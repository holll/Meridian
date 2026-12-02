// Access logs page — per-request logs reported by relay nodes
const accessLogRefreshSeconds = 30;
const accessLogPageSize = 50;

function renderAccessLogs(view) {
  const page = document.getElementById('page-access-logs');
  page.innerHTML = `
    <h1 class="section-title fade-up">访问日志</h1>
    <p class="section-sub fade-up stagger-1">Relay 节点上报的逐请求访问日志</p>
    <div class="controls-row fade-up stagger-1">
      <select class="form-select" id="alog-site-select" aria-label="站点"><option value="">全部站点</option></select>
      <select class="form-select" id="alog-node-select" aria-label="节点"><option value="">全部节点</option></select>
      <select class="form-select" id="alog-isp-select" aria-label="运营商" title="按运营商筛选">
        <option value="">全部运营商</option>
        <option value="telecom">电信</option>
        <option value="unicom">联通</option>
        <option value="mobile">移动</option>
        <option value="hk">港澳</option>
        <option value="oversea">海外</option>
      </select>
      <input type="text" class="form-input" id="alog-ip-input" aria-label="客户端 IP 前缀" placeholder="IP 前缀，如 1.2.3" autocomplete="off" spellcheck="false" style="width:150px">
      <input type="text" class="form-input" id="alog-path-input" aria-label="路径前缀" placeholder="路径前缀，如 /emby/Users" autocomplete="off" spellcheck="false" style="width:180px">
      <input type="number" min="100" max="599" class="form-input" id="alog-status-input" aria-label="HTTP 状态码" placeholder="状态码" style="width:110px" title="按状态码筛选，留空为全部">
      <select class="form-select" id="alog-range-select" aria-label="时间范围" title="时间范围">
        <option value="1">最近 1 小时</option>
        <option value="6">最近 6 小时</option>
        <option value="24" selected>最近 24 小时</option>
        <option value="168">最近 7 天</option>
      </select>
      <button class="btn-login" id="btn-alog-refresh" style="width:auto;padding:8px 18px">刷新</button>
    </div>
    <p class="query-status" id="alog-filter-note" role="status"></p>
    <p class="query-status" id="alog-feedback" role="status"></p>
    <div class="glass-card fade-up stagger-2">
      <div class="glass-card-header">
        <div class="glass-card-title">日志明细</div>
        <span class="alog-countdown" id="alog-countdown"></span>
      </div>
      <div style="overflow-x:auto">
        <table>
          <thead><tr>
            <th>时间</th><th>节点</th><th>站点</th><th>客户端 IP</th><th>归属</th><th>方法</th>
            <th>状态</th><th>路径</th><th>延迟</th><th>出站流量</th>
          </tr></thead>
          <tbody id="alog-table"><tr><td colspan="10" class="relay-loading">加载中...</td></tr></tbody>
        </table>
      </div>
      <nav class="alog-pager" aria-label="日志分页">
        <button type="button" class="btn-login alog-page-btn" id="alog-prev" disabled>上一页</button>
        <span class="alog-page-info" id="alog-page-info" role="status"></span>
        <button type="button" class="btn-login alog-page-btn" id="alog-next" disabled>下一页</button>
      </nav>
    </div>
  `;
  const get = id => page.querySelector('#' + id);
  const site = get('alog-site-select');
  const node = get('alog-node-select');
  const isp = get('alog-isp-select');
  const ip = get('alog-ip-input');
  const path = get('alog-path-input');
  const status = get('alog-status-input');
  const range = get('alog-range-select');
  const tbody = get('alog-table');
  const note = get('alog-filter-note');
  const feedback = get('alog-feedback');
  const countdown = get('alog-countdown');
  const prev = get('alog-prev');
  const next = get('alog-next');
  const pageInfo = get('alog-page-info');
  let seq = 0;
  let pageNumber = 1;
  let totalPages = 1;
  let pending = false;
  let refreshAt = Infinity;
  let exactRange = null;

  const linked = consumeLinkedLogFilter();
  if (linked) {
    // Use the exact IDs even when the options request fails or an item was deleted.
    if (linked.site_id) site.add(new Option(`站点 #${linked.site_id}`, linked.site_id, true, true));
    if (linked.relay_name) node.add(new Option(linked.relay_name, linked.relay_name, true, true));
    if (linked.status) status.value = String(linked.status);
    if (Number.isSafeInteger(linked.from) && Number.isSafeInteger(linked.to) && linked.from > 0 && linked.to >= linked.from) {
      exactRange = {from: linked.from, to: linked.to};
      const interval = `${formatLogTime(linked.from)} – ${formatLogTime(linked.to)}`;
      range.add(new Option('分析时段', 'analysis', true, true));
      range.options[range.selectedIndex].title = interval;
    }
  }

  let optionsError = '';
  function showFilterNote() {
    const exact = range.value === 'analysis' && exactRange;
    note.textContent = [exact ? `分析时段（本地时间）：${formatLogTime(exact.from)} – ${formatLogTime(exact.to)}。` : '', optionsError].filter(Boolean).join(' ');
  }
  function updateCountdown() {
    countdown.textContent = range.value === 'analysis'
      ? '固定分析时段 · 手动刷新'
      : `${Math.max(0, Math.ceil((refreshAt - Date.now()) / 1000))}s 后自动刷新`;
  }
  function setPager() {
    prev.disabled = pending || pageNumber <= 1;
    next.disabled = pending || pageNumber >= totalPages;
  }

  async function load({automatic = false} = {}) {
    if (!view.isCurrent() || (automatic && pending)) return;
    const request = ++seq;
    const isCurrent = () => view.isCurrent() && request === seq;
    const now = Math.floor(Date.now() / 1000);
    const bounds = range.value === 'analysis' && exactRange
      ? exactRange : {from: now - Number(range.value) * 3600, to: now};
    refreshAt = Date.now() + accessLogRefreshSeconds * 1000;
    updateCountdown();
    pending = true;
    setPager();
    if (!automatic) {
      tbody.innerHTML = '<tr><td colspan="10" class="relay-loading">正在加载日志…</td></tr>';
      pageInfo.textContent = '';
      feedback.textContent = '正在加载日志…';
    }
    try {
      const data = await API.getAccessLogs({
        site_id: site.value, relay_name: node.value, isp: isp.value,
        ip: ip.value.trim(), path: path.value.trim(), status: status.value,
        ...bounds, page: pageNumber, page_size: accessLogPageSize,
      });
      if (!isCurrent()) return;
      const logs = data.logs || [];
      const total = data.total || 0;
      totalPages = Math.max(1, Math.ceil(total / accessLogPageSize));
      if (pageNumber > totalPages) {
        pageNumber = totalPages;
        return load();
      }
      feedback.textContent = data.isp_truncated ? '运营商筛选仅统计部分候选日志，条数和分页可能不完整。请缩短时间范围或添加筛选条件。' : '';
      tbody.innerHTML = logs.length ? renderLogRows(logs)
        : '<tr><td colspan="10" class="relay-empty">当前筛选条件下暂无访问日志。</td></tr>';
      pageInfo.textContent = `第 ${pageNumber} / ${totalPages} 页 · 共 ${total} 条`;
    } catch (error) {
      if (!isCurrent()) return;
      if (automatic) {
        feedback.textContent = '自动刷新失败，仍显示上次结果：' + error.message;
      } else {
        feedback.textContent = '加载日志失败：' + error.message;
        tbody.innerHTML = '<tr><td colspan="10" class="relay-empty">未能获取日志，请重试。</td></tr>';
        totalPages = 1;
      }
    } finally {
      if (isCurrent()) {
        pending = false;
        setPager();
      }
    }
  }

  [site, node, isp, ip, path, status, range].forEach(control => {
    control.addEventListener('change', () => {
      pageNumber = 1;
      showFilterNote();
      load();
    });
  });
  get('btn-alog-refresh').addEventListener('click', () => load());
  prev.addEventListener('click', () => { if (!pending && pageNumber > 1) { --pageNumber; load(); } });
  next.addEventListener('click', () => { if (!pending && pageNumber < totalPages) { ++pageNumber; load(); } });
  const refreshTimer = setInterval(() => {
    if (range.value === 'analysis') return;
    updateCountdown();
    if (Date.now() >= refreshAt) load({automatic: true});
  }, 1000);
  loadLogFilterSelects(site, node, view.isCurrent).catch(error => {
    if (!view.isCurrent()) return;
    optionsError = error.message;
    showFilterNote();
  });
  showFilterNote();
  load();
  return () => clearInterval(refreshTimer);
}

