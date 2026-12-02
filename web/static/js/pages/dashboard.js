let dashSSE = null;
let dashAbortController = null;
let dashRetryTimer = null;

function renderDashboard(view) {
  const page = document.getElementById('page-dashboard');
  page.innerHTML = `
    <h1 class="section-title fade-up">仪表盘</h1>
    <p class="section-sub fade-up stagger-1">Emby 反代服务运行概览 <span class="live-indicator" id="sse-status">● 实时</span></p>
    <div class="stats-row" id="dash-stats">
      <div class="stat-card c-blue fade-up stagger-1">
        <div class="stat-icon-wrap blue">
          <svg viewBox="0 0 24 24"><rect x="2" y="3" width="20" height="14" rx="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>
        </div>
        <div class="stat-number" id="s-total">—</div>
        <div class="stat-title">站点总数</div>
      </div>
      <div class="stat-card c-green fade-up stagger-2">
        <div class="stat-icon-wrap green">
          <svg viewBox="0 0 24 24"><path d="M22 11.08V12a10 10 0 1 1-5.93-9.14"/><polyline points="22 4 12 14.01 9 11.01"/></svg>
        </div>
        <div class="stat-number" id="s-running">—</div>
        <div class="stat-title">运行中</div>
      </div>
      <div class="stat-card c-teal fade-up stagger-3">
        <div class="stat-icon-wrap teal">
          <svg viewBox="0 0 24 24"><polyline points="22 12 18 12 15 21 9 3 6 12 2 12"/></svg>
        </div>
        <div class="stat-number" id="s-traffic">0 B</div>
        <div class="stat-title">总流量</div>
      </div>
      <div class="stat-card c-orange fade-up stagger-4">
        <div class="stat-icon-wrap orange">
          <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/></svg>
        </div>
        <div class="stat-number" id="s-uptime">—</div>
        <div class="stat-title">运行时长</div>
      </div>
    </div>
    <section class="glass-card dash-trends fade-up stagger-4" aria-labelledby="dash-trends-title">
      <header class="dash-trends-head">
        <div>
          <h2 class="glass-card-title" id="dash-trends-title">历史流量</h2>
          <p id="dash-trends-note">仅含升级后已入库的 Master 与 Relay 流量，不含尚未上报的数据。时间使用 UTC。</p>
        </div>
        <div class="dash-trends-filters">
          <label for="dash-trends-range">时间范围
            <select class="form-select" id="dash-trends-range">
              <option value="24h">最近 24 小时</option><option value="7d">最近 7 天</option><option value="30d">最近 30 天</option>
            </select>
          </label>
          <label for="dash-trends-site">统计站点
            <select class="form-select" id="dash-trends-site" disabled><option value="">全部站点</option></select>
          </label>
        </div>
      </header>
      <p class="dash-trends-site-note" id="dash-trends-site-note" role="status" hidden></p>
      <p class="dash-trends-status" id="dash-trends-status" role="status">正在读取历史流量…</p>
      <div id="dash-trends-result" hidden></div>
    </section>
    <div class="glass-card fade-up stagger-4">
      <div class="glass-card-header">
        <div class="glass-card-title"><span class="live-dot"></span>站点实时状态</div>
        <div class="glass-card-title" style="font-size:.72rem;color:var(--white-38)" id="s-requests">0 请求</div>
      </div>
      <div style="overflow-x:auto">
        <table>
          <thead><tr>
            <th>站点</th><th>状态</th><th>回源地址</th><th>UA 模式</th><th>访问路径</th><th>已用流量</th>
          </tr></thead>
          <tbody id="dash-table"></tbody>
        </table>
      </div>
    </div>
  `;

  const {updateSites, sitesUnavailable} = mountDashboardTrends(page, view);
  startDashSSE();
  loadDashboardTable(view, updateSites, sitesUnavailable);
}

