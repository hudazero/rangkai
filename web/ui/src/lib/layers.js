export const span = (cut) => (cut.type === 'text' ? cut.duration_frames : cut.out_frame - cut.in_frame);
export const endOf = (layer) => layer.start_frame + span(layer);
export const activeAt = (layer, local) => layer.start_frame <= local && local < endOf(layer);
export const transitionNames = { cut: 'Potong langsung', fade: 'Pudar lewat hitam', dissolve: 'Dissolve' };
export const overlap = (s) => (s?.transition?.type === 'dissolve' ? s.transition.frames : 0);
export const fade = (s) => (s?.transition?.type === 'fade' ? s.transition.frames : 0);
export const advance = (s) => span(s) - overlap(s);

export function cameraAt(seg, local) {
  const camera = seg.camera;
  if (!camera) return '';
  const p = span(seg) > 1 ? 0.5 - 0.5 * Math.cos((Math.PI * local) / (span(seg) - 1)) : 1;
  const focus = camera.focus || 'center';
  let x = focus.endsWith('left') ? 0 : focus.endsWith('right') ? 1 : 0.5;
  let y = focus.startsWith('top') ? 0 : focus.startsWith('bottom') ? 1 : 0.5;
  let scale = camera.amount_pct / 100;
  switch (camera.type) {
    case 'zoom-in': scale *= p; break;
    case 'zoom-out': scale *= 1 - p; break;
    case 'pan-left': x = 1 - p; break;
    case 'pan-right': x = p; break;
    case 'pan-up': y = 1 - p; break;
    case 'pan-down': y = p; break;
  }
  return `translate(${-100 * x * scale}%, ${-100 * y * scale}%) scale(${1 + scale})`;
}

export function fadeLevel(seg, local) {
  const head = seg.fadeIn;
  const tail = Math.floor(fade(seg) / 2);
  if (head && local < head) return local / head;
  if (tail && local >= span(seg) - tail) return (span(seg) - 1 - local) / tail;
  return 1;
}
