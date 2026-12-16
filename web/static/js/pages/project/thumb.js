import { h } from '../../lib/dom.js';

export function clipThumb(clip) {
  const el = h('span', { class: 'thumb', 'aria-hidden': 'true' }, clip?.has_card ? null : clip?.label || '?');
  if (clip?.has_card) el.style.backgroundImage = `url("/api/clips/${clip.id}/card?v=${clip.media_revision || 0}")`;
  return el;
}
