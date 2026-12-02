// Relay nodes management page
let relayRefreshTimer = null;

const ispLabel = { telecom: '电信', unicom: '联通', mobile: '移动', hk: '港澳', oversea: '海外' };

function renderRelay() {
  const page = document.getElementById('page-relay');
  page.innerHTML = `
    <h1 class="section-title fade-up">节点管理</h1>
    <p class="section-sub fade-up stagger-1">Relay 分布式节点状态与流量贡献</p>
    <div class="stats-row" id="relay-stats">
      <div class="stat-card c-blue fade-up stagger-1">
        <div class="stat-icon-wrap blue">
          <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"/></svg>
        </div>
        <div class="stat-number" id="relay-total">—</div>
        <div class="stat-title">节点总数</div>
      </div>
      <div class="stat-card c-green fade-up stagger-2">
        <div class="stat-icon-wrap green">
          <svg viewBox="0 0 24 24"><path d="M22 11.08V12a10 10 0 1 1-5.93-9.14"/><polyline points="22 4 12 14.01 9 11.01"/></svg>
        </div>
        <div class="stat-number" id="relay-online">—</div>
        <div class="stat-title">在线节点</div>
      </div>
      <div class="stat-card c-teal fade-up stagger-3">
        <div class="stat-icon-wrap teal">
          <svg viewBox="0 0 24 24"><polyline points="22 12 18 12 15 21 9 3 6 12 2 12"/></svg>
        </div>
        <div class="stat-number" id="relay-traffic-in">0 B</div>
        <div class="stat-title">节点流量入</div>
      </div>
      <div class="stat-card c-orange fade-up stagger-4">
        <div class="stat-icon-wrap orange">
          <svg viewBox="0 0 24 24"><polyline points="22 12 18 12 15 21 9 3 6 12 2 12"/></svg>
        </div>
        <div class="stat-number" id="relay-traffic-out">0 B</div>
        <div class="stat-title">节点流量出</div>
      </div>
    </div>
    <div class="glass-card fade-up stagger-4">
      <div class="glass-card-header">
        <div class="glass-card-title">节点列表</div>
        <div style="display:flex;gap:8px">
          <button class="btn-relay-refresh" id="btn-relay-install-cmd" title="复制新节点安装命令">
            <svg viewBox="0 0 24 24"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>
          </button>
          <button class="btn-relay-refresh" id="btn-relay-refresh" title="刷新">
            <svg viewBox="0 0 24 24"><polyline points="23 4 23 10 17 10"/><polyline points="1 20 1 14 7 14"/><path d="M3.51 9a9 9 0 0 1 14.85-3.36L23 10M1 14l4.64 4.36A9 9 0 0 0 20.49 15"/></svg>
          </button>
        </div>
      </div>
      <details class="relay-update-help">
        <summary>如何更新节点</summary>
        <p>面板无法在线更新节点。请在对应节点主机上以管理员身份运行：</p>
        <code class="relay-update-command">bash &lt;(curl -fsSL https://raw.githubusercontent.com/holll/Meridian/master/install-relay.sh) update</code>
      </details>
      <div id="relay-table-wrap" style="overflow-x:auto">
        <table>
          <thead><tr>
            <th>节点名称</th><th>运营商</th><th>公网 IP</th><th>版本</th>
            <th>最后心跳</th><th>流量入</th><th>流量出</th><th>状态</th><th>操作</th>
          </tr></thead>
          <tbody id="relay-table"><tr><td colspan="9" class="relay-loading">加载中...</td></tr></tbody>
        </table>
      </div>
    </div>
  `;

  document.getElementById('btn-relay-refresh').addEventListener('click', loadRelayNodes);
  document.getElementById('btn-relay-install-cmd').addEventListener('click', showInstallCmdModal);
  document.getElementById('relay-table').addEventListener('click', event => {
    const button = event.target.closest('button[data-relay-action]');
    if (!button) return;
    const { relayAction, relayName } = button.dataset;
    if (relayAction === 'delete') confirmDeleteRelayNode(relayName, button);
  });
  loadRelayNodes();

  if (relayRefreshTimer) clearInterval(relayRefreshTimer);
  relayRefreshTimer = setInterval(() => {
    if (Router.current === 'relay') loadRelayNodes();
  }, 30000);
}

