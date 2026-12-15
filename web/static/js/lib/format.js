const num1 = new Intl.NumberFormat('id-ID', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
export const numInt = new Intl.NumberFormat('id-ID');

export const num = new Intl.NumberFormat('id-ID', { maximumFractionDigits: 1 });

export function fmtDuration(sec) {
  if (!sec) return '';
  if (sec < 60) return `${num.format(sec)} dtk`;
  const m = Math.floor(sec / 60);
  const s = Math.round(sec % 60);
  return `${m}:${String(s).padStart(2, '0')}`;
}

// fmtTime menampilkan posisi di dalam klip, mis. 0:02.4.
export function fmtTime(sec) {
  const m = Math.floor(sec / 60);
  return `${m}:${(sec - m * 60).toFixed(1).padStart(4, '0')}`;
}

export function fmtSize(bytes) {
  if (!bytes) return '';
  if (bytes < 1024 * 1024) return `${num.format(bytes / 1024)} KB`;
  if (bytes < 1024 ** 3) return `${num.format(bytes / 1024 / 1024)} MB`;
  return `${num.format(bytes / 1024 ** 3)} GB`;
}

export function fmtDate(s) {
  const d = new Date(s);
  return isNaN(d) ? '' : d.toLocaleString('id-ID', { dateStyle: 'medium', timeStyle: 'short' });
}

// fmtFit menampilkan kecocokan kombinasi, mis. "Sambungan +1,0" atau
// "Sambungan −0,5". Tanda selalu tampil; null berarti belum ada sambungan
// yang diurutkan AI.
export function fmtFit(v) {
  if (v == null) return 'Sambungan —';
  const s = Math.abs(v).toFixed(1).replace('.', ',');
  return `Sambungan ${v < 0 && s !== '0,0' ? '−' : '+'}${s}`;
}

// fmtClock menampilkan waktu pemutar, mis. 0:07.25 (menit, detik,
// seperseratus detik). Dibulatkan ke bawah supaya akhir video tidak tampil
// melebihi durasinya.
export function fmtClock(sec) {
  const cs = Number.isFinite(sec) && sec > 0 ? Math.floor(sec * 100 + 1e-6) : 0;
  const m = Math.floor(cs / 6000);
  const s = Math.floor(cs / 100) % 60;
  return `${m}:${String(s).padStart(2, '0')}.${String(cs % 100).padStart(2, '0')}`;
}

export const num2 = new Intl.NumberFormat('id-ID', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

// fmtGain menulis "+2 dB" / "−3 dB" (minus U+2212, seperti teks UI lain).
export function fmtGain(db) {
  const v = num.format(Math.abs(db));
  return `${db > 0 ? '+' : '−'}${v} dB`;
}

// fmtMs: 840 → "0,8 dtk".
export function fmtMs(ms) {
  return `${num1.format((Number(ms) || 0) / 1000)} dtk`;
}