function mountDashboardTrends(page, view) {
  const range = page.querySelector('#dash-trends-range');
  const site = page.querySelector('#dash-trends-site');
  const siteNote = page.querySelector('#dash-trends-site-note');
  const status = page.querySelector('#dash-trends-status');
  const result = page.querySelector('#dash-trends-result');
  let latest = 0;

  async function load() {
    const request = ++latest;
    const current = () => view.isCurrent() && request === latest;
    result.hidden = true;
    result.replaceChildren();
    status.classList.remove('dash-trends-loaded');
    status.textContent = '正在读取历史流量…';
    try {
      const trends = await API.dashboardTrends({range: range.value, site_id: site.value});
      if (!current()) return;
      if (!trends.has_data || !trends.points?.length) {
        status.textContent = '这个时间范围暂无已入库流量。';
        return;
      }
      renderTrendChart(result, trends);
      status.textContent = `已加载历史流量，${trends.points.length} 个时间段。`;
      status.classList.add('dash-trends-loaded');
      result.hidden = false;
    } catch {
      if (current()) status.textContent = '历史流量加载失败，请切换时间范围或重新进入仪表盘。';
    }
  }

  range.addEventListener('change', load);
  site.addEventListener('change', load);
  load();
  return {
    updateSites(sites) {
      for (const item of sites) site.add(new Option(item.name, item.id));
      site.disabled = sites.length === 0;
    },
    sitesUnavailable() {
      siteNote.textContent = '站点列表加载失败，暂时只能查看全部站点。';
      siteNote.hidden = false;
    },
  };
}

function formatTrendBytes(bytes) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB', 'EiB'];
  const index = bytes >= 1 ? Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1) : 0;
  return `${(bytes / 1024 ** index).toLocaleString('zh-CN', {maximumFractionDigits: 1})} ${units[index]}`;
}

function renderTrendChart(result, {points, bucket_seconds: bucketSeconds}) {
  const value = (point, field) => Math.max(0, Number(point[field]) || 0);
  const hourly = bucketSeconds === 3600;
  const fmt = (point, compact = false) => {
    const timestamp = new Date(point.start * 1000).toISOString();
    const day = compact ? timestamp.slice(5, 10) : timestamp.slice(0, 10);
    return hourly ? `${day} ${timestamp.slice(11, 16)}` : day;
  };
  const totals = {bytes_in: 0, bytes_out: 0};
  let max = 0;
  for (const point of points) {
    for (const field of Object.keys(totals)) {
      const n = value(point, field);
      totals[field] += n;
      max = Math.max(max, n);
    }
  }
  const top = Math.max(max, 1);
  const chartLine = field => points.map((p, i) => {
    const x = points.length > 1 ? i * 800 / (points.length - 1) : 400;
    const y = 154 - value(p, field) * 148 / top;
    return `${x.toFixed(2)},${y.toFixed(2)}`;
  }).join(' ');
  const byteNumber = new Intl.NumberFormat('zh-CN');

  result.innerHTML = `
    <div class="dash-trends-legend" role="group" aria-label="所选时间范围内流量">
      <span><i class="dash-trends-key inbound" aria-hidden="true"></i>入站 <strong>${formatTrendBytes(totals.bytes_in)}</strong></span>
      <span><i class="dash-trends-key outbound" aria-hidden="true"></i>出站 <strong>${formatTrendBytes(totals.bytes_out)}</strong></span>
    </div>
    <div class="dash-trends-chart" aria-hidden="true">
      <div class="dash-trends-scale"><span>${formatTrendBytes(max)}</span><span>${formatTrendBytes(max / 2)}</span><span>0 B</span></div>
      <svg viewBox="0 0 800 160" preserveAspectRatio="none" focusable="false">
        <path class="dash-trends-grid" d="M0 6H800M0 80H800M0 154H800" vector-effect="non-scaling-stroke"/>
        <polyline class="dash-trends-series inbound" points="${chartLine('bytes_in')}" vector-effect="non-scaling-stroke"/>
        <polyline class="dash-trends-series outbound" points="${chartLine('bytes_out')}" vector-effect="non-scaling-stroke"/>
      </svg>
      <div class="dash-trends-times"><span>${fmt(points[0], true)}</span><span>${fmt(points[points.length - 1], true)}</span></div>
    </div>
    <details class="dash-trends-details">
      <summary>查看${hourly ? '逐小时' : '逐日'}数据</summary>
      <div class="dash-trends-scroll" role="region" aria-labelledby="dash-trends-caption" tabindex="0">
        <table>
          <caption id="dash-trends-caption">历史流量明细（UTC）</caption>
          <thead><tr><th scope="col">时段起点</th><th scope="col">入站（字节）</th><th scope="col">出站（字节）</th></tr></thead>
          <tbody>${points.map(point => `<tr><th scope="row">${fmt(point)}</th><td>${byteNumber.format(value(point, 'bytes_in'))}</td><td>${byteNumber.format(value(point, 'bytes_out'))}</td></tr>`).join('')}</tbody>
        </table>
      </div>
    </details>`;
}

