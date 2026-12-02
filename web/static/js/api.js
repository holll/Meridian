// Meridian API Client
function qs(params) {
  const parts = [];
  for (const k in params) {
    if (params[k] === undefined || params[k] === null || params[k] === '') continue;
    parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(params[k]));
  }
  return parts.join('&');
}

const API = {
  get token() { return localStorage.getItem('meridian_token'); },
  set token(v) { v ? localStorage.setItem('meridian_token', v) : localStorage.removeItem('meridian_token'); },
  get username() { return localStorage.getItem('meridian_user') || ''; },
  set username(v) { v ? localStorage.setItem('meridian_user', v) : localStorage.removeItem('meridian_user'); },

  async request(method, path, body) {
    const opts = {
      method,
      headers: { 'Content-Type': 'application/json' },
    };
    if (this.token) opts.headers['Authorization'] = 'Bearer ' + this.token;
    if (body) opts.body = JSON.stringify(body);

    const res = await fetch(path, opts);
    const data = await res.json();
    if (!res.ok) {
      if (res.status === 401 && path !== '/api/auth/login') {
        this.logout();
        window.location.reload();
      }
      throw new Error(data.error || 'Request failed');
    }
    return data;
  },

  // Auth
  checkSetup() { return this.request('GET', '/api/auth/check'); },
  login(username, password) { return this.request('POST', '/api/auth/login', { username, password }); },
  setup(username, password, setupToken) {
    return this.request('POST', '/api/auth/setup', { username, password, setup_token: setupToken });
  },

  // Dashboard
  dashboard() { return this.request('GET', '/api/dashboard'); },
  dashboardTrends(params) { return this.request('GET', '/api/dashboard/trends?' + qs(params)); },

  // Sites
  listSites() { return this.request('GET', '/api/sites'); },
  createSite(data) { return this.request('POST', '/api/sites', data); },
  updateSite(id, data) { return this.request('PUT', '/api/sites/' + id, data); },
  deleteSite(id) { return this.request('DELETE', '/api/sites/' + id); },
  toggleSite(id) { return this.request('POST', '/api/sites/' + id + '/toggle'); },
  diagSite(id) { return this.request('GET', '/api/sites/' + id + '/diag'); },

  // Relay Nodes
  getRelayNodes() { return this.request('GET', '/api/relay/nodes'); },
  getRelayInstallCmd() { return this.request('GET', '/api/relay/install-cmd'); },
  updateRelayNode(name) { return this.request('POST', '/api/relay/nodes/update', { name }); },
  deleteRelayNode(name) { return this.request('DELETE', '/api/relay/nodes/' + encodeURIComponent(name)); },

  // Access Logs
  getAccessLogs(params) { return this.request('GET', '/api/access_logs?' + qs(params)); },
  getAccessLogStats(params) { return this.request('GET', '/api/access_logs/stats?' + qs(params)); },

  // UA Profiles
  getProfiles() { return this.request('GET', '/api/ua-profiles'); },

  // Panel self-update
  updateCheck() { return this.request('GET', '/api/admin/update/check'); },
  updatePanel() { return this.request('POST', '/api/admin/update'); },

  // Settings / account
  getAdminSettings() { return this.request('GET', '/api/admin/settings'); },
  getRepoInfo() { return this.request('GET', '/api/admin/repo-info'); },
  changePassword(oldPassword, newPassword) {
    return this.request('POST', '/api/auth/change-password', { old_password: oldPassword, new_password: newPassword });
  },

  logout() {
    this.token = null;
    this.username = null;
  }
};
