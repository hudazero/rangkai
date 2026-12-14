// UI Rangkai: daftar proyek, upload klip per segmen, render kombinasi,
// penilaian AI, pilihan Simpan/Buang, unduh.
// Vanilla JS tanpa build step. Semua teks dari server dimasukkan lewat
// textContent (fungsi h), jadi aman dari HTML injection. Ini penting juga
// untuk alasan AI, karena isinya kutipan transkrip.

const app = document.getElementById('app');
const toastEl = document.getElementById('toast');

const SEGMENTS = [
  { key: 'hook', name: 'Hook', letter: 'H', hint: 'Pembuka yang menarik perhatian' },
  { key: 'body', name: 'Body', letter: 'B', hint: 'Isi review produk' },
  { key: 'cta', name: 'CTA', letter: 'C', hint: 'Ajakan beli, klik, atau follow' },
];

const PRESETS = [
  { label: 'Vertikal 9:16 (TikTok, Reels, Shorts)', w: 1080, h: 1920 },
  { label: 'Portrait 4:5 (feed Instagram)', w: 1080, h: 1350 },
  { label: 'Persegi 1:1', w: 1080, h: 1080 },
  { label: 'Landscape 16:9 (YouTube)', w: 1920, h: 1080 },
];

const CLIP_STATUS = {
  uploading: 'Mengupload',
  queued: 'Antri',
  processing: 'Diproses',
  ready: 'Siap',
  failed: 'Gagal',
};

const TRANSCRIPT_PENDING = ['queued', 'processing'];

const OUTPUT_STATUS = {
  queued: 'Antri',
  rendering: 'Dirender',
  done: 'Selesai',
  failed: 'Gagal',
};

// Penilaian AI atas sambungan antar klip (outputs[].ai.state).
const AI_STATE = { good: 'Cocok', unsure: 'Cek dulu', bad: 'Tidak cocok', pending: 'Menunggu AI…', failed: 'Gagal dinilai', unscored: 'Tidak dinilai' };
// Urutan kartu bila AI aktif: yang cocok di atas, yang tidak cocok di bawah.
const AI_RANK = { good: 0, unsure: 1, pending: 2, unscored: 3, failed: 4, bad: 5 };
// Ringkasan di atas daftar hasil, mis. "AI: 40 cocok · 20 cek dulu".
const AI_SUMMARY = [['good', 'cocok'], ['unsure', 'cek dulu'], ['bad', 'tidak cocok'], ['unscored', 'tidak dinilai'], ['pending', 'menunggu'], ['failed', 'gagal dinilai']];
// State yang belum punya skor; catatannya diambil dari pasangan klip.
const AI_NO_SCORE = ['pending', 'failed', 'unscored'];

const PICK_TABS = [['none', 'Belum dipilih'], ['keep', 'Disimpan'], ['drop', 'Dibuang']];
const PAGE_SIZE = 60;
const MAX_PICK_IDS = 5000; // batas server per request /picks
const PICK_SETTLE_MS = 15000; // batas menunggu polling membawa pilihan yang baru disimpan
const PICK_GAP_MS = 400; // klik Simpan/Buang/Batal sedekat ini dari klik pilihan sebelumnya diabaikan
const HOLD_MS = 10000; // kartu yang videonya baru dijeda/selesai tidak dipindah selama ini

// ---------- helper ----------

function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

async function api(method, path, body) {
  const opt = { method, headers: {} };
  if (body !== undefined) {
    opt.headers['Content-Type'] = 'application/json';
    opt.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, opt);
  } catch {
    throw new Error('Tidak bisa terhubung ke server.');
  }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `Server membalas ${res.status}.`);
  return data;
}

// upload memakai XHR karena fetch belum bisa melaporkan progres upload.
function upload(projectId, segment, files, onProgress) {
  return new Promise((resolve, reject) => {
    const fd = new FormData();
    for (const f of files) fd.append('files', f, f.name);
    const xhr = new XMLHttpRequest();
    xhr.open('POST', `/api/projects/${projectId}/clips?segment=${segment}`);
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) onProgress(e.loaded / e.total);
    };
    xhr.onload = () => {
      let data = {};
      try { data = JSON.parse(xhr.responseText); } catch { /* bukan JSON */ }
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve(data);
        return;
      }
      let msg = data.error || `Upload gagal (${xhr.status}).`;
      if (data.skipped?.length > 1) msg += '\n' + data.skipped.map((f) => `• ${f.reason}`).join('\n');
      reject(new Error(msg));
    };
    xhr.onerror = () => reject(new Error('Koneksi terputus saat upload.'));
    xhr.send(fd);
  });
}

let toastTimer;
function toast(msg, kind = 'info') {
  toastEl.textContent = msg;
  toastEl.className = `show ${kind}`;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { toastEl.className = ''; }, kind === 'info' ? 3500 : 8000);
}

const num = new Intl.NumberFormat('id-ID', { maximumFractionDigits: 1 });

function fmtDuration(sec) {
  if (!sec) return '';
  if (sec < 60) return `${num.format(sec)} dtk`;
  const m = Math.floor(sec / 60);
  const s = Math.round(sec % 60);
  return `${m}:${String(s).padStart(2, '0')}`;
}

// fmtTime menampilkan posisi di dalam klip, mis. 0:02.4.
function fmtTime(sec) {
  const m = Math.floor(sec / 60);
  return `${m}:${(sec - m * 60).toFixed(1).padStart(4, '0')}`;
}

function fmtSize(bytes) {
  if (!bytes) return '';
  if (bytes < 1024 * 1024) return `${num.format(bytes / 1024)} KB`;
  if (bytes < 1024 ** 3) return `${num.format(bytes / 1024 / 1024)} MB`;
  return `${num.format(bytes / 1024 ** 3)} GB`;
}

function fmtDate(s) {
  const d = new Date(s);
  return isNaN(d) ? '' : d.toLocaleString('id-ID', { dateStyle: 'medium', timeStyle: 'short' });
}

function badge(status, labels) {
  return h('span', { class: `badge s-${status}` }, labels[status] || status);
}

function clipSummary(c) {
  const parts = [fmtDuration(c.duration_sec)];
  if (c.status === 'ready') {
    if (!c.has_audio) parts.push('tanpa audio');
    const cut = (c.trim_start_sec || 0) + (c.trim_end_sec || 0);
    if (cut >= 0.05) parts.push(`jeda ${num.format(cut)} dtk dipangkas`);
  }
  return parts.filter(Boolean).join(' · ');
}

