import { AI_NO_SCORE, AI_STATE } from '../constants.js';
import { h } from '../lib/dom.js';

const CHECK_TEXT = 'Periksa sambungan';
const CHECK_TITLE = 'AI urutan menilai kuat, tetapi pemeriksaan pasangan menemukan masalah.';

export function badge(status, labels) {
  return h('span', { class: `badge s-${status}` }, labels[status] || status);
}

// aiBadge menampilkan label AI satu kombinasi, dengan skor bila ada.
// ai null (AI mati) menjadi "Tanpa AI".
export function aiBadge(ai) {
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

export function checkTag() {
  return h('span', { class: 'tag-check', title: CHECK_TITLE }, CHECK_TEXT);
}