function consumeLinkedLogFilter() {
  const linked = sessionStorage.getItem('alog_filter');
  const oldStatus = sessionStorage.getItem('alog_status');
  sessionStorage.removeItem('alog_filter');
  sessionStorage.removeItem('alog_status');
  if (linked) {
    try { return JSON.parse(linked); } catch { /* Ignore an invalid stored filter. */ }
  }
  return oldStatus ? {status: oldStatus} : null;
}

function renderLogRows(logs) {
  return logs.map(l => `
    <tr>
      <td class="mono">${formatLogTime(l.timestamp)}</td>
      <td>${esc(l.relay_name)}</td>
      <td>${l.site_name ? esc(l.site_name) : `<span style="color:var(--white-38)">site#${l.site_id}</span>`}</td>
      <td><span class="mono">${esc(l.client_ip)}</span></td>
      <td>${geoCell(l.geo)}</td>
      <td><span class="alog-method">${esc(l.method)}</span></td>
      <td><span class="alog-status" style="color:${statusColor(l.status)}">${l.status}</span></td>
      <td style="max-width:320px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(l.path)}">${esc(l.path)}</td>
      <td>${formatLatency(l.latency_ms)}</td>
      <td>${formatBytes(l.bytes_out)}</td>
    </tr>
  `).join('');
}
