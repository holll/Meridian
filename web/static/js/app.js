(function() {
  'use strict';

  const loginEl = document.getElementById('page-login');
  const shellEl = document.getElementById('app-shell');
  const loginFooterEl = document.getElementById('login-footer');
  const loginButtonEl = document.getElementById('btn-login');
  const setupTokenGroupEl = document.getElementById('setup-token-group');
  const setupTokenInputEl = document.getElementById('inp-setup-token');
  let dashboardRefreshTimer = null;
  let appBootstrapped = false;
  const modalEl = document.getElementById('modal');
  const modalClose = document.getElementById('modal-close');
  const modalBody = document.getElementById('modal-body');
  const modalFooter = document.getElementById('modal-footer');
  const modalFeedback = document.getElementById('modal-feedback');
  let activeModal = null;
  let authStatus = {
    needs_setup: false,
    mode: 'single_admin',
    jwt_secret_ephemeral: false,
    setup_token_required: false,
  };

  function syncDialogScroll() {
    document.body.classList.toggle('modal-open', modalEl.open || sidebarEl.open);
  }

  function listenForDismiss(dialog, close, canLightDismiss) {
    dialog.addEventListener('cancel', event => {
      event.preventDefault();
      close();
    });
    let startedOnBackdrop = false;
    const outside = event => {
      const rect = dialog.getBoundingClientRect();
      return event.target === dialog && (event.clientX < rect.left || event.clientX >= rect.right ||
        event.clientY < rect.top || event.clientY >= rect.bottom);
    };
    dialog.addEventListener('pointerdown', event => { startedOnBackdrop = outside(event); });
    dialog.addEventListener('click', event => {
      if (startedOnBackdrop && outside(event) && canLightDismiss()) close();
      startedOnBackdrop = false;
    });
  }

  window.openModal = function({title, body = '', footer = '', initialFocus, invoker, closeOnBackdrop = false}) {
    if (!invoker) invoker = activeModal?.invoker || document.activeElement;
    // Every open replaces all three regions, even when the first view is loading.
    document.getElementById('modal-title').textContent = title;
    modalBody.innerHTML = body;
    modalFooter.innerHTML = footer;
    modalFeedback.textContent = '';
    const instance = {
      invoker, closeOnBackdrop,
      isCurrent: () => activeModal === instance && modalEl.open,
      close: () => { if (instance.isCurrent()) closeModal(); },
      setContent(nextBody, nextFooter = '') {
        if (!instance.isCurrent()) return;
        const restoreCloseFocus = modalBody.contains(document.activeElement) || modalFooter.contains(document.activeElement);
        modalBody.innerHTML = nextBody;
        modalFooter.innerHTML = nextFooter;
        modalBody.scrollTop = 0;
        modalFeedback.textContent = '';
        if (restoreCloseFocus) modalClose.focus();
      },
      setFeedback(message) {
        if (instance.isCurrent()) modalFeedback.textContent = message;
      },
    };
    activeModal = instance;
    const focusTarget = (initialFocus && modalEl.querySelector(initialFocus)) || modalClose;
    modalClose.removeAttribute('autofocus');
    focusTarget.setAttribute('autofocus', '');
    if (!modalEl.open) modalEl.showModal();
    else focusTarget.focus();
    modalBody.scrollTop = 0;
    syncDialogScroll();
    return instance;
  };

  window.closeModal = function() {
    if (!activeModal) return;
    const invoker = activeModal.invoker;
    activeModal = null;
    modalEl.close();
    modalBody.replaceChildren();
    modalFooter.replaceChildren();
    modalFeedback.textContent = '';
    syncDialogScroll();
    if (invoker?.isConnected && invoker.getClientRects().length) {
      invoker.focus();
    } else if (invoker === avatarBtn || invoker === sidebarButton) {
      (mobileLayout.matches ? sidebarButton : avatarBtn).focus();
    } else {
      const heading = document.querySelector('.page.active h1');
      if (heading) {
        heading.tabIndex = -1;
        heading.focus();
      }
    }
  };

  listenForDismiss(modalEl, closeModal, () => activeModal?.closeOnBackdrop);
  modalClose.addEventListener('click', closeModal);

  async function checkAuth() {
    try {
      const res = await API.checkSetup();
      authStatus = Object.assign({}, authStatus, res || {});
      window.ROUTE_PREFIX = res.route_prefix || '';
      window.MEDIA_ORIGIN = res.media_origin || '';
      if (API.token) {
        enterApp();
        return;
      }
      if (res.needs_setup) {
        showSetupMode();
        return;
      }
    } catch (e) {
      if (API.token) {
        enterApp();
        return;
      }
    }

    showLoginMode();
  }

  function renderLoginFooter(isSetup) {
    const lines = [];
    if (authStatus.mode === 'single_admin') {
      lines.push(isSetup
        ? '当前为单管理员模式，请创建唯一的管理员账号。'
        : '当前为单管理员模式。首次使用？<a href="#" id="link-register">创建管理员账号</a>');
    } else {
      lines.push(isSetup
        ? '首次使用，请创建管理员账号。'
        : '首次使用？<a href="#" id="link-register">创建管理员账号</a>');
    }

    if (authStatus.jwt_secret_ephemeral) {
      lines.push('<span class="login-note warn">当前未固定 JWT_SECRET，服务重启后需要重新登录。</span>');
    }

    return lines.join('');
  }

  function showSetupMode() {
    loginButtonEl.textContent = '注册';
    loginButtonEl.disabled = false;
    loginFooterEl.innerHTML = renderLoginFooter(true);
    loginEl._isSetup = true;
    setupTokenGroupEl.hidden = !authStatus.setup_token_required;
    setupTokenInputEl.required = !!authStatus.setup_token_required;
  }

  function showLoginMode() {
    loginButtonEl.textContent = '登录';
    loginButtonEl.disabled = false;
    loginFooterEl.innerHTML = renderLoginFooter(false);
    loginEl._isSetup = false;
    setupTokenGroupEl.hidden = true;
    setupTokenInputEl.required = false;
  }

  function startDashboardRefresh() {
    if (dashboardRefreshTimer) clearInterval(dashboardRefreshTimer);
    dashboardRefreshTimer = setInterval(() => {
      if (Router.current === 'dashboard') loadDashboardData();
    }, 15000);
  }

  function stopDashboardRefresh() {
    if (!dashboardRefreshTimer) return;
    clearInterval(dashboardRefreshTimer);
    dashboardRefreshTimer = null;
  }

  function teardownAppRuntime() {
    stopDashboardRefresh();
    if (typeof stopDashSSE === 'function') stopDashSSE();
    if (typeof stopRelayRefresh === 'function') stopRelayRefresh();
  }

  document.getElementById('loginForm').addEventListener('submit', async function(e) {
    e.preventDefault();
    const username = document.getElementById('inp-username').value.trim();
    const password = document.getElementById('inp-password').value;
    const setupToken = setupTokenInputEl.value.trim();

    if (!username || !password) {
      Toast.error('请填写用户名和密码');
      return;
    }

    if (loginEl._isSetup && password.length < 8) {
      Toast.error('管理员密码至少需要 8 位');
      return;
    }

    if (loginEl._isSetup && authStatus.setup_token_required && !setupToken) {
      Toast.error('请填写启动日志中的初始化令牌');
      return;
    }

    loginButtonEl.disabled = true;
    loginButtonEl.textContent = '处理中...';

    try {
      let res;
      if (loginEl._isSetup) {
        res = await API.setup(username, password, setupToken);
        Toast.success('管理员创建成功');
      } else {
        res = await API.login(username, password);
        Toast.success('欢迎回来, ' + res.username + '!');
      }
      API.token = res.token;
      API.username = res.username;
      enterApp();
    } catch (err) {
      Toast.error(err.message);
      loginButtonEl.disabled = false;
      loginButtonEl.textContent = loginEl._isSetup ? '注册' : '登录';
    }
  });

  loginFooterEl.addEventListener('click', function(e) {
    const registerLink = e.target.closest('#link-register');
    if (!registerLink) return;
    e.preventDefault();
    showSetupMode();
  });

  function enterApp() {
    loginEl.classList.add('hidden');
    shellEl.classList.add('active');

    const avatar = document.getElementById('avatar-btn');
    avatar.textContent = (API.username || 'A')[0].toUpperCase();

    if (!appBootstrapped) {
      Router.register('dashboard', renderDashboard);
      Router.register('sites', renderSites);
      Router.register('access-logs', renderAccessLogs);
      Router.register('access-analysis', renderAccessAnalysis);
      Router.register('relay', renderRelay);
      if (typeof renderDiag === 'function') {
        Router.register('diagnostics', renderDiag);
      } else {
        console.error('renderDiag is not defined; diagnostics page script failed to load');
        Router.register('diagnostics', function() {
          var page = document.getElementById('page-diagnostics');
          if (page) {
            page.innerHTML = '<div class="diag-card diag-card-wide"><div class="diag-empty">诊断页面脚本加载失败，请强制刷新浏览器缓存后重试。</div></div>';
          }
        });
      }
      Router.init();
      appBootstrapped = true;
    }

    Router.resolve();
    startDashboardRefresh();
  }

  // Native modal drawer keeps its links out of the closed page's tab order.
  const sidebarEl = document.getElementById('sidebar');
  const sidebarButton = document.getElementById('btn-sidebar-open');
  const mobileLayout = window.matchMedia('(max-width: 768px)');

  function openSidebar() {
    if (sidebarEl.open) return;
    sidebarButton.setAttribute('aria-expanded', 'true');
    sidebarEl.showModal();
    syncDialogScroll();
  }

  function closeSidebar() {
    if (!sidebarEl.open) return;
    sidebarEl.close();
    sidebarButton.setAttribute('aria-expanded', 'false');
    syncDialogScroll();
    (mobileLayout.matches ? sidebarButton : document.getElementById('avatar-btn')).focus();
  }

  sidebarButton.addEventListener('click', openSidebar);
  document.getElementById('btn-sidebar-close').addEventListener('click', closeSidebar);
  listenForDismiss(sidebarEl, closeSidebar, () => true);
  mobileLayout.addEventListener('change', () => { if (!mobileLayout.matches) closeSidebar(); });
  document.querySelectorAll('.sidebar-link[data-page]').forEach(link => {
    link.addEventListener('click', closeSidebar);
  });
  window.addEventListener('hashchange', () => {
    closeSidebar();
    closeModal();
    toggleAvatarMenu(false);
  });

  function logout() {
    if (!confirm('确认退出登录？')) return;
    teardownAppRuntime();
    closeSidebar();
    closeModal();
    Router.deactivate();
    API.logout();
    loginEl.classList.remove('hidden');
    shellEl.classList.remove('active');
    showLoginMode();
    document.getElementById('inp-password').value = '';
    document.getElementById('inp-username').focus();
    Toast.info('已退出登录');
  }

  // Avatar dropdown menu (settings / about / logout)
  const avatarBtn = document.getElementById('avatar-btn');
  const avatarMenu = document.getElementById('avatar-menu');
  function toggleAvatarMenu(open) {
    if (!open && avatarMenu.contains(document.activeElement)) avatarBtn.focus();
    avatarMenu.hidden = !open;
    avatarMenu.classList.toggle('open', open);
    avatarBtn.setAttribute('aria-expanded', String(open));
  }
  avatarBtn.addEventListener('click', () => toggleAvatarMenu(avatarMenu.hidden));
  document.addEventListener('click', event => {
    if (!event.target.closest('.avatar-menu-wrap')) toggleAvatarMenu(false);
  });
  document.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !avatarMenu.hidden) toggleAvatarMenu(false);
  });
  document.getElementById('menu-settings').addEventListener('click', () => {
    toggleAvatarMenu(false);
    showSettingsModal(avatarBtn);
  });
  document.getElementById('menu-about').addEventListener('click', () => {
    toggleAvatarMenu(false);
    showAboutModal(avatarBtn);
  });
  document.getElementById('menu-logout').addEventListener('click', () => {
    toggleAvatarMenu(false);
    logout();
  });
  document.getElementById('btn-sidebar-settings').addEventListener('click', () => {
    closeSidebar();
    showSettingsModal(sidebarButton);
  });
  document.getElementById('btn-sidebar-about').addEventListener('click', () => {
    closeSidebar();
    showAboutModal(sidebarButton);
  });
  document.getElementById('btn-sidebar-logout').addEventListener('click', logout);

  checkAuth();
})();

