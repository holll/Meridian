// Access log analysis page — aggregations over relay-reported access logs
function renderAccessAnalysis(view) {
  const page = document.getElementById('page-access-analysis');
  page.innerHTML = `
    <h1 class="section-title fade-up">日志分析</h1>
    <p class="section-sub fade-up stagger-1">基于 Relay 访问日志的请求与流量分析</p>
    <div class="controls-row fade-up stagger-1">
      <select class="form-select" id="aan-site-select" aria-label="站点"><option value="">全部站点</option></select>
      <select class="form-select" id="aan-node-select" aria-label="节点"><option value="">全部节点</option></select>
      <select class="form-select" id="aan-range-select" aria-label="时间范围">
        <option value="24">最近 24 小时</option>
        <option value="168">最近 7 天</option>
      </select>
      <div class="aan-top-sort" id="aan-top-sort" role="group" aria-label="热门资源排序">
        <button type="button" class="aan-sort-btn" data-sort="count" aria-pressed="true">按次数</button>
        <button type="button" class="aan-sort-btn" data-sort="bytes" aria-pressed="false">按流量</button>
      </div>
      <button class="btn-login" id="btn-aan-refresh" style="width:auto;padding:8px 18px">刷新</button>
    </div>
    <p class="query-status" id="aan-filter-note" role="status"></p>
    <p class="query-status" id="aan-feedback" role="status"></p>
    <div id="aan-results" hidden>
    <div class="stats-row" id="aan-stats"></div>
    <div class="chart-wrap fade-up">
      <div class="chart-head">
        <h3>请求量与出站流量趋势</h3>
        <div class="chart-legend">
          <div class="legend-item"><div class="legend-dot" style="background:#1e63ff"></div>请求数</div>
          <div class="legend-item"><div class="legend-dot out"></div>出站流量</div>
        </div>
      </div>
      <canvas id="aanChart" aria-hidden="true"></canvas>
      <details class="aan-trend-data">
        <summary>查看每小时数据</summary>
        <div style="overflow-x:auto"><table>
          <caption>按小时统计请求数和出站流量（当地时间）</caption>
          <thead><tr><th scope="col">小时</th><th scope="col">请求数</th><th scope="col">出站流量</th></tr></thead>
          <tbody id="aan-trend-table"></tbody>
        </table></div>
      </details>
    </div>
    <div class="aan-cols fade-up">
      <div class="glass-card">
        <div class="glass-card-header"><div class="glass-card-title">状态码分布</div></div>
        <div class="aan-status-grid" id="aan-status"></div>
      </div>
      <div class="glass-card">
        <div class="glass-card-header">
          <div class="glass-card-title">TOP 资源</div>
        </div>
        <div style="overflow-x:auto"><table>
          <thead><tr><th>路径</th><th>次数</th><th>占比</th><th>流量</th></tr></thead>
          <tbody id="aan-paths"></tbody>
        </table></div>
      </div>
    </div>
    <div class="aan-cols fade-up">
      <div class="glass-card">
        <div class="glass-card-header"><div class="glass-card-title">TOP 地区</div></div>
        <div style="overflow-x:auto"><table>
          <thead><tr><th>地区</th><th>次数</th><th>占比</th><th>流量</th></tr></thead>
          <tbody id="aan-countries"></tbody>
        </table></div>
      </div>
      <div class="glass-card">
        <div class="glass-card-header"><div class="glass-card-title">TOP 运营商</div></div>
        <div style="overflow-x:auto"><table>
          <thead><tr><th>运营商</th><th>次数</th><th>占比</th><th>流量</th></tr></thead>
          <tbody id="aan-orgs"></tbody>
        </table></div>
      </div>
    </div>
    <div class="glass-card fade-up">
      <div class="glass-card-header"><div class="glass-card-title">TOP 客户端 IP（最多 20 项）</div></div>
      <div style="overflow-x:auto"><table>
        <thead><tr><th>IP</th><th>归属</th><th>次数</th><th>榜内占比</th><th>出站流量</th><th>平均延迟</th></tr></thead>
        <tbody id="aan-ips"></tbody>
      </table></div>
    </div>
    </div>
  `;
  const get = id => page.querySelector('#' + id);
  const site = get('aan-site-select');
  const node = get('aan-node-select');
  const range = get('aan-range-select');
  const feedback = get('aan-feedback');
  const results = get('aan-results');
  const canvas = get('aanChart');
  const sortButtons = page.querySelectorAll('.aan-sort-btn');
  let topSort = 'count';
  let seq = 0;
  let chart = null;
  let lastSize = '';

  function redraw() {
    if (!view.isCurrent() || !chart) return;
    const box = canvas.parentElement;
    const style = getComputedStyle(box);
    const width = box.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
    const dpr = window.devicePixelRatio || 1;
    const size = `${width}:${dpr}`;
    if (width > 0 && size !== lastSize) {
      lastSize = size;
      drawTrendChart(canvas, chart.trend, chart.hours, width, dpr);
    }
  }
  const observer = new ResizeObserver(redraw);
  observer.observe(canvas.parentElement);
  window.addEventListener('resize', redraw);

  async function load() {
    if (!view.isCurrent()) return;
    const request = ++seq;
    const isCurrent = () => view.isCurrent() && request === seq;
    const hours = Number(range.value);
    const now = Math.floor(Date.now() / 1000);
    const query = {site_id: site.value, relay_name: node.value, from: now - hours * 3600, to: now, top_sort: topSort};
    const selection = `${site.selectedOptions[0].text} / ${node.selectedOptions[0].text}`;
    feedback.textContent = '正在加载分析数据…';
    results.hidden = true;
    chart = null;
    sortButtons.forEach(button => {
      const active = button.dataset.sort === topSort;
      button.classList.toggle('active', active);
      button.setAttribute('aria-pressed', String(active));
    });
    try {
      const stats = await API.getAccessLogStats(query);
      if (!isCurrent()) return;
      const trend = completeHourlyTrend(stats.trend || [], query.from, query.to);
      const status = stats.status || [];
      const paths = stats.top_paths || [];
      const ips = stats.top_ips || [];
      const totalReq = trend.reduce((s, t) => s + (t.requests || 0), 0);

      get('aan-stats').innerHTML = `
        <div class="stat-card c-blue fade-up">
          <div class="stat-number">${totalReq}</div>
          <div class="stat-title">请求总数</div>
        </div>
        <div class="stat-card c-teal fade-up">
          <div class="stat-number">${formatLatency(stats.avg_latency_ms || 0)}</div>
          <div class="stat-title">平均延迟</div>
        </div>
        <div class="stat-card c-orange fade-up">
          <div class="stat-number">${formatLatency(stats.max_latency_ms || 0)}</div>
          <div class="stat-title">最大延迟</div>
        </div>
        <div class="stat-card c-green fade-up">
          <div class="stat-number">${status.length}</div>
          <div class="stat-title">状态码种类</div>
        </div>
      `;

      feedback.textContent = `${selection} · 统计时段（本地时间）：${formatLogTime(query.from)} – ${formatLogTime(query.to)}。`;
      get('aan-trend-table').innerHTML = trend.map(t => `
        <tr><th scope="row">${formatLogTime(t.bucket)}</th><td>${t.requests}</td><td>${formatBytes(t.bytes_out)}</td></tr>
      `).join('');
      renderStatusBars(status, totalReq, query);
      renderTopList('aan-paths', paths.map(p =>
        ({ label: p.path, count: p.count, bytes: p.bytes, dim: !!p.is_other })));
      renderTopList('aan-countries', (stats.regions || []).map(c =>
        ({ label: c.code ? `${c.code} · ${c.name}` : c.name, count: c.count, bytes: c.bytes })));
      renderTopList('aan-orgs', (stats.orgs || []).map(o =>
        ({ label: o.name, count: o.count, bytes: o.bytes })));
      renderTopIPs(ips);
      results.hidden = false;
      chart = {trend, hours};
      lastSize = '';
      redraw();
    } catch (error) {
      if (isCurrent()) feedback.textContent = '加载分析数据失败：' + error.message;
    }
  }

  [site, node, range].forEach(control => control.addEventListener('change', load));
  get('btn-aan-refresh').addEventListener('click', load);
  sortButtons.forEach(button => button.addEventListener('click', () => {
    if (button.dataset.sort === topSort) return;
    topSort = button.dataset.sort;
    load();
  }));
  loadLogFilterSelects(site, node, view.isCurrent).catch(error => {
    if (view.isCurrent()) get('aan-filter-note').textContent = error.message;
  });
  load();
  return () => {
    observer.disconnect();
    window.removeEventListener('resize', redraw);
  };
}

