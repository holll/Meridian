// Sites management page
function renderSites() {
  const page = document.getElementById('page-sites');
  page.innerHTML = `
    <h1 class="section-title fade-up">站点管理</h1>
    <p class="section-sub fade-up stagger-1">管理所有 Emby 反代站点与双上游配置</p>
    <div class="page-toolbar fade-up stagger-1">
      <div class="toolbar-info" id="sites-count"></div>
      <button class="btn-add" id="btn-add-site">
        <svg viewBox="0 0 24 24"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
        添加站点
      </button>
    </div>
    <div class="sites-grid" id="sites-grid"></div>
  `;

  document.getElementById('btn-add-site').onclick = event => showSiteModal(null, event.currentTarget);
  loadSites();
}

async function loadSites() {
  try {
    const sites = await API.listSites();
    document.getElementById('sites-count').innerHTML = `共 <strong>${sites.length}</strong> 个站点`;

    const grid = document.getElementById('sites-grid');
    if (!sites || sites.length === 0) {
      grid.innerHTML = '<div style="text-align:center;color:var(--white-38);padding:60px;grid-column:1/-1">暂无站点，点击右上角添加</div>';
      return;
    }

    grid.innerHTML = sites.map((s, i) => {
      const pct = s.traffic_quota > 0 ? (s.traffic_used / s.traffic_quota * 100).toFixed(1) : 0;
      const pctClass = pct > 85 ? 'danger' : pct > 50 ? 'warn' : 'normal';
      const playbackRow = renderPlaybackRow(s);

      return `
      <div class="site-card fade-up stagger-${Math.min(i + 1, 6)}">
        <div class="site-top">
          <div class="site-name">${esc(s.name)}</div>
          <span class="status-badge">
            <span class="status-led ${s.running ? 'on' : 'off'}"></span>
            ${s.running ? '运行中' : '已停止'}
          </span>
        </div>
        <div class="site-rows">
          <div class="site-row">
            <span class="site-row-label">主回源地址</span>
            <span class="mono">${esc(s.target_url)}</span>
          </div>
          ${playbackRow}
          <div class="site-row">
            <span class="site-row-label">${window.MEDIA_ORIGIN ? '业务访问地址' : '业务访问路径'}</span>
            <span class="mono">${esc(siteAccessAddress(s.path_prefix))}</span>
          </div>
          <div class="site-row">
            <span class="site-row-label">UA 模式</span>
            <span class="pill ${uaClassMap[s.ua_mode] || 'pill-blue'}">${esc(uaNameMap[s.ua_mode] || s.ua_mode)}</span>
          </div>
          ${s.traffic_quota > 0 ? `
          <div class="progress-wrap">
            <div class="progress-labels">
              <span>已用 ${formatBytes(s.traffic_used)}</span>
              <span>${formatBytes(s.traffic_quota)}</span>
            </div>
            <div class="progress-track">
              <div class="progress-fill ${pctClass}" style="width:${Math.min(pct, 100)}%"></div>
            </div>
          </div>
          ` : `
          <div class="site-row">
            <span class="site-row-label">已用流量</span>
            <span>${formatBytes(s.traffic_used)}</span>
          </div>
          `}
        </div>
        <div class="site-actions">
          <button class="btn-ghost" data-site-action="toggle" data-site-id="${s.id}">${s.enabled ? '停用' : '启用'}</button>
          <button class="btn-ghost" data-site-action="edit" data-site-id="${s.id}">编辑</button>
          <button class="btn-ghost danger" data-site-action="delete" data-site-id="${s.id}">删除</button>
        </div>
      </div>`;
    }).join('');

    const sitesById = new Map(sites.map(site => [site.id, site]));
    grid.querySelectorAll('[data-site-action]').forEach(button => {
      button.addEventListener('click', () => {
        const id = Number(button.dataset.siteId);
        const site = sitesById.get(id);
        if (!site) return;
        if (button.dataset.siteAction === 'toggle') toggleSiteAction(id);
        if (button.dataset.siteAction === 'edit') showSiteModal(site, button);
        if (button.dataset.siteAction === 'delete') deleteSiteAction(id, site.name, button);
      });
    });
  } catch (e) {
    Toast.error('加载站点失败: ' + e.message);
  }
}