function startDashSSE() {
  stopDashSSE();
  startFetchSSE();
}

function queueDashSSERetry() {
  if (dashRetryTimer) clearTimeout(dashRetryTimer);
  dashRetryTimer = setTimeout(() => {
    if (Router.current === 'dashboard' && API.token) startFetchSSE();
  }, 5000);
}

async function startFetchSSE() {
  const statusEl = document.getElementById('sse-status');
  const controller = new AbortController();
  dashAbortController = controller;

  try {
    const resp = await fetch('/api/events', {
      headers: { 'Authorization': 'Bearer ' + API.token },
      signal: controller.signal,
    });

    if (!resp.ok) throw new Error('SSE failed');
    if (dashAbortController !== controller) return;

    if (statusEl) statusEl.style.color = 'var(--green)';

    const reader = resp.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';

    while (true) {
      const { done, value } = await reader.read();
      if (done || controller.signal.aborted) break;

      buffer += decoder.decode(value, { stream: true });
      const lines = buffer.split('\n');
      buffer = lines.pop();

      for (const line of lines) {
        if (!line.startsWith('data: ')) continue;
        try {
          updateDashboardLive(JSON.parse(line.slice(6)));
        } catch (e) {
          // Skip malformed chunks and keep stream alive.
        }
      }
    }

    if (!controller.signal.aborted && dashAbortController === controller && Router.current === 'dashboard') {
      if (statusEl) statusEl.style.color = 'var(--red)';
      queueDashSSERetry();
    }
  } catch (e) {
    if (controller.signal.aborted || dashAbortController !== controller) return;
    console.warn('SSE connection lost, retrying in 5s...', e);
    if (statusEl) statusEl.style.color = 'var(--red)';
    queueDashSSERetry();
  }
}

function updateDashboardLive(stats) {
  animateValue('s-total', stats.total_sites || 0);
  animateValue('s-running', stats.running_sites || 0);

  const trafficEl = document.getElementById('s-traffic');
  if (trafficEl) trafficEl.textContent = formatBytes(stats.total_traffic || 0);

  const uptimeEl = document.getElementById('s-uptime');
  if (uptimeEl) uptimeEl.textContent = formatUptime(stats.uptime_seconds || 0);

  const requestsEl = document.getElementById('s-requests');
  if (requestsEl) requestsEl.textContent = formatNumber(stats.total_requests || 0) + ' 请求';
}

function formatUptime(seconds) {
  if (seconds < 60) return seconds + 's';
  if (seconds < 3600) return Math.floor(seconds / 60) + '分';
  if (seconds < 86400) return Math.floor(seconds / 3600) + '时' + Math.floor((seconds % 3600) / 60) + '分';
  return Math.floor(seconds / 86400) + '天' + Math.floor((seconds % 86400) / 3600) + '时';
}

function formatNumber(n) {
  return n.toLocaleString();
}

function animateValue(id, newVal) {
  const el = document.getElementById(id);
  if (!el) return;
  const current = parseInt(el.textContent, 10) || 0;
  if (current === newVal) return;
  el.textContent = newVal;
  el.style.transition = 'transform .15s';
  el.style.transform = 'scale(1.08)';
  setTimeout(() => { el.style.transform = ''; }, 150);
}

function stopDashSSE() {
  if (dashRetryTimer) {
    clearTimeout(dashRetryTimer);
    dashRetryTimer = null;
  }
  if (dashAbortController) {
    dashAbortController.abort();
    dashAbortController = null;
  }
  if (dashSSE) {
    dashSSE.close();
    dashSSE = null;
  }
}

