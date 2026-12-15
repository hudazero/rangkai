// byDesc membandingkan dua angka yang bisa null untuk urutan turun; null
// selalu terakhir.
export function byDesc(a, b) {
  if (a == null || b == null) return (a == null) - (b == null);
  return b - a;
}

export function clamp(v, lo, hi) {
  return Math.min(hi, Math.max(lo, v));
}

// hashStr: FNV-1a 32 bit, untuk parameter cache-buster URL pratinjau.
export function hashStr(s) {
  let x = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) {
    x ^= s.charCodeAt(i);
    x = Math.imul(x, 0x01000193) >>> 0;
  }
  return x.toString(36);
}