function renderPlaybackRow(site) {
  const playback = (site.playback_target_url || '').trim();
  let extraHosts = [];
  try { extraHosts = JSON.parse(site.stream_hosts || '[]'); } catch(e) {}
  const totalHosts = (playback ? 1 : 0) + extraHosts.length;

  if (totalHosts === 0) {
    return `
      <div class="site-row">
        <span class="site-row-label">播放回源</span>
        <span class="mono mono-subtle">跟随主回源</span>
      </div>
    `;
  }

  if (totalHosts === 1 && playback === (site.target_url || '').trim()) {
    return `
      <div class="site-row">
        <span class="site-row-label">播放回源</span>
        <span class="mono mono-subtle">与主回源相同</span>
      </div>
    `;
  }

  const modeLabel = site.playback_mode === 'redirect' ? '重定向跟随' : '直连分流';
  let rows = '';
  if (playback) {
    rows += `
    <div class="site-row">
      <span class="site-row-label">播放回源</span>
      <span class="mono">${esc(playback)}</span>
    </div>`;
  }
  for (const h of extraHosts) {
    rows += `
    <div class="site-row">
      <span class="site-row-label">播放回源</span>
      <span class="mono">${esc(h)}</span>
    </div>`;
  }
  rows += `
    <div class="site-row">
      <span class="site-row-label">播放模式</span>
      <span class="mono">${modeLabel}</span>
    </div>`;
  return rows;
}

function customUAFormState(mode, site) {
  const isCustom = mode === 'custom';
  return {
    visible: isCustom,
    required: isCustom,
    customUserAgent: isCustom && site ? (site.custom_user_agent || '') : '',
    customClient: isCustom && site ? (site.custom_client || '') : '',
    customVersion: isCustom && site ? (site.custom_version || '') : '',
  };
}

function buildCustomUAPayload(mode, customUserAgent, customClient, customVersion) {
  if (mode !== 'custom') {
    return {
      custom_user_agent: '',
      custom_client: '',
      custom_version: '',
    };
  }
  return {
    custom_user_agent: String(customUserAgent || '').trim(),
    custom_client: String(customClient || '').trim(),
    custom_version: String(customVersion || '').trim(),
  };
}

function siteAccessAddress(pathPrefix) {
  const path = (window.ROUTE_PREFIX || '') + pathPrefix;
  return (window.MEDIA_ORIGIN || '') + path.replace(/\/+$/, '') + '/';
}