// showInstallCmdModal fetches the one-line install command and lets the
// operator pick a node name before copying it to the clipboard.
async function showInstallCmdModal(event) {
  const modal = openModal({title: '安装新节点', invoker: event.currentTarget, closeOnBackdrop: true,
    body: '<div class="relay-loading" role="status">正在加载安装命令…</div>'});
  let command;
  try {
    const data = await API.getRelayInstallCmd();
    command = data.command;
  } catch (e) {
    modal.setContent('');
    modal.setFeedback(e.message);
    return;
  }
  if (!modal.isCurrent()) return;

  modal.setContent(`
    <div class="form-group">
      <label for="relay-node-name">节点名称（全局唯一，如 Unicom-SH）</label>
      <input type="text" class="form-input" id="relay-node-name" placeholder="如：Unicom-SH" maxlength="100" autocomplete="off" spellcheck="false">
    </div>
    <div class="form-group">
      <label for="relay-install-cmd">安装命令（随节点名称更新）</label>
      <textarea readonly class="form-input mono" id="relay-install-cmd" rows="4" style="font-size:.76rem;white-space:pre-wrap"></textarea>
    </div>`, `
    <button type="button" class="btn-modal secondary" id="relay-cmd-cancel">取消</button>
    <button type="button" class="btn-modal primary" id="relay-cmd-copy" disabled>复制命令</button>`);

  const nameInput = document.getElementById('relay-node-name');
  const cmdArea = document.getElementById('relay-install-cmd');
  const copy = document.getElementById('relay-cmd-copy');
  let copying = false;
  const renderCmd = () => {
    const name = nameInput.value.trim();
    // Keep the node name a single literal argument in the shell command.
    cmdArea.value = name ? command.replace('__NODE__', () => "'" + name.replaceAll("'", "'\\''") + "'") : '填写节点名称后生成安装命令。';
    copy.disabled = copying || !name;
  };
  nameInput.addEventListener('input', renderCmd);
  renderCmd();

  document.getElementById('relay-cmd-cancel').addEventListener('click', modal.close);
  copy.addEventListener('click', async () => {
    if (!modal.isCurrent() || copy.disabled) return;
    copying = true;
    copy.disabled = true;
    try {
      let copied;
      try {
        await navigator.clipboard.writeText(cmdArea.value);
        copied = true;
      } catch (e) {
        if (!modal.isCurrent()) return;
        cmdArea.focus();
        cmdArea.select();
        copied = document.execCommand('copy');
      }
      if (!modal.isCurrent()) return;
      if (!copied) {
        modal.setFeedback('无法自动复制，请手动复制已选中的命令。');
        return;
      }
      modal.close();
      Toast.success('安装命令已复制');
    } catch {
      modal.setFeedback('无法自动复制，请手动复制已选中的命令。');
    } finally {
      copying = false;
      if (modal.isCurrent()) renderCmd();
    }
  });
}

// Removes only the node registration; historical logs are retained.
function confirmDeleteRelayNode(name, invoker) {
  const modal = openModal({title: '删除节点', invoker, initialFocus: '#relay-del-cancel', closeOnBackdrop: true,
    body: `<p>确定删除节点 <b>${esc(name)}</b> 吗？</p>
    <p style="color:var(--white-60);font-size:.85rem;margin-top:8px">仅删除注册信息，历史访问日志保留。节点重新上线（下次心跳）会自动重新注册。</p>`, footer: `
    <button type="button" class="btn-modal secondary" id="relay-del-cancel">取消</button>
    <button type="button" class="btn-modal primary" id="relay-del-confirm" style="background:var(--red)">删除</button>`});
  const submit = document.getElementById('relay-del-confirm');
  document.getElementById('relay-del-cancel').addEventListener('click', modal.close);
  submit.addEventListener('click', async () => {
    if (!modal.isCurrent() || submit.disabled) return;
    submit.disabled = true;
    modal.setFeedback('');
    try {
      await API.deleteRelayNode(name);
      modal.close();
      Toast.success('节点已删除');
      if (Router.current === 'relay') loadRelayNodes();
    } catch (e) {
      modal.setFeedback('删除失败：' + e.message);
    } finally {
      if (modal.isCurrent()) submit.disabled = false;
    }
  });
}