function completeHourlyTrend(trend, from, to) {
  const first = Math.floor(from / 3600) * 3600;
  const last = Math.floor(to / 3600) * 3600;
  const byHour = new Map(trend.map(point => [point.bucket, point]));
  const hours = [];
  for (let bucket = first; bucket <= last; bucket += 3600) {
    hours.push(byHour.get(bucket) || {bucket, requests: 0, bytes_out: 0});
  }
  return hours;
}

function drawTrendChart(canvas, trend, hours, w, dpr) {
  const ctx = canvas.getContext('2d');
  const h = 280;
  canvas.width = w * dpr;
  canvas.height = h * dpr;
  canvas.style.width = w + 'px';
  canvas.style.height = h + 'px';
  ctx.scale(dpr, dpr);
  ctx.clearRect(0, 0, w, h);

  // right: 62 leaves room for 4-5 digit MB labels ("6042 MB") without
  // clipping; 48 truncated the trailing "B" on wide values.
  const pad = { top: 24, right: 62, bottom: 32, left: 48 };
  const cw = w - pad.left - pad.right;
  const ch = h - pad.top - pad.bottom;

  if (cw <= 0 || !trend.length) return;

  // Leave 15% headroom above the peak so bars/lines do not touch the top edge.
  const maxReq = Math.max(1, ...trend.map(t => t.requests || 0)) * 1.15;
  const maxBytes = Math.max(1, ...trend.map(t => (t.bytes_out || 0) / (1024 * 1024))) * 1.15;
  const n = trend.length;

  // Grid + left axis (requests)
  ctx.strokeStyle = 'rgba(255,255,255,.04)';
  ctx.lineWidth = 1;
  ctx.font = '10px Inter, system-ui';
  ctx.textAlign = 'right';
  for (let i = 0; i <= 4; i++) {
    const yy = pad.top + (i / 4) * ch;
    ctx.beginPath(); ctx.moveTo(pad.left, yy); ctx.lineTo(w - pad.right, yy); ctx.stroke();
    ctx.fillStyle = 'rgba(255,255,255,.2)';
    ctx.fillText(Math.round((4 - i) / 4 * maxReq), pad.left - 8, yy + 4);
  }
  // Right axis (MB)
  ctx.textAlign = 'left';
  for (let i = 0; i <= 4; i++) {
    const yy = pad.top + (i / 4) * ch;
    ctx.fillStyle = 'rgba(100,210,255,.5)';
    ctx.fillText(((4 - i) / 4 * maxBytes).toFixed(0) + ' MB', w - pad.right + 8, yy + 4);
  }

  const slot = cw / n;
  const barW = Math.max(.5, slot * 0.6);

  // Request bars
  trend.forEach((t, i) => {
    const bh = (t.requests || 0) / maxReq * ch;
    if (!bh) return;
    const x = pad.left + i * slot + (slot - barW) / 2;
    const y = pad.top + ch - bh;
    const grad = ctx.createLinearGradient(0, y, 0, pad.top + ch);
    grad.addColorStop(0, 'rgba(30,99,255,.55)');
    grad.addColorStop(1, 'rgba(30,99,255,.08)');
    ctx.fillStyle = grad;
    ctx.fillRect(x, y, barW, bh);
  });

  // Traffic line
  const lineX = i => pad.left + i * slot + slot / 2;
  const lineY = v => pad.top + ch - (v / (1024 * 1024)) / maxBytes * ch;
  ctx.beginPath();
  trend.forEach((t, i) => {
    const x = lineX(i), y = lineY(t.bytes_out || 0);
    if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
  });
  ctx.strokeStyle = 'rgb(100,210,255)';
  ctx.lineWidth = 2;
  ctx.stroke();

  // X labels (every ~10th)
  ctx.fillStyle = 'rgba(255,255,255,.25)';
  ctx.textAlign = 'center';
  const step = Math.max(1, Math.ceil(n / Math.max(2, Math.floor(cw / 48))));
  trend.forEach((t, i) => {
    if (i % step !== 0) return;
    const d = new Date(t.bucket * 1000);
    const p = v => String(v).padStart(2, '0');
    const label = hours > 24 ? `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}h` : `${p(d.getHours())}:${p(d.getMinutes())}`;
    ctx.fillText(label, lineX(i), h - pad.bottom + 16);
  });
}

