const span = (cut) => cut.type === 'text' ? cut.duration_frames : cut.out_frame - cut.in_frame;
const endOf = (layer) => layer.start_frame + span(layer);
const activeAt = (layer, local) => layer.start_frame <= local && local < endOf(layer);
const videoPositions = {
  full: 'Layar penuh', 'top-left': 'Kiri atas', 'top-right': 'Kanan atas',
  'bottom-left': 'Kiri bawah', 'bottom-right': 'Kanan bawah',
};
const textPositions = { top: 'Atas', center: 'Tengah', bottom: 'Bawah' };
const textStyles = { headline: 'Judul', badge: 'Sorotan', cta: 'Ajakan' };

const cameraNames = {
  none: 'Kamera tetap', 'zoom-in': 'Zoom masuk', 'zoom-out': 'Zoom keluar',
  'pan-left': 'Pan ke kiri', 'pan-right': 'Pan ke kanan', 'pan-up': 'Pan ke atas', 'pan-down': 'Pan ke bawah',
};
const focusNames = { center: 'Tengah', top: 'Atas', bottom: 'Bawah', left: 'Kiri', right: 'Kanan',
  'top-left': 'Kiri atas', 'top-right': 'Kanan atas', 'bottom-left': 'Kiri bawah', 'bottom-right': 'Kanan bawah' };
const transitionNames = { cut: 'Potong langsung', fade: 'Pudar lewat hitam', dissolve: 'Dissolve' };
const overlap = (s) => s?.transition?.type === 'dissolve' ? s.transition.frames : 0;
const fade = (s) => s?.transition?.type === 'fade' ? s.transition.frames : 0;
const advance = (s) => span(s) - overlap(s);

function transitionLimit(a, b, fps, type) {
  if (!a || !b) return 0;
  let max = Math.min(fps, Math.floor(span(a) / 2), Math.floor(span(b) / 2));
  if (type === 'dissolve') {
    for (const l of a.layers || []) max = Math.min(max, span(a) - endOf(l));
    for (const l of b.layers || []) max = Math.min(max, l.start_frame);
  }
  return max;
}

function speechAtEdge(clip, s, start, end, fps) {
  if (s.volume === 0 || clip.has_audio === false) return false;
  if (clip.transcript_status !== 'done' || !clip.transcript_segments?.length) return null;
  return clip.transcript_segments.some((line) => line.start < end / fps && line.end > start / fps);
}

