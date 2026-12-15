import { api } from '../../lib/api.js';
import { app, h, toast } from '../../lib/dom.js';
import { fmtMs, numInt } from '../../lib/format.js';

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

// assistantPanel membangun panel Asisten untuk satu proyek: riwayat
// percakapan, aktivitas langsung lewat SSE (cadangan: polling
// state?after=), kartu usulan Jalankan/Batal, dan input pesan.
// Semua teks dari server dan model masuk lewat textContent (fungsi h);
// tidak ada markdown atau HTML.
// Bila server belum punya rute asisten (404) atau jawabannya tidak dikenali,
// panel disembunyikan dan halaman proyek tampil seperti sebelumnya.
// Mengembalikan { el, dispose }.
export function assistantPanel(projectId, { onRefresh, onEnabled }) {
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
