const Router = {
  routes: new Map(),
  current: null,
  view: null,
  initialized: false,

  register(path, handler) {
    this.routes.set(path, handler);
  },

  navigate(path) {
    location.hash = path;
  },

  deactivate() {
    const view = this.view;
    const previous = this.current;
    this.view = null;
    this.current = null;
    view?.cleanup?.();
    if (previous === 'dashboard') stopDashSSE();
  },

  resolve({focus = false} = {}) {
    const hash = location.hash.slice(1) || 'dashboard';
    const route = this.routes.has(hash) ? hash : 'dashboard';
    if (route === this.current) return;
    this.deactivate();
    this.current = route;
    const view = {isCurrent: () => this.view === view, cleanup: null};
    this.view = view;

    document.querySelectorAll('.topnav-link[data-page], .mobile-tab[data-page], .sidebar-link[data-page]').forEach(link => {
      const active = link.dataset.page === route;
      link.classList.toggle('active', active);
      if (active) link.setAttribute('aria-current', 'page');
      else link.removeAttribute('aria-current');
    });

    document.querySelectorAll('.page').forEach(page => page.classList.toggle('active', page.id === 'page-' + route));
    view.cleanup = this.routes.get(route)(view);
    if (focus) {
      const heading = document.querySelector('.page.active h1');
      if (heading) {
        heading.tabIndex = -1;
        heading.focus();
      }
    }
  },

  init() {
    if (this.initialized) return;
    window.addEventListener('hashchange', () => { if (this.view) this.resolve({focus: true}); });
    this.initialized = true;
  }
};
