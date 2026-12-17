export const SEGMENTS = [
  { key: 'hook', name: 'Hook', letter: 'H', hint: 'Pembuka penarik perhatian (3–6 dtk)' },
  { key: 'body', name: 'Body', letter: 'B', hint: 'Isi manfaat atau demo produk' },
  { key: 'cta', name: 'CTA', letter: 'C', hint: 'Penutup & ajakan bertindak' },
];

export const TRANSCRIPT_PENDING = ['queued', 'processing'];

const num1 = new Intl.NumberFormat('id-ID', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
export const numInt = new Intl.NumberFormat('id-ID');
export const num = new Intl.NumberFormat('id-ID', { maximumFractionDigits: 1 });
export const num2 = new Intl.NumberFormat('id-ID', { minimumFractionDigits: 2, maximumFractionDigits: 2 });

export function fmtDuration(sec) {
  if (!sec || sec <= 0) return '0 dtk';
  if (sec < 60) return `${num1.format(sec)} dtk`;
  const m = Math.floor(sec / 60);
  const s = Math.round(sec % 60);
  return `${m}:${String(s).padStart(2, '0')}`;
}

export function fmtClock(sec) {
  if (!sec || sec < 0) return '00:00';
  const total = Math.max(0, Math.round(sec));
  const m = Math.floor(total / 60);
  const s = total % 60;
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
}

export function fmtTime(sec) {
  const safe = Math.max(0, Number(sec) || 0);
  const m = Math.floor(safe / 60);
  return `${m}:${(safe - m * 60).toFixed(1).padStart(4, '0')}`;
}

export function fmtSize(bytes) {
  if (!bytes) return '';
  if (bytes < 1024 * 1024) return `${num.format(bytes / 1024)} KB`;
  if (bytes < 1024 ** 3) return `${num.format(bytes / 1024 / 1024)} MB`;
  return `${num.format(bytes / 1024 ** 3)} GB`;
}

export function fmtDate(s) {
  if (!s) return '';
  const d = new Date(s);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('id-ID', { dateStyle: 'medium', timeStyle: 'short' });
}

export function aspectName(w, hVal) {
  if (!w || !hVal) return '';
  if (w * 16 === hVal * 9) return '9:16';
  if (w * 5 === hVal * 4) return '4:5';
  if (w === hVal) return '1:1';
  if (w * 9 === hVal * 16) return '16:9';
  return `${w}:${hVal}`;
}

export function shortClipName(name) {
  if (!name) return '';
  return name
    .replace(/\.(mp4|mov|webm|mkv|m4v|avi|3gp)$/i, '')
    .replace(/_(1080p|720p|4k)$/i, '')
    .replace(/_[0-9a-f]{6,10}$/i, '')
    .replace(/_/g, ' ')
    .trim() || name;
}

export function stripComboPrefix(name) {
  if (!name) return '';
  return name.replace(/^[A-Z0-9+-]+(?:\s*(?:\+|->|-›|→)\s*[A-Z0-9]+)*\s*·\s*/i, '').trim() || name;
}

export function formatDraftComboCode(draft, clipsById) {
  if (!draft) return '';
  const segLabels = (draft.segments || [])
    .map((s) => (clipsById instanceof Map ? clipsById.get(s.clip_id)?.label : clipsById?.[s.clip_id]?.label))
    .filter(Boolean);
  if (segLabels.length > 0) return segLabels.join(' · ');
  const m = String(draft.name || '').match(/^([A-Z]\d+(?:[-+→\s]+[A-Z]\d+)+)/i);
  if (m) return m[1].replace(/[-+→\s]+/g, ' · ').toUpperCase();
  return String(draft.combo_key || '').replace(/-/g, ' · ');
}