// showSettingsModal displays panel information and a password change form.
async function showSettingsModal(invoker) {
  const modal = openModal({
    title: '设置', invoker, closeOnBackdrop: true,
    body: '<div class="relay-loading" role="status">正在加载设置…</div>',
  });
  let info;
  try {
    info = await API.getAdminSettings();
  } catch (e) {
    modal.setContent('');
    modal.setFeedback('加载设置失败：' + e.message);
    return;
  }
  if (!modal.isCurrent()) return;

  modal.setContent(`
    <div style="font-size:.85rem;margin-bottom:18px">
      <div class="settings-row"><span>面板版本</span><b>${esc(info.version || '—')}</b></div>
      <div class="settings-row"><span>面板地址</span><span class="mono">${esc(info.panel_url || '—')}</span></div>
      <div class="settings-row"><span>路由前缀</span><span class="mono">${esc(info.route_prefix || '—')}</span></div>
      <div class="settings-row"><span>Relay API</span><span>${info.relay_api_enabled ? '已启用' : '未启用'}</span></div>
      <div class="settings-row"><span>GeoLite</span><span>${info.geolite_enabled ? '已启用' : '未启用'}</span></div>
    </div>
    <div class="avatar-menu-sep" style="margin:10px 0"></div>
    <form id="password-form">
      <div class="form-group">
        <label for="pw-old">当前密码</label>
        <input type="password" class="form-input" id="pw-old" autocomplete="current-password" required>
      </div>
      <div class="form-group">
        <label for="pw-new">新密码（8–72 字节）</label>
        <input type="password" class="form-input" id="pw-new" autocomplete="new-password" required>
      </div>
      <div class="form-group">
        <label for="pw-confirm">确认新密码</label>
        <input type="password" class="form-input" id="pw-confirm" autocomplete="new-password" required>
      </div>
    </form>`, `
    <button type="button" class="btn-modal secondary" id="pw-cancel">取消</button>
    <button type="submit" class="btn-modal primary" id="pw-submit" form="password-form">修改密码</button>`);
  const submit = document.getElementById('pw-submit');
  document.getElementById('pw-cancel').addEventListener('click', modal.close);
  document.getElementById('password-form').addEventListener('submit', async event => {
    event.preventDefault();
    if (!modal.isCurrent() || submit.disabled) return;
    const oldPw = document.getElementById('pw-old').value;
    const newPw = document.getElementById('pw-new').value;
    const confirmInput = document.getElementById('pw-confirm');
    if (newPw !== confirmInput.value) {
      modal.setFeedback('两次输入的新密码不一致');
      confirmInput.focus();
      return;
    }
    modal.setFeedback('');
    const token = API.token;
    submit.disabled = true;
    submit.textContent = '正在修改…';
    try {
      await API.changePassword(oldPw, newPw);
      // The server invalidates this session whether or not the dialog is still open.
      if (API.token === token) {
        API.logout();
        window.location.reload();
      }
    } catch (e) {
      modal.setFeedback(e.message);
    } finally {
      if (modal.isCurrent()) {
        submit.disabled = false;
        submit.textContent = '修改密码';
      }
    }
  });
}

