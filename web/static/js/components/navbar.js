import { api } from '../lib/api.js';
import { h } from '../lib/dom.js';

const LAST_PROJ_KEY = 'rangkai:last_project_id';

let navEl = null;
let projectsCache = null;
let loadingProjects = false;
let activeProj = null;
let currentHash = '#/';

let studioLink = null;
let projLink = null;
let bankLink = null;
let projSelect = null;

function readLastProjId() {
  try {
    const n = Number(localStorage.getItem(LAST_PROJ_KEY));
    return Number.isFinite(n) && n > 0 ? n : 0;
  } catch {
    return 0;
  }
}

function saveLastProjId(id) {
  if (!id) return;
  try {
    localStorage.setItem(LAST_PROJ_KEY, String(id));
  } catch {}
}

export function getCachedProjects() {
  return projectsCache || [];
}

export function initNavbar() {
  navEl = document.getElementById('app-nav');
  if (!navEl) return;

  projLink = h('a', { href: '#/', class: 'button small ghost' }, 'Proyek');
  bankLink = h('a', { href: '#/briefs', class: 'button small ghost' }, 'Bank Script');
  studioLink = h('a', { href: '#/', class: 'button small', hidden: true }, 'Buka Studio');
  projSelect = h('select', {
    class: 'app-proj-select',
    hidden: true,
    'aria-label': 'Pindah proyek cepat',
    onchange() {
      const val = Number(projSelect.value);
      if (val > 0) location.hash = `#/p/${val}`;
    },
  }, h('option', { value: '' }, 'Buka proyek…'));

  navEl.replaceChildren(
    h('div', { class: 'app-nav-left' },
      h('a', { href: '#/', class: 'app-brand' }, 'Rangkai'),
      h('span', { class: 'app-nav-sub' }, 'Studio Jahit Video AI')),
    h('div', { class: 'app-nav-right' },
      projLink,
      bankLink,
      projSelect,
      studioLink));
}

function resolveStudioProject() {
  const m = currentHash.match(/^#\/p\/(\d+)/);
  const routeId = m ? Number(m[1]) : 0;
  if (routeId) {
    if (activeProj?.id === routeId) return activeProj;
    const found = projectsCache?.find((p) => p.id === routeId);
    if (found) return found;
    return { id: routeId, name: `#${routeId}` };
  }
  const savedId = readLastProjId();
  if (savedId) {
    const found = projectsCache?.find((p) => p.id === savedId);
    if (found) return found;
    if (activeProj?.id === savedId) return activeProj;
  }
  if (projectsCache?.length) return projectsCache[0];
  return activeProj;
}

function renderNavState() {
  if (!navEl) return;
  if (projLink) projLink.classList.toggle('is-active', !currentHash.startsWith('#/briefs') && !currentHash.startsWith('#/p/'));
  if (bankLink) bankLink.classList.toggle('is-active', currentHash.startsWith('#/briefs'));
  const target = resolveStudioProject();
  if (target?.id) {
    studioLink.hidden = false;
    studioLink.href = `#/p/${target.id}`;
    studioLink.textContent = target.name ? `Studio: ${target.name}` : 'Buka Studio';
    studioLink.title = `Buka Studio proyek ${target.name || target.id}`;
  } else {
    studioLink.hidden = true;
  }

  const list = projectsCache || [];
  if (list.length > 1) {
    projSelect.hidden = false;
    projSelect.replaceChildren(
      h('option', { value: '', selected: true }, 'Buka proyek…'),
      ...list.map((p) => h('option', { value: String(p.id) }, p.name)));
  } else {
    projSelect.hidden = true;
  }
}

export function syncNavbar({ hash, projects, activeProject } = {}) {
  if (!navEl) initNavbar();
  if (typeof hash === 'string' && hash) currentHash = hash;
  if (Array.isArray(projects)) {
    projectsCache = projects;
  }
  if (activeProject?.id) {
    activeProj = activeProject;
    saveLastProjId(activeProject.id);
    if (Array.isArray(projectsCache)) {
      const idx = projectsCache.findIndex((p) => p.id === activeProject.id);
      if (idx >= 0) projectsCache[idx] = { ...projectsCache[idx], ...activeProject };
      else projectsCache = [activeProject, ...projectsCache];
    }
  }
  renderNavState();

  if (!projectsCache && !loadingProjects) {
    loadingProjects = true;
    api('GET', '/api/projects')
      .then((res) => {
        projectsCache = res?.projects || [];
      })
      .catch(() => {})
      .finally(() => {
        loadingProjects = false;
        renderNavState();
      });
  }
}