function renderStatusBars(status, totalReq, query) {
  const el = document.getElementById('aan-status');
  if (!el) return;
  if (status.length === 0) {
    el.innerHTML = '<div class="relay-empty">暂无数据</div>';
    return;
  }
  const maxCount = Math.max(1, ...status.map(s => s.count));
  const statusName = code => code >= 500 ? '服务端错误' : code >= 400 ? '客户端错误' : code >= 300 ? '重定向' : code >= 200 ? '成功' : '其他';
  el.innerHTML = status.map(s => `
    <button type="button" class="aan-status-item" data-status="${Number(s.status)}">
      <span class="aan-status-head">
        <span class="aan-status-dot" style="background:${statusColor(s.status)}" aria-hidden="true"></span>
        <span class="alog-status" style="color:${statusColor(s.status)}">${Number(s.status)}</span>
        <span class="aan-status-name">${statusName(s.status)}</span>
      </span>
      <span class="aan-status-nums">
        <span class="mono">${Number(s.count)}</span>
        <span class="aan-status-pct">${totalReq ? (s.count / totalReq * 100).toFixed(1) : 0}%</span>
      </span>
      <span class="aan-status-bar" aria-hidden="true"><span class="aan-status-fill" style="width:${(s.count / maxCount * 100).toFixed(1)}%;background:${statusColor(s.status)}"></span></span>
    </button>
  `).join('');
  el.querySelectorAll('button[data-status]').forEach(button => {
    button.addEventListener('click', () => openStatusLogs(button.dataset.status, query));
  });
}

