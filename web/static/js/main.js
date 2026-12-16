// UI Rangkai: daftar proyek, upload klip per segmen, render kombinasi,
// penilaian AI, pilihan Simpan/Buang, unduh.
// Vanilla JS tanpa build step. Semua teks dari server dimasukkan lewat
// textContent (fungsi h), jadi aman dari HTML injection. Ini penting juga
// untuk alasan AI, karena isinya kutipan transkrip.

import { initNavbar, syncNavbar } from './components/navbar.js';
import { briefsPage } from './pages/briefs.js';
import { listPage } from './pages/project-list.js';
import { projectPage } from './pages/project/index.js';

let routeSeq = 0;
let cleanup = null;

initNavbar();

function route(event) {
  if (cleanup?.canLeave && !cleanup.canLeave()) {
    history.replaceState(null, '', event.oldURL);
    return;
  }
  if (cleanup) cleanup();
  cleanup = null;
  const seq = ++routeSeq;
  const isCurrent = () => seq === routeSeq;
  const hash = location.hash || '#/';
  syncNavbar({ hash });

  const projMatch = hash.match(/^#\/p\/(\d+)/);

  if (projMatch) {
    cleanup = projectPage(Number(projMatch[1]), isCurrent);
  } else if (hash.startsWith('#/briefs')) {
    cleanup = briefsPage(isCurrent);
  } else {
    listPage(isCurrent);
  }
}

window.addEventListener('hashchange', route);
route();