function showSiteModal(site, invoker) {
  const isEdit = !!site;
  const title = isEdit ? '编辑站点' : '添加站点';

  const modal = openModal({title, invoker, initialFocus: '#m-name', body: `
    <form id="site-form">
    <div class="form-group">
      <label for="m-name">站点名称</label>
      <input type="text" class="form-input" id="m-name" value="${isEdit ? esc(site.name) : ''}" placeholder="如：Emby-US-01" maxlength="100" required>
    </div>
    <div class="form-group">
      <label for="m-target">主回源地址</label>
      <input type="text" class="form-input" id="m-target" value="${isEdit ? esc(site.target_url) : ''}" placeholder="如：192.168.1.10:8096 或 https://emby.example.com" inputmode="url" autocapitalize="none" autocorrect="off" spellcheck="false" maxlength="2048" required>
      <div class="form-help">网页、API 和默认回源都走这里。未写协议时，:443 自动使用 HTTPS，其他端口默认 HTTP。</div>
    </div>
    <div class="form-group">
      <div class="form-label">播放回源列表（可选，留空跟随主回源）</div>
      <div id="m-playback-list"></div>
      <button type="button" class="btn-ghost" id="m-add-playback" style="margin-top:6px;font-size:13px">+ 添加播放回源</button>
      <div class="form-help">播放、转码或直链资源的独立上游地址。可添加多个；未写协议时，:443 自动使用 HTTPS。</div>
    </div>
    <div class="form-group" id="playback-mode-group" style="display:none">
      <label for="m-playback-mode">播放模式</label>
      <select class="form-select modal-select" id="m-playback-mode">
        <option value="direct" ${(!isEdit || site.playback_mode !== 'redirect') ? 'selected' : ''}>直连分流</option>
        <option value="redirect" ${isEdit && site.playback_mode === 'redirect' ? 'selected' : ''}>重定向跟随</option>
      </select>
      <div class="form-help">直连分流：播放请求直接发送到首个播放回源（适合完整 Emby 实例）。重定向跟随：播放请求从主回源开始，仅在允许的回源间有界跟随重定向。</div>
    </div>
    <div class="form-group">
      <label for="m-prefix">站点子路径</label>
      <input type="text" class="form-input" id="m-prefix" value="${isEdit ? esc(site.path_prefix) : ''}" placeholder="如：/emby01" autocapitalize="none" autocorrect="off" spellcheck="false" maxlength="256" required>
      <div class="form-help">只需填写站点标识（以 / 开头），系统会自动加上全局前缀 <code>${esc(window.ROUTE_PREFIX || '(无)')}</code>。<br>${window.MEDIA_ORIGIN ? '业务访问地址' : '请在业务域名下使用此路径'}：<code>${esc(siteAccessAddress(isEdit ? site.path_prefix : '/<子路径>'))}</code></div>
    </div>
    <div class="form-group">
      <label for="m-ua">UA 模式</label>
      <select class="form-select modal-select" id="m-ua">
        <option value="passthrough" ${(!isEdit || site.ua_mode === 'passthrough') ? 'selected' : ''}>跟随（不改写）</option>
        <option value="infuse" ${isEdit && site.ua_mode === 'infuse' ? 'selected' : ''}>Infuse</option>
        <option value="web" ${isEdit && site.ua_mode === 'web' ? 'selected' : ''}>Web</option>
        <option value="client" ${isEdit && site.ua_mode === 'client' ? 'selected' : ''}>客户端</option>
        <option value="custom" ${isEdit && site.ua_mode === 'custom' ? 'selected' : ''}>自定义</option>
      </select>
    </div>
    <div class="form-group" id="m-custom-ua-group" hidden>
      <div class="form-label">自定义身份</div>
      <input type="text" class="form-input" id="m-custom-ua" aria-label="User-Agent" placeholder="User-Agent" maxlength="1024" autocapitalize="none" autocorrect="off" spellcheck="false">
      <input type="text" class="form-input" id="m-custom-client" aria-label="Emby Client" placeholder="Emby Client" maxlength="128" autocapitalize="none" autocorrect="off" spellcheck="false" style="margin-top:8px">
      <input type="text" class="form-input" id="m-custom-version" aria-label="Emby Version" placeholder="Emby Version" maxlength="64" autocapitalize="none" autocorrect="off" spellcheck="false" style="margin-top:8px">
      <div class="form-help">仅改写 User-Agent、Client 和 Version；Device 与 DeviceId 保持原样。</div>
    </div>
    <div class="form-group">
      <label for="m-quota">流量额度（GiB）</label>
      <input type="number" class="form-input" id="m-quota" value="${isEdit ? Number(site.traffic_quota || 0) / 1073741824 : 0}" min="0" step="any" inputmode="decimal" aria-describedby="m-quota-help">
      <div class="form-help" id="m-quota-help">支持小数（例如 0.25 GiB = 256 MiB）；0 表示不限。</div>
    </div>
    <div class="form-group">
      <label for="m-speed">单连接限速 (Mbps, 0=不限)</label>
      <input type="number" class="form-input" id="m-speed" value="${isEdit ? (site.speed_limit || 0) : 0}" placeholder="0" min="0" max="1000000" step="1" inputmode="numeric">
      <div class="form-help">限制单个 HTTP 请求的响应速度；WebSocket 连接不受此项影响。</div>
    </div>
    </form>`, footer: `
    <button type="button" class="btn-modal secondary" id="m-cancel">取消</button>
    <button type="submit" class="btn-modal primary" id="m-submit" form="site-form">${isEdit ? '保存' : '创建'}</button>`});

  const submit = document.getElementById('m-submit');
  document.getElementById('m-cancel').addEventListener('click', modal.close);

  const uaSelect = document.getElementById('m-ua');
  const customUAGroup = document.getElementById('m-custom-ua-group');
  const customUAInputs = [
    document.getElementById('m-custom-ua'),
    document.getElementById('m-custom-client'),
    document.getElementById('m-custom-version'),
  ];
  const initialUAState = customUAFormState(isEdit ? site.ua_mode : 'passthrough', site);
  uaSelect.value = isEdit && site.ua_mode ? site.ua_mode : 'passthrough';
  customUAInputs[0].value = initialUAState.customUserAgent;
  customUAInputs[1].value = initialUAState.customClient;
  customUAInputs[2].value = initialUAState.customVersion;

  function toggleCustomUAFields() {
    const state = customUAFormState(uaSelect.value);
    customUAGroup.hidden = !state.visible;
    customUAInputs.forEach(input => {
      input.required = state.required;
    });
  }
  toggleCustomUAFields();
  uaSelect.addEventListener('change', toggleCustomUAFields);

  // Build initial playback list from existing data
  const listContainer = document.getElementById('m-playback-list');
  const modeGroup = document.getElementById('playback-mode-group');
  let existingHosts = [];
  if (isEdit) {
    if ((site.playback_target_url || '').trim()) existingHosts.push(site.playback_target_url.trim());
    try {
      const extra = JSON.parse(site.stream_hosts || '[]');
      for (const h of extra) if (h && h.trim()) existingHosts.push(h.trim());
    } catch(e) {}
  }
  if (existingHosts.length === 0) existingHosts = [''];

  function renderPlaybackInputs() {
    listContainer.innerHTML = existingHosts.map((val, idx) => `
      <div style="display:flex;gap:6px;margin-bottom:6px;align-items:center">
        <input type="text" class="form-input m-pb-input" aria-label="播放回源地址 ${idx + 1}" value="${esc(val)}" placeholder="${idx === 0 ? '主播放回源地址' : '额外播放回源地址'}" inputmode="url" autocapitalize="none" autocorrect="off" spellcheck="false" maxlength="2048" style="flex:1">
        ${existingHosts.length > 1 ? `<button type="button" class="btn-ghost danger m-pb-remove" data-idx="${idx}" style="padding:4px 8px;font-size:13px;flex-shrink:0">删除</button>` : ''}
      </div>
    `).join('');
    listContainer.querySelectorAll('.m-pb-remove').forEach(btn => {
      btn.onclick = () => {
        existingHosts.splice(parseInt(btn.dataset.idx), 1);
        renderPlaybackInputs();
        toggleModeGroup();
      };
    });
    listContainer.querySelectorAll('.m-pb-input').forEach((inp, idx) => {
      inp.oninput = () => { existingHosts[idx] = inp.value; toggleModeGroup(); };
    });
  }
  renderPlaybackInputs();

  document.getElementById('m-add-playback').onclick = () => {
    existingHosts.push('');
    renderPlaybackInputs();
    const inputs = listContainer.querySelectorAll('.m-pb-input');
    if (inputs.length) inputs[inputs.length - 1].focus();
  };

  function toggleModeGroup() {
    const hasAny = existingHosts.some(h => h.trim());
    modeGroup.style.display = hasAny ? '' : 'none';
  }
  toggleModeGroup();

  const quotaInput = document.getElementById('m-quota');
  quotaInput.addEventListener('input', () => quotaInput.setCustomValidity(''));
  document.getElementById('site-form').addEventListener('submit', async event => {
    event.preventDefault();
    if (!modal.isCurrent() || submit.disabled) return;
    const allHosts = existingHosts.map(h => h.trim()).filter(Boolean);
    const uaMode = uaSelect.value;
    const customUAPayload = buildCustomUAPayload(
      uaMode,
      customUAInputs[0].value,
      customUAInputs[1].value,
      customUAInputs[2].value,
    );
    const data = {
      name: document.getElementById('m-name').value.trim(),
      target_url: document.getElementById('m-target').value.trim(),
      playback_target_url: allHosts.length > 0 ? allHosts[0] : '',
      playback_mode: document.getElementById('m-playback-mode').value,
      stream_hosts: allHosts.length > 1 ? allHosts.slice(1) : [],
      path_prefix: document.getElementById('m-prefix').value.trim(),
      ua_mode: uaMode,
      ...customUAPayload,
      speed_limit: parseInt(document.getElementById('m-speed').value || 0),
    };
    if (!quotaInput.reportValidity()) return;
    // A regular edit must not round-trip the stored int64 through a JS number.
    if (!isEdit || quotaInput.value !== quotaInput.defaultValue) {
      const gib = quotaInput.valueAsNumber;
      const bytes = Math.round(gib * 1073741824);
      if (!Number.isSafeInteger(bytes) || bytes < 0 || (gib > 0 && bytes === 0)) {
        quotaInput.setCustomValidity('请输入可用的流量额度；清除额度请输入 0。');
        quotaInput.reportValidity();
        return;
      }
      data.traffic_quota = bytes;
    }

    if (!data.name || !data.target_url || !data.path_prefix) {
      modal.setFeedback('请填写所有必填项');
      return;
    }
    if (uaMode === 'custom' && (!data.custom_user_agent || !data.custom_client || !data.custom_version)) {
      modal.setFeedback('请完整填写自定义 User-Agent、Client 和 Version');
      return;
    }

    modal.setFeedback('');
    submit.disabled = true;
    try {
      if (isEdit) {
        await API.updateSite(site.id, data);
        Toast.success('站点已更新');
      } else {
        await API.createSite(data);
        Toast.success('站点已创建');
      }
      modal.close();
      if (Router.current === 'sites') loadSites();
    } catch (e) {
      modal.setFeedback(e.message);
    } finally {
      if (modal.isCurrent()) submit.disabled = false;
    }
  });
}