function stopRelayRefresh() {
  if (relayRefreshTimer) {
    clearInterval(relayRefreshTimer);
    relayRefreshTimer = null;
  }
}

async function loadRelayNodes() {
  const refreshBtn = document.getElementById('btn-relay-refresh');
  if (refreshBtn) refreshBtn.classList.add('spinning');

  try {
    const data = await API.getRelayNodes();
    const nodes = data.nodes || [];
    const now = Math.floor(Date.now() / 1000);

    // Update stat cards
    const onlineCount = nodes.filter(n => now - n.last_seen < 300).length;
    const totalIn  = nodes.reduce((s, n) => s + (n.traffic_in  || 0), 0);
    const totalOut = nodes.reduce((s, n) => s + (n.traffic_out || 0), 0);

    setText('relay-total',       nodes.length);
    setText('relay-online',      onlineCount);
    setText('relay-traffic-in',  formatBytes(totalIn));
    setText('relay-traffic-out', formatBytes(totalOut));

    // Render table
    const tbody = document.getElementById('relay-table');
    if (!tbody) return;

    if (nodes.length === 0) {
      tbody.innerHTML = '<tr><td colspan="9" class="relay-empty">暂无注册节点。部署 meridian-relay 后节点将自动出现在此处。</td></tr>';
      return;
    }

    tbody.innerHTML = nodes.map(n => {
      const online  = now - n.last_seen < 300;
      const stale   = !online && n.last_seen > 0;
      const ago     = n.last_seen > 0 ? relayTimeAgo(now - n.last_seen) : '从未';
      const ispText = ispLabel[n.isp] || (n.isp ? esc(n.isp) : '<span style="color:var(--white-38)">—</span>');
      const ipText  = n.public_ip ? `<span class="mono">${esc(n.public_ip)}</span>` : '<span style="color:var(--white-38)">—</span>';
      const verText = n.version   ? `<span class="mono relay-ver">${esc(n.version)}</span>` : '<span style="color:var(--white-38)">—</span>';

      return `<tr>
        <td style="font-weight:600">${esc(n.name)}</td>
        <td>${ispText}</td>
        <td>${ipText}</td>
        <td>${verText}</td>
        <td><span class="relay-ago ${online ? 'fresh' : stale ? 'stale' : ''}">${esc(ago)}</span></td>
        <td>${formatBytes(n.traffic_in  || 0)}</td>
        <td>${formatBytes(n.traffic_out || 0)}</td>
        <td><span class="status-badge">
          <span class="status-led ${online ? 'on' : 'off'}"></span>
          ${online ? '在线' : '离线'}
        </span></td>
        <td>
          <div style="display:flex;gap:6px">
            <button type="button" class="btn-relay-refresh" data-relay-action="delete" data-relay-name="${esc(n.name)}" aria-label="删除节点 ${esc(n.name)}" title="删除此节点注册（改名后请删除旧名称记录）" style="color:var(--red)">
              <svg viewBox="0 0 24 24" aria-hidden="true"><polyline points="3 6 5 6 21 6"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/></svg>
            </button>
          </div>
        </td>
      </tr>`;
    }).join('');
  } catch (e) {
    const tbody = document.getElementById('relay-table');
    if (tbody) {
      tbody.innerHTML = '<tr><td colspan="9" class="relay-empty" style="color:var(--red)">加载失败：' + esc(e.message) + '</td></tr>';
    }
  } finally {
    if (refreshBtn) refreshBtn.classList.remove('spinning');
  }
}

function relayTimeAgo(seconds) {
  if (seconds < 60)   return seconds + ' 秒前';
  if (seconds < 3600) return Math.floor(seconds / 60) + ' 分钟前';
  if (seconds < 86400) return Math.floor(seconds / 3600) + ' 小时前';
  return Math.floor(seconds / 86400) + ' 天前';
}

function setText(id, val) {
  const el = document.getElementById(id);
  if (el) el.textContent = val;
}
