// UI Rangkai: daftar proyek, upload klip per segmen, render kombinasi,
// penilaian AI, pilihan Simpan/Buang, unduh.
// Vanilla JS tanpa build step. Semua teks dari server dimasukkan lewat
// textContent (fungsi h), jadi aman dari HTML injection. Ini penting juga
// untuk alasan AI, karena isinya kutipan transkrip.

import { draftPanel } from './timeline.js';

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
// Output tanpa penilaian (mis. kombinasi lama) paling bawah.
const AI_RANK = { good: 0, unsure: 1, pending: 2, unscored: 3, failed: 4, bad: 5 };
const AI_RANK_NONE = 6;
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

// Panel Saran: urutan lanjutan per klip (ai_slots) dan Top kombinasi (ai_combos).
const TOP_N = 10;
const NILAI = { kuat: 'kuat', cukup: 'cukup', lemah: 'lemah', tak_dinilai: 'tak dinilai' };
const NILAI_CLASS = { kuat: 'nilai-kuat', cukup: 'nilai-cukup', lemah: 'nilai-lemah', tak_dinilai: 'nilai-tak' };
const CHECK_TEXT = 'Periksa sambungan';
const CHECK_TITLE = 'AI urutan menilai kuat, tetapi pemeriksaan pasangan menemukan masalah.';
const FIT_TITLE = 'Rata-rata penilaian AI untuk sambungan antarklip, dari −1 (janggal) sampai +1 (nyambung). Terpisah dari skor.';
// Status output untuk baris Top kombinasi.
const TOP_OUTPUT = { done: 'Sudah dirender', queued: 'Dalam antrian', rendering: 'Sedang dirender', failed: 'Gagal' };
// Grid Video hanya membuat kartu untuk status ini; output queued diringkas
// di satu baris antrian (render berjalan satu per satu).
const SHOWN_OUTPUT = new Set(['rendering', 'done', 'failed']);
// Output yang pernah dirender lalu diantrikan ulang (mis. klipnya dipotong
// lewat Asisten) tetap punya kartu walau statusnya queued, supaya tidak
// "hilang" dari grid sampai mulai dirender. Kartu ini juga tetap dihitung
// di baris antrian (drawQueueLine), karena memang masih menunggu render.
// render_rev output baru mulai dari 0 (DEFAULT kolom) dan naik setiap kali
// diantrikan ulang, jadi > 0 berarti pernah diantrikan ulang.
function isRerender(o) {
  return (o.status === 'queued' || o.status === 'rendering') && Number(o.render_rev) > 0;
}
// Warna titik penanda sambungan di timeline pratinjau.
const CUT_CLASS = { kuat: 'cut-kuat', cukup: 'cut-cukup', lemah: 'cut-lemah', tak_dinilai: 'cut-tak' };
const PV_MAX_H = 360; // tinggi maksimal video pratinjau (px)
const PV_AROUND = 2; // "Putar sambungan": detik sebelum dan sesudah sambungan

