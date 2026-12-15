// UI Rangkai: daftar proyek, upload klip per segmen, render kombinasi,
// penilaian AI, pilihan Simpan/Buang, unduh.
// Vanilla JS tanpa build step. Semua teks dari server dimasukkan lewat
// textContent (fungsi h), jadi aman dari HTML injection. Ini penting juga
// untuk alasan AI, karena isinya kutipan transkrip.

import { listPage } from './pages/project-list.js';
import { projectPage } from './pages/project/index.js';

let routeSeq = 0;
let cleanup = null;

function route(event) {
  if (cleanup?.canLeave && !cleanup.canLeave()) {
    history.replaceState(null, '', event.oldURL);
    return;
  }
  if (cleanup) cleanup();
  cleanup = null;
  const seq = ++routeSeq;
  const isCurrent = () => seq === routeSeq;
  const m = location.hash.match(/^#\/p\/(\d+)$/);
  if (m) cleanup = projectPage(Number(m[1]), isCurrent);
  else listPage(isCurrent);
}

window.addEventListener('hashchange', route);
route();