function automaticTransition(a, b, fps, clips, reviews) {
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

function cameraAt(seg, local) {
  const camera = seg.camera;
  if (!camera) return '';
  const p = .5 - .5 * Math.cos(Math.PI * local / (span(seg) - 1));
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

function fadeLevel(seg, local) {
  const head = seg.fadeIn, tail = Math.floor(fade(seg) / 2);
  if (head && local < head) return local / head;
  if (tail && local >= span(seg) - tail) return (span(seg) - 1 - local) / tail;
  return 1;
}

function freeSpan(seg, type, start, except) {
  let end = span(seg);
  for (const layer of seg.layers || []) {
    if (layer === except || layer.type !== type || endOf(layer) <= start) continue;
    end = Math.min(end, layer.start_frame);
  }
  return Math.max(0, end - start);
}

function insertionPoint(seg, type, preferred, first = 0) {
  if (preferred >= first && preferred < advance(seg) && freeSpan(seg, type, preferred)) return preferred;
  const ends = (seg.layers || []).filter((l) => l.type === type).map(endOf).sort((a, b) => a - b);
  const choices = [first, ...ends].filter((n) => n >= first && n < advance(seg) && freeSpan(seg, type, n));
  return choices.find((n) => n >= preferred) ?? choices[0];
}

function timelineCaptions(list, fps, captions) {
  const out = [];
  list.forEach((s, i) => {
    const begin = (s.in_frame + Math.floor((overlap(list[i - 1]) + 1) / 2)) / fps;
    const end = (s.out_frame - Math.floor(overlap(s) / 2)) / fps;
    const offset = (s.at - s.in_frame) / fps;
    for (const line of captions[s.clip_id] || []) {
      const from = Math.max(begin, line.start) + offset, to = Math.min(end, line.end) + offset;
      if (to > from) out.push({ from: Math.round(from * 100) * 10, to: Math.round(to * 100) * 10, text: line.text });
    }
  });
  return out;
}

export function timelinePlayer(h, projectID, onPlay, { height = 330, onUpdate = () => {} } = {}) {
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
  const play = h('button', { type: 'button', onclick: toggle }, 'Putar');
  const scrub = h('input', { type: 'range', min: 0, step: 1, value: 0, 'aria-label': 'Posisi draf',
    oninput: () => seek(Number(scrub.value), false) });
  const time = h('output', { class: 'small' });
  const el = h('div', { class: 'tl-player', hidden: true }, stage,
    h('div', { class: 'tl-row' }, play, scrub, time), status);

  let list = [], clips, fps, total = 0, index = -1, frame = 0;
  let captions = {}, lines = [];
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

  function report(text, kind = '') {
    if (status.textContent !== text) status.textContent = text;
    status.dataset.kind = kind;
  }

  function setPlaying(run) {
    playing = run;
    play.textContent = run ? 'Jeda' : 'Putar';
  }

  function halt() {
    generation++;
    setPlaying(false);
    stopAt = 0;
    cancelAnimationFrame(pending);
    for (const v of videos) v.pause();
  }

  function pause() {
    halt();
    onUpdate();
  }

  function stopWithError(message) {
    pause();
    report(message, 'error');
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
    drawCaption();
    onUpdate();
  }

  function drawCaption() {
    const ms = Math.floor(frame * (1 / fps) * 1000);
    const text = frame === total ? '' : lines.filter((l) => l.from <= ms && ms < l.to).map((l) => l.text).reverse().join('\n');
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
        halt();
        current.currentTime = (seg.out_frame - 1) / fps;
        frame = total;
        report('Selesai');
        showPosition();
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
      report('Memuat video…', 'loading');
    } else {
      report(mixed ? 'Dissolve · ' + clips.get(seg.clip_id).label + ' → ' + clips.get(list[index + 1].clip_id).label
        : 'Segmen ' + (index + 1) + ' dari ' + list.length + ' · ' + clips.get(seg.clip_id).label);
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
    halt();
    stopAt = until;
    frame = Math.min(Math.max(0, to), total - 1);
    const dest = list.findIndex((s) => frame < s.at + span(s));
    const swap = dest === index + 1 && index >= 0;
    if (swap) [current, next] = [next, current];
    index = dest;
    const seg = list[index];
    setPlaying(run);
    report('Memuat video…', 'loading');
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
    run();
  }

  function run(from = frame, until = 0) {
    onPlay();
    seek(from >= total ? 0 : from, true, until);
  }

  function clear(message = '') {
    halt();
    index = -1;
    list = [];
    lines = [];
    frame = total = 0;
    caption.textContent = '';
    report(message, message ? 'empty' : '');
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
    el, stage, status, pause, clear, toggle, run,
    playing: () => playing,
    time: () => fps ? (frame + .001) / fps : 0,
    seek: (to) => seek(to, playing),
    showSubtitles(show) { caption.hidden = !show; },
    captions(map) {
      captions = map || {};
      if (!list.length) return;
      lines = timelineCaptions(list, fps, captions);
      drawCaption();
    },
    set(segments, project, media, at = frame, play = false) {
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
      lines = timelineCaptions(list, fps, captions);
      index = -1;
      el.hidden = false;
      stage.style.aspectRatio = project.width + ' / ' + project.height;
      stage.style.maxWidth = Math.round(height * project.width / project.height) + 'px';
      const bottomTitle = list.some((s) => s.titles.some((l) => l.position === 'bottom'));
      stage.style.setProperty('--tl-caption-bottom', bottomTitle ? '28%' : project.height > project.width ? '22%' : '8%');
      scrub.max = total;
      seek(at, play);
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

const arcBody = { menepati: 'ditepati', sebagian: 'ditepati sebagian', meleset: 'belum dijawab' };
const arcCTA = { nyambung: 'terhubung', lemah: 'kurang terhubung', lepas: 'tidak terhubung' };

function draftRanking({ h, api, endpoint, button, row, openDraft }) {
  const aspectNames = { hook: 'Hook', cerita: 'Cerita', visual: 'Visual', retensi: 'Retensi',
    pesan: 'Pesan', sinkron: 'Audio dan gambar', cta: 'CTA', potongan: 'Potongan' };
  const choices = h('div', { class: 'tl-rank-picks' });
  const status = h('span', { class: 'muted small', role: 'status' });
  const results = h('div', { class: 'tl-rank-results' });
  const checkVisual = h('input', { type: 'checkbox', checked: true, onchange: () => reset() });
  const submit = button('Nilai pilihan', rank);
  const cancel = button('Batalkan', () => stop('Penilaian dibatalkan.'), { hidden: true });
  const note = h('div', { class: 'muted small' });
  const el = h('details', { class: 'tl-ranking', hidden: true },
    h('summary', {}, 'Ranking draf AI'), note, choices,
    h('label', { class: 'check' }, checkVisual, 'Cek gambar sambungan pada 5 draf teratas yang memiliki sambungan'),
    h('div', { class: 'small muted' }, 'Jika dicentang, AI menerima hingga 12 pasangan gambar dalam 3 lembar. Penilaian gambar bisa menambah biaya.'),
    row(submit, cancel, status), results);
  let data, pending, lookup, timer, running = false, restored = false, basis, menu, sources;
  const picked = new Map();
  const selection = () => data.drafts.filter((d) => picked.get(d.draft_id) === d.revision);
  function controls() {
    const count = picked.size, busy = !!pending || running;
    submit.textContent = busy ? 'Menilai…' : 'Nilai pilihan (' + count + ')';
    submit.disabled = busy || !count || count > data.draft_rank_limit || !!basis;
    cancel.hidden = !busy;
    choices.inert = busy;
    checkVisual.disabled = busy;
  }
  function reset(message = '') {
    basis = null;
    sources = null;
    results.replaceChildren();
    status.textContent = message;
    controls();
  }
  function drawChoices() {
    const previous = new Map(picked);
    picked.clear();
    choices.replaceChildren(...data.drafts.map((d) => {
      const checkbox = h('input', { type: 'checkbox', onchange() {
        if (checkbox.checked && picked.size >= data.draft_rank_limit) {
          checkbox.checked = false;
          status.textContent = 'Maksimal ' + data.draft_rank_limit + ' draf per penilaian.';
          return;
        }
        if (checkbox.checked) picked.set(d.draft_id, d.revision);
        else picked.delete(d.draft_id);
        reset();
      } });
      if (previous.get(d.draft_id) === d.revision) {
        checkbox.checked = true;
        picked.set(d.draft_id, d.revision);
      }
      return h('label', { class: 'check' }, checkbox, d.name + ' · D' + d.draft_id + '-v' + d.revision);
    }));
    note.textContent = 'Pilih hingga ' + data.draft_rank_limit + ' revisi tersimpan. AI menilai transkrip, teks, dan metadata yang tersedia tanpa render. Hasil tersimpan dan dipakai lagi selama draf dan bahannya tidak berubah.';
    controls();
  }
  function show(ranks) {
    const drafts = new Map(data.drafts.map((d) => [d.draft_id, d]));
    results.replaceChildren(...ranks.map((r, i) => {
      const d = drafts.get(r.draft_id);
      const heading = (i + 1) + '. ' + r.score + '/100' + (r.provisional ? ' (sementara)' : '') +
        ' · bukti ' + r.evidence + '% · ' + d.name + ' · D' + d.draft_id + '-v' + d.revision;
      const open = (index, join = false) => openDraft(d.draft_id, d.revision, index, join);
      const breakdown = Object.entries(aspectNames).map(([key, name]) => name + ' ' + (r.aspects?.[key] ?? '—'));
      const joins = r.joins || [];
      const scored = joins.filter((j) => j.score != null).length;
      const issues = r.arc?.issues || [];
      const story = [
        r.arc?.summary && 'Alur: ' + r.arc.summary,
        r.arc?.promise && 'Janji pembuka: “' + r.arc.promise + '”' + (arcBody[r.arc.body] ? ' (' + arcBody[r.arc.body] + ')' : ''),
        arcCTA[r.arc?.cta] && 'CTA ' + arcCTA[r.arc.cta] + ' dengan isi',
      ].filter(Boolean);
      return h('div', { class: 'tl-rank-item' }, row(h('strong', {}, heading),
        button('Buka draf', () => open(0)),
        r.review_segment && !issues.some((is) => is.segment === r.review_segment) ? button('Cek segmen ' + r.review_segment, () => open(r.review_segment - 1)) : null),
      h('span', {}, r.reason),
      story.length > 0 && h('span', { class: 'muted' }, story.join(' · ')),
      issues.map((is) => row(
        button('Cek segmen ' + is.segment, () => open(is.segment - 1)),
        h('span', {}, (is.other_segment ? 'Segmen ' + Math.min(is.segment, is.other_segment) + ' dan ' + Math.max(is.segment, is.other_segment) + ': ' : '') +
          is.reason + (is.visual ? ' (dari deskripsi gambar)' : '')))),
      r.warnings?.length && h('span', { class: 'muted' }, 'Cek dulu · ' + r.warnings.join(' · ')),
      r.provisional && h('span', { class: 'muted small' }, 'Bukti belum cukup, jadi draf ini ditempatkan setelah draf yang buktinya lebih lengkap.'),
      r.aspects && h('span', { class: 'muted small' }, breakdown.join(' · ')),
      joins.length ? h('details', { class: 'tl-join-review' },
        h('summary', {}, 'Gambar sambungan · ' + scored + '/' + r.join_count + ' dinilai'),
        h('span', { class: 'muted small' }, r.visual_updated
          ? 'Nilai sambungan sudah diperhitungkan dalam skor visual.'
          : 'Bukti belum cukup untuk memperbarui skor keseluruhan.'),
        joins.map((j) => row(
          button('Putar ' + j.after + ' → ' + (j.after + 1), () => open(j.after - 1, true)),
          h('strong', {}, j.score == null ? 'Belum pasti' : j.score + '/100'),
          h('span', {}, j.reason)))) : null);
    }));
  }
  function accept(result, message) {
    sources = new Set(result.clip_ids);
    basis = evidenceKey(data, sources);
    show(result.ranks);
    status.textContent = message + ' Tanda — berarti aspek tidak dinilai.';
  }
  async function rank() {
    if (submit.disabled) return;
    const drafts = selection().map(({ draft_id, revision }) => ({ draft_id, revision }));
    lookup?.abort();
    const request = pending = new AbortController();
    status.textContent = checkVisual.checked ? 'Menilai cerita dan memeriksa gambar sambungan…' : 'Menilai cerita dan metadata…';
    controls();
    try {
      const result = await api('POST', endpoint + '/rank', { drafts, check_visual: checkVisual.checked }, request.signal);
      if (!request.signal.aborted) accept(result, 'Urutan untuk revisi terpilih.');
    } catch (e) {
      if (!request.signal.aborted) {
        pending = null;
        reset(e.message);
        if (!e.status || e.status === 409) restore();
      }
    } finally {
      if (pending === request) pending = null;
      controls();
    }
  }
  async function stop(message) {
    clearTimeout(timer);
    lookup?.abort();
    pending?.abort();
    const request = pending = new AbortController();
    reset(message);
    try {
      await api('DELETE', endpoint + '/rank', undefined, request.signal);
      running = false;
    } catch (e) {
      if (!request.signal.aborted) status.textContent = e.message;
    } finally {
      if (pending === request) pending = null;
      controls();
      if (running && !request.signal.aborted) timer = setTimeout(restore, 3000);
    }
  }
  async function restore() {
    clearTimeout(timer);
    lookup?.abort();
    const request = lookup = new AbortController();
    let last;
    try {
      last = await api('GET', endpoint + '/rank', undefined, request.signal);
    } catch {
      if (running && !request.signal.aborted) timer = setTimeout(restore, 3000);
      return;
    }
    if (request.signal.aborted || pending) return;
    const waited = running;
    running = last.running;
    const usable = last.ranks && last.drafts.every((ref) => data.drafts.some((d) => d.draft_id === ref.draft_id && d.revision === ref.revision)) &&
      (!picked.size || picked.size === last.drafts.length && last.drafts.every((ref) => picked.get(ref.draft_id) === ref.revision));
    if (running) {
      status.textContent = 'Penilaian sebelumnya masih berjalan…';
      timer = setTimeout(restore, 3000);
    } else if (usable && !basis) {
      for (const ref of last.drafts) picked.set(ref.draft_id, ref.revision);
      drawChoices();
      checkVisual.checked = last.check_visual;
      accept(last, 'Hasil terakhir dimuat tanpa memanggil AI lagi.');
    } else if (waited) {
      reset('Penilaian sebelumnya selesai. Pilih draf untuk menilai lagi.');
    }
    controls();
  }
  return {
    el,
    sync(fresh, key) {
      data = fresh;
      el.hidden = !data.draft_rank_limit || !data.drafts.length;
      if (((pending || basis) && selection().length !== picked.size) || (basis && basis !== evidenceKey(data, sources))) {
        (pending ? stop : reset)('Revisi atau bahan berubah. Pilih revisi terbaru dan nilai ulang.');
      }
      if (menu !== key) {
        menu = key;
        drawChoices();
      }
      if (!restored && !el.hidden) {
        restored = true;
        restore();
      }
    },
    dispose() {
      clearTimeout(timer);
      running = false;
      lookup?.abort();
      pending?.abort();
    },
  };
}

function evidenceKey(data, ids) {
  return JSON.stringify(data.clips.filter((c) => ids.has(c.id)).map((c) => [c.id, c.status, c.duplicate_of, c.media_revision,
    c.edit_gain_db, c.transcript_status, c.transcript_segments, data.ai_reviews?.[c.id]]));
}

function visionText(v) {
  if (!v || v.done >= v.total) return '';
  if (v.off) return 'Model AI tidak menerima gambar. Draf dinilai dari transkrip dan teks tanpa analisis visual.';
  const parts = [];
  if (v.done + v.failed < v.total) parts.push('Analisis visual: ' + v.done + ' dari ' + v.total + ' klip siap.');
  if (v.failed) parts.push(v.failed + ' klip gagal dianalisis visual. Coba lagi lewat Susun dengan AI.');
  return parts.join(' ');
}

function applyJoinCuts(segments, changes) {
  for (const cut of changes) {
    const a = segments[cut.after - 1], b = segments[cut.after];
    const shift = cut.in_frame - b.in_frame;
    a.out_frame = cut.out_frame;
    b.in_frame = cut.in_frame;
    for (const layer of b.layers || []) layer.start_frame -= shift;
  }
}

export function draftPanel(projectID, { h, api, toast, refresh, closePlayer, suggest, previewSeconds }) {
  const endpoint = '/api/projects/' + projectID + '/drafts';
  const button = (text, onclick, attrs = {}) => h('button', { type: 'button', onclick, ...attrs }, text);
  const row = (...nodes) => h('div', { class: 'tl-row' }, nodes);
  const option = (value, text) => h('option', { value }, text);
  const player = timelinePlayer(h, projectID, closePlayer);
  const picker = h('select', { 'aria-label': 'Draf tersimpan', onchange: open });
  const name = h('input', { maxlength: 100, placeholder: 'Nama draf', 'aria-label': 'Nama draf', oninput: controls });
  const addPicker = h('select', { 'aria-label': 'Klip untuk ditambahkan' });
  const add = button('Tambah klip', () => change((cuts) => cuts.push(full(Number(addPicker.value))), segments.length));
  const automatic = button('Transisi otomatis', applyTransitions, { title: 'Sesuaikan sambungan dengan ucapan, gerakan, dan ruang kosong antarlapisan.' });
  const smartCut = button('Cari titik potong', findCuts, { title: 'Periksa akhir dan awal setiap pasangan klip tanpa render.' });
  const suggestions = h('div', { class: 'tl-cuts', hidden: true, role: 'status' });
  const ranking = draftRanking({ h, api, endpoint, button, row, openDraft });
  const aiEffects = button('Usulkan efek AI', () => {
    if (!saved || dirty()) return toast('Simpan perubahan draf dulu.', 'warn');
    player.pause();
    suggest('Periksa draf #' + saved.draft_id + ' revisi ' + saved.revision + ' dengan lihat_draf serta lihat_klip. Pilih transisi, zoom atau pan hanya jika sesuai dengan gerakan, posisi produk, teks, dan ucapan. Jelaskan pilihanmu dan ajukan variasi dengan efek_draf. Pertahankan susunan dan lapisan. Tanpa render.');
  }, { hidden: true, title: 'Simpan draf untuk meminta variasi efek dari Asisten.' });
  const undo = button('Urungkan', () => restore(past, future));
  const redo = button('Ulangi', () => restore(future, past));
  const save = button('Simpan draf', () => persist(false), { class: 'primary' });
  const render = button('Ekspor draf ini', exportDraft, { class: 'primary' });
  const subtitles = h('input', { type: 'checkbox', onchange() {
    player.showSubtitles(subtitles.checked);
    controls();
  } });
  const subLabel = h('label', { class: 'check' }, subtitles, 'Sertakan subtitle');
  const subNote = h('span', { class: 'muted small', role: 'status', hidden: true });
  const copy = button('Simpan salinan', () => persist(true));
  const remove = button('Hapus draf', destroy, { class: 'danger ghost' });
  const state = h('span', { class: 'muted small', role: 'status' });
  const warning = h('div', { class: 'error small', role: 'alert' });
  const strip = h('div', { class: 'tl-strip' });
  const details = h('div', { class: 'tl-details' });
  const editor = h('div', { class: 'tl-editor', hidden: true },
    row(name, undo, redo, button('Tutup', () => { if (canLeave()) reset(); })),
    row(addPicker, add, smartCut, automatic), strip, warning, suggestions,
    h('div', { class: 'tl-work' }, player.el, details),
    row(save, copy, aiEffects, remove, state), row(render, subLabel, subNote));
  const title = h('h2', {}, 'Draf video');
  const create = button('Draf baru', () => createFrom([]));
  const variants = h('select', { hidden: true, 'aria-label': 'Jumlah draf dari AI' },
    option(3, '3 alternatif'), option(2, '2 alternatif'), option(1, '1 draf'));
  const compose = button('Susun dengan AI', () => {
    if (data.ai_scoring) api('POST', endpoint + '/analyze').then(refresh, (e) => toast(e.message, 'warn'));
    const task = variants.value === '1' ? 'Susun satu draf baru.' :
      'Susun ' + variants.value + ' alternatif dalam satu usulan susun_alternatif. Bedakan pembuka, alur cerita atau potongan yang bermakna. Beri nama dan alasan tiap versi.';
    suggest(task + ' Gunakan klip siap di proyek ini. Periksa transkrip dan metadata visual. Rapikan sambungan dengan mempertimbangkan jeda suara dan gerakan. Ajukan untuk saya tinjau tanpa render.');
  }, { hidden: true, class: 'primary' });
  const vision = h('div', { class: 'muted small', role: 'status', hidden: true });
  const el = h('section', { class: 'card timeline', hidden: true },
    row(title, picker, create, variants, compose),
    h('div', { class: 'muted small' }, 'Susun klip dan coba potongan langsung. Perubahan hanya berlaku pada draf ini.'),
    vision, ranking.el, editor);

  let data, clips = new Map(), selected = 0, selectedLayer = -1, segments = [], saved, original;
  let busy = false, disposed = false, valid = false, mediaKey = '', menuKey = '';
  let cutBasis;
  const past = [], future = [];
  const fps = () => data.project.fps;
  const frames = (c) => Math.round(c.duration_sec * fps());
  const stale = (s) => s.type !== 'text' && (clips.get(s.clip_id)?.media_revision !== s.media_revision ||
    clips.get(s.clip_id)?.edit_gain_db !== (s.source_gain_db || 0));
  const full = (id) => {
    const c = clips.get(id);
    return { clip_id: id, media_revision: c.media_revision, source_gain_db: c.edit_gain_db, in_frame: 0, out_frame: frames(c), volume: 1 };
  };
  const inputs = () => JSON.stringify([name.value, segments]);
  const dirty = () => !editor.hidden && inputs() !== original;
  const canLeave = () => !busy && (!dirty() || confirm('Bỏ các thay đổi chưa lưu trong draf?'));
  const beforeUnload = (e) => {
    if (dirty()) {
      e.preventDefault();
      e.returnValue = true;
    }
  };
  window.addEventListener('beforeunload', beforeUnload);

  function options() {
    return [...clips.values()].map((c) => option(c.id, c.label + ' · ' + c.original_name));
  }

  function controls() {
    if (editor.hidden) return;
    const id = saved?.draft_id;
    const changed = id && data.drafts.find((d) => d.draft_id === id)?.revision !== saved.revision;
    const unsaved = dirty();
    const blocked = !valid || !name.value.trim();
    const untranscribed = data.stt_enabled && subtitles.checked
      ? [...new Set(segments.map((s) => clips.get(s.clip_id)))].filter((c) => c && !['done', 'skipped'].includes(c.transcript_status)) : [];
    const failed = untranscribed.filter((c) => c.transcript_status === 'failed').map((c) => c.label);
    const waiting = untranscribed.length > 0;
    const reason = failed.length
      ? 'Transkrip ' + failed.join(', ') + ' gagal. Ulangi transkripnya atau matikan subtitle.'
      : 'Subtitle belum lengkap. Tunggu transkrip semua segmen selesai atau matikan subtitle.';
    if (subNote.textContent !== reason) subNote.textContent = reason;
    undo.disabled = !past.length;
    redo.disabled = !future.length;
    add.disabled = !clips.size || segments.length >= 32;
    automatic.disabled = !valid || segments.length < 2;
    smartCut.disabled = !valid || segments.length < 2;
    aiEffects.disabled = !id || blocked || unsaved || !!changed;
    save.disabled = blocked || !!changed || !unsaved;
    render.disabled = blocked || !!changed || unsaved || !id || waiting;
    render.title = waiting ? subNote.textContent : render.disabled ? 'Simpan draf yang valid sebelum ekspor.' : 'Render hanya revisi ini';
    subLabel.hidden = !data.stt_enabled;
    subNote.hidden = !waiting;
    remove.hidden = copy.hidden = !id;
    remove.disabled = !!changed;
    copy.disabled = blocked;
    state.textContent = changed ? 'Draf berubah. Buka ulang atau simpan salinan.'
      : (id ? 'D' + id + '-v' + saved.revision + ' · ' : '') + (unsaved ? 'Belum disimpan' : id ? 'Tersimpan' : 'Draf baru');
  }

  function reset(draft, index = 0) {
    player.clear();
    clearCuts();
    past.length = future.length = 0;
    saved = draft?.draft_id ? draft : null;
    subtitles.checked = false;
    player.showSubtitles(false);
    segments = draft?.segments || [];
    selected = index;
    selectedLayer = -1;
    name.value = draft?.name || '';
    editor.hidden = !draft;
    if (!draft) return;
    closePlayer();
    original = saved ? inputs() : JSON.stringify([name.value, []]);
    draw();
    el.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  }

  function createFrom(ids, label) {
    if (!canLeave()) return;
    if (ids.some((id) => !clips.has(id))) return toast('Klip kombinasi belum siap.', 'warn');
    reset({ name: label || 'Draf ' + (data.drafts.length + 1), segments: ids.map(full) });
    name.select();
  }

  async function request(action) {
    if (busy || disposed) return;
    busy = true;
    el.inert = true;
    el.setAttribute('aria-busy', 'true');
    player.pause();
    try {
      await action();
    } catch (e) {
      if (!disposed) toast(e.message, 'error');
    } finally {
      busy = false;
      el.inert = false;
      el.removeAttribute('aria-busy');
    }
  }

  function open() {
    const id = picker.value;
    picker.value = '';
    openDraft(id);
  }

  function openDraft(id, revision, index = 0, join = false) {
    if (!id || !canLeave()) return;
    request(async () => {
      const draft = await api('GET', endpoint + '/' + id);
      if (disposed) return;
      if (revision && draft.revision !== revision) {
        toast('Revisi berubah. Nilai ulang draf ini.', 'warn');
        await refresh();
        return;
      }
      reset(draft, index);
      if (revision) editor.scrollIntoView({ block: 'nearest' });
      if (join && valid && index + 1 < segments.length) player.previewJoin(index, previewSeconds);
    });
  }

  function persist(asCopy) {
    const existing = !asCopy && saved;
    const body = { name: name.value.trim(), segments, revision: existing?.revision || 0 };
    if (asCopy && body.name === saved.name) body.name = body.name.slice(0, 90) + ' (salinan)';
    request(async () => {
      const d = await api(existing ? 'PUT' : 'POST', existing ? endpoint + '/' + existing.draft_id : endpoint, body);
      if (disposed) return;
      saved = d;
      name.value = d.name;
      original = inputs();
      toast('Draf tersimpan.');
      await refresh();
    });
  }

  function destroy() {
    if (!confirm('Hapus draf “' + saved.name + '” beserta suntingan yang belum disimpan?')) return;
    request(async () => {
      await api('DELETE', endpoint + '/' + saved.draft_id + '?revision=' + saved.revision);
      if (disposed) return;
      reset();
      await refresh();
    });
  }

  function exportDraft() {
    if (render.disabled) return;
    const subs = data.stt_enabled && subtitles.checked;
    if (!confirm('Render hanya “' + saved.name + '” revisi ' + saved.revision + (subs ? ' dengan subtitle?' : ' tanpa subtitle?'))) return;
    request(async () => {
      const result = await api('POST', endpoint + '/' + saved.draft_id + '/render', { revision: saved.revision, subtitles: subs });
      if (disposed) return;
      toast(result.label + (result.queued ? ' masuk antrean render.' : ' sudah ada di Hasil.'));
      await refresh();
    });
  }

  function change(edit, i = selected, layer = -1) {
    const cuts = structuredClone(segments);
    const neighbors = new Map(cuts.map((s, j) => [s, cuts[j + 1]]));
    edit(cuts);
    let cleared = false;
    cuts.forEach((s, j) => {
      if (s.camera && span(s) < 2) {
        delete s.camera;
        cleared = true;
      }
      if (!s.transition) return;
      const next = cuts[j + 1];
      if (neighbors.get(s) !== next || s.transition.frames > transitionLimit(s, next, fps(), s.transition.type)) {
        delete s.transition;
        cleared = true;
      }
    });
    if (JSON.stringify(cuts) === JSON.stringify(segments)) return;
    past.push({ segments, selected, selectedLayer });
    if (past.length > 60) past.shift();
    future.length = 0;
    segments = cuts;
    selected = Math.max(0, Math.min(i, cuts.length - 1));
    selectedLayer = layer;
    draw();
    if (cleared) toast('Efek yang kehilangan sambungan atau ruang dilepas. Urungkan untuk memulihkan.', 'warn');
  }

  function clearCuts() {
    cutBasis = null;
    suggestions.hidden = true;
    suggestions.replaceChildren();
  }

  function findCuts() {
    if (smartCut.disabled) return;
    request(async () => {
      clearCuts();
      const ids = new Set(segments.map((s) => s.clip_id));
      const basis = evidenceKey(data, ids);
      const cuts = await api('POST', endpoint + '/cuts', { name: name.value.trim() || 'Draf', segments });
      if (disposed) return;
      if (!valid || evidenceKey(data, ids) !== basis) return toast('Bahan berubah. Periksa lagi titik potong.', 'warn');
      cutBasis = { ids, basis };
      suggestions.hidden = false;
      if (!cuts.length) {
        suggestions.append(row(h('span', {}, 'Belum ada pasangan potongan yang lebih aman. Batas saat ini dipertahankan.'), button('Tutup', clearCuts)));
        return;
      }
      const time = (frame) => (frame / fps()).toFixed(2) + ' dtk';
      const apply = (items) => {
        const index = items[0].after - 1;
        change((parts) => applyJoinCuts(parts, items), index);
        player.previewJoin(index, previewSeconds);
      };
      suggestions.append(row(h('strong', {}, 'Saran titik potong'),
        cuts.length > 1 && button('Pakai semua (' + cuts.length + ')', () => apply(cuts)),
        button('Tutup', clearCuts)));
      for (const cut of cuts) {
        const first = cut.after - 1;
        const a = segments[first], b = segments[cut.after];
        const delta = a.out_frame - cut.out_frame + cut.in_frame - b.in_frame;
        suggestions.append(row(h('span', {}, cut.reason + ' ' + cut.after + ' → ' + (cut.after + 1) + ' · −' + time(delta)),
          h('span', { class: 'muted small' }, 'Keluar ' + time(cut.out_frame) + ' · Masuk ' + time(cut.in_frame)),
          button('Putar saat ini', () => player.previewJoin(first, previewSeconds)),
          button('Terapkan dan putar', () => apply([cut]))));
      }
      suggestions.append(h('span', { class: 'muted small' }, 'Perubahan bisa diurungkan. Klip sumber tetap utuh.'));
    });
  }

  function applyTransitions() {
    if (!valid || segments.length < 2) return;
    const choices = segments.map((s, i) => i + 1 < segments.length
      ? automaticTransition(s, segments[i + 1], fps(), clips, data.ai_reviews) : null);
    const fades = choices.filter((t) => t?.type === 'fade').length;
    const mixes = choices.filter((t) => t?.type === 'dissolve').length;
    const summary = mixes + ' dissolve · ' + fades + ' pudar · ' + (choices.length - 1 - fades - mixes) + ' potong langsung';
    if (segments.some((s) => s.transition) && !confirm('Ganti transisi draf ini? ' + summary)) return;
    change((cuts) => cuts.forEach((s, i) => {
      if (choices[i]) s.transition = choices[i];
      else delete s.transition;
    }));
    toast(summary);
  }

  function restore(from, to) {
    to.push({ segments, selected, selectedLayer });
    ({ segments, selected, selectedLayer } = from.pop());
    draw();
  }

  function seconds(label, value, min, max, update) {
    const input = h('input', { type: 'number', min: min / fps(), max: max / fps(),
      step: 1 / fps(), value: Number((value / fps()).toFixed(4)),
      onchange() {
        const n = Math.round(input.valueAsNumber * fps());
        if (!Number.isFinite(n) || n < min || n > max) {
          input.value = (value / fps()).toFixed(4);
          return toast('Titik potong di luar rentang.', 'warn');
        }
        input.value = (n / fps()).toFixed(4);
        update(n);
      } });
    return h('label', {}, label + ' (dtk)', input);
  }

  function drawDetails() {
    const seg = segments[selected];
    if (!seg) {
      details.replaceChildren(h('span', { class: 'muted' }, 'Pilih klip pertama untuk mulai menyusun.'));
      return;
    }
    const edit = (fn) => change((cuts) => fn(cuts[selected]), selected, selectedLayer);
    const move = (to) => change((cuts) => cuts.splice(to, 0, ...cuts.splice(selected, 1)), to);
    const replace = h('select', { 'aria-label': 'Ganti klip', onchange() {
      if (!replace.value) return;
      if (seg.layers?.length && !confirm('Ganti klip dan lepaskan semua lapisan pada segmen ini?')) {
        replace.value = '';
        return;
      }
      change((cuts) => { cuts[selected] = full(Number(replace.value)); });
    } }, option('', 'Ganti klip dan reset potongan…'), options());
    details.replaceChildren(row(h('strong', {}, 'Segmen ' + (selected + 1)),
      button('← Geser', () => move(selected - 1), { disabled: !selected }),
      button('Geser →', () => move(selected + 1), { disabled: selected === segments.length - 1 }),
      button('Lepas', () => change((cuts) => cuts.splice(selected, 1)), { class: 'danger' })), replace);
    if (stale(seg)) return;
    const c = clips.get(seg.clip_id);
    const volume = h('input', { type: 'range', min: 0, max: 100, value: Math.round(seg.volume * 100),
      oninput() { percent.textContent = volume.value + '%'; },
      onchange() { edit((s) => { s.volume = Number(volume.value) / 100; }); } });
    const percent = h('span', {}, volume.value + '%');
    const trim = (a, b) => {
      const shift = seg.in_frame - a;
      if (seg.layers?.some((l) => l.start_frame + shift < 0 || endOf(l) + shift > b - a)) {
        toast('Geser, pangkas, atau lepas lapisan di luar potongan dulu.', 'warn');
        drawDetails();
        return;
      }
      edit((s) => {
        s.in_frame = a;
        s.out_frame = b;
        for (const l of s.layers || []) l.start_frame += shift;
      });
    };
    details.append(row(seconds('Masuk', seg.in_frame, 0, seg.out_frame - 1, (n) => trim(n, seg.out_frame)),
      seconds('Keluar', seg.out_frame, seg.in_frame + 1, frames(c), (n) => trim(seg.in_frame, n)),
      h('label', {}, 'Volume ', percent, volume)));
    const cut = data.ai_reviews?.[c.id]?.potongan;
    if (cut) {
      const a = Math.round((cut.buang_awal || 0) * fps());
      const b = frames(c) - Math.round((cut.buang_akhir || 0) * fps());
      if ((a || b < frames(c)) && a >= 0 && a < b && b <= frames(c)) {
        details.append(button('Pakai saran AI · ' + (a / fps()).toFixed(2) + '–' + (b / fps()).toFixed(2) + ' dtk',
          () => trim(a, b), { title: cut.alasan?.join(', ') }));
      }
    }
    drawEffects(seg);
    drawLayers(seg);
  }

  function choice(label, items, value, update) {
    const select = h('select', { onchange: () => update(select.value) },
      Object.entries(items).map(([key, name]) => option(key, name)));
    select.value = value;
    return h('label', {}, label, select);
  }

  function drawEffects(seg) {
    const next = segments[selected + 1];
    const box = h('section', { class: 'tl-effects' }, h('strong', {}, 'Gerakan dan transisi'));
    details.append(box);
    const set = (field, value) => change((cuts) => {
      if (value) cuts[selected][field] = value;
      else delete cuts[selected][field];
    });
    const camera = seg.camera;
    if (span(seg) >= 2) {
      const motion = choice('Kamera utama', cameraNames, camera?.type || 'none', (type) => {
        if (type === 'none') return set('camera', null);
        const setting = { type, amount_pct: camera?.amount_pct || 8 };
        if (type.startsWith('zoom-')) setting.focus = camera?.focus || 'center';
        set('camera', setting);
      });
      const controls = row(motion);
      if (camera) {
        const amount = h('span', {}, camera.amount_pct + '%');
        const slider = h('input', { type: 'range', min: 1, max: 30, value: camera.amount_pct,
          oninput() { amount.textContent = slider.value + '%'; },
          onchange() { set('camera', { ...camera, amount_pct: Number(slider.value) }); } });
        controls.append(h('label', {}, 'Pembesaran ', amount, slider));
        if (camera.type.startsWith('zoom-')) {
          controls.append(choice('Titik fokus', focusNames, camera.focus || 'center', (focus) =>
            set('camera', { ...camera, focus })));
        }
      }
      box.append(controls);
    }
    if (!next) {
      if (!box.querySelector('select')) box.hidden = true;
      return;
    }
    const limit = (type) => transitionLimit(seg, next, fps(), type);
    const t = seg.transition;
    const join = choice('Ke segmen ' + (selected + 2), transitionNames, t?.type || 'cut', (type) => {
      if (type === 'cut') return set('transition', null);
      const max = limit(type);
      if (max < 2) {
        toast(type === 'dissolve' ? 'Sisakan ujung kedua segmen tanpa lapisan untuk dissolve.' : 'Segmen terlalu pendek untuk transisi.', 'warn');
        drawDetails();
        return;
      }
      set('transition', { type, frames: Math.min(max, Math.max(2, t?.frames || Math.round(fps() * .3))) });
    });
    const duration = t && seconds('Durasi', t.frames, 2, limit(t.type), (frames) => set('transition', { ...t, frames }));
    box.append(row(join, duration, button('Putar sambungan', () => player.previewJoin(selected, previewSeconds), { disabled: !valid })));
    if (t?.type === 'dissolve') {
      const n = t.frames;
      const quiet = valid && speechAtEdge(clips.get(seg.clip_id), seg, seg.out_frame - n, seg.out_frame, fps()) === false
        && speechAtEdge(clips.get(next.clip_id), next, next.in_frame, next.in_frame + n, fps()) === false;
      box.append(h('span', { class: 'muted small' }, 'Gambar dan suara menyatu selama ' + (n / fps()).toFixed(2) +
        ' dtk. Durasi draf berkurang sebesar itu.' + (quiet ? '' : ' Dengarkan sambungannya, ucapan bisa bertumpuk.')));
    }
  }

  function titleInput(text = '') {
    const input = h('input', { type: 'text', value: text, maxlength: 60, placeholder: 'Judul, sorotan atau ajakan…', 'aria-label': 'Teks layar' });
    const read = () => {
      const value = input.value.trim().replace(/\s+/g, ' ');
      if (!value || /[{}\\\u0000-\u001f\u007f-\u009f]/u.test(value)) {
        toast('Isi teks biasa tanpa kurung kurawal atau garis miring terbalik.', 'warn');
        input.value = text;
        return null;
      }
      return value;
    };
    return { input, read };
  }

  function drawLayers(seg) {
    const layers = seg.layers || [];
    const videos = layers.filter((l) => l.type === 'video');
    const texts = layers.filter((l) => l.type === 'text');
    const count = segments.reduce((n, s) => n + (s.layers?.filter((l) => l.type === 'video').length || 0), 0);
    const box = h('section', { class: 'tl-layers' }, row(h('strong', {}, 'Lapisan'), h('span', { class: 'small muted' }, 'Waktu dari awal segmen · ' + (span(seg) / fps()).toFixed(2) + ' dtk')));
    details.append(box);

    function insert(type, value) {
      const start = insertionPoint(seg, type, valid ? player.localFrame(selected) : 0, overlap(segments[selected - 1]));
      if (start == null) return toast('Tidak ada ruang kosong. Pendekkan lapisan sejenis dulu.', 'warn');
      const duration = Math.min(fps() * 2, freeSpan(seg, type, start), advance(seg) - start);
      const layer = { type, start_frame: start };
      if (type === 'video') {
        const src = full(value);
        Object.assign(layer, src, { out_frame: Math.min(src.out_frame, duration), volume: 0 });
      } else {
        Object.assign(layer, { text: value, duration_frames: duration, position: 'top', style: 'headline' });
      }
      change((cuts) => { (cuts[selected].layers ??= []).push(layer); }, selected, layers.length);
    }

    const addVideo = h('select', { 'aria-label': 'Tambah B-roll senyap', disabled: videos.length >= 4 || count >= 32,
      onchange() {
        const id = Number(addVideo.value);
        addVideo.value = '';
        if (id) insert('video', id);
      } }, option('', '+ B-roll senyap · ' + videos.length + '/4'), options());
    const entry = titleInput();
    const addText = () => {
      const text = entry.read();
      if (text) insert('text', text);
    };
    entry.input.disabled = texts.length >= 4;
    entry.input.onkeydown = (e) => { if (e.key === 'Enter' && !e.isComposing) addText(); };
    box.append(addVideo, row(entry.input, button('+ Teks · ' + texts.length + '/4', addText, { disabled: entry.input.disabled })));
    if (!layers.length) return;

    const selectLayer = (index) => {
      selectedLayer = index;
      drawDetails();
      if (valid) player.jump(selected, layers[index]?.start_frame);
    };
    for (const [label, items] of [['B-roll', videos], ['Teks', texts]]) {
      if (!items.length) continue;
      const track = h('div', { class: 'tl-track' });
      for (const layer of items.sort((a, b) => a.start_frame - b.start_frame)) {
        const index = layers.indexOf(layer);
        const content = layer.type === 'text' ? layer.text : stale(layer) ? '! Ganti klip' : clips.get(layer.clip_id).label;
        const range = (layer.start_frame / fps()).toFixed(2) + '–' + (endOf(layer) / fps()).toFixed(2) + ' dtk';
        const title = label + ' · ' + content + ' · ' + range;
        const block = button(h('span', {}, content), () => selectLayer(index),
          { class: 'tl-block', title, 'aria-label': title, 'aria-pressed': String(index === selectedLayer) });
        block.style.left = (100 * layer.start_frame / span(seg)) + '%';
        block.style.width = (100 * span(layer) / span(seg)) + '%';
        track.append(block);
      }
      box.append(h('div', { class: 'tl-track-line' }, h('span', { class: 'muted' }, label), track));
    }
    const pick = h('select', { 'aria-label': 'Sunting lapisan', onchange: () => selectLayer(Number(pick.value)) },
      option(-1, 'Pilih lapisan untuk disunting…'),
      layers.map((l, i) => option(i, (l.start_frame / fps()).toFixed(2) + ' dtk · ' +
        (l.type === 'video' ? 'B-roll ' + (stale(l) ? '! Ganti klip' : clips.get(l.clip_id).label) : l.text))));
    pick.value = selectedLayer;
    const layer = layers[selectedLayer];
    if (layer) drawLayerEditor(box, seg, layer, pick);
    else box.append(pick);
  }

  function drawLayerEditor(box, seg, layer, pick) {
    const index = selectedLayer;
    const video = layer.type === 'video';
    const edit = (patch) => change((cuts) => {
      Object.assign(cuts[selected].layers[index], patch);
    }, selected, index);
    const remove = () => change((cuts) => {
      const s = cuts[selected];
      s.layers.splice(index, 1);
      if (!s.layers.length) delete s.layers;
    });
    box.append(row(pick, button('Lepas lapisan', remove, { class: 'danger ghost' })));
    if (video) {
      const replace = h('select', { 'aria-label': 'Ganti sumber B-roll', onchange() {
        if (!replace.value) return;
        const src = full(Number(replace.value));
        edit({ ...src, out_frame: Math.min(src.out_frame, span(layer)), volume: 0 });
      } }, option('', stale(layer) ? 'Klip berubah · pilih ulang' : 'Ganti sumber B-roll…'), options());
      box.append(replace);
      if (stale(layer)) return;
      const position = layer.position || 'full';
      const placement = choice('Tampilan', videoPositions, position, (value) =>
        edit({ position: value, width_pct: value === 'full' ? 0 : layer.width_pct || 36 }));
      const width = h('input', { type: 'range', min: 20, max: 60, step: 1, value: layer.width_pct || 36,
        oninput() { percent.textContent = width.value + '%'; },
        onchange() { edit({ width_pct: Number(width.value) }); } });
      const percent = h('span', {}, width.value + '%');
      box.append(row(placement, position !== 'full' && h('label', {}, 'Lebar ', percent, width)));
    } else {
      const field = titleInput(layer.text);
      field.input.onchange = () => {
        const text = field.read();
        if (text) edit({ text });
      };
      field.input.onkeydown = (e) => { if (e.key === 'Enter' && !e.isComposing) field.input.blur(); };
      box.append(field.input, row(
        choice('Posisi', textPositions, layer.position, (position) => edit({ position })),
        choice('Gaya', textStyles, layer.style, (style) => edit({ style }))));
    }
    const available = Math.min(freeSpan(seg, layer.type, layer.start_frame, layer), advance(seg) - layer.start_frame);
    const sourceLength = video ? frames(clips.get(layer.clip_id)) : 0;
    box.append(row(seconds('Tampil pada', layer.start_frame, overlap(segments[selected - 1]), advance(seg) - span(layer), (start) => {
      if (freeSpan(seg, layer.type, start, layer) < span(layer)) {
        toast('Waktu itu bertumpuk dengan lapisan sejenis.', 'warn');
        drawDetails();
        return;
      }
      edit({ start_frame: start });
    }), video && seconds('Masuk klip', layer.in_frame, 0, sourceLength - 1, (n) =>
      edit({ in_frame: n, out_frame: Math.min(sourceLength, n + span(layer)) })),
    seconds('Durasi', span(layer), 1, video ? Math.min(available, sourceLength - layer.in_frame) : available,
      (n) => edit(video ? { out_frame: layer.in_frame + n } : { duration_frames: n }))));
  }

  function draw(keepPlayback = false) {
    if (editor.hidden) return;
    clearCuts();
    const bad = (s) => stale(s) || s.layers?.some(stale);
    valid = !!segments.length && !segments.some(bad);
    warning.textContent = segments.some(bad) ? 'Media berubah atau hilang. Ganti atau lepas klip bertanda !.' : '';
    strip.replaceChildren(...segments.map((s, i) => button(
      (bad(s) ? '! ' : '') + (i + 1) + ' · ' + (clips.get(s.clip_id)?.label || 'Hilang') + (s.layers?.length ? ' + ' + s.layers.length + ' lapisan' : '') +
      ' · ' + (span(s) / fps()).toFixed(2) + ' dtk' + (s.camera ? ' · ' + cameraNames[s.camera.type] : '') +
      (s.transition ? ' → ' + transitionNames[s.transition.type] : ''), () => {
        selected = i;
        selectedLayer = -1;
        for (const b of strip.children) b.setAttribute('aria-pressed', String(b === strip.children[i]));
        drawDetails();
        if (valid) player.jump(i);
      }, { 'aria-pressed': String(i === selected) })));
    drawDetails();
    controls();
    if (!valid) player.clear();
    else if (!keepPlayback) {
      const start = segments.slice(0, selected).reduce((a, s) => a + advance(s), 0);
      const offset = segments[selected].layers?.[selectedLayer]?.start_frame ?? overlap(segments[selected - 1]);
      player.set(segments, data.project, clips, start + offset);
    }
  }

  return {
    el, canLeave, pause: player.pause,
    setAI(enabled) { variants.hidden = compose.hidden = aiEffects.hidden = !enabled; },
    fromCombo(combo) { createFrom(combo.segments.map((s) => s.clip_id), combo.label); },
    sync(fresh) {
      data = fresh;
      const ready = data.clips.filter((c) => c.status === 'ready' && !c.duplicate_of && frames(c) > 0);
      el.hidden = editor.hidden && !ready.length && !data.drafts.length;
      variants.disabled = compose.disabled = create.disabled = !ready.length;
      const progress = visionText(data.ai_vision);
      vision.hidden = !progress;
      if (vision.textContent !== progress) vision.textContent = progress;
      player.captions(data.captions);
      const menu = JSON.stringify(data.drafts);
      ranking.sync(data, menu);
      if (cutBasis && evidenceKey(data, cutBasis.ids) !== cutBasis.basis) clearCuts();
      if (menu !== menuKey) {
        menuKey = menu;
        picker.hidden = !data.drafts.length;
        picker.replaceChildren(option('', 'Buka draf (' + data.drafts.length + ')'),
          ...data.drafts.map((d) => option(d.draft_id, d.name + ' · v' + d.revision)));
      }
      const key = JSON.stringify(ready.map((c) => [c.id, c.media_revision, c.edit_gain_db, c.label, c.duration_sec]));
      clips.clear();
      for (const c of ready) clips.set(c.id, c);
      if (key !== mediaKey) {
        mediaKey = key;
        const prev = addPicker.value;
        addPicker.replaceChildren(...options());
        if (clips.has(Number(prev))) addPicker.value = prev;
        draw(valid);
      } else controls();
    },
    dispose() {
      disposed = true;
      ranking.dispose();
      window.removeEventListener('beforeunload', beforeUnload);
      player.dispose();
    },
  };
}