// Panel Asisten (lihat assistantPanel). Konstanta ditaruh di sini, bukan di
// dekat fungsinya, karena projectPage sudah berjalan sebelum baris akhir
// modul dievaluasi.
const ASISTEN_TUTUP_KEY = 'rangkai.asisten.tutup';
const ASISTEN_MAX_CHARS = 4000;
const ASISTEN_COUNT_FROM = 3500; // hitungan karakter tampil mulai dari sini
const ASISTEN_SHOW_STEPS = 6; // item aktivitas yang tampil sebelum "Tampilkan semua"
const ASISTEN_WATCHDOG_MS = 45000; // tanpa event apa pun (termasuk ping) → sambung ulang
const ASISTEN_POLL_MS = 2000;
const ASISTEN_RETRY_SSE_MS = 30000; // dari mode polling, coba SSE lagi
const ASISTEN_RESET_WINDOW_MS = 60000;
const ASISTEN_RESET_MAX = 3; // reset sebanyak ini dalam jendela → mode polling
const ASISTEN_REFRESH_DEBOUNCE_MS = 300;
const ASISTEN_BOTTOM_PX = 80; // log dianggap "di bawah" bila sedekat ini
const ASISTEN_EVENTS = ['percakapan', 'pesan', 'run', 'aktivitas', 'narasi', 'usulan', 'jawaban', 'segarkan', 'ping', 'reset'];
const ASISTEN_RUN_ACTIVE = new Set(['berjalan', 'menunggu']);
const ASISTEN_FASE = new Set(['antre', 'berpikir', 'alat', 'menunggu']);
const ASISTEN_CONTOH = [
  'Kenapa kombinasi teratas ada di urutan pertama?',
  'Periksa klip yang awalnya hitam atau akhirnya beku.',
  'Render 3 kombinasi terbaik dengan subtitle.',
];
// Teks hasil kartu usulan per status: [awalan, kelas warna].
const USULAN_HASIL = {
  disetujui: ['Disetujui, menunggu dijalankan…', 'muted'],
  dijalankan: ['Sedang dijalankan…', 'muted'],
  selesai: ['Selesai. ', 'ok'],
  gagal: ['Gagal: ', 'gagal'],
  ditolak: ['Dibatalkan oleh Anda.', 'muted'],
  dibatalkan: ['Tidak dijalankan: ', 'muted'],
  tidak_pasti: ['Belum pasti: ', 'warn'],
};
const USULAN_FINAL = new Set(['selesai', 'gagal', 'ditolak', 'dibatalkan', 'tidak_pasti']);
const num1 = new Intl.NumberFormat('id-ID', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
const numInt = new Intl.NumberFormat('id-ID');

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

async function api(method, path, body, signal) {
  const opt = { method, headers: {}, signal };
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
  if (!res.ok) {
    // status dan kode dibawa supaya pemanggil bisa membedakan 404/409,
    // mis. 409 "usulan_menunggu" di panel Asisten.
    const err = new Error(data.error || `Server membalas ${res.status}.`);
    err.status = res.status;
    err.kode = data.kode || '';
    throw err;
  }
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

// aiBadge menampilkan label AI satu kombinasi, dengan skor bila ada.
// ai null (AI mati) menjadi "Tanpa AI".
function aiBadge(ai) {
  if (!ai) return h('span', { class: 'badge' }, 'Tanpa AI');
  let text = AI_STATE[ai.state] || ai.state;
  if (!AI_NO_SCORE.includes(ai.state) && ai.score != null) text += ` (${ai.score})`;
  if (ai.visual_only) text += ' · Visual';
  const b = badge(`ai-${ai.state}`, { [`ai-${ai.state}`]: text });
  b.title = ai.visual_only
    ? 'Ada klip yang dinilai dari gambar saja. Kecocokan ucapan dan fakta pada klip tersebut belum bisa diperiksa.'
    : 'AI menilai sambungan ucapan dan, bila tersedia, kesinambungan visual (skor 0–100). Keputusan tetap di tanganmu.';
  return b;
}

// fmtFit menampilkan kecocokan kombinasi, mis. "Sambungan +1,0" atau
// "Sambungan −0,5". Tanda selalu tampil; null berarti belum ada sambungan
// yang diurutkan AI.
function fmtFit(v) {
  if (v == null) return 'Sambungan —';
  const s = Math.abs(v).toFixed(1).replace('.', ',');
  return `Sambungan ${v < 0 && s !== '0,0' ? '−' : '+'}${s}`;
}

function checkTag() {
  return h('span', { class: 'tag-check', title: CHECK_TITLE }, CHECK_TEXT);
}

// byDesc membandingkan dua angka yang bisa null untuk urutan turun; null
// selalu terakhir.
function byDesc(a, b) {
  if (a == null || b == null) return (a == null) - (b == null);
  return b - a;
}

// ---------- pemutar pratinjau: fungsi murni ----------
// Tanpa DOM, supaya bisa diuji terpisah dengan node. Waktu dalam detik.
// segs adalah ai_combos[i].segments yang sudah lewat normSegs.

// fmtClock menampilkan waktu pemutar, mis. 0:07.25 (menit, detik,
// seperseratus detik). Dibulatkan ke bawah supaya akhir video tidak tampil
// melebihi durasinya.
function fmtClock(sec) {
  const cs = Number.isFinite(sec) && sec > 0 ? Math.floor(sec * 100 + 1e-6) : 0;
  const m = Math.floor(cs / 6000);
  const s = Math.floor(cs / 100) % 60;
  return `${m}:${String(s).padStart(2, '0')}.${String(cs % 100).padStart(2, '0')}`;
}

function clamp(v, lo, hi) {
  return Math.min(hi, Math.max(lo, v));
}

// normSegs merapikan segmen dari server: durasi tidak negatif, dan start
// dihitung kumulatif bila tidak ada.
function normSegs(segs) {
  let at = 0;
  return (segs || []).map((s) => {
    const duration = Math.max(0, Number(s.duration) || 0);
    const start = Number.isFinite(s.start) ? s.start : at;
    at = start + duration;
    return { ...s, start, duration };
  });
}

// segsTotal: durasi seluruh rangkaian.
function segsTotal(segs) {
  if (!segs.length) return 0;
  const last = segs[segs.length - 1];
  return last.start + last.duration;
}

// timeToFrac dan fracToTime memetakan waktu ↔ posisi di strip timeline (0..1).
function timeToFrac(t, total) {
  return total > 0 ? clamp(t / total, 0, 1) : 0;
}

function fracToTime(f, total) {
  return clamp(Number.isFinite(f) ? f : 0, 0, 1) * Math.max(0, total);
}

// pointerTime: waktu untuk kursor di x pada strip selebar width mulai left.
function pointerTime(x, left, width, total) {
  return width > 0 ? fracToTime((x - left) / width, total) : 0;
}

// segmentAt: indeks segmen yang memuat t; tepat di sambungan ikut segmen
// sesudahnya. -1 bila tidak ada segmen.
function segmentAt(segs, t) {
  if (!segs.length) return -1;
  let i = 0;
  while (i < segs.length - 1 && t >= segs[i + 1].start) i++;
  return i;
}

// cutTimes: waktu setiap sambungan (awal segmen ke-2 dan seterusnya).
function cutTimes(segs) {
  return segs.slice(1).map((s) => s.start);
}

// nearestCut: indeks sambungan terdekat ke t (seri: yang lebih awal), -1
// bila tidak ada sambungan.
function nearestCut(cuts, t) {
  let best = -1;
  for (let i = 0; i < cuts.length; i++) {
    if (best < 0 || Math.abs(cuts[i] - t) < Math.abs(cuts[best] - t)) best = i;
  }
  return best;
}

// Sambungan sejauh ini dari t dianggap "di sini" saat mencari sambungan
// sebelum/berikutnya, supaya tombol tidak berhenti di sambungan yang sama.
const CUT_EPS = 0.05;

function nextCut(cuts, t) {
  return cuts.findIndex((c) => c > t + CUT_EPS);
}

function prevCut(cuts, t) {
  for (let i = cuts.length - 1; i >= 0; i--) {
    if (cuts[i] < t - CUT_EPS) return i;
  }
  return -1;
}

// mapTime memindahkan posisi t ke kombinasi lain dengan jarak yang sama dari
// titik acuan terdekat: awal, sambungan ke-k, atau akhir rangkaian. Jadi
// pengguna yang sedang di sambungan ke-1 langsung berada di sambungan ke-1
// kombinasi berikutnya. Hasil selalu di dalam durasi baru.
function mapTime(oldSegs, newSegs, t) {
  const newTotal = segsTotal(newSegs);
  if (newTotal <= 0) return 0;
  const end = Math.max(0, newTotal - 0.05);
  const from = [0, ...cutTimes(oldSegs), segsTotal(oldSegs)];
  const to = [0, ...cutTimes(newSegs), newTotal];
  let k = 0;
  for (let i = 1; i < from.length; i++) {
    if (Math.abs(from[i] - t) < Math.abs(from[k] - t)) k = i;
  }
  // Jumlah segmen sama untuk semua kombinasi satu proyek; jaga-jaga saja.
  if (k === from.length - 1) k = to.length - 1;
  else k = Math.min(k, to.length - 1);
  return clamp(to[k] + (t - from[k]), 0, end);
}

// frameStep maju/mundur satu frame (dir = 1 / -1) dari t. Hasilnya di
// tengah frame supaya browser pasti menampilkan frame itu.
function frameStep(t, fps, dir) {
  const f = fps > 0 ? fps : 30;
  const frame = Math.max(0, Math.floor(t * f + 1e-6) + dir);
  return (frame + 0.5) / f;
}

// hashStr: FNV-1a 32 bit, untuk parameter cache-buster URL pratinjau.
function hashStr(s) {
  let x = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) {
    x ^= s.charCodeAt(i);
    x = Math.imul(x, 0x01000193) >>> 0;
  }
  return x.toString(36);
}

// ---------- akhir fungsi murni pemutar ----------

// keyboardIn: fokus keyboard ada di dalam el. Fokus karena klik mouse
// (mis. tombol play video atau checkbox) tidak dihitung, supaya urutan
// tidak beku selama fokus tertinggal di sana.
function keyboardIn(el) {
  const a = document.activeElement;
  if (!a || !el.contains(a)) return false;
  try {
    return a.matches(':focus-visible');
  } catch {
    return true; // browser lama tanpa :focus-visible
  }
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
  if (c.visual_error) lines.push(`Cek visual gagal: ${c.visual_error}`);
  return lines.join('\n') || null;
}

// ---------- penanda potongan manual (Asisten) ----------

const num2 = new Intl.NumberFormat('id-ID', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

// hasManualCut: klip punya jendela potong manual (edit_start/edit_end).
// Server lama tanpa field ini menghasilkan undefined, jadi dianggap tidak.
function hasManualCut(c) {
  return c.edit_start != null || c.edit_end != null;
}

// fmtGain menulis "+2 dB" / "−3 dB" (minus U+2212, seperti teks UI lain).
function fmtGain(db) {
  const v = num.format(Math.abs(db));
  return `${db > 0 ? '+' : '−'}${v} dB`;
}

// editFlags membuat lencana redup untuk potongan dan volume manual.
function editFlags(c) {
  const flags = [];
  if (hasManualCut(c)) {
    const start = Number(c.trim_start_sec) || 0;
    const end = start + (Number(c.duration_sec) || 0);
    flags.push(h('span', {
      class: 'vis-flag info',
      title: `Bagian file asli yang dipakai: ${num2.format(start)}–${num2.format(end)} dtk. Kembalikan lewat Asisten ("kembalikan potongan ${c.label}").`,
    }, 'Dipotong manual'));
  }
  const gain = Number(c.edit_gain_db) || 0;
  if (gain !== 0) {
    flags.push(h('span', {
      class: 'vis-flag info',
      title: 'Volume klip diubah lewat Asisten, di atas penyamaan kenyaringan otomatis.',
    }, `Volume ${fmtGain(gain)}`));
  }
  return flags;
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

function route(event) {
  if (cleanup?.canLeave && !cleanup.canLeave()) {
    history.replaceState(null, '', event.oldURL);
    return;
  }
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
  let rendering = false; // request render sedang berjalan
  let renderOk = false; // render diizinkan (hasil drawRenderBar terakhir)
  const selected = new Map();
  let topLimit = TOP_N;
  let topHoldUntil = 0; // urutan Top ditahan sampai waktu ini (setelah klik/ketuk)
  let hoverTop = false; // kursor mouse/pen ada di atas daftar Top
  const openSlots = new Set(); // "asal-kandidat" yang <details>-nya terbuka
  const slotRows = new Map(); // id klip asal → { el, update }
  const topRows = new Map(); // combo key → { el, update }
  let arranging = false; // request "Susun kombinasi" sedang berjalan
  let comboKeys = new Set(); // combo key pada draw terakhir (deteksi set kombinasi berganti)
  let refreshSeq = 0; // nomor request GET proyek terbaru

  const title = h('h2', {}, 'Memuat…');
  const meta = h('p', { class: 'muted' });
  const deleteBtn = h('button', { class: 'danger ghost', onclick: deleteProject }, 'Hapus proyek');
  const pausedBanner = h('div', { class: 'banner warn', role: 'alert', hidden: true });

  const buckets = Object.fromEntries(SEGMENTS.map((s) => [s.key, makeBucket(s)]));

  const renderInfo = h('p', { class: 'render-info' });
  const renderNote = h('p', { class: 'muted small', hidden: true });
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

  const suggestNote = h('p', { class: 'muted small suggest-note', hidden: true });
  const slotList = h('div', { class: 'slot-list' });
  const slotBox = h('div', { class: 'suggest-part', hidden: true },
    h('h3', {}, 'Urutan lanjutan'),
    h('p', { class: 'muted small' }, 'Klip berikutnya diurutkan dari yang paling nyambung menurut AI. Klik untuk melihat alasannya.'),
    slotList);
  // Urutan baris Top ditahan selama kursor atau fokus keyboard ada di
  // daftar, dan sebentar setelah klik/ketuk (lihat drawTop).
  const topList = h('div', {
    class: 'top-list', role: 'group', 'aria-label': 'Top kombinasi',
    onpointerenter: (e) => { hoverTop = e.pointerType !== 'touch'; },
    onpointerleave: () => {
      if (!hoverTop) return;
      hoverTop = false;
      setTimeout(thawTop);
    },
    onpointerdown: () => { topHoldUntil = Date.now() + HOLD_MS; },
    onfocusout: (e) => {
      if (!topList.contains(e.relatedTarget)) setTimeout(thawTop);
    },
  });
  const topHint = h('p', { class: 'muted small' });
  const topMoreBtn = h('button', {
    class: 'more', hidden: true,
    onclick: () => {
      topLimit += TOP_N;
      drawTop();
    },
  }, `Tampilkan ${TOP_N} lagi`);
  const topCount = h('p', { class: 'muted small', hidden: true });
  const renderSelBtn = h('button', {
    class: 'primary', disabled: true,
    onclick: startRender,
  }, 'Render pilihan (0)');
  const allBtn = h('button', { type: 'button', class: 'link', onclick: toggleAll });
  // Sebelum disusun: hanya jumlah kombinasi dan tombol "Susun kombinasi".
  // AI belum menilai apa pun untuk proyek yang belum disusun.
  const arrangeInfo = h('p', {});
  const arrangeHint = h('p', { class: 'muted small' });
  const arrangeBtn = h('button', { class: 'primary', onclick: arrangeCombos }, 'Susun kombinasi');
  const arrangeBox = h('div', { class: 'arrange', hidden: true }, h('div', {}, arrangeInfo, arrangeHint), arrangeBtn);
  const player = makePlayer();
  const drafts = draftPanel(id, { h, api, toast, refresh, closePlayer: player.close, suggest: (text) => asisten.suggest(text), previewSeconds: PV_AROUND });
  const arrangedBox = h('div', { class: 'suggest-body', hidden: true },
    slotBox,
    h('div', { class: 'suggest-part' }, h('h3', {}, 'Pratinjau dan pilih kombinasi'), topHint, topList, topMoreBtn),
    h('div', { class: 'suggest-foot' }, topCount, allBtn, renderSelBtn));
  const suggestPanel = h('section', { class: 'card suggest', hidden: true },
    h('h2', {}, 'Kombinasi klasik'),
    player.el,
    suggestNote,
    arrangeBox,
    arrangedBox);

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
  const outputsEmpty = h('p', { class: 'muted' }, 'Belum ada video. Susun kombinasi, lihat pratinjau, lalu render pilihanmu.');
  const queueLine = h('p', { class: 'queue-line small', hidden: true, role: 'status' });
  const tabEmpty = h('p', { class: 'muted', hidden: true }, 'Belum ada video di tab ini.');
  const moreBtn = h('button', {
    class: 'more', hidden: true,
    onclick: () => {
      limit += PAGE_SIZE;
      drawOutputs();
    },
  });

  // Panel Asisten di kolom kanan (layar lebar) atau di bawah isi proyek
  // (layar sempit). draw() tidak pernah menyentuh panel.
  const asisten = assistantPanel(id, { onRefresh: () => { if (!stopped) refresh(); }, onEnabled: drafts.setAI });
  app.classList.add('with-asisten');
  app.replaceChildren(h('div', { class: 'project-layout' },
    h('div', { class: 'project-main' },
      h('div', { class: 'page-head' },
        h('div', {}, h('a', { href: '#/', class: 'muted small' }, '← Semua proyek'), title, meta),
        deleteBtn),
      pausedBanner,
      h('section', { class: 'buckets' }, SEGMENTS.map((s) => buckets[s.key].el)),
      drafts.el,
      h('section', { class: 'card render-bar' },
        h('div', {}, renderInfo, renderNote),
        h('div', { class: 'render-actions' }, subsLabel)),
      suggestPanel,
      h('section', {},
        h('div', { class: 'outputs-head' }, outputsTitle, progress, h('div', { class: 'zip-links' }, zipLink, zipKeepLink)),
        outputsTools,
        outputsEmpty,
        queueLine,
        tabEmpty,
        outputsGrid,
        moreBtn),
    ),
    asisten.el));

  refresh();
  const dispose = () => {
    stopped = true;
    clearTimeout(timer);
    // Video yang dilepas dari DOM tetap berbunyi bila tidak dijeda.
    player.dispose();
    drafts.dispose();
    asisten.dispose();
    app.classList.remove('with-asisten');
  };
  dispose.canLeave = drafts.canLeave;
  return dispose;

  async function refresh() {
    clearTimeout(timer);
    // Response dari request yang lebih lama (mis. polling yang sudah
    // berjalan sebelum "Susun kombinasi") dibuang supaya tidak menimpa data
    // yang lebih baru; request terbaru yang menggambar dan menjadwalkan.
    const mySeq = ++refreshSeq;
    let fresh;
    try {
      fresh = await api('GET', `/api/projects/${id}`);
    } catch (e) {
      if (stopped || seq !== routeSeq || mySeq !== refreshSeq) return;
      if (!data) {
        asisten.dispose();
        app.classList.remove('with-asisten');
        app.replaceChildren(h('p', { class: 'error', role: 'alert' }, e.message), h('a', { href: '#/' }, '← Kembali'));
        return;
      }
      toast(e.message, 'error');
      schedule(5000);
      return;
    }
    if (stopped || seq !== routeSeq || mySeq !== refreshSeq) return;
    data = fresh;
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
      || data.outputs.some((o) => o.status === 'queued' || o.status === 'rendering')
      || Boolean(data.ai_progress && data.ai_progress.done < data.ai_progress.total);
  }

  // isArranged: kombinasi sudah disusun (atau proyek sudah punya output).
  // Server lama tanpa field arranged dianggap sudah disusun.
  function isArranged() {
    return data?.arranged !== false;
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
    drafts.sync(data);
    drawSuggest();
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
    else if (total === 0) msg = 'Isi minimal dua segmen (mis. Hook dan Body) untuk menyusun kombinasi.';
    else {
      msg = `${formula} = ${total} kombinasi`;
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
        notes.push(`Render dengan subtitle akan menunggu transkrip ${txWaiting.length} klip selesai.`);
      }
    }
    if (ok) {
      const flip = (data.ai_combos || []).filter((c) => selected.has(c.key) && c.output_id && c.output_subtitles !== subs).length;
      if (flip) notes.push(`${flip} video yang sudah ada akan dirender ulang ${subs ? 'dengan' : 'tanpa'} subtitle.`);
    }
    renderInfo.textContent = msg;
    renderNote.textContent = notes.join(' ');
    renderNote.hidden = notes.length === 0;
    renderOk = ok;
    renderSelBtn.textContent = rendering ? 'Mengantrekan…' : `Render pilihan (${selected.size})`;
    renderSelBtn.disabled = !selected.size || !renderOk || rendering;
    renderSelBtn.title = !renderOk ? renderInfo.textContent : !selected.size ? 'Centang kombinasi yang ingin dirender.' : '';
    subsBox.disabled = rendering;
  }

  // ---------- panel Kombinasi ----------

  // drawSuggest menampilkan panel Kombinasi bila sudah ada kombinasi yang
  // bisa dibuat (minimal dua segmen berisi klip), walaupun belum ada output.
  // Sebelum disusun, panel hanya berisi jumlah kombinasi dan tombol Susun.
  function drawSuggest() {
    if (!data) return;
    const combos = data.ai_combos || [];
    const keys = new Set(combos.map((c) => c.key));
    if (comboKeys.size > 0 && keys.size > 0 && ![...comboKeys].some((k) => keys.has(k))) {
      topLimit = TOP_N;
    }
    if (keys.size > 0) comboKeys = keys; // set kosong tidak menghapus pembanding
    const before = selected.size;
    for (const key of selected.keys()) {
      if (!keys.has(key)) selected.delete(key);
    }
    for (const c of combos) {
      if (selected.has(c.key) && selected.get(c.key) !== segSig(c)) selected.delete(c.key);
    }
    if (selected.size < before) toast('Sebagian pilihan berubah atau tidak tersedia. Periksa kembali sebelum render.', 'warn');
    suggestPanel.hidden = !(data.combo_total > 0);
    if (suggestPanel.hidden) {
      player.close();
    } else {
      const arranged = isArranged();
      arrangeBox.hidden = arranged;
      arrangedBox.hidden = !arranged;
      if (arranged) {
        drawSlots();
        drawTop();
      } else {
        drawArrange();
        player.close();
      }
      drawSuggestNote();
      player.sync();
    }
  }

  function segSig(c) {
    return hashStr(JSON.stringify([c.key, (c.segments || []).map((s) => [s.clip_id, s.duration, s.media_revision])]));
  }

  function playSig(c) {
    const gains = (c.segments || []).map((s) => data.clips.find((x) => x.id === s.clip_id)?.edit_gain_db || 0);
    return hashStr(segSig(c) + gains.join());
  }

  function shownCombos() {
    return (data?.ai_combos || []).filter((c) => topRows.has(c.key) && c.segments?.length);
  }

  function setSelected(combos, on) {
    if (rendering) return;
    topHoldUntil = Date.now() + HOLD_MS;
    for (const c of combos) {
      if (on && c.segments?.length) selected.set(c.key, segSig(c));
      else selected.delete(c.key);
    }
    drawTop();
    drawRenderBar();
    player.sync();
  }

  function toggleAll() {
    const shown = shownCombos();
    setSelected(shown, shown.some((c) => !selected.has(c.key)));
  }

  function drawArrange() {
    arrangeInfo.textContent = `${data.combo_total} kombinasi bisa dibuat dari klip ini.`;
    arrangeHint.textContent = data.ai_scoring
      ? 'AI menerima sampel gambar dan transkrip yang tersedia. Klip tanpa transkrip bisa dinilai dari gambar jika model mendukung. Buka pratinjau untuk mengecek analisis sebelum memilih render.'
      : 'Setelah disusun, kombinasi bisa diputar dulu, lalu render yang kamu pilih.';
    const waiting = Object.keys(uploading).length > 0
      || data.clips.some((c) => c.status !== 'ready' && c.status !== 'failed');
    arrangeBtn.disabled = waiting || arranging;
    arrangeBtn.title = waiting ? 'Tunggu semua klip selesai diproses' : '';
  }

  async function arrangeCombos() {
    arranging = true;
    arrangeBtn.disabled = true;
    try {
      const res = await api('POST', `/api/projects/${id}/arrange`);
      if (stopped) return;
      if (res?.ai) toast('AI mulai menyusun kombinasi. Saran muncul bertahap.');
    } catch (e) {
      toast(e.message, 'error');
    }
    arranging = false;
    if (!stopped) refresh();
  }

  // selectedInOrder: combo key yang dicentang, dalam urutan saran.
  function selectedInOrder() {
    return (data?.ai_combos || []).filter((c) => selected.has(c.key)).map((c) => c.key);
  }

  function drawSuggestNote() {
    const parts = [];
    let warn = false;
    if (!isArranged()) {
      suggestNote.hidden = true; // keterangan ada di arrangeHint
      return;
    }
    if (!data.ai_scoring) parts.push('Penilaian AI mati; urutan sesuai daftar klip.');
    else {
      if (data.ai_paused) {
        parts.push(data.ai_paused);
        warn = true;
      }
      const p = data.ai_progress;
      if (p?.visual_clips) parts.push(`Deskripsi visual AI tersedia untuk ${p.visual_clips} klip.`);
      else if (p?.total && p.done === p.total) parts.push('Tidak ada deskripsi visual AI untuk sambungan ini.');
      if (p && p.done < p.total) parts.push(`AI menyusun kombinasi… ${p.done} dari ${p.total} sambungan dinilai.`);
    }
    suggestNote.className = warn ? 'small suggest-note warn' : 'muted small suggest-note';
    suggestNote.textContent = parts.join(' ');
    suggestNote.hidden = parts.length === 0;
  }

  // drawSlots menampilkan urutan lanjutan setiap klip asal (hook dulu, lalu
  // body; urutan dari server). Baris dan item diperbarui di tempat, dikunci
  // id klip, supaya <details> yang terbuka tidak tertutup oleh polling.
  function drawSlots() {
    const slots = data.ai_ranking ? data.ai_slots || [] : [];
    slotBox.hidden = slots.length === 0;
    const seen = new Set();
    slots.forEach((s, i) => {
      seen.add(s.clip_id);
      let row = slotRows.get(s.clip_id);
      if (!row) {
        row = makeSlotRow(s.clip_id);
        slotRows.set(s.clip_id, row);
      }
      row.update(s);
      if (slotList.children[i] !== row.el) slotList.insertBefore(row.el, slotList.children[i] ?? null);
    });
    for (const [cid, row] of slotRows) {
      if (!seen.has(cid)) {
        row.el.remove();
        slotRows.delete(cid);
      }
    }
  }

  function makeSlotRow(from) {
    const head = h('span', { class: 'slot-from' });
    const list = h('div', { class: 'slot-items' });
    const note = h('span', { class: 'muted small slot-note' });
    const el = h('div', { class: 'slot-row' }, head, list, note);
    const items = new Map(); // id klip kandidat → { el, update }
    return {
      el,
      update(s) {
        head.textContent = `${s.label} →`;
        const shown = s.state === 'ranked' ? s.items || [] : [];
        if (s.state === 'pending') note.textContent = 'Menunggu AI…';
        else if (s.state === 'ranked') note.textContent = shown.length ? '' : 'Belum ada klip lanjutan.';
        else note.textContent = s.note || AI_STATE[s.state] || s.state;
        note.hidden = !note.textContent;
        const seen = new Set();
        shown.forEach((it, i) => {
          seen.add(it.clip_id);
          let item = items.get(it.clip_id);
          if (!item) {
            item = makeSlotItem(`${from}-${it.clip_id}`);
            items.set(it.clip_id, item);
          }
          item.update(it);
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

  // makeSlotItem membuat satu kandidat dalam urutan lanjutan. Alasan dan
  // kutipan berasal dari AI (kutipan transkrip), jadi hanya lewat textContent.
  function makeSlotItem(openKey) {
    const name = h('span', {});
    const check = checkTag();
    const weak = h('span', { class: 'muted small' }, 'bukti tidak ditemukan');
    const reason = h('p', {});
    const quote = h('p', { class: 'muted' });
    const el = h('details', {
      class: 'slot-item',
      open: openSlots.has(openKey),
      ontoggle: (e) => (e.target.open ? openSlots.add(openKey) : openSlots.delete(openKey)),
    },
    h('summary', {}, name, check, weak),
    h('div', { class: 'slot-detail small' }, reason, quote));
    let sig = null;
    return {
      el,
      update(it) {
        const key = JSON.stringify(it);
        if (key === sig) return;
        sig = key;
        name.className = NILAI_CLASS[it.nilai] || 'nilai-cukup';
        name.textContent = `${it.label} · ${NILAI[it.nilai] || it.nilai}`;
        check.hidden = !it.konflik;
        weak.hidden = !it.diturunkan;
        // Alasan tak_dinilai ditulis sistem (mis. klip tanpa suara), bukan AI.
        if (!it.alasan) {
          reason.className = 'muted';
          reason.textContent = 'Tanpa alasan.';
        } else {
          reason.className = '';
          reason.textContent = it.nilai === 'tak_dinilai' ? it.alasan : `Menurut AI: ${it.alasan}`;
        }
        quote.hidden = !it.kutipan_a && !it.kutipan_b;
        const evidence = (text, visual) => text ? (visual ? `Visual: ${text}` : `“${text}”`) : '…';
        quote.textContent = `${evidence(it.kutipan_a, it.visual_a)} → ${evidence(it.kutipan_b, it.visual_b)}`;
      },
    };
  }

  // drawTop menampilkan baris Top kombinasi (urutan saran dari server).
  // Baris diperbarui di tempat, dikunci combo key. Selama urutan ditahan,
  // baris yang sudah tampil tidak dipindah dan baris baru ditambahkan di
  // akhir; urutan diterapkan lagi saat kursor/fokus keluar (thawTop) atau
  // pada polling berikutnya.
  function drawTop() {
    const combos = data.ai_combos || [];
    const byKey = new Map(combos.map((c) => [c.key, c]));
    const visible = combos.filter((c, i) => i < topLimit || selected.has(c.key) || player.key() === c.key);
    const frozen = topFrozen();
    const shown = new Set(visible.map((c) => c.key));
    for (const [key, row] of topRows) {
      if (shown.has(key)) continue;
      const c = byKey.get(key);
      if (c && frozen) {
        row.update(c);
        row.el.classList.toggle('is-playing', key === player.key());
        continue;
      }
      row.el.remove();
      topRows.delete(key);
    }
    const order = [];
    for (const c of visible) {
      let row = topRows.get(c.key);
      if (!row) {
        row = makeTopRow(c.key);
        topRows.set(c.key, row);
      }
      row.update(c);
      row.el.classList.toggle('is-playing', c.key === player.key());
      order.push(row.el);
    }
    if (frozen) {
      for (const el of order) {
        if (el.parentNode !== topList) topList.append(el);
      }
    } else {
      order.forEach((el, i) => {
        if (topList.children[i] !== el) topList.insertBefore(el, topList.children[i] ?? null);
      });
    }
    topHint.textContent = 'Putar pratinjau untuk memeriksa sambungan. Centang video yang kamu suka, lalu tekan Render pilihan.';
    const rest = combos.length - visible.length;
    topMoreBtn.hidden = rest <= 0;
    topCount.hidden = topRows.size >= data.combo_total;
    topCount.textContent = `${topRows.size} dari ${data.combo_total} kombinasi ditampilkan.`;
    const ready = shownCombos();
    allBtn.disabled = !ready.length || rendering;
    allBtn.textContent = ready.length && ready.every((c) => selected.has(c.key))
      ? 'Batalkan pilihan' : `Pilih yang tampil (${ready.length})`;
  }

  // topFrozen: urutan Top ditahan selama kursor mouse/pen ada di atasnya,
  // fokus keyboard ada di dalamnya, atau sebentar setelah klik/ketuk.
  function topFrozen() {
    return (hoverTop && topList.matches(':hover')) || keyboardIn(topList) || Date.now() < topHoldUntil;
  }

  function thawTop() {
    if (data && !stopped && !suggestPanel.hidden) drawTop();
  }

  function makeTopRow(key) {
    let current;
    const box = h('input', {
      type: 'checkbox',
      onchange: () => setSelected([current], box.checked),
    });
    const label = h('strong', {});
    const badgeBox = h('span', {});
    const fit = h('span', { class: 'muted small', title: FIT_TITLE });
    const check = checkTag();
    const out = h('span', { class: 'small top-out' });
    // Tombol di dalam <label> tidak ikut mengubah checkbox saat diklik.
    const playBtn = h('button', {
      type: 'button', class: 'button small top-play',
      onclick: (e) => {
        e.preventDefault();
        topHoldUntil = Date.now() + HOLD_MS;
        player.open(key);
      },
    }, 'Pratinjau');
    const draftBtn = h('button', {
      type: 'button', class: 'button small',
      onclick: (e) => {
        e.preventDefault();
        drafts.fromCombo(current);
      },
    }, 'Buat draf');
    const el = h('label', { class: 'top-row' }, box, label, badgeBox, fit, check, out, draftBtn, playBtn);
    let sig = null;
    return {
      el,
      update(c) {
        current = c;
        box.checked = selected.has(key);
        box.disabled = rendering || !c.segments?.length;
        const ai = data.ai_scoring ? c.ai : null;
        const ranking = Boolean(data.ai_ranking);
        const ready = Array.isArray(c.segments) && c.segments.length > 0;
        const next = JSON.stringify([c.label, ai, c.output_status, ranking, ready]);
        if (next === sig) return;
        sig = next;
        label.textContent = c.label;
        box.setAttribute('aria-label', `Pilih ${c.label}`);
        draftBtn.disabled = playBtn.disabled = !ready;
        playBtn.title = ready ? `Putar pratinjau ${c.label} tanpa render` : 'Klip belum selesai diproses.';
        badgeBox.replaceChildren(aiBadge(ai));
        fit.hidden = !ai || (!ranking && ai.creative == null);
        fit.textContent = [ranking && fmtFit(ai?.kecocokan), ai?.creative != null && `Kreatif ${ai.creative}/100`].filter(Boolean).join(' · ');
        fit.title = [ranking && FIT_TITLE, ai?.creative != null && 'Nilai kreatif merangkum daya tarik, komposisi, potensi retensi dan kekuatan pembuka untuk klip Hook.'].filter(Boolean).join(' ');
        check.hidden = !ai?.cek_dulu;
        out.className = c.output_status === 'failed' ? 'small top-out error' : 'muted small top-out';
        out.textContent = TOP_OUTPUT[c.output_status] || '';
      },
    };
  }

  // ---------- pemutar pratinjau ----------

  // makePlayer membangun pemutar pratinjau kombinasi sekali per halaman.
  // Video, timeline, dan state-nya tinggal di closure ini; polling hanya
  // memanggil sync(), yang menyentuh video hanya bila segmen kombinasi yang
  // diputar berubah (mis. klip dinormalisasi ulang). Jadi posisi dan status
  // putar tidak pernah di-reset oleh polling.
  // Pratinjau dirakit server tanpa encode (concat -c copy), sama dengan
  // hasil render kecuali subtitle, yang tampil sebagai track WebVTT.
  function makePlayer() {
    let key = null; // combo key yang sedang dimuat; null = tertutup
    let combo = null; // baris ai_combos terakhir untuk key
    let segs = [];
    let cuts = [];
    let total = 0;
    let srcSig = null; // tanda segmen video yang sedang dimuat
    let blockSig = null;
    let cutSig = null;
    let trackSig = null;
    let reviewSig = null;
    let pending = null; // { t, play }: diterapkan saat metadata video siap
    let stopAt = null; // "Putar sambungan": jeda di waktu ini
    let raf = 0;
    let activeSeg = -2;
    let activeCut = -2;
    let scrub = null; // { id, play } selama strip diseret
    let subsOn = true;

    const video = h('video', {
      class: 'pv-video', playsinline: true, preload: 'auto',
      onclick: () => togglePlay(),
      onloadedmetadata: () => {
        if (pending) {
          video.currentTime = clamp(pending.t, 0, Math.max(0, video.duration - 0.05));
          if (pending.play) video.play().catch(() => {});
          pending = null;
        }
        tick();
      },
      onloadeddata: () => setStatus(''),
      onerror: () => showError(),
      onplay: () => {
        drawPlayBtn();
        startLoop();
      },
      onpause: () => {
        stopAt = null;
        drawPlayBtn();
        stopLoop();
        tick();
      },
      onended: () => {
        drawPlayBtn();
        stopLoop();
        tick();
      },
      onseeked: () => tick(),
      ontimeupdate: () => {
        // Cadangan bila requestAnimationFrame tertahan (tab di latar):
        // "Putar sambungan" tetap berhenti di dekat stopAt.
        if (stopAt != null && video.currentTime >= stopAt) video.pause();
        if (!raf) tick();
      },
    });
    const status = h('p', { class: 'pv-status', role: 'status', hidden: true });
    const marker = h('span', { class: 'pv-marker', hidden: true, 'aria-hidden': true });
    const stage = h('div', { class: 'pv-stage' }, video, marker, status);

    const seq = h('span', { class: 'pv-seq' });
    const closeBtn = h('button', { type: 'button', class: 'button small', onclick: () => close() }, 'Tutup');

    // Timeline: blok segmen selebar durasinya, penanda sambungan, playhead.
    const blocks = h('div', { class: 'pv-blocks' });
    const marks = h('div', { class: 'pv-marks' });
    const playhead = h('div', { class: 'pv-playhead' });
    const timeline = h('div', {
      class: 'pv-timeline',
      onpointerdown: (e) => {
        if (e.button !== 0 || !srcSig) return;
        e.preventDefault();
        el.focus({ preventScroll: true });
        timeline.setPointerCapture(e.pointerId);
        scrub = { id: e.pointerId, play: !video.paused && !video.ended };
        if (scrub.play) video.pause();
        scrubTo(e);
      },
      onpointermove: (e) => {
        if (scrub && e.pointerId === scrub.id) scrubTo(e);
      },
      onpointerup: endScrub,
      onpointercancel: endScrub,
      onlostpointercapture: endScrub,
    }, blocks, marks, playhead);

    const playBtn = h('button', { type: 'button', class: 'button small pv-play', onclick: () => togglePlay() }, 'Putar');
    const prevCutBtn = h('button', { type: 'button', class: 'button small', title: 'Sambungan sebelumnya ([)', onclick: () => jumpCut(-1) }, '⟨ Sambungan sebelumnya');
    const nextCutBtn = h('button', { type: 'button', class: 'button small', title: 'Sambungan berikutnya (])', onclick: () => jumpCut(1) }, 'Sambungan berikutnya ⟩');
    const playCutBtn = h('button', {
      type: 'button', class: 'button small',
      title: `Putar ${PV_AROUND} detik sebelum sampai ${PV_AROUND} detik sesudah sambungan terdekat (S)`,
      onclick: () => playCut(nearestCut(cuts, now())),
    }, 'Putar sambungan');
    const timeEl = h('span', { class: 'pv-time' }, fmtClock(0), ' / ', fmtClock(0));
    const cutInfo = h('p', { class: 'small pv-cutinfo' });
    const trackProduct = h('input', { type: 'checkbox', onchange: () => tick() });
    const trackLabel = h('label', { class: 'check small' }, trackProduct, 'Tandai perkiraan posisi produk saat terlacak');
    const reviewBody = h('div', { class: 'pv-reviews small' });
    const reviews = h('details', { class: 'pv-review', hidden: true },
      h('summary', {}, 'Analisis klip dan saran potong'), trackLabel, reviewBody);

    const subsToggle = h('input', {
      type: 'checkbox', checked: true,
      onchange: () => {
        subsOn = subsToggle.checked;
        for (const t of video.querySelectorAll('track')) t.track.mode = subsOn ? 'showing' : 'hidden';
      },
    });
    const subsBoxEl = h('div', { class: 'pv-subs', hidden: true },
      h('label', { class: 'check' }, subsToggle, 'Subtitle'),
      h('span', { class: 'muted small' }, 'Subtitle pratinjau; tampilan akhir mengikuti gaya render.'));

    const prevComboBtn = h('button', { type: 'button', class: 'button small', onclick: () => stepCombo(-1) }, '‹ Kombinasi sebelumnya');
    const nextComboBtn = h('button', { type: 'button', class: 'button small', onclick: () => stepCombo(1) }, 'Kombinasi berikutnya ›');
    const selBox = h('input', {
      type: 'checkbox',
      onchange: () => {
        if (combo) setSelected([combo], selBox.checked);
      },
    });

    const el = h('div', {
      class: 'pv', tabindex: '0', role: 'group', hidden: true, 'aria-label': 'Pratinjau kombinasi',
      onkeydown: onKey,
    },
    h('div', { class: 'pv-head' }, h('strong', {}, 'Pratinjau'), seq, closeBtn),
    stage,
    timeline,
    h('div', { class: 'pv-controls' }, playBtn, prevCutBtn, nextCutBtn, playCutBtn, timeEl),
    cutInfo,
    subsBoxEl,
    reviews,
    h('div', { class: 'pv-nav' },
      prevComboBtn,
      h('button', { onclick: () => drafts.fromCombo(combo) }, 'Edit sebagai draf'),
      h('label', { class: 'check pv-pick' }, selBox, 'Pilih untuk render'),
      nextComboBtn),
    h('p', { class: 'muted small' }, 'Pratinjau tidak membuat video final. Render dimulai setelah kamu menekan Render pilihan.'));

    return {
      el,
      key: () => key,
      // open memutar kombinasi dari awal dan menggulir pemutar ke layar.
      open(k) {
        const c = (data?.ai_combos || []).find((x) => x.key === k);
        if (!c) return;
        drafts.pause();
        const first = el.hidden;
        el.hidden = false;
        if (first) sizeStage();
        load(c, 0, true);
        drawTop();
        el.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
        el.focus({ preventScroll: true });
      },
      sync,
      close,
      dispose: stopMedia,
    };

    // now: posisi yang sedang ditampilkan (termasuk posisi yang menunggu
    // metadata video).
    function now() {
      return pending ? pending.t : video.currentTime || 0;
    }

    function fps() {
      return data?.project?.fps || 30;
    }

    // sizeStage: tinggi maksimal PV_MAX_H dengan rasio proyek.
    function sizeStage() {
      const p = data?.project;
      if (!p?.width || !p?.height) return;
      stage.style.width = `min(100%, ${Math.round((PV_MAX_H * p.width) / p.height)}px)`;
      video.style.aspectRatio = `${p.width} / ${p.height}`;
    }

    function setStatus(text, error) {
      status.textContent = text;
      status.hidden = !text;
      status.classList.toggle('error', Boolean(error));
    }

    // showError mengambil pesan error server (mis. 404 kombinasi tidak
    // berlaku, 409 klip belum siap), karena elemen video tidak membawa isi
    // response. URL pratinjau tidak diminta ulang: bila rakitan gagal,
    // permintaan kedua akan menjalankan ffmpeg lagi. Endpoint preview.vtt
    // memvalidasi proyek dan kombinasi dengan cara yang sama tanpa merakit
    // video; bila ia lolos, kegagalannya ada di rakitan atau pemutaran.
    async function showError() {
      const src = video.getAttribute('src');
      if (!src) return;
      let msg = 'Pratinjau gagal dimuat atau tidak bisa diputar di browser ini. Coba lagi sebentar.';
      try {
        const res = await fetch(src.replace('/preview?', '/preview.vtt?'), { cache: 'no-store' });
        if (!res.ok) {
          const d = await res.json().catch(() => ({}));
          msg = d.error || `Pratinjau gagal dimuat (${res.status}).`;
        }
      } catch {
        msg = 'Tidak bisa terhubung ke server.';
      }
      if (video.getAttribute('src') === src) setStatus(msg, true);
    }

    function stopMedia() {
      stopLoop();
      pending = null;
      stopAt = null;
      video.pause();
      if (video.hasAttribute('src')) {
        video.removeAttribute('src');
        video.load(); // hentikan unduhan
      }
      srcSig = null;
    }

    function close() {
      if (!key) return;
      stopMedia();
      key = null;
      combo = null;
      el.hidden = true;
      if (!suggestPanel.hidden) drawTop(); // hapus sorotan baris
    }

    // load memuat kombinasi c dan menempatkan playhead di t. Video hanya
    // dimuat ulang bila segmennya berubah.
    function load(c, t, play) {
      key = c.key;
      combo = c;
      segs = normSegs(c.segments);
      cuts = cutTimes(segs);
      total = segsTotal(segs);
      if (!c.segments?.length) {
        stopMedia();
        setStatus('Klip belum selesai diproses.', false);
      } else {
        const sig = playSig(c);
        if (sig !== srcSig) {
          stopLoop();
          stopAt = null;
          srcSig = sig;
          pending = { t, play };
          setStatus('Menyiapkan pratinjau…');
          video.src = `/api/projects/${id}/preview?combo=${encodeURIComponent(c.key)}&v=${sig}`;
        } else {
          seek(t);
          if (play) video.play().catch(() => {});
        }
      }
      drawStatic();
      tick();
    }

    // sync dipanggil setiap draw: memperbarui isi tanpa mengganggu video.
    function sync() {
      if (!key) return;
      const c = (data.ai_combos || []).find((x) => x.key === key);
      if (!c) {
        close();
        toast('Kombinasi yang diputar tidak berlaku lagi karena klipnya berubah.', 'warn');
        return;
      }
      combo = c;
      if (playSig(c) !== srcSig) {
        // Klip dinormalisasi ulang atau baru siap: muat ulang, pertahankan posisi.
        const ns = normSegs(c.segments);
        const playing = (!video.paused && !video.ended) || Boolean(pending?.play);
        load(c, mapTime(segs, ns, now()), playing);
        return;
      }
      drawStatic();
    }

    // drawStatic memperbarui bagian yang hanya berubah bila data berubah.
    function drawStatic() {
      const list = data.ai_combos || [];
      const i = list.findIndex((x) => x.key === key);
      prevComboBtn.disabled = i <= 0;
      nextComboBtn.disabled = i < 0 || i >= list.length - 1;
      selBox.checked = selected.has(key);
      selBox.disabled = rendering || !combo.segments?.length;
      el.setAttribute('aria-label', `Pratinjau kombinasi ${combo.label}`);
      const ready = srcSig != null;
      for (const b of [playBtn, prevCutBtn, nextCutBtn, playCutBtn]) b.disabled = !ready;
      playCutBtn.disabled = !ready || cuts.length === 0;
      drawBlocks();
      drawCuts();
      drawTrack();
      drawReviews();
      activeSeg = -2; // gambar ulang sorotan, label, dan info sambungan
      activeCut = -2;
      tick();
    }

    function drawBlocks() {
      const clips = segs.map((s) => data.clips.find((c) => c.id === s.clip_id));
      const sig = JSON.stringify([segs.map((s) => [s.clip_id, s.label, s.duration]), clips.map((c) => Boolean(c?.has_card))]);
      if (sig === blockSig) return;
      blockSig = sig;
      blocks.replaceChildren(...segs.map((s, i) => {
        const b = h('div', { class: 'pv-block', title: `${s.label} · ${num.format(s.duration)} dtk` },
          h('span', { class: 'pv-block-label' }, s.label, ' ', h('span', { class: 'pv-block-dur' }, `${num.format(s.duration)} dtk`)));
        // Lebar persis sebanding durasi supaya titik sambungan dan playhead
        // (posisi dari timeToFrac) jatuh tepat di batas blok.
        b.style.flex = `0 0 ${(timeToFrac(s.start + s.duration, total) - timeToFrac(s.start, total)) * 100}%`;
        // Frame pertama = kuadran kiri atas kartu visual 2×2.
        if (clips[i]?.has_card) b.style.backgroundImage = `url("/api/clips/${Number(s.clip_id)}/card")`;
        else b.classList.add('plain');
        return b;
      }));
    }

    function drawCuts() {
      const vals = cuts.map((_, i) => combo.cuts?.[i] ?? null);
      const sig = JSON.stringify([cuts, vals]);
      if (sig === cutSig) return;
      cutSig = sig;
      marks.replaceChildren(...cuts.map((t, i) => {
        const v = vals[i];
        const dot = h('span', {
          class: `pv-dot ${CUT_CLASS[v?.nilai] || 'cut-none'}`,
          title: cutTitle(v),
          onpointerdown: (e) => {
            if (e.button !== 0) return;
            e.stopPropagation();
            e.preventDefault();
            el.focus({ preventScroll: true });
            seek(t);
          },
        });
        const m = h('div', { class: 'pv-cut' }, dot);
        m.style.left = `${timeToFrac(t, total) * 100}%`;
        return m;
      }));
    }

    function cutTitle(v) {
      if (!v || !v.nilai) return data.ai_ranking ? 'Sambungan ini belum dinilai AI.' : 'Sambungan';
      if (v.nilai === 'tak_dinilai') return v.alasan || 'Tidak dinilai.';
      return `Menurut AI: ${v.alasan || NILAI[v.nilai] || v.nilai}`;
    }

    // drawTrack memasang subtitle pratinjau (WebVTT dari transkrip yang
    // sudah diedit) bila ada klip dengan transkrip. Track diganti hanya bila
    // transkrip atau segmennya berubah.
    function drawTrack() {
      const clips = segs.map((s) => data.clips.find((c) => c.id === s.clip_id));
      const has = srcSig != null && data.stt_enabled
        && clips.some((c) => c?.transcript_status === 'done' && c.transcript_segments?.length);
      const sig = has
        ? hashStr(JSON.stringify([srcSig, clips.map((c) => (c?.transcript_status === 'done' ? c.transcript_segments : null))]))
        : null;
      subsBoxEl.hidden = !has;
      if (sig === trackSig) return;
      trackSig = sig;
      for (const t of video.querySelectorAll('track')) t.remove();
      if (!sig) return;
      const tr = h('track', {
        kind: 'subtitles', srclang: 'id', label: 'Subtitle (perkiraan)', default: subsOn,
        src: `/api/projects/${id}/preview.vtt?combo=${encodeURIComponent(key)}&v=${sig}`,
      });
      video.append(tr);
      tr.track.mode = subsOn ? 'showing' : 'hidden';
    }

    function drawReviews() {
      const list = segs.map((s) => data.ai_reviews?.[s.clip_id]);
      const sig = JSON.stringify([srcSig, segs.map((s) => s.label), list]);
      if (sig === reviewSig) return;
      reviewSig = sig;
      reviews.hidden = !srcSig || !list.some(Boolean);
      trackLabel.hidden = !list.some((r) => r?.gerak?.lintasan?.some((p) => p.selesai > p.mulai));
      reviewBody.replaceChildren(...list.flatMap((r, i) => r ? [clipReview(segs[i], r)] : []));
    }

    function clipReview(s, r) {
      const row = (...items) => h('div', { class: 'pv-review-row' }, ...items);
      const button = (text, onclick) => h('button', { type: 'button', class: 'button small', onclick }, text);
      const play = (from, to) => playRange(s.start + Math.max(0, from), s.start + Math.min(s.duration, to));
      const around = (text, at) => button(`${text} ${num2.format(at)} dtk`, () => play(at - 0.6, at + 0.8));
      const box = h('section', {}, row(h('strong', {}, s.label), r.visual_saja && 'Visual saja', r.produk));
      const q = r.kreatif;
      if (q) {
        box.append(row(`Hook ${q.hook}/5 · Daya tarik ${q.daya_tarik}/5 · Komposisi ${q.komposisi}/5 · Potensi retensi ${q.retensi}/5`));
        if (q.alasan) box.append(h('div', { class: 'muted' }, q.alasan));
      }
      const m = r.gerak;
      if (m) {
        box.append(row(`Gerak aktif ${m.aktif}% · ${num2.format(m.fps)} fps`,
          m.puncak > 0 && around('Puncak', m.puncak),
          (m.peralihan || []).filter((t) => t !== m.puncak).slice(0, 3).map((t) => around('Peralihan', t))));
      }
      const states = {
        terlihat: 'terlihat di sampel',
        terlacak: 'diperkirakan terlihat dari pelacakan',
        periksa: 'tidak terlihat di sampel, cek lagi',
        belum_pasti: 'belum pasti',
      };
      if (r.sinkronisasi?.length) {
        box.append(h('strong', {}, 'Produk saat kalimat diucapkan'), h('span', { class: 'muted' },
          'Waktu dihitung dari awal klip. Sampel produk terdekat bisa berada di luar rentang kalimat.'));
      } else {
        box.append(h('span', { class: 'muted' }, r.visual_saja
          ? 'Sinkronisasi belum bisa diperiksa tanpa transkrip.'
          : 'Belum ada nama produk yang cocok antara gambar dan transkrip.'));
      }
      for (const a of r.sinkronisasi || []) {
        box.append(row(`“${a.produk}” · ${states[a.status] || states.belum_pasti}`,
          button(`Putar ${num2.format(a.mulai)}–${num2.format(a.selesai)} dtk`, () => play(a.mulai, a.selesai)),
          a.terlihat != null && around('Cek produk', a.terlihat)));
      }
      const cut = r.potongan;
      if (cut) {
        const trims = [cut.buang_awal > 0 && `awal ${num2.format(cut.buang_awal)} dtk`,
          cut.buang_akhir > 0 && `akhir ${num2.format(cut.buang_akhir)} dtk`].filter(Boolean);
        box.append(row(h('strong', {}, `Saran pangkas ${trims.join(' dan ')}`), cut.alasan.join(', ')),
          row(button('Coba potongan', () => play(cut.buang_awal, s.duration - cut.buang_akhir)),
            button('Siapkan pesan ke Asisten', () => asisten.suggest(`Usulkan potong ${s.label} sesuai saran otomatis yang saya lihat di pratinjau. Pangkas ${trims.join(' dan ')}. Jika saran berubah, beri tahu saya dulu.`))));
        box.append(h('span', { class: 'muted' }, 'Mencoba tidak mengubah klip. Jika potongan disetujui di Asisten, hasil render lama yang memakai klip ini akan diproses ulang.'));
      }
      return box;
    }

    function drawMarker(s, t) {
      const at = s && t - s.start;
      const path = trackProduct.checked && s && data.ai_reviews?.[s.clip_id]?.gerak?.lintasan
        ?.find((p) => at >= p.mulai && at <= p.selesai && p.selesai > p.mulai);
      if (!path) {
        if (!marker.hidden) marker.hidden = true;
        return;
      }
      if (marker.hidden) marker.hidden = false;
      const f = (at - path.mulai) / (path.selesai - path.mulai);
      const coord = (i) => `${path.dari[i] + (path.ke[i] - path.dari[i]) * f}%`;
      marker.style.left = coord(0);
      marker.style.top = coord(1);
    }

    // tick memperbarui playhead, waktu, segmen aktif, dan sambungan aktif.
    function tick() {
      if (!key) return;
      const t = now();
      playhead.style.left = `${timeToFrac(t, total) * 100}%`;
      timeEl.textContent = `${fmtClock(t)} / ${fmtClock(total)}`;
      const si = segmentAt(segs, t);
      drawMarker(segs[si], t);
      if (si !== activeSeg) {
        activeSeg = si;
        [...blocks.children].forEach((b, i) => b.classList.toggle('active', i === si));
        seq.replaceChildren(...segs.flatMap((s, i) => [
          i > 0 ? ' → ' : null,
          i === si ? h('strong', {}, s.label) : h('span', {}, s.label),
        ]).filter(Boolean));
      }
      const ci = nearestCut(cuts, t);
      if (ci !== activeCut) {
        activeCut = ci;
        [...marks.children].forEach((m, i) => m.classList.toggle('active', i === ci));
        drawCutInfo(ci);
      }
    }

    function drawCutInfo(ci) {
      if (ci < 0) {
        cutInfo.replaceChildren();
        cutInfo.hidden = true;
        return;
      }
      cutInfo.hidden = false;
      const v = combo.cuts?.[ci] ?? null;
      const parts = [h('span', { class: 'muted' }, `Sambungan ${ci + 1}: ${segs[ci].label} → ${segs[ci + 1].label}`)];
      if (v?.nilai) {
        parts.push(' · ', h('span', { class: NILAI_CLASS[v.nilai] || 'nilai-cukup' }, NILAI[v.nilai] || v.nilai));
        if (v.alasan) parts.push(' · ', v.nilai === 'tak_dinilai' ? v.alasan : `Menurut AI: ${v.alasan}`);
      } else if (data.ai_ranking) {
        parts.push(' · ', h('span', { class: 'muted' }, 'belum dinilai AI'));
      }
      cutInfo.replaceChildren(...parts);
    }

    function drawPlayBtn() {
      playBtn.textContent = !video.paused && !video.ended ? 'Jeda' : 'Putar';
    }

    function loop() {
      raf = 0;
      if (stopAt != null && video.currentTime >= stopAt) video.pause();
      tick();
      if (!video.paused && !video.ended) raf = requestAnimationFrame(loop);
    }

    function startLoop() {
      if (!raf) raf = requestAnimationFrame(loop);
    }

    function stopLoop() {
      cancelAnimationFrame(raf);
      raf = 0;
    }

    function seek(t) {
      if (!srcSig) return;
      stopAt = null;
      const max = Number.isFinite(video.duration) ? Math.min(video.duration, total || video.duration) : total;
      const v = clamp(t, 0, Math.max(0, max - 0.01));
      if (pending) pending.t = v;
      else if (video.readyState > 0) video.currentTime = v;
      tick();
    }

    function togglePlay() {
      if (!srcSig) return;
      if (pending) {
        pending.play = !pending.play;
        return;
      }
      if (video.paused || video.ended) {
        if (video.ended || now() >= total - 0.05) video.currentTime = 0;
        video.play().catch(() => {});
      } else {
        video.pause();
      }
    }

    function jumpCut(dir) {
      const i = dir < 0 ? prevCut(cuts, now()) : nextCut(cuts, now());
      if (i >= 0) seek(cuts[i]);
    }

    // playCut memutar PV_AROUND detik sebelum sampai sesudah sambungan i,
    // lalu berhenti: cara tercepat menilai nyambung atau tidak.
    function playCut(i) {
      if (i < 0 || !srcSig) return;
      playRange(cuts[i] - PV_AROUND, cuts[i] + PV_AROUND);
    }

    function playRange(start, end) {
      if (!srcSig || start >= end) return;
      seek(start);
      stopAt = Math.min(total, end);
      if (pending) pending.play = true;
      else video.play().catch(() => {});
    }

    function scrubTo(e) {
      const r = blocks.getBoundingClientRect();
      seek(pointerTime(e.clientX, r.left, r.width, total));
    }

    function endScrub(e) {
      if (!scrub || e.pointerId !== scrub.id) return;
      const play = scrub.play;
      scrub = null;
      if (timeline.hasPointerCapture?.(e.pointerId)) timeline.releasePointerCapture(e.pointerId);
      if (play) video.play().catch(() => {});
    }

    // stepCombo pindah ke kombinasi sebelum/berikutnya (urutan Top) dengan
    // posisi relatif yang sama, mis. sambungan ke-1 ke sambungan ke-1.
    function stepCombo(dir) {
      const list = data.ai_combos || [];
      const i = list.findIndex((x) => x.key === key);
      const next = list[i + dir];
      if (i < 0 || !next) return;
      const playing = (!video.paused && !video.ended) || Boolean(pending?.play);
      const t = mapTime(segs, normSegs(next.segments), now());
      load(next, t, playing);
      // Baris yang diputar harus terlihat di daftar Top.
      const ni = i + dir;
      if (ni >= topLimit) topLimit = Math.ceil((ni + 1) / TOP_N) * TOP_N;
      drawTop();
    }

    // Keyboard hanya saat fokus di dalam pemutar (handler di container).
    function onKey(e) {
      if (e.ctrlKey || e.metaKey || e.altKey || !key) return;
      const control = e.target !== el && /^(BUTTON|INPUT|SELECT|TEXTAREA|A|SUMMARY)$/.test(e.target.tagName);
      switch (e.key) {
        case ' ':
        case 'Spacebar':
          if (control) return; // spasi pada tombol/checkbox tetap menekan tombol itu
          togglePlay();
          break;
        case 'ArrowLeft':
        case 'ArrowRight': {
          const dir = e.key === 'ArrowLeft' ? -1 : 1;
          if (e.shiftKey) seek(now() + dir);
          else {
            if (!video.paused) video.pause();
            seek(frameStep(now(), fps(), dir));
          }
          break;
        }
        case '[':
          jumpCut(-1);
          break;
        case ']':
          jumpCut(1);
          break;
        case 's':
        case 'S':
          playCut(nearestCut(cuts, now()));
          break;
        default:
          return;
      }
      e.preventDefault();
    }
  }

  function withSubtitles() {
    return Boolean(data?.stt_enabled && subsBox.checked);
  }

  function drawOutputs() {
    const all = data.outputs;
    const now = Date.now();
    for (const o of all) {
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
    // Kartu hanya untuk output yang sedang/sudah dirender; yang masih antri
    // diringkas di queueLine. Progres judul tetap menghitung semuanya.
    const outputs = shownOutputs();
    const done = all.filter((o) => o.status === 'done').length;
    outputsTitle.textContent = all.length ? `Hasil (${done}/${all.length} selesai)` : 'Hasil';
    progress.hidden = all.length === 0 || done === all.length;
    progress.value = all.length ? done / all.length : 0;
    outputsEmpty.hidden = all.length > 0;
    outputsEmpty.textContent = 'Belum ada video. Ekspor draf yang sudah ditinjau atau render pilihan dari kombinasi klasik.';
    outputsTools.hidden = outputs.length === 0;
    drawQueueLine();

    drawZipLinks();

    // Hitungan tab dari semua output yang tampil (bukan yang masih antri),
    // bukan hanya halaman yang tampil.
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
      // Sama dengan urutan saran di server: label → kecocokan → skor → id.
      const rank = (o) => AI_RANK[o.ai?.state] ?? AI_RANK_NONE;
      list.sort((a, b) => rank(a) - rank(b)
        || byDesc(a.ai?.kecocokan, b.ai?.kecocokan)
        || byDesc(a.ai?.score, b.ai?.score)
        || byDesc(a.ai?.creative, b.ai?.creative)
        || a.id - b.id);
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

  function shownOutputs() {
    return data.outputs.filter((o) => SHOWN_OUTPUT.has(o.status) || isRerender(o));
  }

  // drawQueueLine meringkas output yang masih antri dalam satu baris.
  // queued_count/queued_next dari server; dihitung sendiri bila tidak ada.
  function drawQueueLine() {
    const queued = data.outputs.filter((o) => o.status === 'queued');
    const n = Number.isFinite(data.queued_count) ? data.queued_count : queued.length;
    queueLine.hidden = !(n > 0);
    if (!(n > 0)) return;
    let text = `Antrian render: ${n} video menunggu`;
    if (data.queued_next) text += ` (berikutnya: ${data.queued_next})`;
    text += '.';
    if (queued.some(waitingTranscript)) text += ' Sebagian menunggu transkrip selesai.';
    queueLine.textContent = text;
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

  // keyboardInGrid: fokus keyboard ada di dalam grid. Kartu yang memegang
  // fokus karena klik mouse tetap tidak dipindah (lihat drawOutputs).
  function keyboardInGrid() {
    return keyboardIn(outputsGrid);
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
      for (const o of shownOutputs()) {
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
  // dari semua output yang punya kartu (bukan yang masih antri), bukan hanya
  // halaman yang tampil.
  function goodUnpicked() {
    return shownOutputs().filter((o) => o.pick === 'none' && o.ai?.state === 'good');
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
    const staleTag = h('span', {
      class: 'tag-stale', hidden: true,
      title: 'Kombinasi ini tidak berlaku lagi karena klipnya berubah. Render berikutnya menghapusnya, kecuali yang ditandai Simpan.',
    }, 'Kombinasi lama');
    const rerenderTag = h('span', {
      class: 'vis-flag info', hidden: true,
      // render_rev naik bukan hanya karena klip diedit: juga saat output gagal
      // dirender ulang, subtitle diubah, atau transkrip berubah.
      title: 'Video ini diantrikan untuk dirender ulang (klip, transkrip, atau subtitle berubah, atau render sebelumnya gagal). Pilihan Simpan/Buang tetap berlaku.',
    }, 'Dirender ulang');
    const status = h('span', {});
    const info = h('span', { class: 'muted small' });
    const media = h('div', { class: 'media' });
    const aiLine = h('div', { class: 'ai-line' });
    const aiReasons = h('ul', { class: 'ai-reasons small' });
    const aiBox = h('div', { class: 'ai-box', hidden: true }, aiLine, aiReasons);
    const pickBox = h('div', { class: 'pick-actions' });
    const actions = h('div', { class: 'actions' });
    const errorText = h('p', { class: 'error small', hidden: true });
    const el = h('div', { class: 'card output-card' },
      h('div', { class: 'output-head' }, h('span', {}, label, ' ', subTag, ' ', staleTag, ' ', rerenderTag), status), media, info, aiBox, errorText,
      h('div', { class: 'output-foot' }, pickBox, actions));
    let version = null;
    let aiKey = null;
    let pickShown = null;
    let outputId = null;
    let stoppedAt = 0; // waktu video terakhir dijeda atau selesai

    const video = () => media.querySelector('video');
    const markStopped = () => { stoppedAt = Date.now(); };

    // drawAI menampilkan label AI, kecocokan, dan alasannya. Dibangun ulang
    // hanya bila isinya berubah. Output kombinasi lama tidak dinilai (ai
    // null dari server), tetapi tetap diberi keterangan bila AI aktif.
    function drawAI(o) {
      const stale = Boolean(o.stale);
      const ai = data.ai_scoring && !stale ? o.ai : null;
      const ranking = Boolean(data.ai_ranking);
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
      const staleNote = stale && Boolean(data.ai_scoring);
      const key = JSON.stringify([ai?.state, ai?.score, ai?.creative, ai?.visual_only, lines, ai?.kecocokan, ai?.cek_dulu, stale, ranking, staleNote]);
      if (key === aiKey) return;
      aiKey = key;
      aiBox.hidden = !ai && !staleNote;
      if (staleNote) {
        aiLine.replaceChildren(h('span', { class: 'muted small' }, 'Tidak dinilai (kombinasi lama)'));
        aiReasons.replaceChildren();
        aiReasons.hidden = true;
        return;
      }
      if (!ai) {
        aiLine.replaceChildren();
        aiReasons.replaceChildren();
        return;
      }

      // replaceChildren mengubah null menjadi teks "null"; buang dulu.
      aiLine.replaceChildren(...[
        aiBadge(ai),
        ai.creative != null ? h('span', { class: 'muted small' }, `Kreatif ${ai.creative}/100`) : null,
        ranking ? h('span', { class: 'muted small', title: FIT_TITLE }, fmtFit(ai.kecocokan)) : null,
        ai.cek_dulu ? checkTag() : null,
      ].filter(Boolean));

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
        staleTag.hidden = !o.stale;
        const rerender = isRerender(o);
        rerenderTag.hidden = !rerender;
        status.replaceChildren(badge(o.status, OUTPUT_STATUS));
        // Kartu render ulang belum punya video baru: tanpa pemutar, hanya teks.
        if (waitingTranscript) info.textContent = 'Menunggu transkrip…';
        else if (rerender && o.status === 'queued') info.textContent = 'Menunggu giliran render ulang…';
        else if (rerender) info.textContent = 'Sedang dirender ulang…';
        else info.textContent = [fmtDuration(o.duration_sec), fmtSize(o.size_bytes)].filter(Boolean).join(' · ');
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
      type: 'file', multiple: true, accept: 'video/*', class: 'sr-only',
      'aria-label': `Pilih video untuk ${seg.name}`,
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
      if (data) {
        drawRenderBar();
        drawSuggest(); // tombol Susun menunggu upload selesai
      }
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
    const cls = ['clip'];
    if (c.duplicate_of != null) cls.push('is-dup');
    if (c.has_card) cls.push('has-card');
    // Kartu visual: 4 frame klip. Klik membukanya di tab baru.
    const card = c.has_card
      ? h('a', { class: 'clip-card-link', href: `/api/clips/${c.id}/card`, target: '_blank', rel: 'noopener' },
          h('img', { class: 'clip-card', loading: 'lazy', alt: `Kartu visual ${c.label}`, src: `/api/clips/${c.id}/card` }))
      : null;
    // Bendera visual hanya peringatan; tidak memengaruhi penilaian AI.
    const flags = [
      c.black_start ? h('span', { class: 'vis-flag', title: '1 detik pertama klip gelap.' }, 'Awal hitam') : null,
      c.frozen_end ? h('span', { class: 'vis-flag', title: 'Gambar diam di akhir klip.' }, 'Akhir beku') : null,
      ...editFlags(c),
    ].filter(Boolean);
    const manualCut = hasManualCut(c);
    return h('li', { class: cls.join(' ') },
      h('span', { class: 'clip-label' }, c.label),
      card,
      h('div', { class: 'clip-body' },
        h('span', { class: 'clip-name', title: c.original_name }, c.original_name),
        h('span', { class: 'muted small', title: clipTooltip(c) }, clipSummary(c)),
        flags.length ? h('span', { class: 'vis-flags' }, flags) : null,
        c.duplicate_of != null ? h('span', { class: 'dup small' },
          `Mirip ${clipLabel(c.duplicate_of)}`,
          h('button', { class: 'link', onclick: () => notDuplicate(c) }, 'Bukan duplikat')) : null,
        c.status === 'failed' && c.error ? h('span', { class: 'error small clip-error', title: c.error }, c.error) : null,
        c.status === 'failed' && manualCut
          ? h('span', { class: 'muted small' }, 'Minta Asisten mengembalikan potongan klip ini.') : null),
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
    if (!data || !isArranged() || !renderOk || rendering || stopped) return;
    const keys = selectedInOrder();
    if (!keys.length || keys.length !== selected.size) return;
    rendering = true;
    try {
      drawRenderBar();
      drawTop();
      player.sync();
      const body = { combo_keys: keys };
      if (data.stt_enabled) body.subtitles = withSubtitles();
      const res = await api('POST', `/api/projects/${id}/render`, body);
      let msg = `${res.queued} dari ${res.total} video masuk antrian.`;
      if (res.removed > 0) msg += ` ${res.removed} video lama dihapus karena kombinasinya tidak berlaku lagi.`;
      if (res.kept_stale > 0) msg += ` ${res.kept_stale} video lama yang disimpan tetap ada.`;
      if (res.ai_pending > 0) msg += ` AI masih menilai ${res.ai_pending} sambungan untuk pilihan ini.`;
      toast(msg);
      for (const k of keys) selected.delete(k);
    } catch (e) {
      toast(e.message, 'error');
    } finally {
      rendering = false;
      if (!stopped && data) {
        drawRenderBar();
        drawTop();
        player.sync();
        refresh();
      }
    }
  }

  async function deleteProject() {
    if (!confirm(`Hapus proyek "${data?.project.name ?? ''}" beserta semua klip dan videonya? Tindakan ini tidak bisa dibatalkan.`)) return;
    try {
      await api('DELETE', `/api/projects/${id}`);
      dispose.canLeave = null;
      location.hash = '#/';
    } catch (e) {
      toast(e.message, 'error');
    }
  }
}

// ---------- panel Asisten ----------

// assistantPanel membangun panel Asisten untuk satu proyek: riwayat
// percakapan, aktivitas langsung lewat SSE (cadangan: polling
// state?after=), kartu usulan Jalankan/Batal, dan input pesan.
// Semua teks dari server dan model masuk lewat textContent (fungsi h);
// tidak ada markdown atau HTML.
// Bila server belum punya rute asisten (404) atau jawabannya tidak dikenali,
// panel disembunyikan dan halaman proyek tampil seperti sebelumnya.
// Mengembalikan { el, dispose }.
function assistantPanel(projectId, { onRefresh, onEnabled }) {
  const base = `/api/projects/${projectId}/agent`;
  let stopped = false;
  let st = null; // State terakhir dari server, diperbarui oleh event
  let lastSeq = 0;
  let fase = ''; // fase giliran aktif dari state atau event run: berpikir|alat|menunggu|antre
  let loading = false; // state penuh sedang dimuat; event ditampung dulu
  let loadP = null; // janji loadState yang sedang berjalan (panggilan serentak digabung)
  let loadAgain = false; // ada panggilan loadState baru selama memuat → muat sekali lagi
  let buffered = [];
  let es = null;
  let mode = 'sse'; // 'sse' | 'poll'
  let gagalBeruntun = 0;
  let resets = []; // waktu event reset terakhir (batas 3 per menit)
  let sending = false;
  let stoppingRun = 0; // id giliran yang sedang dihentikan
  let closed = readClosed();
  let watchdog = null;
  let reconnectTimer = null;
  let pollTimer = null;
  let retrySseTimer = null;
  let refreshTimer = null;
  let drawTimer = null;
  let pendingAnnounce = []; // pengumuman pembaca layar untuk gambar berikutnya
  const answering = new Set(); // id usulan yang jawabannya sedang dikirim
  const openSteps = new Set(); // "idGiliran:step_id" yang <details>-nya terbuka
  const showAll = new Set(); // id giliran yang menampilkan semua aktivitas
  const turnEls = new Map(); // id giliran → { el, sig, parts } (lihat reconcile)

  const statusEl = h('span', { class: 'asisten-status muted small', role: 'status' }, 'Memuat…');
  const newBtn = h('button', { type: 'button', class: 'ghost small', hidden: true, onclick: newConversation }, 'Percakapan baru');
  const closeBtn = h('button', { type: 'button', class: 'icon asisten-toggle', onclick: () => setClosed(!closed) });
  const head = h('header', { class: 'asisten-head' }, h('h3', {}, 'Asisten'), statusEl, newBtn, closeBtn);
  const stripDot = h('span', { class: 'dot s-berjalan', hidden: true, 'aria-hidden': 'true' });
  const strip = h('button', {
    type: 'button', class: 'asisten-strip', 'aria-label': 'Buka panel Asisten', title: 'Buka panel Asisten',
    onclick: () => setClosed(false),
  }, h('span', { class: 'asisten-strip-text' }, 'Asisten'), stripDot);

  const textarea = h('textarea', {
    rows: '2', maxlength: String(ASISTEN_MAX_CHARS),
    placeholder: 'Tanya atau minta sesuatu tentang proyek ini…', 'aria-label': 'Pesan untuk Asisten',
    oninput: () => { autosize(); drawInput(); },
    onkeydown: onKey,
  });
  const contohBox = h('div', { class: 'asisten-contoh' }, ASISTEN_CONTOH.map((q) => h('button', {
    type: 'button', class: 'link small',
    onclick: () => {
      // Hanya mengisi; pengguna yang menekan Kirim.
      textarea.value = q;
      autosize();
      drawInput();
      textarea.focus();
    },
  }, q)));
  const emptyBox = h('div', { class: 'asisten-kosong', hidden: true },
    h('p', { class: 'muted small' }, 'Asisten membaca data proyek ini. Untuk mengecek gambar, coba “Lihat H1 pada detik 2,5”. Maksimal dua gambar per pesan. Perubahan hanya dijalankan setelah Anda menekan Jalankan.'),
    contohBox);
  const olderNote = h('p', { class: 'muted small', hidden: true }, 'Riwayat lama tidak ditampilkan.');
  const turnsBox = h('div', { class: 'asisten-turns' });
  // Log baru tampil setelah state pertama dimuat (drawAll), supaya tidak ada
  // kotak kosong saat memuat atau saat gagal memuat.
  const log = h('div', {
    class: 'asisten-log', role: 'log', 'aria-live': 'polite', 'aria-label': 'Percakapan dengan Asisten', hidden: true,
  }, olderNote, emptyBox, turnsBox);
  // Pengumuman singkat untuk pembaca layar (mis. "Usulan baru: …"). Di luar
  // log dan di luar body, jadi tetap terbaca walau panel ditutup.
  const announcer = h('div', { class: 'sr-only', 'aria-live': 'polite' });
  const unstableNote = h('p', { class: 'muted small', hidden: true }, 'Sambungan langsung tidak stabil; memakai pembaruan berkala.');
  const offNote = h('p', { class: 'asisten-mati muted small', hidden: true });
  const loadError = h('div', { class: 'asisten-galat', hidden: true });
  const countEl = h('span', { class: 'muted small', hidden: true });
  const hintEl = h('span', { class: 'muted small asisten-hint', hidden: true },
    'Jawab usulan di atas dulu, atau kirim pesan baru untuk membatalkannya.');
  const stopBtn = h('button', { type: 'button', class: 'danger', hidden: true, onclick: stopRun }, 'Hentikan');
  const sendBtn = h('button', { type: 'submit', class: 'primary', disabled: true }, 'Kirim');
  const form = h('form', {
    class: 'asisten-input', hidden: true,
    onsubmit: (e) => {
      e.preventDefault();
      send();
    },
  }, textarea, h('div', { class: 'asisten-aksi' }, countEl, hintEl, stopBtn, sendBtn));
  const body = h('div', { class: 'asisten-body' }, log, unstableNote, offNote, loadError, form);
  const el = h('aside', { class: 'asisten card', 'aria-label': 'Asisten AI' }, head, strip, body, announcer);

  applyClosed();
  // Kelas tata letak dipasang di induk; induknya baru ada setelah
  // projectPage memasang el.
  queueMicrotask(applyClosed);
  resync();

  return { el, dispose, suggest };

  function suggest(text) {
    if (!st?.enabled || el.hidden) return toast('Asisten belum tersedia.', 'warn');
    setClosed(false);
    if (textarea.value.trim()) {
      toast('Selesaikan draf pesan di Asisten dulu.', 'warn');
    } else {
      textarea.value = text;
      autosize();
      drawInput();
    }
    textarea.focus();
  }

  function dispose() {
    stopped = true;
    closeES();
    for (const t of [watchdog, reconnectTimer, pollTimer, retrySseTimer, refreshTimer, drawTimer]) clearTimeout(t);
  }

  // ---- buka/tutup ----

  function readClosed() {
    try { return localStorage.getItem(ASISTEN_TUTUP_KEY) === '1'; } catch { return false; }
  }

  function setClosed(v) {
    closed = v;
    try { localStorage.setItem(ASISTEN_TUTUP_KEY, v ? '1' : '0'); } catch { /* mode privat */ }
    applyClosed();
    if (!closed) {
      drawAll();
      log.scrollTop = log.scrollHeight;
    }
  }

  function applyClosed() {
    el.classList.toggle('tutup', closed);
    body.hidden = closed;
    el.parentElement?.classList.toggle('asisten-tutup', closed);
    closeBtn.textContent = closed ? 'Buka' : '–';
    closeBtn.setAttribute('aria-label', closed ? 'Buka panel Asisten' : 'Tutup panel Asisten');
    closeBtn.title = closed ? 'Buka panel' : 'Tutup panel';
    closeBtn.setAttribute('aria-expanded', String(!closed));
  }

  // hidePanel dipakai bila server tidak punya fitur asisten (404): halaman
  // proyek kembali ke tata letak satu kolom.
  function hidePanel() {
    onEnabled(false);
    closeES();
    stopPolling();
    if (stopped) return;
    el.hidden = true;
    app.classList.remove('with-asisten');
    el.parentElement?.classList.add('asisten-none');
  }

  // ---- muat state ----

  // loadState memuat state penuh. Hasil: true (berhasil), false (galat,
  // state lama tetap dipakai), null (panel disembunyikan atau dilepas).
  // Panggilan yang datang selagi memuat (mis. event percakapan dan tombol
  // Percakapan baru bersamaan) tidak membuat request paralel: semuanya
  // menunggu janji yang sama, lalu state dimuat sekali lagi supaya snapshot
  // terakhir yang dipakai. Selama itu event tetap ditampung.
  function loadState() {
    if (loadP) {
      loadAgain = true;
      return loadP;
    }
    loadP = (async () => {
      try {
        let r;
        do {
          loadAgain = false;
          r = await loadOnce();
        } while (loadAgain && r !== null && !stopped);
        return r;
      } finally {
        loadP = null;
      }
    })();
    return loadP;
  }

  async function loadOnce() {
    loading = true;
    let fresh;
    try {
      fresh = await api('GET', `${base}/state`);
    } catch (e) {
      if (stopped) return null;
      // 404/405: server versi lama tanpa rute asisten.
      if (e.status === 404 || e.status === 405) {
        loading = false;
        buffered = [];
        hidePanel();
        return null;
      }
      // Ada panggilan baru: langsung dicoba lagi, event tetap ditampung.
      if (loadAgain) return false;
      loading = false;
      drainBuffered();
      if (!st) showLoadError(e.message);
      else toast(e.message, 'error');
      return false;
    }
    if (stopped) return null;
    if (!fresh || typeof fresh.enabled !== 'boolean') {
      loading = false;
      buffered = [];
      hidePanel();
      return null;
    }
    const sebelum = st && st.conversation_id === fresh.conversation_id
      ? new Map(st.giliran.flatMap((t) => t.usulan.map((u) => [u.id, u.status]))) : null;
    st = normalizeState(fresh);
    onEnabled(st.enabled);
    if (sebelum) {
      for (const t of st.giliran) for (const u of t.usulan) announceEffect(u, sebelum.get(u.id));
    }
    lastSeq = Number(st.last_seq) || 0;
    // Event run akhir bisa tertelan oleh snapshot; jangan biarkan id lama
    // menahan tombol Hentikan untuk giliran berikutnya.
    if (!st.aktif || st.aktif.id !== stoppingRun) stoppingRun = 0;
    fase = faseOf(st.fase);
    loadError.hidden = true;
    if (loadAgain) return true;
    loading = false;
    drainBuffered();
    drawAll();
    return true;
  }

  // drainBuffered menerapkan event yang datang selama memuat; yang seq-nya
  // sudah termasuk state dibuang oleh take.
  function drainBuffered() {
    const pend = buffered;
    buffered = [];
    for (const ev of pend) take(ev);
  }

  function normalizeState(s) {
    s.giliran = Array.isArray(s.giliran) ? s.giliran.filter((t) => t && t.run) : [];
    for (const t of s.giliran) {
      t.langkah = Array.isArray(t.langkah) ? t.langkah : [];
      t.usulan = Array.isArray(t.usulan) ? t.usulan : [];
    }
    s.giliran.sort((a, b) => a.run.id - b.run.id);
    if (s.aktif) {
      const t = s.giliran.find((x) => x.run.id === s.aktif.id);
      if (t) s.aktif = t.run;
    }
    return s;
  }

  function faseOf(v) {
    const menunggu = st?.aktif?.status === 'menunggu';
    return ASISTEN_FASE.has(v) && (v === 'menunggu') === menunggu ? v : inferFase();
  }

  function inferFase() {
    const a = st?.aktif;
    if (!a) return '';
    if (a.status === 'menunggu') return 'menunggu';
    const last = lastTool(turnOf(a.id));
    return last && last.status === 'berjalan' ? 'alat' : 'berpikir';
  }

  function showLoadError(msg) {
    statusEl.textContent = 'Gagal memuat';
    loadError.replaceChildren(
      h('p', { class: 'error small' }, msg),
      h('button', { type: 'button', class: 'small', onclick: () => resync() }, 'Coba lagi'));
    loadError.hidden = false;
  }

  // resync memuat ulang state penuh lalu membuka stream lagi (atau
  // melanjutkan polling).
  async function resync({ poll = false } = {}) {
    clearTimeout(reconnectTimer);
    const ok = await loadState();
    if (stopped || ok === null) return;
    if (ok === false) {
      if (st) {
        // Mode polling memakai pollTimer: reconnectTimer dibatalkan oleh
        // connect() dari retrySse, dan polling akan berhenti total bila
        // percobaan SSE itu juga gagal.
        if (poll) {
          clearTimeout(pollTimer);
          pollTimer = setTimeout(() => resync({ poll: true }), 5000);
        } else {
          reconnectTimer = setTimeout(() => resync({ poll }), 5000);
        }
      }
      return;
    }
    if (!st.enabled) {
      // AI mati: riwayat saja, tanpa SSE.
      closeES();
      stopPolling();
      return;
    }
    if (poll) startPolling();
    else connect();
  }

  // ---- SSE dan polling ----

  function connect() {
    closeES();
    clearTimeout(reconnectTimer);
    if (stopped || !st?.enabled) return;
    let source;
    try {
      source = new EventSource(`${base}/stream?after=${lastSeq}`);
    } catch {
      onStreamError();
      return;
    }
    es = source;
    armWatchdog();
    for (const type of ASISTEN_EVENTS) {
      source.addEventListener(type, (e) => onStreamEvent(source, type, e));
    }
    source.onerror = () => {
      if (source === es) onStreamError();
    };
  }

  function closeES() {
    clearTimeout(watchdog);
    if (es) {
      es.close();
      es = null;
    }
  }

  function armWatchdog() {
    clearTimeout(watchdog);
    watchdog = setTimeout(() => {
      if (es && !stopped) onStreamError();
    }, ASISTEN_WATCHDOG_MS);
  }

  function onStreamEvent(source, type, e) {
    if (stopped || source !== es) return;
    gagalBeruntun = 0;
    armWatchdog();
    if (type === 'reset') {
      onReset();
      return;
    }
    // Stream hidup lagi: polling dihentikan dan pemberitahuannya hilang.
    if (mode === 'poll') {
      stopPolling();
      mode = 'sse';
    }
    unstableNote.hidden = true;
    if (type === 'ping') return;
    let ev;
    try {
      ev = JSON.parse(e.data);
    } catch {
      return;
    }
    if (!ev || typeof ev !== 'object') return;
    if (!ev.type) ev.type = type;
    take(ev);
  }

  function onStreamError() {
    closeES();
    if (stopped) return;
    // Percobaan SSE dari mode polling: polling tetap berjalan.
    if (mode === 'poll') return;
    gagalBeruntun++;
    if (gagalBeruntun >= 3) {
      startPolling();
      return;
    }
    const wait = Math.min(250 * 2 ** (gagalBeruntun - 1), 5000);
    clearTimeout(reconnectTimer);
    reconnectTimer = setTimeout(connect, wait);
  }

  function onReset() {
    closeES();
    const now = Date.now();
    resets = resets.filter((t) => now - t < ASISTEN_RESET_WINDOW_MS);
    resets.push(now);
    if (resets.length >= ASISTEN_RESET_MAX) {
      // Terlalu sering reset (mis. proxy bermasalah): pakai polling.
      unstableNote.hidden = false;
      resync({ poll: true });
      return;
    }
    resync({ poll: mode === 'poll' });
  }

  function startPolling() {
    closeES();
    clearTimeout(reconnectTimer);
    mode = 'poll';
    clearTimeout(pollTimer);
    pollTimer = setTimeout(pollOnce, ASISTEN_POLL_MS);
    clearTimeout(retrySseTimer);
    retrySseTimer = setTimeout(retrySse, ASISTEN_RETRY_SSE_MS);
  }

  function stopPolling() {
    clearTimeout(pollTimer);
    clearTimeout(retrySseTimer);
    pollTimer = null;
    retrySseTimer = null;
  }

  // retrySse mencoba stream sekali setiap 30 dtk selama mode polling.
  function retrySse() {
    if (stopped || mode !== 'poll') return;
    connect();
    retrySseTimer = setTimeout(retrySse, ASISTEN_RETRY_SSE_MS);
  }

  async function pollOnce() {
    if (stopped || mode !== 'poll') return;
    try {
      const res = await api('GET', `${base}/state?after=${lastSeq}`);
      if (stopped || mode !== 'poll') return;
      if (res?.reset) {
        await resync({ poll: true }); // menjadwalkan polling berikutnya
        return;
      }
      for (const ev of res?.events || []) take(ev);
    } catch (e) {
      if (stopped) return;
      if (e.status === 404) {
        hidePanel();
        return;
      }
    }
    if (!stopped && mode === 'poll') pollTimer = setTimeout(pollOnce, ASISTEN_POLL_MS);
  }

  // take menerapkan satu event sekali saja (berdasarkan seq).
  function take(ev) {
    if (loading) {
      buffered.push(ev);
      return;
    }
    if (!st) return;
    if (ev.seq != null) {
      if (ev.seq <= lastSeq) return;
      lastSeq = ev.seq;
    }
    apply(ev);
  }

  // ---- terapkan event ----

  function apply(ev) {
    const p = ev.payload || {};
    switch (ev.type) {
      case 'percakapan':
        // Percakapan berganti (mis. dari tab lain): muat ulang semuanya.
        loadState();
        return;
      case 'pesan': {
        const t = turnFor(p.run_id ?? ev.run_id, ev.created_at);
        if (t) t.pesan = { id: p.message_id, teks: p.teks || '', dibuat: ev.created_at };
        break;
      }
      case 'run':
        if (p.run) applyRun(p.run, ev.created_at);
        fase = faseOf(p.fase);
        break;
      case 'aktivitas': {
        const t = turnFor(ev.run_id, ev.created_at);
        if (!t || !p.step_id) return;
        const step = { jenis: 'alat', ...p };
        const i = t.langkah.findIndex((s) => s.jenis === 'alat' && s.step_id === p.step_id);
        if (i >= 0) t.langkah[i] = step;
        else t.langkah.push(step);
        // Setelah antre selesai, usulan yang disetujui langsung dijalankan
        // tanpa event run baru: giliran ini sudah tidak menunggu lagi.
        if (t.run.status === 'menunggu' && p.status === 'berjalan' && !openEffects(t)) {
          applyRun({ id: t.run.id, status: 'berjalan' });
        }
        if (st.aktif?.id === t.run.id) fase = inferFase();
        break;
      }
      case 'narasi': {
        const t = turnFor(ev.run_id, ev.created_at);
        if (!t || !p.teks) return;
        if (t.langkah.some((s) => s.jenis === 'narasi' && s.message_id === p.message_id)) return;
        t.langkah.push({ jenis: 'narasi', message_id: p.message_id, teks: p.teks });
        if (fase === 'antre' || fase === 'alat') fase = 'berpikir';
        break;
      }
      case 'usulan':
        if (p.effect) upsertEffect(p.effect, false);
        break;
      case 'jawaban': {
        const t = turnFor(ev.run_id, ev.created_at);
        if (t) t.jawaban = { message_id: p.message_id, teks: p.teks || '' };
        break;
      }
      case 'segarkan':
        clearTimeout(refreshTimer);
        refreshTimer = setTimeout(() => {
          if (!stopped) onRefresh();
        }, ASISTEN_REFRESH_DEBOUNCE_MS);
        return;
      default:
        return;
    }
    drawSoon();
  }

  function turnOf(runId) {
    return st?.giliran.find((t) => t.run.id === runId) || null;
  }

  // turnFor mencari giliran, atau membuatnya bila event datang lebih dulu
  // daripada state (giliran baru).
  function turnFor(runId, createdAt) {
    if (runId == null || !st) return null;
    let t = turnOf(runId);
    if (t) return t;
    t = {
      run: { id: runId, status: 'berjalan', error: '', steps: 0, rounds: 0, active_ms: 0, started_at: createdAt || '', finished_at: null },
      pesan: null, langkah: [], usulan: [], jawaban: null,
    };
    st.giliran.push(t);
    st.giliran.sort((a, b) => a.run.id - b.run.id);
    return t;
  }

  function applyRun(run, createdAt) {
    const t = turnFor(run.id, createdAt);
    if (!t) return;
    t.run = { ...t.run, ...run };
    if (ASISTEN_RUN_ACTIVE.has(t.run.status)) st.aktif = t.run;
    else {
      if (st.aktif?.id === t.run.id) st.aktif = null;
      if (stoppingRun === t.run.id) stoppingRun = 0;
      closeSteps(t);
    }
  }

  function closeSteps(t) {
    for (const s of t.langkah) {
      if (s.jenis !== 'alat' || s.status !== 'menunggu_persetujuan') continue;
      const usulan = t.usulan.filter((u) => u.tool === s.tool);
      if (usulan.length && usulan.every((u) => u.status === 'dibatalkan' || u.status === 'ditolak')) s.status = 'dibatalkan';
    }
  }

  // Urutan status usulan; jawaban POST yang datang setelah event lebih baru
  // tidak boleh memundurkan kartu.
  function effectStep(s) {
    if (s === 'diusulkan') return 0;
    if (s === 'disetujui' || s === 'ditolak') return 1;
    if (s === 'dijalankan') return 2;
    return 3;
  }

  function upsertEffect(eff, fromResponse) {
    const t = turnFor(eff.run_id);
    if (!t) return;
    const i = t.usulan.findIndex((u) => u.id === eff.id);
    if (i < 0) {
      t.usulan.push(eff);
      t.usulan.sort((a, b) => a.id - b.id);
      announceEffect(eff);
    } else if (!fromResponse || effectStep(eff.status) >= effectStep(t.usulan[i].status)) {
      const lama = t.usulan[i].status;
      t.usulan[i] = eff;
      announceEffect(eff, lama);
    }
  }

  function announceEffect(u, lama) {
    if (u.status === lama) return;
    const judul = u.judul || u.tool || 'Usulan';
    if (u.status === 'diusulkan') announce(`Usulan baru: ${judul}`);
    else if (USULAN_FINAL.has(u.status)) announce(`${judul}: ${resultText(u)}`);
  }

  function openEffects(t) {
    return t ? t.usulan.filter((u) => u.status === 'diusulkan').length : 0;
  }

  function pendingCount() {
    let n = 0;
    for (const t of st?.giliran || []) n += openEffects(t);
    return n;
  }

  function waitsOthers(u) {
    return u.status === 'disetujui' && openEffects(turnOf(u.run_id)) > 0;
  }

  function cancelNote() {
    const n = turnOf(st?.aktif?.id)?.usulan.filter((u) => u.status === 'disetujui').length || 0;
    return n > 0
      ? `Usulan yang belum dijawab dan ${n} usulan yang sudah Anda setujui tetapi belum dijalankan ikut dibatalkan.`
      : 'Usulan yang belum dijawab dibatalkan.';
  }

  function lastTool(t) {
    if (!t) return null;
    for (let i = t.langkah.length - 1; i >= 0; i--) {
      if (t.langkah[i].jenis === 'alat') return t.langkah[i];
    }
    return null;
  }

  // ---- gambar ----

  function drawSoon() {
    if (drawTimer || stopped) return;
    drawTimer = setTimeout(drawAll, 30);
  }

  function drawAll() {
    clearTimeout(drawTimer);
    drawTimer = null;
    if (stopped || !st) return;
    // Gulir ikut ke bawah hanya bila pengguna memang sedang di bawah.
    const nearBottom = log.scrollHeight - log.scrollTop - log.clientHeight <= ASISTEN_BOTTOM_PX;
    el.classList.toggle('nonaktif', !st.enabled);
    olderNote.hidden = !st.lebih_lama;
    // Teks kosong menyebut tombol Jalankan, jadi hanya saat AI aktif; saat AI
    // mati, p.asisten-mati sudah cukup dan log tanpa isi tidak ditampilkan.
    emptyBox.hidden = st.giliran.length > 0 || !st.enabled;
    log.hidden = !st.lebih_lama && st.giliran.length === 0 && !st.enabled;

    // Bagian yang berubah saja yang diganti (lihat reconcile): section per
    // giliran tetap, isinya dibandingkan per bagian.
    reconcile(turnsBox, turnEls, st.giliran.map((t) => [t.run.id, '', () => h('section', { class: 'giliran' })]));
    for (const t of st.giliran) drawTurn(t, turnEls.get(String(t.run.id)));
    drawHead();
    drawInput();
    if (pendingAnnounce.length) {
      announcer.replaceChildren(...pendingAnnounce.map((teks) => h('p', {}, teks)));
      pendingAnnounce = [];
    }
    if (nearBottom) log.scrollTop = log.scrollHeight;
  }

  // announce mengosongkan pengumuman sekarang dan mengisinya pada gambar
  // berikutnya, supaya teks yang sama tetap dibacakan ulang.
  function announce(text) {
    announcer.replaceChildren();
    pendingAnnounce.push(text);
  }

  // reconcile menyamakan anak-anak box dengan want, daftar [kunci, sig, buat].
  // Bagian dengan sig yang sama tidak disentuh. Bagian yang berubah dibuat
  // ulang dan diganti di tempat (swap), jadi fokus keyboard tidak hilang dan
  // log (aria-live) hanya membacakan bagian yang memang berubah.
  // parts: Map kunci → { el, sig } milik box; box hanya berisi elemen ini.
  function reconcile(box, parts, want) {
    const keyed = [];
    const seen = new Set();
    for (const [k, sig, build] of want) {
      let key = String(k);
      for (let n = 2; seen.has(key); n++) key = `${k}#${n}`;
      seen.add(key);
      keyed.push([key, sig, build]);
    }
    // Yang tidak dipakai lagi dibuang dulu, supaya elemen yang tetap tidak
    // perlu dipindah (memindah elemen melepas fokus di dalamnya).
    for (const [key, part] of parts) {
      if (!seen.has(key)) {
        part.el.remove();
        parts.delete(key);
      }
    }
    keyed.forEach(([key, sig, build], i) => {
      let part = parts.get(key);
      if (!part || part.sig !== sig) {
        const fresh = { el: build(), sig };
        if (part) swap(part.el, fresh.el);
        parts.set(key, (part = fresh));
      }
      if (box.children[i] !== part.el) box.insertBefore(part.el, box.children[i] ?? null);
    });
  }

  // swap mengganti old dengan el. Bila fokus ada di dalam old, fokus pindah
  // ke elemen el dengan data-fokus yang sama; bila elemen itu tidak ada atau
  // nonaktif (mis. tombol kartu saat jawaban dikirim), ke leluhur terdekat
  // yang punya data-fokus (kartu usulan).
  function swap(old, fresh) {
    const keys = [];
    const a = document.activeElement;
    if (a && a !== document.body && old.contains(a)) {
      for (let n = a; n; n = n === old ? null : n.parentElement) {
        const k = n.getAttribute('data-fokus');
        if (k) keys.push(k);
      }
    }
    old.replaceWith(fresh);
    for (const k of keys) {
      const target = fokusTarget(fresh, k);
      if (target && !target.disabled) {
        target.focus({ preventScroll: true });
        return;
      }
    }
  }

  function fokusTarget(root, key) {
    if (root.getAttribute?.('data-fokus') === key) return root;
    for (const n of root.querySelectorAll('[data-fokus]')) {
      if (n.getAttribute('data-fokus') === key) return n;
    }
    return null;
  }

  function statusText() {
    if (!st) return 'Memuat…';
    if (!st.enabled) return 'Tidak aktif';
    const a = st.aktif;
    if (!a) return 'Siap';
    if (a.status === 'menunggu') return 'Menunggu persetujuan';
    if (fase === 'antre') return 'Menunggu giliran (asisten sibuk di proyek lain)…';
    if (fase === 'alat') {
      const last = lastTool(turnOf(a.id));
      if (last?.label) return `${last.label}…`;
    }
    return 'Berpikir…';
  }

  function drawHead() {
    const status = statusText();
    if (statusEl.textContent !== status) statusEl.textContent = status;
    newBtn.hidden = !st?.enabled;
    stripDot.hidden = !(st?.aktif || pendingCount() > 0);
  }

  function drawInput() {
    const enabled = Boolean(st?.enabled);
    form.hidden = !enabled;
    offNote.hidden = !st || enabled;
    offNote.textContent = st?.alasan_mati || 'Asisten AI tidak aktif di server ini.';
    if (!enabled) return;
    const aktif = st.aktif;
    const running = aktif?.status === 'berjalan';
    hintEl.hidden = pendingCount() === 0;
    stopBtn.hidden = !aktif;
    const stopping = Boolean(aktif) && stoppingRun === aktif.id;
    stopBtn.disabled = stopping;
    stopBtn.textContent = stopping ? 'Menghentikan…' : 'Hentikan';
    sendBtn.disabled = !textarea.value.trim() || running || sending;
    const len = textarea.value.length;
    countEl.hidden = len <= ASISTEN_COUNT_FROM;
    countEl.textContent = `${numInt.format(len)}/${numInt.format(ASISTEN_MAX_CHARS)}`;
  }

  // drawTurn mengisi section.giliran per bagian: pesan, aktivitas, kartu
  // usulan (satu per id), jawaban, penutup.
  function drawTurn(t, item) {
    item.parts ??= new Map();
    const want = [];
    if (t.pesan) want.push(['pesan', t.pesan.teks, () => h('div', { class: 'msg user' }, t.pesan.teks)]);
    const items = groupSteps(t.langkah);
    // Wadah aktivitas tetap; isinya dibandingkan per langkah (drawActivity).
    if (items.length) want.push(['aktivitas', '', () => h('div', { class: 'aktivitas' })]);
    for (const u of t.usulan) {
      want.push([`usulan:${u.id}`, JSON.stringify([u, answering.has(u.id), st.enabled, waitsOthers(u)]), () => effectView(u)]);
    }
    if (t.jawaban?.teks) {
      const teks = t.jawaban.teks;
      want.push(['jawaban', teks, () => h('div', { class: 'jawaban-blok' }, answerView(teks))]);
    }
    if (t.run.status === 'gagal' || t.run.status === 'dibatalkan') {
      want.push(['penutup', JSON.stringify([t.run.status, t.run.error]), () => closingView(t.run)]);
    }
    reconcile(item.el, item.parts, want);
    if (items.length) drawActivity(t, items, item.parts.get('aktivitas'));
  }

  // groupSteps menggabung langkah alat selesai berurutan yang labelnya sama
  // menjadi satu baris "label ×N".
  function groupSteps(list) {
    const out = [];
    for (const s of list) {
      if (s.jenis === 'narasi') {
        if (s.teks) out.push(s);
        continue;
      }
      if (s.jenis !== 'alat') continue;
      const prev = out[out.length - 1];
      if (prev?.jenis === 'alat' && prev.status === 'selesai' && s.status === 'selesai' && prev.label === s.label) {
        prev.group.push(s);
        continue;
      }
      out.push({ ...s, group: [s] });
    }
    return out;
  }

  // drawActivity mengisi div.aktivitas: baris ringkas, tombol "Tampilkan
  // semua", lalu langkah. Langkah yang tidak berubah tidak digambar ulang.
  function drawActivity(t, items, part) {
    part.parts ??= new Map();
    const rid = t.run.id;
    const tools = t.langkah.filter((s) => s.jenis === 'alat');
    const last = lastTool(t);
    const running = t.run.status === 'berjalan';
    let summary;
    if (running && fase === 'antre' && st.aktif?.id === rid) summary = 'Menunggu giliran…';
    else if (running) summary = last && last.status !== 'dibatalkan' ? `${last.label}…` : 'Berpikir…';
    else summary = [`${tools.length} langkah`, t.run.active_ms > 0 ? fmtMs(t.run.active_ms) : ''].filter(Boolean).join(' · ');
    const want = [['ringkas', summary, () => h('p', {
      class: 'aktivitas-ringkas muted small', 'aria-live': running ? 'off' : null,
    }, summary)]];
    let shown = items;
    if (!showAll.has(rid) && items.length > ASISTEN_SHOW_STEPS) {
      shown = items.slice(-ASISTEN_SHOW_STEPS);
      const n = tools.length;
      want.push(['semua', String(n), () => h('button', {
        type: 'button', class: 'link small', 'data-fokus': `semua:${rid}`,
        onclick: () => {
          showAll.add(rid);
          drawAll();
          // Tombolnya hilang: fokus pindah ke langkah pertama.
          part.el.querySelector('summary')?.focus();
        },
      }, `Tampilkan semua (${n} langkah)`)]);
    }
    for (const it of shown) {
      if (it.jenis === 'narasi') {
        want.push([`narasi:${it.message_id}`, it.teks, () => h('p', { class: 'narasi muted small' }, it.teks)]);
      } else {
        want.push([`alat:${it.step_id}`, JSON.stringify(it.group), () => stepView(rid, it)]);
      }
    }
    reconcile(part.el, part.parts, want);
  }

  function stepView(rid, it) {
    const key = `${rid}:${it.step_id}`;
    const n = it.group.length;
    let right = null;
    if (it.status === 'gagal' || it.status === 'terputus') {
      right = h('span', { class: 'waktu gagal' }, it.status);
    } else if (it.status === 'dibatalkan') {
      right = h('span', { class: 'waktu' }, it.status);
    } else if (it.status === 'selesai') {
      const ms = it.group.reduce((sum, s) => sum + (Number(s.ms) || 0), 0);
      if (ms > 0) right = h('span', { class: 'waktu' }, fmtMs(ms));
    }
    const det = h('details', {
      class: 'langkah',
      ontoggle: () => {
        if (det.open) openSteps.add(key);
        else openSteps.delete(key);
      },
    },
    h('summary', { 'data-fokus': `langkah:${key}` },
      h('span', { class: `dot s-${it.status}`, 'aria-hidden': 'true' }),
      h('span', { class: 'sr-only' }, `${STEP_STATUS[it.status] || it.status}: `),
      h('span', { class: 'langkah-label' }, n > 1 ? `${it.label} ×${n}` : it.label),
      right),
    it.group.map((s) => h('div', { class: 'langkah-isi' },
      h('p', { class: 'muted small' }, 'Argumen'),
      h('pre', { class: 'small' }, fmtArgs(s.args)),
      s.ringkasan ? [h('p', { class: 'muted small' }, 'Hasil'), h('p', { class: 'pre small' }, s.ringkasan)] : null)));
    if (openSteps.has(key)) det.open = true;
    return det;
  }

  function effectView(u) {
    const kids = [h('strong', {}, u.judul || u.tool)];
    if (u.rincian) kids.push(h('p', { class: 'pre small' }, u.rincian));
    if (u.peringatan?.length) kids.push(h('ul', { class: 'peringatan small' }, u.peringatan.map((w) => h('li', {}, w))));
    if (u.status === 'diusulkan') {
      if (st.enabled) {
        const busy = answering.has(u.id);
        kids.push(h('div', { class: 'usulan-aksi' },
          h('button', {
            type: 'button', class: 'primary', disabled: busy, 'data-fokus': `usulan:${u.id}:jalankan`,
            onclick: () => answer(u, true),
          }, 'Jalankan'),
          h('button', {
            type: 'button', disabled: busy, 'data-fokus': `usulan:${u.id}:batal`,
            onclick: () => answer(u, false),
          }, 'Batal')));
      } else {
        kids.push(h('p', { class: 'usulan-hasil small muted' }, 'Belum dijawab. Asisten tidak aktif, jadi usulan ini tidak bisa dijalankan.'));
      }
    } else {
      kids.push(resultLine(u));
    }
    // tabindex -1: kartu bisa menerima fokus saat tombolnya hilang atau
    // nonaktif (lihat swap), jadi fokus tidak jatuh ke <body>.
    return h('div', {
      class: 'usulan', 'data-status': u.status, 'data-fokus': `usulan:${u.id}`, tabindex: '-1',
      role: 'group', 'aria-label': u.judul || u.tool || 'Usulan', 'aria-live': 'off',
    }, kids);
  }

  function resultLine(u) {
    const cls = USULAN_HASIL[u.status]?.[1] || 'muted';
    return h('p', { class: `usulan-hasil small ${cls}` }, resultText(u));
  }

  function resultText(u) {
    const prefix = USULAN_HASIL[u.status]?.[0];
    let text;
    if (prefix === undefined) text = u.hasil || u.status;
    else if (u.status === 'ditolak') text = u.hasil && u.hasil !== 'Ditolak pengguna.' ? u.hasil : prefix;
    else if (waitsOthers(u)) text = 'Disetujui. Dijalankan setelah usulan lain dijawab.';
    else if (u.status === 'disetujui' || u.status === 'dijalankan') text = prefix;
    // Hasil yang sudah diawali kata yang sama ("Selesai. …", "Gagal: …")
    // tidak diberi awalan lagi.
    else if (u.hasil && u.hasil.startsWith(prefix.trim())) text = u.hasil;
    else text = prefix + (u.hasil || '');
    return String(text).trim();
  }

  // answerView memisahkan baris terakhir "Sumber: …" dari jawaban.
  function answerView(text) {
    const lines = text.replace(/\s+$/, '').split('\n');
    let source = null;
    const last = lines.length ? lines[lines.length - 1] : '';
    if (/^\s*Sumber:/.test(last)) source = lines.pop().trim();
    else {
      // Model kadang menulis "Sumber:" di ujung paragraf terakhir, bukan di
      // baris sendiri; pisahkan juga bila didahului akhir kalimat.
      const m = /^(.*[.!?…»”)])\s+(Sumber:\s.*)$/.exec(last);
      if (m) {
        lines[lines.length - 1] = m[1];
        source = m[2].trim();
      }
    }
    const main = lines.join('\n').replace(/\s+$/, '');
    return [
      main ? h('div', { class: 'msg jawaban' }, main) : null,
      source ? h('p', { class: 'sumber muted small' }, source) : null,
    ];
  }

  function closingView(run) {
    if (run.status === 'gagal') return h('p', { class: 'error small' }, run.error || 'Asisten gagal menyelesaikan permintaan ini.');
    if (run.status === 'dibatalkan') return h('p', { class: 'muted small' }, run.error || 'Dihentikan.');
    return null;
  }

  // ---- aksi pengguna ----

  async function answer(u, approve) {
    if (answering.has(u.id) || stopped) return;
    answering.add(u.id);
    // Tombol jadi nonaktif; swap memindah fokus ke kartu.
    drawAll();
    try {
      const res = await api('POST', `${base}/effects/${u.id}/answer`, { keputusan: approve ? 'jalankan' : 'batal' });
      answering.delete(u.id);
      if (stopped) return;
      if (res?.effect) upsertEffect(res.effect, true);
      drawAll();
    } catch (e) {
      answering.delete(u.id);
      if (stopped) return;
      if (e.status === 404) {
        toast('Usulan tidak ditemukan.');
        loadState();
      } else if (e.status === 409) {
        toast(e.message);
        loadState();
      } else {
        toast(e.message, 'error');
        drawAll();
        // Tombol aktif lagi: fokus kembali ke tombol yang ditekan bila masih
        // di kartu (pengguna belum pindah ke tempat lain).
        if (document.activeElement?.getAttribute('data-fokus') === `usulan:${u.id}`) {
          fokusTarget(turnsBox, `usulan:${u.id}:${approve ? 'jalankan' : 'batal'}`)?.focus();
        }
      }
    }
  }

  async function send(replacePending = false) {
    const teks = textarea.value.trim();
    if (!teks || sending || stopped || !st?.enabled || st.aktif?.status === 'berjalan') return;
    sending = true;
    drawInput();
    try {
      const res = await api('POST', `${base}/messages`, replacePending ? { teks, replace_pending: true } : { teks });
      sending = false;
      if (stopped) return;
      textarea.value = '';
      autosize();
      // Giliran baru biasanya datang lewat event; bila response lebih dulu,
      // tampilkan sekarang supaya Kirim langsung nonaktif.
      if (res?.run && !turnOf(res.run.id)) {
        const t = turnFor(res.run.id, res.run.started_at);
        t.pesan = { id: res.message_id, teks, dibuat: res.run.started_at };
        applyRun(res.run);
        fase = 'berpikir';
      }
      drawAll();
      textarea.focus();
    } catch (e) {
      if (stopped) return;
      if (e.status === 409 && e.kode === 'usulan_menunggu') {
        // Muat state dulu: kartu yang dimaksud mungkin belum sampai ke tab
        // ini (mode polling, tab lain). sending tetap true supaya Kirim
        // tidak bisa ditekan lagi selama itu.
        const ok = await loadState();
        sending = false;
        if (stopped || ok === null) return;
        drawInput();
        if (ok && pendingCount() === 0) {
          toast('Usulan yang menunggu sudah tidak ada. Silakan kirim lagi.');
          return;
        }
        const card = turnsBox.querySelector('.usulan[data-status="diusulkan"]');
        if (card) {
          card.scrollIntoView({ block: 'nearest' });
          // Beri kesempatan browser menggambar kartu sebelum dialog tampil.
          // Batas 300 ms: requestAnimationFrame bisa tertahan (tab di latar).
          await new Promise((r) => {
            requestAnimationFrame(() => setTimeout(r, 0));
            setTimeout(r, 300);
          });
          if (stopped) return;
        }
        if (confirm(`Kirim pesan baru dan batalkan usulan yang menunggu? ${cancelNote()}`)) {
          send(true);
        } else {
          focusPending();
        }
        return;
      }
      sending = false;
      drawInput();
      toast(e.message, [400, 409, 429].includes(e.status) ? 'info' : 'error');
    }
  }

  function focusPending() {
    const btn = turnsBox.querySelector('.usulan[data-status="diusulkan"] button:not(:disabled)');
    if (!btn) {
      toast('Ada usulan yang menunggu jawaban di percakapan ini.');
      return;
    }
    btn.scrollIntoView({ block: 'nearest' });
    btn.focus();
  }

  async function stopRun() {
    const run = st?.aktif;
    if (!run || stoppingRun === run.id || stopped) return;
    stoppingRun = run.id;
    drawInput();
    try {
      const res = await api('POST', `${base}/runs/${run.id}/cancel`);
      if (stopped) return;
      // Giliran berjalan baru berhenti sesaat lagi (lewat event run); status
      // akhir yang sudah ada di response langsung dipakai.
      if (res?.run && !ASISTEN_RUN_ACTIVE.has(res.run.status)) applyRun(res.run);
    } catch (e) {
      if (stopped) return;
      stoppingRun = 0;
      if (e.status === 404 || e.status === 409) {
        toast(e.message);
        loadState();
      } else {
        toast(e.message, 'error');
      }
    }
    drawAll();
  }

  async function newConversation() {
    if (!confirm(`Mulai percakapan baru? Percakapan ini diarsipkan. ${cancelNote()}`)) return;
    newBtn.disabled = true;
    try {
      await api('POST', `${base}/conversations`);
      if (!stopped) await loadState();
    } catch (e) {
      if (!stopped) toast(e.message, e.status === 409 ? 'info' : 'error');
    }
    newBtn.disabled = false;
  }

  function onKey(e) {
    // Enter mengirim, Shift+Enter baris baru; Enter saat IME menyusun huruf
    // tidak mengirim.
    if (e.key !== 'Enter' || e.shiftKey || e.isComposing || e.keyCode === 229) return;
    e.preventDefault();
    if (!sendBtn.disabled) send();
  }

  // autosize menumbuhkan textarea sampai 8 baris.
  function autosize() {
    textarea.style.height = 'auto';
    const cs = getComputedStyle(textarea);
    const line = parseFloat(cs.lineHeight) || 20;
    const borders = (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.borderBottomWidth) || 0);
    const max = line * 8 + (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0) + borders;
    const want = textarea.scrollHeight + borders;
    textarea.style.height = `${Math.min(want, max)}px`;
    textarea.style.overflowY = want > max ? 'auto' : 'hidden';
  }
}

// Teks status langkah untuk pembaca layar (titik warna tidak terbaca).
const STEP_STATUS = {
  berjalan: 'berjalan', selesai: 'selesai', gagal: 'gagal', terputus: 'terputus',
  menunggu_persetujuan: 'menunggu persetujuan', dibatalkan: 'dibatalkan',
};

// fmtMs: 840 → "0,8 dtk".
function fmtMs(ms) {
  return `${num1.format((Number(ms) || 0) / 1000)} dtk`;
}

// fmtArgs menampilkan argumen alat apa adanya (sudah disanitasi server).
function fmtArgs(args) {
  if (args == null) return '{}';
  if (typeof args === 'string') return args;
  try {
    return JSON.stringify(args, null, 2);
  } catch {
    return String(args);
  }
}
