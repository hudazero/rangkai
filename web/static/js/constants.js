export const SEGMENTS = [
  { key: 'hook', name: 'Hook', letter: 'H', hint: 'Pembuka yang menarik perhatian' },
  { key: 'body', name: 'Body', letter: 'B', hint: 'Isi review produk' },
  { key: 'cta', name: 'CTA', letter: 'C', hint: 'Ajakan beli, klik, atau follow' },
];

export const TRANSCRIPT_PENDING = ['queued', 'processing'];

// Penilaian AI atas sambungan antar klip (outputs[].ai.state).
export const AI_STATE = { good: 'Cocok', unsure: 'Cek dulu', bad: 'Tidak cocok', pending: 'Menunggu AI…', failed: 'Gagal dinilai', unscored: 'Tidak dinilai' };
// State yang belum punya skor; catatannya diambil dari pasangan klip.
export const AI_NO_SCORE = ['pending', 'failed', 'unscored'];

export const PICK_TABS = [['none', 'Belum dipilih'], ['keep', 'Disimpan'], ['drop', 'Dibuang']];
export const PAGE_SIZE = 60;
export const HOLD_MS = 10000; // kartu yang videonya baru dijeda/selesai tidak dipindah selama ini

// Panel Saran: urutan lanjutan per klip (ai_slots) dan Top kombinasi (ai_combos).
export const TOP_N = 10;
export const NILAI = { kuat: 'kuat', cukup: 'cukup', lemah: 'lemah', tak_dinilai: 'tak dinilai' };
export const NILAI_CLASS = { kuat: 'nilai-kuat', cukup: 'nilai-cukup', lemah: 'nilai-lemah', tak_dinilai: 'nilai-tak' };
export const FIT_TITLE = 'Rata-rata penilaian AI untuk sambungan antarklip, dari −1 (janggal) sampai +1 (nyambung). Terpisah dari skor.';
export const PV_AROUND = 2; // "Putar sambungan": detik sebelum dan sesudah sambungan
