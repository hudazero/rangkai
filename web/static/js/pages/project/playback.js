import { clamp } from '../../lib/util.js';

// normSegs membulatkan durasi segmen ke frame proyek dan menghitung start
// secara kumulatif, sama dengan susunan yang diputar.
export function normSegs(segs, fps) {
  let at = 0;
  return (segs || []).map((s) => {
    const frames = Math.max(1, Math.round((Number(s.duration) || 0) * fps));
    const start = at / fps;
    at += frames;
    return { ...s, start, duration: frames / fps, frames };
  });
}

// segsTotal: durasi seluruh rangkaian.
export function segsTotal(segs) {
  if (!segs.length) return 0;
  const last = segs[segs.length - 1];
  return last.start + last.duration;
}

// timeToFrac dan fracToTime memetakan waktu ↔ posisi di strip timeline (0..1).
export function timeToFrac(t, total) {
  return total > 0 ? clamp(t / total, 0, 1) : 0;
}

function fracToTime(f, total) {
  return clamp(Number.isFinite(f) ? f : 0, 0, 1) * Math.max(0, total);
}

// pointerTime: waktu untuk kursor di x pada strip selebar width mulai left.
export function pointerTime(x, left, width, total) {
  return width > 0 ? fracToTime((x - left) / width, total) : 0;
}

// segmentAt: indeks segmen yang memuat t; tepat di sambungan ikut segmen
// sesudahnya. -1 bila tidak ada segmen.
export function segmentAt(segs, t) {
  if (!segs.length) return -1;
  let i = 0;
  while (i < segs.length - 1 && t >= segs[i + 1].start) i++;
  return i;
}

// cutTimes: waktu setiap sambungan (awal segmen ke-2 dan seterusnya).
export function cutTimes(segs) {
  return segs.slice(1).map((s) => s.start);
}

// nearestCut: indeks sambungan terdekat ke t (seri: yang lebih awal), -1
// bila tidak ada sambungan.
export function nearestCut(cuts, t) {
  let best = -1;
  for (let i = 0; i < cuts.length; i++) {
    if (best < 0 || Math.abs(cuts[i] - t) < Math.abs(cuts[best] - t)) best = i;
  }
  return best;
}

// Sambungan sejauh ini dari t dianggap "di sini" saat mencari sambungan
// sebelum/berikutnya, supaya tombol tidak berhenti di sambungan yang sama.
const CUT_EPS = 0.05;

export function nextCut(cuts, t) {
  return cuts.findIndex((c) => c > t + CUT_EPS);
}

export function prevCut(cuts, t) {
  for (let i = cuts.length - 1; i >= 0; i--) {
    if (cuts[i] < t - CUT_EPS) return i;
  }
  return -1;
}

// mapTime memindahkan posisi t ke kombinasi lain dengan jarak yang sama dari
// titik acuan terdekat: awal, sambungan ke-k, atau akhir rangkaian. Jadi
// pengguna yang sedang di sambungan ke-1 langsung berada di sambungan ke-1
// kombinasi berikutnya. Hasil selalu di dalam durasi baru.
export function mapTime(oldSegs, newSegs, t) {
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
export function frameStep(t, fps, dir) {
  const f = fps > 0 ? fps : 30;
  const frame = Math.max(0, Math.floor(t * f + 1e-6) + dir);
  return (frame + 0.5) / f;
}