function clipTooltip(c) {
  if (c.status !== 'ready') return null;
  const lines = [];
  if (c.src_width) lines.push(`Asli: ${c.src_width}×${c.src_height}, ${num.format(c.src_fps)} fps`);
  if (c.trim_start_sec || c.trim_end_sec) {
    lines.push(`Dipangkas: ${num.format(c.trim_start_sec)} dtk di awal, ${num.format(c.trim_end_sec)} dtk di akhir`);
  }
  if (c.loudness_lufs != null) lines.push(`Kenyaringan asli ${num.format(c.loudness_lufs)} LUFS, disamakan ke −14 LUFS`);
  return lines.join('\n') || null;
}

// checkDisk menanyakan sisa disk server sebelum upload, supaya file besar
// tidak sempat dikirim lalu ditolak. Server tetap memeriksa sendiri.
async function checkDisk(files) {
  let health;
  try {
    health = await api('GET', '/api/health');
  } catch {
    return null;
  }
  if (!health.min_free_mb || health.disk_free_mb == null) return null;
  const uploadMB = files.reduce((n, f) => n + f.size, 0) / 1024 / 1024;
  if (health.disk_free_mb >= health.min_free_mb + uploadMB) return null;
  return `Ruang disk server tidak cukup: sisa ${num.format(health.disk_free_mb)} MB, upload ini ${num.format(uploadMB)} MB, `
    + `dan minimal ${num.format(health.min_free_mb)} MB harus tetap kosong. Hapus proyek atau hasil render yang tidak dipakai.`;
}

// ---------- router ----------

let routeSeq = 0;
let cleanup = null;