// Global actions
window.toggleSiteAction = async function(id) {
  try {
    const res = await API.toggleSite(id);
    Toast.success(res.enabled ? '站点已启用' : '站点已停用');
    loadSites();
  } catch (e) {
    Toast.error(e.message);
  }
};

function deleteSiteAction(id, name, invoker) {
  const modal = openModal({title: '确认删除', invoker, initialFocus: '#delete-cancel', closeOnBackdrop: true,
    body: `<p>确定要删除站点 <strong>${esc(name)}</strong> 吗？此操作不可撤销。</p>`, footer: `
    <button type="button" class="btn-modal secondary" id="delete-cancel">取消</button>
    <button type="button" class="btn-modal primary" id="delete-confirm" style="background:var(--red)">删除</button>`});
  const submit = document.getElementById('delete-confirm');
  document.getElementById('delete-cancel').addEventListener('click', modal.close);
  submit.addEventListener('click', async () => {
    if (!modal.isCurrent() || submit.disabled) return;
    submit.disabled = true;
    modal.setFeedback('');
    try {
      await API.deleteSite(id);
      modal.close();
      Toast.success('站点已删除');
      if (Router.current === 'sites') loadSites();
    } catch (e) {
      modal.setFeedback(e.message);
    } finally {
      if (modal.isCurrent()) submit.disabled = false;
    }
  });
}
