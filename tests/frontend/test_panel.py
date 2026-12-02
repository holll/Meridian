"""Browser regressions with mocked management APIs and no listening server.

Run from the repository root after installing Playwright and its Chromium:
    python3 -m unittest discover -s tests/frontend -v
"""

import asyncio
import json
import mimetypes
from pathlib import Path
import unittest
from urllib.parse import parse_qs, urlsplit

from playwright.async_api import async_playwright, expect

STATIC = Path(__file__).resolve().parents[2] / 'web' / 'static'
ORIGIN = 'https://meridian.test'
CSP = ("default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; "
       "form-action 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "
       "img-src 'self' data:; font-src 'self'; connect-src 'self'")
SITES = [{'id': 1, 'name': '站点甲'}, {'id': 2, 'name': '站点乙'}]
RELAY = {'nodes': [{'name': 'Tokyo', 'last_seen': 0, 'version': 'v1.0.0'}]}
STATS = '/api/access_logs/stats'
LOGS = '/api/access_logs'
TRENDS = '/api/dashboard/trends'
UPDATE = '/api/admin/update/check'
PASSWORD = '/api/auth/change-password'


class PanelBrowserTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        playwright = await async_playwright().start()
        self.addAsyncCleanup(playwright.stop)
        browser = await playwright.chromium.launch()
        self.addAsyncCleanup(browser.close)
        self.page = await browser.new_page(viewport={'width': 390, 'height': 844}, reduced_motion='reduce')
        self.page.set_default_timeout(4000)
        self.errors = []
        self.requests = []
        self.held = {}
        self.page.on('pageerror', lambda error: self.errors.append(str(error)))
        await self.page.add_init_script('''
            if (!sessionStorage.getItem('fixture')) {
              localStorage.setItem('meridian_token', 'fixture-token');
              localStorage.setItem('meridian_user', 'test-admin');
              sessionStorage.setItem('fixture', 'true');
            }
            window.cspViolations = [];
            document.addEventListener('securitypolicyviolation', e => window.cspViolations.push(e.violatedDirective));
        ''')
        await self.page.route('**/*', self.route)

    async def asyncTearDown(self):
        self.assertEqual(self.errors, [])
        self.assertEqual(await self.page.evaluate('window.cspViolations || []'), [])

    async def route(self, route):
        url = urlsplit(route.request.url)
        if url.netloc != 'meridian.test':
            await route.abort()
            return
        path = url.path
        if path.startswith('/api/'):
            self.requests.append((route.request.method, path, parse_qs(url.query)))
            if path in self.held:
                self.held[path].put_nowait(route)
                return
            payloads = {
                '/api/auth/check': {'needs_setup': False, 'media_origin': 'https://media.meridian.test'},
                '/api/sites': SITES,
                '/api/relay/nodes': RELAY,
                '/api/admin/repo-info': {'stars': 1, 'license': 'MIT'},
                TRENDS: {'range': '24h', 'bucket_seconds': 3600, 'points': [], 'has_data': False},
            }
            if path == '/api/events':
                await route.fulfill(content_type='text/event-stream', body=': heartbeat\n\n')
            elif path in payloads:
                await self.respond(route, payloads[path])
            else:
                await self.respond(route, {'error': 'Unexpected API route'}, status=404)
            return
        asset = STATIC / (path.lstrip('/') or 'index.html')
        if asset.is_file():
            await route.fulfill(path=asset, content_type=mimetypes.guess_type(asset.name)[0],
                                headers={'content-security-policy': CSP})
        else:
            await route.fulfill(status=404)

    def hold(self, *paths):
        for path in paths:
            self.held[path] = asyncio.Queue()

    async def take(self, path):
        return await asyncio.wait_for(self.held[path].get(), timeout=4)

    async def respond(self, route, payload, status=200):
        await route.fulfill(status=status, content_type='application/json', body=json.dumps(payload))

    async def delivered(self, route, payload, status=200):
        async with self.page.expect_event('requestfinished', predicate=lambda request: request.url == route.request.url):
            await self.respond(route, payload, status)
        await self.page.evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))')

    async def open(self, path):
        await self.page.goto(f'{ORIGIN}/#{path}')
        await expect(self.page.locator(f'#page-{path} h1')).to_be_visible()

    async def nav(self, path):
        await self.page.evaluate('(path) => location.hash = path', path)
        await expect(self.page.locator(f'#page-{path} h1')).to_be_visible()

    async def test_mobile_dialogs_keep_focus_and_reject_stale_settings(self):
        self.hold('/api/admin/settings', UPDATE, PASSWORD)
        await self.open('dashboard')
        more = self.page.get_by_role('button', name='更多菜单')
        drawer = self.page.get_by_role('dialog', name='更多菜单')
        await expect(drawer).to_have_count(0)
        for _ in range(12):
            await self.page.keyboard.press('Tab')
            self.assertFalse(await self.page.evaluate("Boolean(document.activeElement.closest('#sidebar'))"))
        await more.focus()
        await self.page.keyboard.press('Enter')
        await expect(more).to_have_attribute('aria-expanded', 'true')
        await expect(drawer.get_by_role('button', name='关闭菜单')).to_be_focused()
        await expect(drawer.get_by_role('button', name='退出登录')).to_be_visible()
        await self.page.keyboard.press('Escape')
        await expect(more).to_be_focused()
        await expect(more).to_have_attribute('aria-expanded', 'false')

        await more.click()
        await drawer.get_by_role('button', name='设置').click()
        stale_settings = await self.take('/api/admin/settings')
        settings = self.page.get_by_role('dialog', name='设置')
        await expect(settings.get_by_role('button', name='关闭弹窗')).to_be_focused()
        await expect(settings.locator('#modal-footer button')).to_have_count(0)
        await self.page.keyboard.press('Escape')
        await expect(more).to_be_focused()

        await more.click()
        await drawer.get_by_role('button', name='关于').click()
        about = self.page.get_by_role('dialog', name='关于')
        first = await self.take(UPDATE)
        await self.delivered(stale_settings, {'version': 'stale-dialog-version'})
        await expect(about.get_by_text('stale-dialog-version')).to_have_count(0)
        await self.respond(first, {'error': '发布服务暂不可用'}, status=502)
        await expect(about.locator('#about-version')).to_contain_text('检查更新失败：发布服务暂不可用')
        await about.get_by_role('button', name='检查更新').click()
        await self.respond(await self.take(UPDATE), {'available': False, 'update_available': True,
                            'status': 'manual_required', 'current': 'v1.0.0', 'latest': 'v1.1.0',
                            'reason': '请在主机上手动更新'})
        await expect(about.locator('#about-version')).to_contain_text('v1.1.0')
        await expect(about.locator('#about-manual-update')).to_contain_text('install.sh) update')
        await expect(about.get_by_role('link', name='GitHub Releases')).to_be_visible()
        await expect(about.get_by_role('button', name='立即更新')).to_have_count(0)
        for _ in range(8):
            await self.page.keyboard.press('Tab')
            self.assertTrue(await self.page.evaluate("document.activeElement === document.body || Boolean(document.activeElement.closest('#modal'))"))
        await self.page.keyboard.press('Escape')
        await expect(more).to_be_focused()

        await more.click()
        await drawer.get_by_role('button', name='设置').click()
        await self.respond(await self.take('/api/admin/settings'), {'version': 'v1.0.0'})
        await settings.get_by_label('当前密码').fill('old-password')
        await settings.get_by_label('新密码（8–72 字节）').fill('new-password')
        confirmation = settings.get_by_label('确认新密码')
        await confirmation.fill('not-equal')
        await confirmation.press('Enter')
        await expect(settings.get_by_role('alert')).to_contain_text('两次输入的新密码不一致')
        await confirmation.fill('new-password')
        await confirmation.press('Enter')
        change = await self.take(PASSWORD)
        await expect(settings.get_by_role('button', name='正在修改…')).to_be_disabled()
        await self.page.keyboard.press('Escape')
        await more.click()
        await drawer.get_by_role('button', name='关于').click()
        await self.delivered(change, {'error': '旧密码错误'}, status=400)
        await expect(about.get_by_text('旧密码错误')).to_have_count(0)
        self.assertFalse(any(method == 'POST' and '/update' in path for method, path, _ in self.requests))

    async def test_site_form_keeps_edits_and_resets_scroll(self):
        await self.page.set_viewport_size({'width': 390, 'height': 500})
        await self.open('sites')
        add = self.page.get_by_role('button', name='添加站点')
        await add.click()
        dialog = self.page.get_by_role('dialog', name='添加站点')
        name = dialog.get_by_label('站点名称')
        body = dialog.locator('#modal-body')
        await name.fill('未保存站点')
        self.assertGreater(await body.evaluate('(element) => element.scrollHeight - element.clientHeight'), 0)
        await body.evaluate('(element) => element.scrollTop = element.scrollHeight')
        self.assertGreater(await body.evaluate('(element) => element.scrollTop'), 0)
        await expect(dialog.get_by_role('button', name='创建')).to_be_in_viewport()
        await self.page.mouse.click(1, 1)
        await expect(dialog).to_be_visible()
        await expect(name).to_have_value('未保存站点')
        await self.page.keyboard.press('Escape')
        await expect(add).to_be_focused()
        await add.click()
        await expect(dialog).to_be_visible()
        self.assertEqual(await body.evaluate('(element) => element.scrollTop'), 0)
        await expect(name).to_have_value('')

    async def test_desktop_account_and_relay_manual_update(self):
        self.hold(UPDATE, '/api/admin/repo-info')
        await self.page.set_viewport_size({'width': 1200, 'height': 900})
        await self.open('relay')
        account = self.page.get_by_role('button', name='管理员选项')
        await account.focus()
        await self.page.keyboard.press('Enter')
        await expect(account).to_have_attribute('aria-expanded', 'true')
        await self.page.keyboard.press('Escape')
        await expect(account).to_be_focused()
        await account.click()
        await self.page.get_by_role('button', name='关于').click()
        await self.respond(await self.take(UPDATE), {'available': False, 'update_available': False,
                            'status': 'manual_required', 'current': 'v1.1.0', 'latest': 'v1.1.0'})
        await self.respond(await self.take('/api/admin/repo-info'), {'error': '仓库信息暂不可用'})
        about_version = self.page.locator('#about-version')
        await expect(about_version).to_contain_text('没有更高版本')
        await expect(self.page.locator('#about-repo')).to_have_text('仓库信息暂不可用')
        await self.page.get_by_role('button', name='检查更新').click()
        await self.respond(await self.take(UPDATE), {'available': False, 'update_available': False,
                            'status': 'manual_required', 'comparable': False,
                            'current': 'custom', 'latest': 'v1.1.0',
                            'reason': '当前构建的版本无法自动比较，请在发布页手动核对。'})
        await expect(about_version).to_contain_text('当前构建的版本无法自动比较')
        await expect(about_version).not_to_contain_text('没有更高版本')
        await self.page.get_by_text('如何手动更新').click()
        await expect(self.page.get_by_role('link', name='GitHub Releases')).to_be_visible()
        await self.page.keyboard.press('Escape')
        await expect(account).to_be_focused()
        await self.page.get_by_text('如何更新节点').click()
        await expect(self.page.locator('.relay-update-command')).to_contain_text('install-relay.sh) update')
        delete = self.page.get_by_role('button', name='删除节点 Tokyo')
        await delete.focus()
        await self.page.keyboard.press('Enter')
        dialog = self.page.get_by_role('dialog', name='删除节点')
        await expect(dialog.get_by_role('button', name='取消')).to_be_focused()
        await self.page.keyboard.press('Escape')
        await expect(delete).to_be_focused()
        await account.click()
        self.page.once('dialog', lambda confirmation: confirmation.accept())
        await self.page.get_by_role('button', name='退出登录').click()
        await expect(self.page.get_by_label('用户名')).to_be_focused()
        await expect(self.page.get_by_label('密码', exact=True)).to_be_visible()

    async def test_diagnostics_ignore_out_of_order_and_abandoned_results(self):
        first_path, second_path = '/api/sites/1/diag', '/api/sites/2/diag'
        self.hold(first_path, second_path)
        await self.open('diagnostics')
        select = self.page.get_by_label('站点')
        scan = self.page.get_by_role('button', name='开始诊断')
        feedback = self.page.locator('#diag-status')
        await scan.click()
        old = await self.take(first_path)
        await expect(self.page.get_by_role('button', name='诊断中…')).to_be_disabled()
        await select.select_option('2')
        await scan.click()
        current = await self.take(second_path)
        await self.delivered(old, {'error': '过期错误'}, status=500)
        await expect(feedback).to_have_text('正在诊断 站点乙…')
        await expect(self.page.get_by_role('button', name='诊断中…')).to_be_disabled()
        await self.respond(current, {'upstreams': {'primary': {'effective_url': 'https://current.test'}}})
        await expect(feedback).to_have_text('站点乙 的诊断已完成。')
        await expect(self.page.get_by_text('https://current.test').first).to_be_visible()
        await scan.click()
        abandoned = await self.take(second_path)
        await self.nav('dashboard')
        await self.nav('diagnostics')
        await self.delivered(abandoned, {'upstreams': {'primary': {'effective_url': 'https://abandoned.test'}}})
        await expect(self.page.get_by_text('https://abandoned.test')).to_have_count(0)
        await expect(scan).to_be_enabled()

    async def test_analysis_and_logs_preserve_exact_snapshot_and_latest_response(self):
        self.hold(STATS, LOGS)
        await self.open('access-analysis')
        stale_range = await self.take(STATS)
        await self.page.locator('#aan-range-select').select_option('168')
        stale_sort = await self.take(STATS)
        await self.page.get_by_role('button', name='按流量').click()
        current = await self.take(STATS)
        query = parse_qs(urlsplit(current.request.url).query)
        start, end = (int(query[key][0]) for key in ('from', 'to'))
        self.assertEqual(end - start, 168 * 3600)
        self.assertEqual(query['top_sort'], ['bytes'])
        first_bucket = start // 3600 * 3600
        await self.respond(current, {
            'trend': [{'bucket': first_bucket, 'requests': 3, 'bytes_out': 24},
                      {'bucket': first_bucket + 7200, 'requests': 4, 'bytes_out': 510}],
            'status': [{'status': 503, 'count': 7}], 'top_ips': [{'ip': '192.0.2.1', 'count': 2}],
        })
        status = self.page.locator('button[data-status="503"]')
        await expect(status).to_be_visible()
        await self.delivered(stale_range, {'error': '过期分析错误'}, status=500)
        await self.delivered(stale_sort, {'status': [{'status': 200, 'count': 100}]})
        await expect(status).to_be_visible()
        await expect(self.page.get_by_text('过期分析错误')).to_have_count(0)
        await expect(self.page.locator('#aan-trend-table tr')).to_have_count(169)
        await self.page.get_by_text('查看每小时数据').click()
        await expect(self.page.locator('#aan-trend-table tr').nth(1).locator('td').first).to_have_text('0')
        await expect(self.page.get_by_role('columnheader', name='榜内占比')).to_be_visible()
        canvas = self.page.locator('#aanChart')
        width = await canvas.evaluate('el => el.width')
        await self.page.set_viewport_size({'width': 550, 'height': 844})
        await self.page.wait_for_function('width => document.querySelector("#aanChart").width !== width', arg=width)
        self.assertEqual(sum(path == STATS for _, path, _ in self.requests), 3)

        # Move the clock without waiting: the click must use the rendered result, not Date.now().
        await self.page.evaluate('Date.now = () => new Date().valueOf() + 12345000')
        await status.focus()
        await self.page.keyboard.press('Enter')
        first = await self.take(LOGS)
        drill = parse_qs(urlsplit(first.request.url).query)
        self.assertEqual({key: drill[key] for key in ('from', 'to')}, {key: query[key] for key in ('from', 'to')})
        self.assertEqual(drill['status'], ['503'])
        self.assertEqual(drill['page'], ['1'])
        await self.respond(first, {'logs': [], 'total': 60, 'isp_truncated': True})
        await expect(self.page.locator('#alog-feedback')).to_contain_text('候选日志')
        await expect(self.page.locator('#alog-countdown')).to_contain_text('固定分析时段')
        await self.page.get_by_role('button', name='下一页').click()
        old = await self.take(LOGS)
        self.assertEqual(parse_qs(urlsplit(old.request.url).query)['page'], ['2'])
        await self.page.locator('#alog-status-input').fill('504')
        await self.page.locator('#alog-status-input').dispatch_event('change')
        new = await self.take(LOGS)
        updated = parse_qs(urlsplit(new.request.url).query)
        self.assertEqual(updated['page'], ['1'])
        self.assertEqual(updated['status'], ['504'])
        self.assertEqual(updated['to'], query['to'])
        await self.respond(new, {'logs': [{'timestamp': end, 'status': 504, 'site_id': 1,
                                          'relay_name': 'Tokyo', 'client_ip': '192.0.2.1', 'method': 'GET',
                                          'path': '/latest', 'latency_ms': 1, 'bytes_out': 2}], 'total': 1})
        latest = self.page.get_by_text('/latest')
        await expect(latest).to_be_visible()
        await self.delivered(old, {'error': '过期日志错误'}, status=500)
        await expect(latest).to_be_visible()
        await expect(self.page.get_by_text('过期日志错误')).to_have_count(0)
        await self.nav('dashboard')
        await self.nav('access-logs')
        new_start = await self.take(LOGS)
        self.assertEqual(parse_qs(urlsplit(new_start.request.url).query)['page'], ['1'])
        await self.respond(new_start, {'logs': [], 'total': 0})
        await expect(self.page.locator('#alog-page-info')).to_contain_text('共 0 条')

    async def test_dashboard_traffic_trends_use_latest_range_and_site(self):
        self.hold(TRENDS)
        await self.open('dashboard')
        initial = await self.take(TRENDS)
        site = self.page.get_by_role('combobox', name='统计站点')
        period = self.page.get_by_role('combobox', name='时间范围')
        self.assertEqual(parse_qs(urlsplit(initial.request.url).query), {'range': ['24h']})
        await expect(site).to_be_enabled()
        await period.select_option('30d')
        earlier = await self.take(TRENDS)
        await site.select_option('2')
        newest = await self.take(TRENDS)
        self.assertEqual(parse_qs(urlsplit(newest.request.url).query), {'range': ['30d'], 'site_id': ['2']})
        await self.respond(newest, {
            'range': '30d', 'bucket_seconds': 86400, 'has_data': True,
            'points': [{'start': 1767225600, 'bytes_in': 512, 'bytes_out': 2048},
                       {'start': 1767312000, 'bytes_in': 0, 'bytes_out': 0}],
        })
        await expect(self.page.locator('#dash-trends-status')).to_contain_text('2 个时间段')
        await self.delivered(initial, {'error': '过期请求'}, status=500)
        await self.delivered(earlier, {'has_data': False, 'points': []})
        await expect(self.page.locator('#dash-trends-status')).to_contain_text('2 个时间段')
        await self.page.get_by_text('查看逐日数据').press('Enter')
        details = self.page.get_by_role('region', name='历史流量明细（UTC）')
        await expect(details.get_by_role('rowheader', name='2026-01-01')).to_be_visible()
        await expect(details.get_by_role('cell', name='2,048', exact=True)).to_be_visible()
        await self.page.keyboard.press('Tab')
        await expect(details).to_be_focused()
        await period.select_option('7d')
        empty = await self.take(TRENDS)
        await self.respond(empty, {'range': '7d', 'bucket_seconds': 3600, 'has_data': False, 'points': []})
        await expect(self.page.locator('#dash-trends-status')).to_contain_text('暂无已入库流量')
        await expect(details).to_have_count(0)
