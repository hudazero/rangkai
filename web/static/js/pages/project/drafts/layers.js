export const span = (cut) => cut.type === 'text' ? cut.duration_frames : cut.out_frame - cut.in_frame;
export const endOf = (layer) => layer.start_frame + span(layer);
export const activeAt = (layer, local) => layer.start_frame <= local && local < endOf(layer);
export const videoPositions = {
  full: 'Layar penuh', 'top-left': 'Kiri atas', 'top-right': 'Kanan atas',
  'bottom-left': 'Kiri bawah', 'bottom-right': 'Kanan bawah',
};
export const textPositions = { top: 'Atas', center: 'Tengah', bottom: 'Bawah' };
export const textStyles = { headline: 'Judul', badge: 'Sorotan', cta: 'Ajakan' };

export const cameraNames = {
  none: 'Kamera tetap', 'zoom-in': 'Zoom masuk', 'zoom-out': 'Zoom keluar',
  'pan-left': 'Pan ke kiri', 'pan-right': 'Pan ke kanan', 'pan-up': 'Pan ke atas', 'pan-down': 'Pan ke bawah',
};
export const focusNames = { center: 'Tengah', top: 'Atas', bottom: 'Bawah', left: 'Kiri', right: 'Kanan',
  'top-left': 'Kiri atas', 'top-right': 'Kanan atas', 'bottom-left': 'Kiri bawah', 'bottom-right': 'Kanan bawah' };
export const transitionNames = { cut: 'Potong langsung', fade: 'Pudar lewat hitam', dissolve: 'Dissolve' };
export const overlap = (s) => s?.transition?.type === 'dissolve' ? s.transition.frames : 0;
export const fade = (s) => s?.transition?.type === 'fade' ? s.transition.frames : 0;
export const advance = (s) => span(s) - overlap(s);

export function transitionLimit(a, b, fps, type) {
  if (!a || !b) return 0;
  let max = Math.min(fps, Math.floor(span(a) / 2), Math.floor(span(b) / 2));
  if (type === 'dissolve') {
    for (const l of a.layers || []) max = Math.min(max, span(a) - endOf(l));
    for (const l of b.layers || []) max = Math.min(max, l.start_frame);
  }
  return max;
}

export function speechAtEdge(clip, s, start, end, fps) {
  if (s.volume === 0 || clip.has_audio === false) return false;
  if (clip.transcript_status !== 'done' || !clip.transcript_segments?.length) return null;
  return clip.transcript_segments.some((line) => line.start < end / fps && line.end > start / fps);
}

export function automaticTransition(a, b, fps, clips, reviews) {
  const left = clips.get(a.clip_id), right = clips.get(b.clip_id);
  if (!left || !right || a.clip_id === b.clip_id || Math.min(span(a), span(b)) < fps * .6) return null;
  const moving = (s, edge) => {
    const motion = reviews?.[s.clip_id]?.gerak;
    return motion?.aktif >= 55 || motion?.peralihan?.some((t) => Math.abs(t * fps - edge) < fps * .3);
  };
  if (moving(a, a.out_frame) || moving(b, b.in_frame)) return null;
  const n = Math.min(transitionLimit(a, b, fps, 'dissolve'), Math.round(fps * .35));
  const window = Math.max(n, Math.round(fps * .15));
  const end = speechAtEdge(left, a, a.out_frame - window, a.out_frame, fps);
  const start = speechAtEdge(right, b, b.in_frame, b.in_frame + window, fps);
  if (end || start) return null;
  if (n >= Math.max(2, Math.round(fps * .15)) && end === false && start === false) {
    return { type: 'dissolve', frames: n };
  }
  const frames = Math.min(transitionLimit(a, b, fps, 'fade'), Math.round(fps * .24));
  return frames >= 2 && left.segment !== right.segment ? { type: 'fade', frames } : null;
}

export function cameraAt(seg, local) {
  const camera = seg.camera;
  if (!camera) return '';
  const p = span(seg) > 1 ? .5 - .5 * Math.cos(Math.PI * local / (span(seg) - 1)) : 1;
  const focus = camera.focus || 'center';
  let x = focus.endsWith('left') ? 0 : focus.endsWith('right') ? 1 : .5;
  let y = focus.startsWith('top') ? 0 : focus.startsWith('bottom') ? 1 : .5;
  let scale = camera.amount_pct / 100;
  switch (camera.type) {
    case 'zoom-in': scale *= p; break;
    case 'zoom-out': scale *= 1 - p; break;
    case 'pan-left': x = 1 - p; break;
    case 'pan-right': x = p; break;
    case 'pan-up': y = 1 - p; break;
    case 'pan-down': y = p; break;
  }
  return 'translate(' + (-100 * x * scale) + '%, ' + (-100 * y * scale) + '%) scale(' + (1 + scale) + ')';
}

export function fadeLevel(seg, local) {
  const head = seg.fadeIn, tail = Math.floor(fade(seg) / 2);
  if (head && local < head) return local / head;
  if (tail && local >= span(seg) - tail) return (span(seg) - 1 - local) / tail;
  return 1;
}

export function freeSpan(seg, type, start, except) {
  let end = span(seg);
  for (const layer of seg.layers || []) {
    if (layer === except || layer.type !== type || endOf(layer) <= start) continue;
    end = Math.min(end, layer.start_frame);
  }
  return Math.max(0, end - start);
}

export function insertionPoint(seg, type, preferred, first = 0) {
  if (preferred >= first && preferred < advance(seg) && freeSpan(seg, type, preferred)) return preferred;
  const ends = (seg.layers || []).filter((l) => l.type === type).map(endOf).sort((a, b) => a - b);
  const choices = [first, ...ends].filter((n) => n >= first && n < advance(seg) && freeSpan(seg, type, n));
  return choices.find((n) => n >= preferred) ?? choices[0];
}