// About checks release metadata; installing an update always requires the host administrator.
function showAboutModal(invoker) {
  const modal = openModal({
    title: '关于', invoker, closeOnBackdrop: true,
    body: `<div class="about-summary">
      <h4>Meridian</h4>
      <div id="about-version" class="about-version" role="status"></div>
      <details id="about-manual-update" class="about-manual-update">
        <summary>如何手动更新</summary>
        <p>Linux：在面板主机上以管理员身份运行：</p>
        <code>bash &lt;(curl -fsSL https://raw.githubusercontent.com/holll/Meridian/master/install.sh) update</code>
        <p>Windows：停止当前进程，从 <a href="https://github.com/holll/Meridian/releases" target="_blank" rel="noopener">GitHub Releases</a> 下载对应版本，替换程序后重新启动。</p>
      </details>
      <div id="about-repo"></div>
      <a href="https://github.com/holll/Meridian" target="_blank" rel="noopener" class="about-link">GitHub 仓库</a>
    </div>`,
    footer: `<button type="button" class="btn-modal secondary" id="about-close">关闭</button>
             <button type="button" class="btn-modal primary" id="about-check">检查更新</button>`,
  });
  document.getElementById('about-close').addEventListener('click', modal.close);
  const repoEl = document.getElementById('about-repo');
  const versionEl = document.getElementById('about-version');
  const manualEl = document.getElementById('about-manual-update');
  const check = document.getElementById('about-check');

  async function checkRelease() {
    if (!modal.isCurrent() || check.disabled) return;
    check.disabled = true;
    versionEl.textContent = '正在检查更新…';
    try {
      const res = await API.updateCheck();
      if (!modal.isCurrent()) return;
      let message = `当前版本 ${res.current || '—'}。`;
      if (res.update_available && res.latest) message += `有新版本 ${res.latest}。`;
      else if (res.comparable !== false && res.latest && res.latest === res.current) message += '没有更高版本。';
      else if (res.latest) message += `最新发布版本 ${res.latest}。`;
      message += res.reason || '不支持从面板在线安装更新，请在主机上手动操作。';
      versionEl.textContent = message;
      if (res.update_available) manualEl.open = true;
    } catch (e) {
      if (modal.isCurrent()) versionEl.textContent = '检查更新失败：' + e.message;
    } finally {
      if (modal.isCurrent()) check.disabled = false;
    }
  }

  check.addEventListener('click', checkRelease);
  checkRelease();
  API.getRepoInfo().then(repo => {
    if (!modal.isCurrent()) return;
    if (repo.error) {
      repoEl.textContent = repo.error;
      return;
    }
    repoEl.innerHTML = `<div class="about-stats">
      <div class="about-stat"><b>${Number(repo.stars) || 0}</b><span>Star</span></div>
      <div class="about-stat"><b>${Number(repo.forks) || 0}</b><span>Fork</span></div>
      <div class="about-stat"><b>${Number(repo.open_issues) || 0}</b><span>Issues</span></div>
      <div class="about-stat"><b>${esc(repo.license || '—')}</b><span>License</span></div>
    </div>${repo.description ? `<p class="about-version">${esc(repo.description)}</p>` : ''}`;
  }).catch(() => {
    if (modal.isCurrent()) repoEl.textContent = '无法获取仓库信息';
  });
}