// Drill through using exactly the filters for the rendered status distribution.
function openStatusLogs(code, {site_id, relay_name, from, to}) {
  sessionStorage.setItem('alog_filter', JSON.stringify({status: String(code), site_id, relay_name, from, to}));
  Router.navigate('access-logs');
}

// renderTopList renders rows of {label, count, bytes, dim} objects. Labels are
// plain text (escaped here) so no HTML/quote ever reaches attributes or cells.
function renderTopList(tbodyId, rows) {
  const tbody = document.getElementById(tbodyId);
  if (!tbody) return;
  if (rows.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="relay-empty">暂无数据</td></tr>';
    return;
  }
  const total = rows.reduce((s, r) => s + (r.count || 0), 0);
  tbody.innerHTML = rows.map(r => `
    <tr>
      <td class="${r.dim ? 'top-dim' : ''}" style="max-width:320px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(r.label)}">${esc(r.label)}</td>
      <td>${r.count}</td>
      <td>${total ? ((r.count / total) * 100).toFixed(1) : 0}%</td>
      <td>${formatBytes(r.bytes || 0)}</td>
    </tr>
  `).join('');
}

function renderTopIPs(ips) {
  const tbody = document.getElementById('aan-ips');
  if (!tbody) return;
  if (ips.length === 0) {
    tbody.innerHTML = '<tr><td colspan="6" class="relay-empty">暂无数据</td></tr>';
    return;
  }
  const total = ips.reduce((s, i) => s + (i.count || 0), 0);
  tbody.innerHTML = ips.map(i => `
    <tr>
      <td><span class="mono">${esc(i.ip)}</span></td>
      <td>${geoCell(i.geo)}</td>
      <td>${i.count}</td>
      <td>${total ? ((i.count / total) * 100).toFixed(1) : 0}%</td>
      <td>${formatBytes(i.bytes || 0)}</td>
      <td>${formatLatency(i.avg_latency_ms || 0)}</td>
    </tr>
  `).join('');
}