async function loadDashboardTable(view, onSites, onFailure) {
  try {
    const sites = await API.listSites();
    if (!view?.isCurrent()) return;
    onSites?.(sites || []);
    const tbody = document.getElementById('dash-table');
    if (!tbody) return;

    if (!sites || sites.length === 0) {
      tbody.innerHTML = '<tr><td colspan="6" style="text-align:center;color:var(--white-38);padding:40px">暂无站点，前往站点管理添加</td></tr>';
      return;
    }

    tbody.innerHTML = sites.map(s => `
      <tr>
        <td style="font-weight:600">${esc(s.name)}</td>
        <td><span class="status-badge"><span class="status-led ${s.running ? 'on' : 'off'}"></span>${s.running ? '运行中' : '已停止'}</span></td>
        <td class="mono">${esc(s.target_url)}</td>
        <td><span class="pill ${uaClassMap[s.ua_mode] || 'pill-blue'}">${esc(uaNameMap[s.ua_mode] || s.ua_mode)}</span></td>
        <td class="mono">${esc((window.ROUTE_PREFIX || '') + s.path_prefix)}</td>
        <td>${formatBytes(s.traffic_used)}</td>
      </tr>
    `).join('');
  } catch (e) {
    if (!view?.isCurrent()) return;
    onFailure?.();
    console.error('Dashboard table load error:', e);
  }
}

function loadDashboardData() {
  loadDashboardTable(Router.view);
}

const uaClassMap = { passthrough: 'pill-gray', infuse: 'pill-blue', web: 'pill-green', client: 'pill-orange', custom: 'pill-purple' };
const uaNameMap = { passthrough: '跟随', infuse: 'Infuse', web: 'Web', client: '客户端', custom: '自定义' };

function formatBytes(bytes) {
  if (!bytes || !isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  const i = Math.floor(Math.log(bytes) / Math.log(1024));
  return (bytes / Math.pow(1024, i)).toFixed(i > 1 ? 1 : 0) + ' ' + units[i];
}

function esc(str) {
  return String(str).replace(/[&<>"']/g, char => ({
    '&': '&amp;',
    '<': '&lt;',
    '>': '&gt;',
    '"': '&quot;',
    "'": '&#39;',
  })[char]);
}

// Shared helpers for the access log pages (loaded before them in index.html).

function formatLogTime(ts) {
  const d = new Date(ts * 1000);
  const p = n => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

function statusColor(code) {
  if (code >= 500) return '#ff6b6b';
  if (code >= 400) return '#ffa94d';
  if (code >= 300) return '#64d2ff';
  return '#51cf66';
}

function formatLatency(ms) {
  if (ms >= 1000) return (ms / 1000).toFixed(1) + ' s';
  return ms + ' ms';
}

// ispZh maps an ASN org name to its Chinese operator label, keeping unknown
// (mostly foreign) ISPs as-is. Mirrors DetectISP on the backend.
function ispZh(org) {
  if (!org) return '';
  const o = org.toLowerCase();
  if (o.includes('chinanet') || o.includes('china telecom')) return '中国电信';
  if (o.includes('china unicom')) return '中国联通';
  if (o.includes('china mobile')) return '中国移动';
  return org;
}

// geoCell renders the geolocation/ISP attribution for one IP (from GeoLite).
// Domestic (China) traffic omits the country, showing only the ISP.
function geoCell(geo) {
  if (!geo) return '<span style="color:var(--white-38)">—</span>';
  const org = ispZh(geo.org || '');
  const isChina = geo.country === '中国' || geo.countryCode === 'CN';
  if (isChina) {
    return org
      ? `<div class="geo-main">${esc(org)}</div>`
      : '<span style="color:var(--white-38)">中国</span>';
  }
  const place = [geo.country, geo.city].filter(Boolean).join(' · ');
  return `<div class="geo-main">${esc(place)}</div>${org ? `<div class="geo-sub">${esc(org)}</div>` : ''}`;
}

async function loadLogFilterSelects(siteSelect, nodeSelect, isCurrent) {
  const [sites, relay] = await Promise.allSettled([API.listSites(), API.getRelayNodes()]);
  if (!isCurrent()) return;
  function addOption(select, label, value) {
    const existing = Array.from(select.options).find(option => option.value === String(value));
    if (existing) existing.textContent = label;
    else select.add(new Option(label, value));
  }
  for (const site of sites.value || []) addOption(siteSelect, site.name, site.id);
  for (const node of relay.value?.nodes || []) addOption(nodeSelect, node.name, node.name);
  if (sites.status === 'rejected' || relay.status === 'rejected') throw new Error('部分筛选选项加载失败');
}
