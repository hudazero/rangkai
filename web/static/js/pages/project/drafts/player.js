import { activeAt, advance, cameraAt, endOf, fade, fadeLevel, overlap, span } from './layers.js';

export function timelinePlayer(h, projectID, onPlay) {
  const makeVideo = () => h('video', { playsinline: true, preload: 'auto', hidden: true });
  let current = makeVideo();
  let next = makeVideo();
  const overlay = makeVideo();
  overlay.className = 'tl-overlay';
  const videos = [current, next, overlay];
  const caption = h('div', { class: 'tl-caption' });
  const title = h('div', { class: 'tl-title' });
  const shade = h('div', { class: 'tl-fade', hidden: true });
  const stage = h('div', { class: 'tl-stage' }, videos, shade, title, caption);
  const status = h('div', { class: 'muted small', role: 'status' });
  const play = h('button', { onclick: toggle }, 'Putar');
  const scrub = h('input', { type: 'range', min: 0, step: 1, value: 0, 'aria-label': 'Posisi draf',
    oninput: () => seek(Number(scrub.value), false) });
  const time = h('output', { class: 'small' });
  const el = h('div', { class: 'tl-player', hidden: true }, stage,
    h('div', { class: 'tl-row' }, play, scrub, time), status);

  let list = [], clips, fps, total, index = -1, frame = 0;
  let playing = false, pending = 0, generation = 0, stopAt = 0;
  let loadedLayer, visibleTitle;
  const source = (cut) => '/api/projects/' + projectID + '/clips/' + cut.clip_id + '/media?rev=' + cut.media_revision + '&gain=' + (cut.source_gain_db || 0);

  function prepare(video, cut, position) {
    video.pause();
    video.muted = true;
    video.hidden = true;
    video.style.opacity = '';
    video.style.transform = '';
    video.onloadedmetadata = null;
    if (!cut) {
      if (video.hasAttribute('src')) {
        video.removeAttribute('src');
        video.load();
      }
      return;
    }
    const src = source(cut);
    if (video.getAttribute('src') !== src || video.error) video.src = src;
    const place = () => {
      video.onloadedmetadata = null;
      if (Math.abs(video.currentTime - position / fps) > 0.001) video.currentTime = position / fps;
      if (video === current) {
        video.muted = cut.volume === 0;
        video.volume = cut.volume;
        video.hidden = false;
        sync();
      }
    };
    if (video.readyState >= 1) place();
    else video.onloadedmetadata = place;
  }

  function pause() {
    generation++;
    playing = false;
    stopAt = 0;
    play.textContent = 'Putar';
    cancelAnimationFrame(pending);
    for (const v of videos) v.pause();
  }

  function stopWithError(message) {
    pause();
    status.textContent = message;
  }

  function start(video) {
    if (!video.paused || video.ended) return;
    const token = generation;
    video.play().catch((e) => {
      if (token === generation && e.name !== 'AbortError') {
        stopWithError('Video gagal diputar. Periksa klip lalu tekan Putar lagi.');
      }
    });
  }

  function showPosition() {
    scrub.value = frame;
    time.textContent = (frame / fps).toFixed(2) + ' / ' + (total / fps).toFixed(2) + ' dtk';
    const base = list[index];
    const switchAt = base.at + span(base) - Math.floor(overlap(base) / 2);
    const seg = frame >= switchAt && overlap(base) ? list[index + 1] : base;
    const local = Math.min(frame - seg.at, span(seg) - 1);
    const heading = seg.titles.find((l) => activeAt(l, local));
    if (heading !== visibleTitle) {
      visibleTitle = heading;
      title.textContent = heading?.text || '';
      title.dataset.position = heading?.position || '';
      title.dataset.style = heading?.style || '';
    }
    const t = (seg.in_frame + local) / fps;
    const line = clips.get(seg.clip_id)?.transcript_segments?.find((s) => s.start <= t && t < s.end);
    const text = line?.text || '';
    if (caption.textContent !== text) caption.textContent = text;
  }

  function syncOverlay(seg, local, force = false) {
    const layer = seg.overlays.find((l) => endOf(l) > local);
    const visible = !!layer && local >= layer.start_frame;
    const at = layer ? layer.in_frame + Math.max(0, local - layer.start_frame) : 0;
    if (layer !== loadedLayer || force) {
      loadedLayer = layer;
      overlay.dataset.position = layer?.position || 'full';
      overlay.style.setProperty('--tl-inset-size', (layer?.width_pct || 100) + '%');
      prepare(overlay, layer, at);
    }
    if (!visible && !overlay.paused) overlay.pause();
    if (visible && overlay.readyState >= 1 && !overlay.seeking) {
      const target = at / fps;
      if (Math.abs(overlay.currentTime - target) > (playing ? 2 : 0.5) / fps) overlay.currentTime = target;
    }
    overlay.hidden = !visible || current.hidden || overlay.readyState < 2;
    return visible;
  }

  function syncEffects(seg, local) {
    current.style.transform = cameraAt(seg, local);
    const level = fadeLevel(seg, local);
    shade.hidden = level === 1;
    shade.style.opacity = 1 - level;
    const incoming = list[index + 1];
    const mixed = overlap(seg) > 0 && local >= advance(seg);
    const delta = local - advance(seg);
    const ratio = mixed ? delta / overlap(seg) : 0;
    current.volume = seg.volume * (1 - ratio);
    if (!mixed) {
      next.hidden = true;
      next.muted = true;
      if (!next.paused) next.pause();
      return false;
    }
    const target = (incoming.in_frame + delta) / fps;
    if (next.readyState >= 1 && !next.seeking && Math.abs(next.currentTime - target) > (playing ? 1.5 : .5) / fps) {
      next.currentTime = target;
    }
    next.style.transform = cameraAt(incoming, delta);
    next.style.opacity = ratio;
    next.hidden = next.readyState < 2;
    next.volume = incoming.volume * ratio;
    next.muted = incoming.volume === 0;
    return true;
  }

  function advancePlayback() {
    const boundary = list[index].at + span(list[index]);
    if (next.paused || next.seeking || next.readyState < 2) return seek(boundary, true, stopAt);
    current.pause();
    [current, next] = [next, current];
    index++;
    frame = boundary;
    current.hidden = false;
    current.style.opacity = '';
    current.style.zIndex = 0;
    current.volume = list[index].volume;
    next.style.zIndex = 1;
    prepare(next, list[index + 1], list[index + 1]?.in_frame);
    showPosition();
    sync();
  }

  function sync() {
    cancelAnimationFrame(pending);
    if (index < 0 || current.hidden || frame === total) return;
    const seg = list[index];
    if (!current.seeking && (current.readyState >= 2 || current.ended)) {
      const at = Math.floor(current.currentTime * fps + 0.0001);
      if (playing && stopAt && seg.at + (current.ended ? span(seg) : at - seg.in_frame) >= stopAt) {
        return seek(stopAt - 1, false);
      }
      if (playing && (at >= seg.out_frame || current.ended)) {
        if (index + 1 < list.length) return advancePlayback();
        pause();
        current.currentTime = (seg.out_frame - 1) / fps;
        frame = total;
        status.textContent = 'Selesai';
        showPosition();
        caption.textContent = '';
        return;
      }
      const pos = seg.at + Math.max(0, Math.min(span(seg) - 1, at - seg.in_frame));
      if (frame !== pos) {
        frame = pos;
        showPosition();
      }
    }
    const local = frame - seg.at;
    const visible = syncOverlay(seg, local);
    const mixed = syncEffects(seg, local);
    const waiting = (v) => v.seeking || v.readyState < 2;
    if (current.error || (visible && overlay.error) || (mixed && next.error)) return stopWithError('Media tidak tersedia. Periksa revisi klip.');
    if (waiting(current) || (visible && waiting(overlay)) || (mixed && waiting(next))) {
      current.pause();
      next.pause();
      overlay.pause();
      status.textContent = 'Memuat video…';
    } else {
      const text = mixed ? 'Dissolve · ' + clips.get(seg.clip_id).label + ' → ' + clips.get(list[index + 1].clip_id).label
        : 'Segmen ' + (index + 1) + ' dari ' + list.length + ' · ' + clips.get(seg.clip_id).label;
      if (status.textContent !== text) status.textContent = text;
      if (playing) {
        start(current);
        if (mixed) start(next);
        if (visible) start(overlay);
      }
    }
    if (playing) pending = requestAnimationFrame(sync);
  }

  function seek(to, run, until = 0) {
    if (!list.length) return;
    pause();
    stopAt = until;
    frame = Math.min(Math.max(0, to), total - 1);
    const dest = list.findIndex((s) => frame < s.at + span(s));
    const swap = dest === index + 1 && index >= 0;
    if (swap) [current, next] = [next, current];
    index = dest;
    const seg = list[index];
    playing = run;
    play.textContent = run ? 'Jeda' : 'Putar';
    status.textContent = 'Memuat video…';
    showPosition();
    current.hidden = true;
    current.style.zIndex = 0;
    next.style.zIndex = 1;
    const incoming = list[index + 1];
    prepare(next, incoming, incoming ? incoming.in_frame + Math.max(0, frame - incoming.at) : 0);
    syncOverlay(seg, frame - seg.at, true);
    prepare(current, seg, seg.in_frame + frame - seg.at);
  }

  function toggle() {
    if (playing) return pause();
    onPlay();
    seek(frame === total ? 0 : frame, true);
  }

  function clear() {
    pause();
    index = -1;
    list = [];
    loadedLayer = visibleTitle = undefined;
    title.textContent = '';
    el.hidden = true;
    for (const v of videos) prepare(v, null);
  }

  for (const v of videos) {
    v.oncanplay = v.onseeked = v.onended = v.ontimeupdate = () => {
      if (v === current || v === overlay || (v === next && frame >= list[index + 1]?.at)) sync();
    };
    v.onerror = () => {
      if (index >= 0 && (v === current || (v === next && frame >= list[index + 1]?.at) || (v === overlay && loadedLayer && activeAt(loadedLayer, frame - list[index].at)))) {
        stopWithError('Media tidak tersedia. Periksa revisi klip.');
      }
    };
  }

  const onVisibility = () => { if (document.hidden) pause(); };
  document.addEventListener('visibilitychange', onVisibility);
  return {
    el, pause, clear,
    showSubtitles(show) { caption.hidden = !show; },
    set(segments, project, media, at = frame) {
      clips = media;
      fps = project.fps;
      total = 0;
      list = segments.map((s, i) => {
        const at = total;
        total += advance(s);
        const overlays = (s.layers || []).filter((l) => l.type === 'video').sort((a, b) => a.start_frame - b.start_frame);
        const titles = (s.layers || []).filter((l) => l.type === 'text');
        return { ...s, at, overlays, titles, fadeIn: Math.ceil(fade(segments[i - 1]) / 2) };
      });
      el.hidden = false;
      stage.style.aspectRatio = project.width + ' / ' + project.height;
      stage.style.maxWidth = Math.round(330 * project.width / project.height) + 'px';
      const bottomTitle = list.some((s) => s.titles.some((l) => l.position === 'bottom'));
      stage.style.setProperty('--tl-caption-bottom', bottomTitle ? '28%' : project.height > project.width ? '22%' : '8%');
      scrub.max = total;
      seek(at, false);
    },
    jump(i, offset) { seek(list[i].at + (offset ?? overlap(list[i - 1])), false); },
    previewJoin(i, seconds) {
      onPlay();
      const seg = list[i], incoming = list[i + 1];
      const margin = Math.round(fps * seconds);
      const first = Math.max(seg.at + overlap(list[i - 1]), incoming.at - margin);
      const last = Math.min(incoming.at + advance(incoming), seg.at + span(seg) + margin);
      seek(first, true, last);
    },
    localFrame(i) {
      const s = list[i];
      return s && frame >= s.at && frame < s.at + span(s) ? frame - s.at : 0;
    },
    dispose() {
      document.removeEventListener('visibilitychange', onVisibility);
      clear();
    },
  };
}