function route() {
  if (cleanup) cleanup();
  cleanup = null;
  const seq = ++routeSeq;
  const m = location.hash.match(/^#\/p\/(\d+)$/);
  if (m) cleanup = projectPage(Number(m[1]), seq);
  else listPage(seq);
}

window.addEventListener('hashchange', route);
route();

// ---------- halaman daftar proyek ----------

async function listPage(seq) {
  app.replaceChildren(h('p', { class: 'muted' }, 'Memuat…'));
  let projects;
  try {
    ({ projects } = await api('GET', '/api/projects'));
  } catch (e) {
    if (seq === routeSeq) app.replaceChildren(h('p', { class: 'error', role: 'alert' }, e.message));
    return;
  }
  if (seq !== routeSeq) return;

  const list = projects.length
    ? h('div', { class: 'project-grid' }, projects.map((p) =>
        h('a', { class: 'card project-card', href: `#/p/${p.id}` },
          h('strong', {}, p.name),
          h('span', { class: 'muted' }, `${p.width}×${p.height} · ${p.fps} fps`),
          h('span', { class: 'muted small' }, fmtDate(p.created_at)))))
    : h('p', { class: 'muted' }, 'Belum ada proyek. Buat yang pertama di atas.');

  app.replaceChildren(
    h('section', { class: 'card' }, h('h2', {}, 'Proyek baru'), createForm()),
    h('section', {}, h('h2', {}, 'Proyek'), list),
  );
}

function createForm() {
  const name = h('input', { name: 'name', required: true, maxlength: '100', placeholder: 'mis. Serum Glow — Desember', autocomplete: 'off' });
  const preset = h('select', { name: 'preset' },
    PRESETS.map((p, i) => h('option', { value: String(i) }, `${p.label} — ${p.w}×${p.h}`)));
  const fps = h('select', { name: 'fps' },
    [24, 25, 30, 60].map((f) => h('option', { value: String(f), selected: f === 30 }, `${f} fps`)));
  const trim = h('input', { type: 'checkbox', name: 'trim_silence', checked: true });
  const submit = h('button', { type: 'submit', class: 'primary' }, 'Buat proyek');

  return h('form', {
    class: 'create-form',
    onsubmit: async (e) => {
      e.preventDefault();
      const p = PRESETS[Number(preset.value)];
      submit.disabled = true;
      try {
        const project = await api('POST', '/api/projects', {
          name: name.value.trim(), width: p.w, height: p.h, fps: Number(fps.value), trim_silence: trim.checked,
        });
        location.hash = `#/p/${project.id}`;
      } catch (err) {
        toast(err.message, 'error');
        submit.disabled = false;
      }
    },
  },
  h('label', {}, 'Nama proyek', name),
  h('label', {}, 'Format video', preset),
  h('label', {}, 'FPS', fps),
  submit,
  h('label', { class: 'check full' }, trim,
    h('span', {}, 'Pangkas jeda senyap di awal dan akhir setiap klip ',
      h('span', { class: 'muted' }, '(disarankan, supaya sambungan antar klip tidak ada jeda kosong)'))),
  h('p', { class: 'muted small full' }, 'Format, FPS, dan pilihan pangkas jeda tidak bisa diubah setelah proyek dibuat. Semua klip akan dipotong ke ukuran ini tanpa bar hitam, dan volume suaranya disamakan.'));
}

// ---------- halaman proyek ----------

function projectPage(id, seq) {
  let stopped = false;
  let timer = null;
  let data = null;
  const uploading = {}; // segment → progres 0..1
  const outputCards = new Map(); // id output → { el, update, playing, dispose }
  // Editor transkrip dibangun ulang bila data klipnya berubah; yang sedang
  // diketik dan yang sedang dibuka disimpan di sini supaya tidak hilang.
  const txOpen = new Set(); // id klip
  const txDrafts = new Map(); // id klip → { sig, values }
  // Tab dan paging hasil hanya di memori: kembali ke "Belum dipilih" saat
  // halaman dibuka lagi.
  let tab = 'none';
  let limit = PAGE_SIZE;
  // Pilihan yang belum terlihat di data server. Ditimpakan ke hasil polling
  // supaya kartu tidak sempat kembali ke tab lama: selama request-nya belum
  // selesai, dan sesudahnya sampai polling membawa nilai yang sama (polling
  // yang sudah berjalan sebelum request selesai masih membawa nilai lama).
  const pickOverrides = new Map(); // id output → { pick, seq, settledAt }
  let pickSeq = 0;
  let pickChain = Promise.resolve(); // request /picks dikirim berurutan
  let lastPickAt = 0; // waktu setPick terakhir, untuk menolak klik ganda
  let hoverGrid = false; // kursor mouse/pen ada di atas grid hasil

  const title = h('h2', {}, 'Memuat…');
  const meta = h('p', { class: 'muted' });
  const deleteBtn = h('button', { class: 'danger ghost', onclick: deleteProject }, 'Hapus proyek');
  const pausedBanner = h('div', { class: 'banner warn', role: 'alert', hidden: true });

  const buckets = Object.fromEntries(SEGMENTS.map((s) => [s.key, makeBucket(s)]));

  const renderInfo = h('p', { class: 'render-info' });
  const renderNote = h('p', { class: 'muted small', hidden: true });
  const renderBtn = h('button', { class: 'primary', onclick: startRender, disabled: true }, 'Render');
  const subsKey = `rangkai:subtitles:${id}`;
  let subsInit = false;
  const subsBox = h('input', {
    type: 'checkbox',
    onchange: () => {
      try { localStorage.setItem(subsKey, subsBox.checked ? '1' : '0'); } catch { /* mode privat */ }
      drawRenderBar();
    },
  });
  const subsLabel = h('label', { class: 'check', hidden: true, title: 'Ucapan di setiap klip ditranskrip lalu ditampilkan sebagai teks di video.' },
    subsBox, 'Subtitle otomatis');

  const outputsTitle = h('h2', {}, 'Hasil');
  const progress = h('progress', { max: '1', value: '0', hidden: true });
  const zipLink = h('a', { class: 'button disabled', 'aria-disabled': 'true' }, 'Unduh semua (ZIP)');
  const zipKeepLink = h('a', { class: 'button disabled', 'aria-disabled': 'true' }, 'Unduh pilihan (ZIP)');
  const tabBtns = Object.fromEntries(PICK_TABS.map(([key, name]) => [key, h('button', {
    type: 'button',
    onclick: () => {
      tab = key;
      limit = PAGE_SIZE;
      if (data) drawOutputs();
    },
  }, name)]));
  const aiNote = h('p', { class: 'muted small ai-note', hidden: true });
  const bulkBtn = h('button', {
    class: 'button small bulk', hidden: true, onclick: keepAllGood,
    title: 'Pindahkan semua video belum dipilih yang berlabel Cocok ke tab Disimpan. Bisa dibatalkan per video.',
  });
  const outputsTools = h('div', { class: 'outputs-tools', hidden: true },
    h('div', { class: 'tabs', role: 'group', 'aria-label': 'Pilihan video' }, PICK_TABS.map(([key]) => tabBtns[key])),
    aiNote,
    bulkBtn);
  // Urutan kartu dibekukan selama kursor atau fokus keyboard ada di grid
  // (lihat drawOutputs), lalu diterapkan lagi begitu keduanya keluar.
  const outputsGrid = h('div', {
    class: 'outputs',
    onpointerenter: (e) => { hoverGrid = e.pointerType !== 'touch'; },
    onpointerleave: () => {
      if (!hoverGrid) return;
      hoverGrid = false;
      setTimeout(thaw);
    },
    onfocusout: (e) => {
      if (!outputsGrid.contains(e.relatedTarget)) setTimeout(thaw);
    },
  });
  const outputsEmpty = h('p', { class: 'muted' }, 'Belum ada video. Upload klip lalu tekan Render.');
  const tabEmpty = h('p', { class: 'muted', hidden: true }, 'Belum ada video di tab ini.');
  const moreBtn = h('button', {
    class: 'more', hidden: true,
    onclick: () => {
      limit += PAGE_SIZE;
      drawOutputs();
    },
  });

  app.replaceChildren(
    h('div', { class: 'page-head' },
      h('div', {}, h('a', { href: '#/', class: 'muted small' }, '← Semua proyek'), title, meta),
      deleteBtn),
    pausedBanner,
    h('section', { class: 'buckets' }, SEGMENTS.map((s) => buckets[s.key].el)),
    h('section', { class: 'card render-bar' },
      h('div', {}, renderInfo, renderNote),
      h('div', { class: 'render-actions' }, subsLabel, renderBtn)),
    h('section', {},
      h('div', { class: 'outputs-head' }, outputsTitle, progress, h('div', { class: 'zip-links' }, zipLink, zipKeepLink)),
      outputsTools,
      outputsEmpty,
      tabEmpty,
      outputsGrid,
      moreBtn),
  );

  refresh();
  return () => {
    stopped = true;
    clearTimeout(timer);
  };

  async function refresh() {
    clearTimeout(timer);
    try {
      data = await api('GET', `/api/projects/${id}`);
    } catch (e) {
      if (stopped || seq !== routeSeq) return;
      if (!data) {
        app.replaceChildren(h('p', { class: 'error', role: 'alert' }, e.message), h('a', { href: '#/' }, '← Kembali'));
        return;
      }
      toast(e.message, 'error');
      schedule(5000);
      return;
    }
    if (stopped || seq !== routeSeq) return;
    draw();
    schedule(isBusy() ? 1500 : 5000);
  }

  function schedule(ms) {
    clearTimeout(timer);
    if (!stopped) timer = setTimeout(refresh, ms);
  }

  function isBusy() {
    return Object.keys(uploading).length > 0
      || data.clips.some((c) => c.status !== 'ready' && c.status !== 'failed')
      || data.clips.some((c) => c.status === 'ready' && TRANSCRIPT_PENDING.includes(c.transcript_status))
      || data.outputs.some((o) => o.status === 'queued' || o.status === 'rendering');
  }

  function draw() {
    const p = data.project;
    title.textContent = p.name;
    document.title = `${p.name} — Rangkai`;
    meta.textContent = `${p.width}×${p.height} · ${p.fps} fps · pangkas jeda ${p.trim_silence ? 'aktif' : 'nonaktif'}`;
    pausedBanner.hidden = !data.queue_paused;
    pausedBanner.textContent = data.queue_paused || '';
    if (!subsInit) {
      subsInit = true;
      let saved = null;
      try { saved = localStorage.getItem(subsKey); } catch { /* mode privat */ }
      // Tanpa pilihan tersimpan, ikuti render terakhir proyek ini.
      subsBox.checked = saved != null ? saved === '1' : data.outputs.some((o) => o.subtitles);
    }
    subsLabel.hidden = !data.stt_enabled;

    for (const s of SEGMENTS) {
      buckets[s.key].update(data.clips.filter((c) => c.segment === s.key));
    }
    drawRenderBar();
    drawOutputs();
  }

  function drawRenderBar() {
    const ready = { hook: 0, body: 0, cta: 0 };
    let pending = 0;
    let failed = 0;
    for (const c of data.clips) {
      if (c.status === 'ready') ready[c.segment]++;
      else if (c.status === 'failed') failed++;
      else pending++;
    }
    const dups = data.clips.filter((c) => c.duplicate_of != null);
    const filled = SEGMENTS.filter((s) => ready[s.key] > 0);
    const total = filled.length >= 2 ? filled.reduce((n, s) => n * ready[s.key], 1) : 0;
    const formula = filled.map((s) => `${ready[s.key]} ${s.name}`).join(' × ');

    let msg;
    let ok = false;
    if (Object.keys(uploading).length > 0) msg = 'Menunggu upload selesai…';
    else if (pending > 0) msg = `Menunggu ${pending} klip selesai diproses…`;
    else if (failed > 0) msg = `${failed} klip gagal diproses. Hapus dulu klip tersebut, lalu upload ulang.`;
    else if (dups.length === 1) {
      msg = `${dups[0].label} mirip ${clipLabel(dups[0].duplicate_of)} (rekaman yang sama). `
        + 'Hapus salah satu, atau klik "Bukan duplikat" bila memang berbeda.';
    } else if (dups.length > 1) {
      msg = `${dups.length} klip terdeteksi duplikat (${dups.map((c) => c.label).join(', ')}). `
        + 'Hapus salinannya, atau klik "Bukan duplikat" bila memang berbeda.';
    }
    else if (total === 0) msg = 'Isi minimal dua segmen (mis. Hook dan Body) untuk mulai merender.';
    else {
      msg = `${formula} = ${total} video`;
      ok = true;
    }

    const notes = [];
    const subs = withSubtitles();
    if (ok && subs) {
      const readyClips = data.clips.filter((c) => c.status === 'ready');
      const txFailed = readyClips.filter((c) => c.transcript_status === 'failed');
      const txWaiting = readyClips.filter((c) => c.has_audio && (c.transcript_status === 'none' || TRANSCRIPT_PENDING.includes(c.transcript_status)));
      if (txFailed.length) {
        msg = `Transkrip ${txFailed.map((c) => c.label).join(', ')} gagal. Ulangi transkripnya, atau matikan subtitle.`;
        ok = false;
      } else if (txWaiting.length) {
        notes.push(`Video dirender setelah transkrip ${txWaiting.length} klip selesai.`);
      }
    }
    if (ok) {
      const flip = data.outputs.filter((o) => o.subtitles !== subs).length;
      if (flip) notes.push(`${flip} video yang sudah ada akan dirender ulang ${subs ? 'dengan' : 'tanpa'} subtitle.`);
    }
    renderInfo.textContent = msg;
    renderNote.textContent = notes.join(' ');
    renderNote.hidden = notes.length === 0;
    renderBtn.disabled = !ok;
    renderBtn.textContent = ok ? `Render ${total} video` : 'Render';
  }

  function withSubtitles() {
    return Boolean(data?.stt_enabled && subsBox.checked);
  }

  function drawOutputs() {
    const outputs = data.outputs;
    const now = Date.now();
    for (const o of outputs) {
      // serverPick dicatat sekali per data baru; o.pick bisa ditimpa pilihan
      // yang belum terlihat di server.
      if (o.serverPick === undefined) o.serverPick = o.pick || 'none';
      const ov = pickOverrides.get(o.id);
      if (ov?.settledAt && ov.pick === o.serverPick) pickOverrides.delete(o.id);
      o.pick = pickOverrides.get(o.id)?.pick ?? o.serverPick;
    }
    for (const [oid, ov] of pickOverrides) {
      // Jaring pengaman bila server tetap berbeda (mis. diubah dari tab lain).
      if (ov.settledAt && now - ov.settledAt > PICK_SETTLE_MS) pickOverrides.delete(oid);
    }
    const aiOn = Boolean(data.ai_scoring);
    const done = outputs.filter((o) => o.status === 'done').length;
    outputsTitle.textContent = outputs.length ? `Hasil (${done}/${outputs.length} selesai)` : 'Hasil';
    progress.hidden = outputs.length === 0 || done === outputs.length;
    progress.value = outputs.length ? done / outputs.length : 0;
    outputsEmpty.hidden = outputs.length > 0;
    outputsTools.hidden = outputs.length === 0;

    drawZipLinks();

    // Hitungan tab selalu dari semua output, bukan hanya yang tampil.
    const counts = { none: 0, keep: 0, drop: 0 };
    for (const o of outputs) counts[o.pick] = (counts[o.pick] || 0) + 1;
    for (const [key, name] of PICK_TABS) {
      const b = tabBtns[key];
      b.textContent = `${name} (${counts[key]})`;
      b.classList.toggle('active', key === tab);
      b.setAttribute('aria-pressed', String(key === tab));
    }

    drawAINote();
    const good = aiOn && tab === 'none' ? goodUnpicked().length : 0;
    bulkBtn.hidden = good === 0;
    bulkBtn.textContent = `Simpan semua yang cocok (${good})`;

    const list = outputs.filter((o) => o.pick === tab);
    if (aiOn) {
      const rank = (o) => AI_RANK[o.ai?.state] ?? 3;
      const score = (o) => o.ai?.score ?? -1;
      list.sort((a, b) => rank(a) - rank(b) || score(b) - score(a) || a.id - b.id);
    }
    const visible = list.slice(0, limit);

    // Kartu diperbarui di tempat supaya video tidak ter-reset. Node kartu
    // hanya dipindah bila posisinya salah: memindah node yang terpasang
    // berarti melepasnya dari DOM, sehingga fokus, layar penuh, dan seleksi
    // teks di dalamnya hilang.
    // - Kartu yang sibuk (video diputar, layar penuh, atau baru dijeda atau
    //   selesai) dan kartu yang memegang fokus tidak dipindah, dan tidak
    //   dihapus oleh polling selama outputnya masih di tab ini.
    // - Urutan dibekukan selama ada kartu sibuk, kursor ada di atas grid,
    //   atau fokus keyboard ada di dalam grid, supaya kartu tidak bergeser
    //   saat label AI berdatangan. Selama beku, kartu lama yang masih di tab
    //   ini tetap tampil dan kartu baru hanya ditambahkan di akhir sampai
    //   batas halaman. Urutan diterapkan lagi saat kursor/fokus keluar
    //   (thaw) atau pada polling berikutnya.
    const held = new Set(); // id output
    let busy = false;
    for (const [oid, card] of outputCards) {
      if (card.busy()) busy = true;
      else if (!card.focused()) continue;
      held.add(oid);
    }
    const frozen = busy || pointerInGrid() || keyboardInGrid();
    const byId = new Map(outputs.map((o) => [o.id, o]));
    const shown = new Set(visible.map((o) => o.id));
    for (const [oid, card] of outputCards) {
      if (shown.has(oid)) continue;
      const o = byId.get(oid);
      if (o && o.pick === tab && (frozen || held.has(oid))) {
        card.update(o, waitingTranscript(o));
        continue;
      }
      // Dibuang dari DOM dan dari peta supaya <video>-nya tidak terus memuat.
      card.dispose();
      card.el.remove();
      outputCards.delete(oid);
    }
    let room = limit - outputsGrid.children.length;
    const order = [];
    for (const o of visible) {
      let card = outputCards.get(o.id);
      if (!card) {
        if (frozen && room-- <= 0) continue; // ditambahkan setelah urutan dibuka lagi
        card = makeOutputCard();
        outputCards.set(o.id, card);
      }
      card.update(o, waitingTranscript(o));
      order.push(card.el);
    }
    if (frozen) {
      for (const el of order) {
        if (el.parentNode !== outputsGrid) outputsGrid.append(el);
      }
    } else {
      const pinned = new Set();
      for (const oid of held) {
        const card = outputCards.get(oid);
        if (card) pinned.add(card.el);
      }
      arrange(order, pinned);
    }

    tabEmpty.hidden = !(outputs.length > 0 && list.length === 0);
    const rest = list.length - limit;
    moreBtn.hidden = rest <= 0;
    moreBtn.textContent = rest > PAGE_SIZE ? `Tampilkan ${PAGE_SIZE} lagi (sisa ${rest})` : `Tampilkan ${rest} lagi`;
  }

  // arrange menyusun anak outputsGrid mengikuti order dengan memindah node
  // hanya bila posisinya salah (pola yang sama dengan makeBucket). Node di
  // pinned tidak pernah dilepas dari DOM dan tetap di indeksnya sekarang;
  // kartu lain disusun di sekitarnya. Setiap anak grid ada di order atau
  // di pinned (kartu lain sudah dihapus oleh drawOutputs).
  function arrange(order, pinned) {
    const target = order.filter((el) => !pinned.has(el));
    [...outputsGrid.children].forEach((el, i) => {
      if (pinned.has(el)) target.splice(i, 0, el);
    });
    const kids = outputsGrid.children; // live
    target.forEach((el, i) => {
      if (pinned.has(el)) {
        // Urutan relatif node tersemat tidak pernah berubah, jadi node di
        // depannya pasti tidak tersemat: geser ke belakang, nanti ditata.
        while (kids[i] !== el) outputsGrid.append(kids[i]);
      } else if (kids[i] !== el) {
        outputsGrid.insertBefore(el, kids[i] ?? null);
      }
    });
  }

  // pointerInGrid: kursor mouse/pen ada di atas grid. :hover menjaga bila
  // pointerleave sempat terlewat.
  function pointerInGrid() {
    return hoverGrid && outputsGrid.matches(':hover');
  }

  // keyboardInGrid: fokus keyboard ada di dalam grid. Fokus karena klik
  // mouse (mis. tombol play video) tidak dihitung, supaya urutan tidak beku
  // selama fokus tertinggal di sana; kartu itu sendiri tetap tidak dipindah.
  function keyboardInGrid() {
    const a = document.activeElement;
    if (!a || !outputsGrid.contains(a)) return false;
    try {
      return a.matches(':focus-visible');
    } catch {
      return true; // browser lama tanpa :focus-visible
    }
  }

  // thaw menerapkan lagi urutan kartu setelah kursor/fokus keluar grid.
  function thaw() {
    if (data && !stopped) drawOutputs();
  }

  // drawZipLinks memperbarui kedua tautan ZIP. "Unduh pilihan" nonaktif
  // selama ada pilihan yang belum tersimpan di server (request /picks masih
  // berjalan), supaya ZIP tidak dibuat dari pilihan lama atau dibalas 409.
  function drawZipLinks() {
    const outputs = data.outputs;
    const done = outputs.filter((o) => o.status === 'done').length;
    setZipLink(zipLink, done > 0 ? `/api/projects/${id}/download.zip` : null,
      done > 0 ? `Unduh semua (ZIP, ${done} video)` : 'Unduh semua (ZIP)');
    const kept = outputs.filter((o) => o.status === 'done' && o.pick === 'keep').length;
    const saving = [...pickOverrides.values()].some((ov) => !ov.settledAt);
    setZipLink(zipKeepLink, kept > 0 && !saving ? `/api/projects/${id}/download.zip?pick=keep` : null,
      kept > 0 ? `Unduh pilihan (ZIP, ${kept} video)` : 'Unduh pilihan (ZIP)');
  }

  function setZipLink(a, href, text) {
    if (href) {
      a.href = href;
      a.className = 'button';
      a.removeAttribute('aria-disabled');
    } else {
      a.removeAttribute('href');
      a.className = 'button disabled';
      a.setAttribute('aria-disabled', 'true');
    }
    a.textContent = text;
  }

  // drawAINote menampilkan alasan penilaian AI dijeda, atau ringkasan label
  // semua video. Tidak tampil bila AI mati.
  function drawAINote() {
    let text = '';
    if (data.ai_scoring && data.ai_paused) {
      text = data.ai_paused;
    } else if (data.ai_scoring) {
      const n = {};
      for (const o of data.outputs) {
        if (o.ai) n[o.ai.state] = (n[o.ai.state] || 0) + 1;
      }
      const parts = AI_SUMMARY.filter(([st]) => n[st] > 0).map(([st, word]) => `${n[st]} ${word}`);
      if (parts.length) text = `AI: ${parts.join(' · ')}`;
    }
    aiNote.className = data.ai_paused ? 'small ai-note warn' : 'muted small ai-note';
    aiNote.textContent = text;
    aiNote.hidden = !text;
  }

  function waitingTranscript(o) {
    return o.subtitles && o.status === 'queued'
      && [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].some((cid) =>
        TRANSCRIPT_PENDING.includes(data.clips.find((c) => c.id === cid)?.transcript_status));
  }

  // goodUnpicked mengembalikan semua video belum dipilih yang dinilai Cocok,
  // dari semua output (bukan hanya halaman yang tampil).
  function goodUnpicked() {
    return data.outputs.filter((o) => o.pick === 'none' && o.ai?.state === 'good');
  }

  async function keepAllGood() {
    const ids = goodUnpicked().map((o) => o.id);
    if (!ids.length) return;
    // Tanpa confirm(): setiap video bisa dikembalikan lewat tombol Batal.
    if (await setPick(ids, 'keep')) toast(`${ids.length} video dipindah ke Disimpan.`);
  }

  // setPick mengubah pilihan secara optimistis: kartu langsung pindah tab,
  // lalu server diberi tahu. Bila gagal, data dimuat ulang dari server.
  async function setPick(ids, pick) {
    lastPickAt = Date.now();
    const seq = ++pickSeq;
    for (const oid of ids) pickOverrides.set(oid, { pick, seq });
    drawOutputs();
    const req = pickChain.then(async () => {
      for (let i = 0; i < ids.length; i += MAX_PICK_IDS) {
        await api('POST', `/api/projects/${id}/picks`, { output_ids: ids.slice(i, i + MAX_PICK_IDS), pick });
      }
    });
    pickChain = req.catch(() => {});
    let ok = true;
    try {
      await req;
    } catch (e) {
      ok = false;
      toast(e.message, 'error');
    }
    for (const oid of ids) {
      const ov = pickOverrides.get(oid);
      if (ov?.seq !== seq) continue; // sudah ditimpa klik yang lebih baru
      if (ok) ov.settledAt = Date.now();
      else pickOverrides.delete(oid);
    }
    if (!ok && !stopped) {
      drawOutputs(); // kembalikan ke nilai server yang terakhir diketahui
      refresh();
    } else if (!stopped) {
      drawZipLinks(); // "Unduh pilihan" aktif lagi bila semua sudah tersimpan
    }
    return ok;
  }

  function makeOutputCard() {
    const label = h('strong', {});
    const subTag = h('span', { class: 'tag', title: 'Dengan subtitle', hidden: true }, 'SUB');
    const status = h('span', {});
    const info = h('span', { class: 'muted small' });
    const media = h('div', { class: 'media' });
    const aiBadge = h('div', {});
    const aiReasons = h('ul', { class: 'ai-reasons small' });
    const aiBox = h('div', { class: 'ai-box', hidden: true }, aiBadge, aiReasons);
    const pickBox = h('div', { class: 'pick-actions' });
    const actions = h('div', { class: 'actions' });
    const errorText = h('p', { class: 'error small', hidden: true });
    const el = h('div', { class: 'card output-card' },
      h('div', { class: 'output-head' }, h('span', {}, label, ' ', subTag), status), media, info, aiBox, errorText,
      h('div', { class: 'output-foot' }, pickBox, actions));
    let version = null;
    let aiKey = null;
    let pickShown = null;
    let outputId = null;
    let stoppedAt = 0; // waktu video terakhir dijeda atau selesai

    const video = () => media.querySelector('video');
    const markStopped = () => { stoppedAt = Date.now(); };

    // drawAI menampilkan label AI dan alasannya. Dibangun ulang hanya bila
    // isinya berubah.
    function drawAI(o) {
      const ai = data.ai_scoring ? o.ai : null;
      const lines = [];
      if (ai) {
        const pairs = (ai.pairs || []).map((key) => data.ai_pairs?.[key]).filter(Boolean);
        if (AI_NO_SCORE.includes(ai.state)) {
          const note = pairs.find((p) => p.state === ai.state)?.note;
          if (note) lines.push(note);
        }
        for (const p of pairs) {
          for (const reason of p.reasons || []) lines.push(`${p.label}: ${reason}`);
        }
      }
      const key = JSON.stringify([ai?.state, ai?.score, lines]);
      if (key === aiKey) return;
      aiKey = key;
      aiBox.hidden = !ai;
      if (!ai) {
        aiBadge.replaceChildren();
        aiReasons.replaceChildren();
        return;
      }

      let text = AI_STATE[ai.state] || ai.state;
      if (!AI_NO_SCORE.includes(ai.state) && ai.score != null) text += ` (${ai.score})`;
      const b = badge(`ai-${ai.state}`, { [`ai-${ai.state}`]: text });
      b.title = 'Penilaian AI: apakah ucapan antar klip nyambung (skor 0–100). Keputusan tetap di tanganmu.';
      aiBadge.replaceChildren(b);

      const items = lines.slice(0, 3).map((line) => h('li', {}, line));
      if (lines.length > 3) items.push(h('li', { class: 'muted' }, `+${lines.length - 3} lainnya`));
      aiReasons.replaceChildren(...items);
      aiReasons.hidden = lines.length === 0;
      if (lines.length > 3) aiReasons.title = lines.join('\n');
      else aiReasons.removeAttribute('title');
    }

    // drawPick menampilkan tombol pilihan. Dibangun ulang hanya bila
    // pilihannya berubah, supaya klik tidak hilang karena polling.
    function drawPick(pick) {
      if (pick === pickShown) return;
      pickShown = pick;
      const btn = (to, text, cls, title) => h('button', {
        class: `button small ${cls}`, title,
        onclick: (e) => {
          // Kartu ini langsung pindah tab dan kartu berikutnya naik ke
          // posisinya, jadi klik kedua dari klik ganda (atau klik beruntun)
          // akan memilih kartu itu tanpa disadari. Abaikan.
          if (e.detail > 1 || Date.now() - lastPickAt < PICK_GAP_MS) return;
          setPick([outputId], to);
        },
      }, text);
      const keep = () => btn('keep', 'Simpan', 'pick-keep', 'Pindahkan ke tab Disimpan');
      const drop = () => btn('drop', 'Buang', 'pick-drop', 'Pindahkan ke tab Dibuang');
      const undo = () => btn('none', 'Batal', 'pick-undo', 'Kembalikan ke Belum dipilih');
      if (pick === 'keep') pickBox.replaceChildren(drop(), undo());
      else if (pick === 'drop') pickBox.replaceChildren(keep(), undo());
      else pickBox.replaceChildren(keep(), drop());
    }

    return {
      el,
      // busy: video sedang diputar, sedang layar penuh, atau baru dijeda
      // atau selesai (kurang dari HOLD_MS), mis. pengguna sedang memutuskan
      // Simpan atau Buang.
      busy() {
        const fs = document.fullscreenElement || document.webkitFullscreenElement;
        if (fs && el.contains(fs)) return true;
        const v = video();
        if (!v) return false;
        return (!v.paused && !v.ended) || Boolean(v.webkitDisplayingFullscreen)
          || Date.now() - stoppedAt < HOLD_MS;
      },
      // focused: fokus (tombol, tautan, atau kontrol video) ada di kartu ini.
      focused() {
        return el.contains(document.activeElement);
      },
      // dispose menghentikan unduhan video sebelum kartu dibuang.
      dispose() {
        const v = video();
        if (!v) return;
        v.pause();
        v.removeAttribute('src');
        v.load();
      },
      update(o, waitingTranscript) {
        outputId = o.id;
        label.textContent = o.label;
        subTag.hidden = !o.subtitles;
        status.replaceChildren(badge(o.status, OUTPUT_STATUS));
        info.textContent = waitingTranscript
          ? 'Menunggu transkrip…'
          : [fmtDuration(o.duration_sec), fmtSize(o.size_bytes)].filter(Boolean).join(' · ');
        errorText.hidden = o.status !== 'failed';
        errorText.textContent = o.error || '';
        // AI dan pilihan diperbarui sebelum cek versi: mengubah pilihan
        // tidak mengubah updated_at, jadi video tidak dimuat ulang.
        drawAI(o);
        drawPick(o.pick);

        const v = o.status === 'done' ? o.updated_at : null;
        if (v === version) return;
        version = v;
        if (v) {
          const src = `/api/outputs/${o.id}/file?v=${encodeURIComponent(v)}`;
          // #t=0.1 membuat browser menampilkan frame pertama sebagai sampul.
          media.replaceChildren(h('video', {
            src: `${src}#t=0.1`, controls: true, preload: 'metadata', playsinline: true,
            onpause: markStopped, onended: markStopped,
          }));
          actions.replaceChildren(h('a', { class: 'button small', href: `/api/outputs/${o.id}/file?download=1`, download: o.filename }, 'Unduh'));
        } else {
          media.replaceChildren(h('div', { class: 'placeholder' }, o.status === 'failed' ? '✕' : '…'));
          actions.replaceChildren();
        }
      },
    };
  }

  function makeBucket(seg) {
    const count = h('span', { class: 'muted small' });
    const list = h('ul', { class: 'clips' });
    const bar = h('progress', { max: '1', value: '0', hidden: true });
    const input = h('input', {
      type: 'file', multiple: true, accept: 'video/*', hidden: true,
      onchange: () => {
        sendFiles([...input.files]);
        input.value = '';
      },
    });
    const drop = h('label', {
      class: 'drop',
      ondragover: (e) => { e.preventDefault(); drop.classList.add('over'); },
      ondragleave: () => drop.classList.remove('over'),
      ondrop: (e) => {
        e.preventDefault();
        drop.classList.remove('over');
        sendFiles([...e.dataTransfer.files]);
      },
    }, input, h('span', {}, 'Tarik video ke sini'), h('span', { class: 'muted small' }, 'atau klik untuk memilih'));

    const el = h('div', { class: `card bucket b-${seg.key}` },
      h('div', { class: 'bucket-head' },
        h('h3', {}, seg.name), count),
      h('p', { class: 'muted small' }, seg.hint),
      drop, bar, list);

    async function sendFiles(files) {
      files = files.filter((f) => f.type.startsWith('video/') || /\.(mp4|mov|m4v|webm|mkv|avi|3gp)$/i.test(f.name));
      if (!files.length) {
        toast('Pilih file video.', 'error');
        return;
      }
      if (uploading[seg.key] !== undefined) {
        toast(`Tunggu upload ${seg.name} sebelumnya selesai.`, 'error');
        return;
      }
      uploading[seg.key] = 0;
      bar.hidden = false;
      bar.value = 0;
      drawRenderBar();
      try {
        const diskMsg = await checkDisk(files);
        if (diskMsg) throw new Error(diskMsg);
        const res = await upload(id, seg.key, files, (p) => { bar.value = p; });
        let msg = `${res.clips.length} klip ${seg.name} diupload. Sedang diproses…`;
        if (res.skipped?.length) {
          msg += `\n${res.skipped.length} file dilewati:\n` + res.skipped.map((f) => `• ${f.reason}`).join('\n');
        }
        toast(msg, res.skipped?.length ? 'warn' : 'info');
      } catch (e) {
        toast(e.message, 'error');
      } finally {
        delete uploading[seg.key];
        bar.hidden = true;
        if (!stopped) refresh();
      }
    }

    // Polling memanggil update tiap beberapa detik. Setiap klip hanya
    // dibangun ulang bila datanya berubah, dan elemennya tidak dipindah bila
    // urutannya sama, supaya klik, hover, dan ketikan tidak terputus.
    const items = new Map(); // id klip → { el, key }
    return {
      el,
      update(clips) {
        count.textContent = clips.length ? `${clips.length} klip` : '';
        const seen = new Set();
        clips.forEach((c, i) => {
          seen.add(c.id);
          const key = JSON.stringify([c, c.duplicate_of != null ? clipLabel(c.duplicate_of) : '', data.stt_enabled]);
          let item = items.get(c.id);
          if (!item || item.key !== key) {
            const fresh = { el: clipItem(c), key };
            if (item) item.el.replaceWith(fresh.el);
            items.set(c.id, (item = fresh));
          }
          if (list.children[i] !== item.el) list.insertBefore(item.el, list.children[i] ?? null);
        });
        for (const [cid, item] of items) {
          if (!seen.has(cid)) {
            item.el.remove();
            items.delete(cid);
          }
        }
      },
    };
  }

  function clipItem(c) {
    return h('li', { class: c.duplicate_of != null ? 'clip is-dup' : 'clip' },
      h('span', { class: 'clip-label' }, c.label),
      h('div', { class: 'clip-body' },
        h('span', { class: 'clip-name', title: c.original_name }, c.original_name),
        h('span', { class: 'muted small', title: clipTooltip(c) }, clipSummary(c)),
        c.duplicate_of != null ? h('span', { class: 'dup small' },
          `Mirip ${clipLabel(c.duplicate_of)}`,
          h('button', { class: 'link', onclick: () => notDuplicate(c) }, 'Bukan duplikat')) : null,
        c.status === 'failed' && c.error ? h('span', { class: 'error small clip-error', title: c.error }, c.error) : null),
      badge(c.status, CLIP_STATUS),
      h('button', {
        class: 'icon ghost', title: `Hapus ${c.label}`, 'aria-label': `Hapus ${c.label}`,
        onclick: () => deleteClip(c),
      }, '✕'),
      transcriptView(c));
  }

  // transcriptView menampilkan status transkrip klip, atau editornya bila
  // sudah selesai. Tidak tampil bila STT mati atau klip tanpa audio.
  function transcriptView(c) {
    if (!data.stt_enabled || c.status !== 'ready') return null;
    const row = (...children) => h('div', { class: 'transcript small' }, ...children);
    switch (c.transcript_status) {
      case 'queued':
        return row(h('span', { class: 'muted' }, 'Transkrip: antri…'));
      case 'processing':
        return row(h('span', { class: 'muted' }, 'Transkrip: sedang dibuat…'));
      case 'none':
        if (!c.has_audio) return null;
        return row(h('span', { class: 'muted' }, 'Belum ada transkrip. '),
          h('button', { class: 'link', onclick: () => retryTranscript(c) }, 'Buat transkrip'));
      case 'failed':
        return row(h('span', { class: 'error clip-error', title: c.transcript_error }, `Transkrip gagal: ${c.transcript_error}`),
          h('button', { class: 'link', onclick: () => retryTranscript(c) }, 'Ulangi'));
      case 'done':
        return transcriptEditor(c);
      default:
        return null; // skipped: klip tanpa audio
    }
  }

  function transcriptEditor(c) {
    const segs = c.transcript_segments;
    if (!segs.length) {
      return h('div', { class: 'transcript small' },
        h('span', { class: 'muted' }, 'Tidak ada ucapan terdeteksi, jadi klip ini tanpa subtitle. '),
        h('button', { class: 'link', onclick: () => retryTranscript(c) }, 'Transkrip ulang'));
    }
    const original = segs.map((s) => s.text);
    const sig = JSON.stringify(original);
    const draft = txDrafts.get(c.id);
    const values = draft?.sig === sig ? draft.values : original;

    const saveBtn = h('button', { class: 'button small primary', disabled: true }, 'Simpan');
    const inputs = segs.map((s, i) => h('input', {
      value: values[i], maxlength: '500', 'aria-label': `Baris ${i + 1} transkrip ${c.label}`,
      oninput: changed,
    }));
    function changed() {
      const now = inputs.map((x) => x.value);
      const dirty = now.some((v, i) => v !== original[i]);
      if (dirty) txDrafts.set(c.id, { sig, values: now });
      else txDrafts.delete(c.id);
      saveBtn.disabled = !dirty;
    }
    saveBtn.onclick = () => saveTranscript(c, inputs.map((x) => x.value), saveBtn);
    if (values !== original) changed();

    const meta = [c.transcript_lang, `${segs.length} baris`, c.transcript_edited ? 'diedit' : ''].filter(Boolean).join(', ');
    return h('details', {
      class: 'transcript small',
      open: txOpen.has(c.id),
      ontoggle: (e) => (e.target.open ? txOpen.add(c.id) : txOpen.delete(c.id)),
    },
    h('summary', {}, h('span', {}, `Transkrip (${meta})`), h('span', { class: 'muted preview' }, original.join(' '))),
    h('div', { class: 'segments' }, segs.map((s, i) =>
      h('label', { class: 'segment' }, h('span', { class: 'muted time' }, fmtTime(s.start)), inputs[i]))),
    h('p', { class: 'muted' }, 'Betulkan kata yang salah dengar, mis. nama produk. Kosongkan baris untuk membuangnya dari subtitle.'),
    h('div', { class: 'actions' }, saveBtn,
      h('button', { class: 'button small', onclick: () => retryTranscript(c) }, 'Transkrip ulang')));
  }

  function usedBySubtitled(c) {
    return data.outputs.some((o) => o.subtitles && [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].includes(c.id));
  }

  async function saveTranscript(c, values, btn) {
    btn.disabled = true;
    try {
      await api('PUT', `/api/clips/${c.id}/transcript`, { segments: values.map((text) => ({ text })) });
      txDrafts.delete(c.id);
      toast(usedBySubtitled(c)
        ? `Transkrip ${c.label} disimpan. Video bersubtitle yang memakai klip ini dirender ulang.`
        : `Transkrip ${c.label} disimpan.`);
    } catch (e) {
      toast(e.message, 'error');
      btn.disabled = false;
    }
    refresh();
  }

  async function retryTranscript(c) {
    if (c.transcript_status === 'done') {
      const lost = c.transcript_edited || txDrafts.has(c.id) ? ' Teks yang sudah diedit akan diganti.' : '';
      if (!confirm(`Buat ulang transkrip ${c.label}?${lost}`)) return;
    }
    try {
      await api('POST', `/api/clips/${c.id}/transcript/retry`);
      txDrafts.delete(c.id);
      toast(`Transkrip ${c.label} sedang dibuat ulang.`);
    } catch (e) {
      toast(e.message, 'error');
    }
    refresh();
  }

  function clipLabel(clipId) {
    return data.clips.find((x) => x.id === clipId)?.label ?? 'klip lain';
  }

  async function notDuplicate(c) {
    try {
      await api('POST', `/api/clips/${c.id}/not-duplicate`);
      toast(`${c.label} ditandai bukan duplikat.`);
    } catch (e) {
      toast(e.message, 'error');
    }
    refresh();
  }

  async function deleteClip(c) {
    const used = data.outputs.some((o) => [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].includes(c.id));
    const msg = used
      ? `Hapus klip ${c.label} (${c.original_name})?\nVideo hasil yang memakai klip ini juga ikut terhapus.`
      : `Hapus klip ${c.label} (${c.original_name})?`;
    if (!confirm(msg)) return;
    try {
      await api('DELETE', `/api/clips/${c.id}`);
      refresh();
    } catch (e) {
      toast(e.message, 'error');
    }
  }

  async function startRender() {
    renderBtn.disabled = true;
    try {
      const subs = withSubtitles();
      const res = await api('POST', `/api/projects/${id}/render`, data?.stt_enabled ? { subtitles: subs } : undefined);
      let msg = res.queued > 0
        ? `${res.queued} video masuk antrian render${subs ? ' dengan subtitle' : ''}.`
        : `Semua ${res.total} kombinasi sudah dirender.`;
      if (res.ai_pending > 0) msg += ` ${res.ai_pending} sambungan akan dinilai AI.`;
      toast(msg);
    } catch (e) {
      toast(e.message, 'error');
    }
    refresh();
  }

  async function deleteProject() {
    if (!confirm(`Hapus proyek "${data?.project.name ?? ''}" beserta semua klip dan videonya? Tindakan ini tidak bisa dibatalkan.`)) return;
    try {
      await api('DELETE', `/api/projects/${id}`);
      location.hash = '#/';
    } catch (e) {
      toast(e.message, 'error');
    }
  }
}
