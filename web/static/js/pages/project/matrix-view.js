import { TRANSCRIPT_PENDING } from '../../constants.js';
import { icon } from '../../components/icons.js';
import { api } from '../../lib/api.js';
import { appendBrandScriptBlock, formatBrandCaption } from '../../lib/branding.js';
import { h, toast } from '../../lib/dom.js';
import { fmtTime } from '../../lib/format.js';
import { advance, overlap, transitionNames } from './drafts/layers.js';
import { timelinePlayer } from './drafts/player.js';
import { clipThumb } from './thumb.js';

function makePipelineStep(title) {
  const status = h('span', { class: 'muted small' });
  const bar = h('progress', { max: '1', value: '0', 'aria-label': title });
  const el = h('div', { class: 'pipe-step' },
    h('div', { class: 'pipe-row' }, h('span', { class: 'pipe-name' }, title), status),
    bar);
  return {
    el,
    set(text, done, total, kind = '') {
      if (status.textContent !== text) status.textContent = text;
      status.dataset.kind = kind;
      if (done == null) bar.removeAttribute('value');
      else {
        bar.max = total || 1;
        bar.value = total ? done : 0;
      }
    },
  };
}

function fmtSec(sec) {
  if (!sec || sec < 0) return '0,0 dtk';
  return `${sec.toFixed(1).replace('.', ',')} dtk`;
}

function shortName(name) {
  if (!name) return '';
  return name
    .replace(/\.(mp4|mov|webm|mkv|m4v|avi|3gp)$/i, '')
    .replace(/_(1080p|720p|4k)$/i, '')
    .replace(/_[0-9a-f]{6,10}$/i, '')
    .replace(/_/g, ' ')
    .trim() || name;
}

function stripComboPrefix(name) {
  if (!name) return '';
  return name.replace(/^[A-Z0-9+-]+(?:\s*\+\s*[A-Z0-9]+)*\s*·\s*/i, '').trim() || name;
}

function copyText(text, msg) {
  if (!text) return;
  navigator.clipboard?.writeText(text).then(() => toast(msg), () => toast('Gagal menyalin teks.', 'error'));
}

export function makeMatrixView(page, { onSelectionChange, onOpenOutputs, withSubtitles }) {
  let data = null;
  let viewMode = 'matrix';
  let selectedIds = new Set();
  let selectedSig = '';
  let composing = false;
  let lastAutoAttemptSig = '';
  let previewDraftId = 0;
  let pvSegments = [];
  let pvDirty = false;
  let pvSaving = false;
  let disposed = false;

  const pipeNorm = makePipelineStep('1. Normalisasi');
  const pipeStt = makePipelineStep('2. Suara & Transkrip');
  const pipeVis = makePipelineStep('3. Visual Timeline AI');
  const pipeComp = makePipelineStep('4. Formula & Script AI');
  const retryVisBtn = h('button', { type: 'button', class: 'link small', hidden: true, onclick: retryVision }, 'Analisis ulang');
  const pipelineCard = h('section', { class: 'card pipeline-card', hidden: true },
    h('div', { class: 'pipe-grid' }, pipeNorm.el, pipeStt.el, pipeVis.el, pipeComp.el),
    retryVisBtn);

  const briefTitle = h('h2', { class: 'brief-headline' }, 'Brief & Formula AI');
  const briefProdTag = h('span', { class: 'tag', hidden: true });
  const briefFilterBadge = h('span', { class: 'muted small brief-filter-meta', hidden: true });
  const briefCopyBtn = h('button', { type: 'button', class: 'button small ghost', hidden: true, onclick: copyBriefScript }, icon('copy', 14), 'Salin Brief');
  const briefSaveBankBtn = h('button', { type: 'button', class: 'button small', hidden: true, onclick: saveToBriefBank }, 'Simpan ke Bank Script');
  const briefSummary = h('p', { class: 'brief-summary secondary' });
  const briefVisualNote = h('p', { class: 'brief-note muted small', hidden: true });
  const formulasBox = h('div', { class: 'formula-rows', hidden: true });
  const captionBox = h('div', { class: 'caption-bar', hidden: true });
  const breakdownSummary = h('summary', {}, 'Rincian Timestamp & Script per Klip');
  const breakdownBody = h('div', { class: 'bd-table' });
  const breakdownDetails = h('details', { class: 'clip-breakdown-details', hidden: true },
    breakdownSummary,
    briefVisualNote,
    breakdownBody);
  const briefCard = h('section', { class: 'card brief-card', hidden: true },
    h('div', { class: 'brief-head' },
      h('div', { class: 'brief-head-left' }, briefTitle, briefProdTag, briefFilterBadge),
      h('div', { class: 'brief-head-actions' }, briefCopyBtn, briefSaveBankBtn)),
    briefSummary,
    formulasBox,
    captionBox,
    breakdownDetails);

  const matrixCount = h('span', { class: 'muted small matrix-count' });
  const btnPickRec = h('button', { type: 'button', class: 'button small ghost', onclick: selectRecommended }, 'Rekomendasi AI');
  const btnPickAll = h('button', { type: 'button', class: 'button small ghost', onclick: selectAll }, 'Pilih semua');
  const btnPickClear = h('button', { type: 'button', class: 'button small ghost', onclick: clearSelection }, 'Kosongkan');
  const btnModeMatrix = h('button', { type: 'button', class: 'button small', 'aria-pressed': 'true', onclick: () => setViewMode('matrix') }, icon('grid', 14), 'Matriks');
  const btnModeCards = h('button', { type: 'button', class: 'button small', 'aria-pressed': 'false', onclick: () => setViewMode('cards') }, icon('list', 14), 'Daftar & Script');
  const matrixBody = h('div', { class: 'matrix-body' });
  const emptyNote = h('p', { class: 'muted empty-matrix' }, 'Unggah minimal klip di 2 kategori (Hook, Body, CTA) untuk menyusun Brief, Script, dan Matrix Formula AI.');
  const rejectionsBox = h('div', { class: 'rej-wrap', hidden: true });
  const matrixCard = h('section', { class: 'card matrix-card' },
    h('div', { class: 'matrix-head' },
      h('div', { class: 'matrix-title-group' }, h('h2', {}, 'Matrix Formula'), matrixCount),
      h('div', { class: 'matrix-actions' },
        btnPickRec, btnPickAll, btnPickClear,
        h('div', { class: 'view-toggle', role: 'group', 'aria-label': 'Tampilan kombinasi' }, btnModeMatrix, btnModeCards))),
    emptyNote,
    matrixBody,
    rejectionsBox);

  const previewPlayer = timelinePlayer(h, page.id, () => {}, { height: 340 });
  const pvTitle = h('h3', {});
  const pvScore = h('span', { class: 'draft-score' });
  const pvBadge = h('span', { class: 'draft-best small', hidden: true }, icon('star', 12), 'Rekomendasi AI');
  const pvFormula = h('span', { class: 'tag', hidden: true });
  const pvReason = h('p', { class: 'small secondary' });
  const pvTimelineInfo = h('div', { class: 'pv-segments small' });
  const pvCaptionInput = h('textarea', {
    class: 'pv-caption-input',
    rows: 2,
    maxlength: '500',
    placeholder: 'Tulis caption kombinasi ini…',
    oninput() {
      markPreviewDirty();
      refreshCaptionPreview();
    },
  });
  const pvCaptionBrand = h('p', { class: 'muted small pv-caption-brand', hidden: true });
  const pvCaptionBox = h('div', { class: 'pv-caption-box small' },
    h('label', { class: 'pv-caption-lbl' }, h('strong', {}, 'Caption kombinasi'), pvCaptionInput),
    pvCaptionBrand);
  const pvSaveBtn = h('button', { type: 'button', class: 'button small', hidden: true, onclick: savePreviewEdits }, 'Simpan Teks');
  const pvCopyBtn = h('button', { type: 'button', class: 'button small', onclick: copyPreviewScript }, icon('copy', 14), 'Salin Script & Caption');
  const pvSelectCheck = h('input', { type: 'checkbox', onchange: () => toggleDraft(previewDraftId, pvSelectCheck.checked) });
  const pvRenderBtn = h('button', { type: 'button', class: 'button small primary', onclick: renderPreviewed }, icon('play', 14), 'Render MP4');
  const pvPrevBtn = h('button', { type: 'button', class: 'button small', onclick: () => stepPreview(-1) }, 'Sebelumnya');
  const pvNextBtn = h('button', { type: 'button', class: 'button small', onclick: () => stepPreview(1) }, 'Berikutnya');
  const pvCloseBtn = h('button', { type: 'button', class: 'button small ghost', onclick: closePreview, 'aria-label': 'Tutup pratinjau' }, icon('close', 14), 'Tutup');
  const pvBox = h('div', {
    class: 'card vc-modal-card pv-modal-card',
    role: 'dialog',
    'aria-modal': 'true',
    onclick: (e) => e.stopPropagation(),
  },
  h('div', { class: 'vc-modal-head' },
    h('div', { class: 'pv-head-title' }, pvTitle, pvScore, pvBadge, pvFormula),
    h('div', { class: 'vc-modal-head-actions' }, pvPrevBtn, pvNextBtn, pvCloseBtn)),
  h('div', { class: 'pv-modal-grid' },
    h('div', { class: 'pv-modal-player' }, previewPlayer.el),
    h('div', { class: 'pv-modal-details' },
      pvReason,
      h('h4', {}, 'Script & Timeline ber-Timestamp'),
      pvTimelineInfo,
      pvCaptionBox,
      h('div', { class: 'pv-modal-foot' },
        h('label', { class: 'check' }, pvSelectCheck, 'Ikut render batch'),
        h('div', { class: 'pv-foot-btns' }, pvSaveBtn, pvCopyBtn, pvRenderBtn)))));
  const pvModal = h('div', { class: 'vc-modal', hidden: true, onclick: closePreview }, pvBox);

  const onKeyDown = (e) => {
    if (e.key === 'Escape' && !pvModal.hidden) closePreview();
  };
  document.addEventListener('keydown', onKeyDown);

  const el = h('div', { class: 'matrix-wrap' }, pipelineCard, briefCard, matrixCard);

  return {
    el,
    briefEl: briefCard,
    matrixEl: matrixCard,
    modalEl: pvModal,
    sync,
    canCompose() {
      return expectedComboCount(data?.clips || []) > 0;
    },
    recompose(instruction) {
      return runCompose(instruction, false);
    },
    pause() {
      previewPlayer.pause();
    },
    setSubtitles(on) {
      previewPlayer.showSubtitles(on);
    },
    selectedRefs() {
      if (!data?.drafts?.length) return [];
      return data.drafts
        .filter((d) => selectedIds.has(d.draft_id))
        .map((d) => ({ draft_id: d.draft_id, revision: d.revision }));
    },
    selectedCount() {
      return selectedIds.size;
    },
    totalCount() {
      return data?.drafts?.length || 0;
    },
    isComposing() {
      return composing || Boolean(data?.matrix_composing);
    },
    dispose() {
      disposed = true;
      document.removeEventListener('keydown', onKeyDown);
      closePreview();
      previewPlayer.dispose();
    },
  };

  function setViewMode(mode) {
    viewMode = mode;
    btnModeMatrix.setAttribute('aria-pressed', String(mode === 'matrix'));
    btnModeCards.setAttribute('aria-pressed', String(mode === 'cards'));
    if (data) drawMatrix();
  }

  function readyClipsMap() {
    const m = new Map();
    for (const c of data?.clips || []) {
      if (c.status === 'ready' && !c.duplicate_of && c.duration_sec > 0) m.set(c.id, c);
    }
    return m;
  }

  function comboDurationSec(d) {
    const fps = data?.project?.fps || 30;
    const frames = (d.segments || []).reduce((sum, s) => sum + advance(s), 0);
    return frames / fps;
  }

  function outputForDraft(d) {
    const wmKey = data?.watermark_key || '';
    const prefix = `D${d.draft_id}-v${d.revision}${wmKey ? `-W${wmKey}` : ''}`;
    const subs = withSubtitles();
    const outs = data?.outputs || [];
    const matching = outs.filter((o) => subs
      ? (o.subtitles && o.label.startsWith(`${prefix}-T`))
      : (!o.subtitles && o.label === prefix));
    if (matching.length) return matching[matching.length - 1];
    return outs.find((o) => o.status === 'done' && (o.label === prefix || o.label.startsWith(`${prefix}-T`))) || null;
  }

  function expectedComboCount(clips) {
    const counts = { hook: 0, body: 0, cta: 0 };
    for (const c of clips) {
      if (c.status === 'ready' && !c.duplicate_of && c.duration_sec > 0) {
        counts[c.segment] = (counts[c.segment] || 0) + 1;
      }
    }
    const active = [counts.hook, counts.body, counts.cta].filter((n) => n > 0);
    if (active.length < 2) return 0;
    return active.reduce((a, b) => a * b, 1);
  }

  function toggleDraft(id, checked) {
    if (!id) return;
    if (checked) selectedIds.add(id);
    else selectedIds.delete(id);
    if (previewDraftId === id) pvSelectCheck.checked = checked;
    drawMatrix();
    onSelectionChange();
  }

  function selectRecommended() {
    if (!data?.drafts?.length) return;
    selectedIds = new Set(data.drafts.filter((d) => d.recommended).map((d) => d.draft_id));
    if (selectedIds.size === 0 && data.drafts.length > 0) selectedIds.add(data.drafts[0].draft_id);
    drawMatrix();
    onSelectionChange();
  }

  function selectAll() {
    if (!data?.drafts?.length) return;
    selectedIds = new Set(data.drafts.map((d) => d.draft_id));
    drawMatrix();
    onSelectionChange();
  }

  function clearSelection() {
    selectedIds.clear();
    drawMatrix();
    onSelectionChange();
  }

  async function retryVision() {
    try {
      await api('POST', `/api/projects/${page.id}/drafts/analyze`);
      toast('Analisis visual timeline dimulai ulang.');
      if (!page.stopped) page.refresh();
    } catch (e) {
      toast(e.message, 'error');
    }
  }

  async function runCompose(instruction, isAuto) {
    if (composing || page.stopped || disposed) return;
    composing = true;
    drawPipeline();
    onSelectionChange();
    try {
      await api('POST', `/api/projects/${page.id}/drafts/compose`, { instruction: instruction || '' });
      if (disposed || page.stopped) return;
      selectedSig = '';
      if (!isAuto) toast('Analisa brief, script & matrix formula AI diperbarui.');
      await page.refresh();
    } catch (e) {
      if (disposed || page.stopped) return;
      if (e.status === 409) {
        if (!isAuto) toast(e.message, 'warn');
      } else {
        toast(e.message, 'error');
      }
    } finally {
      composing = false;
      if (!disposed && !page.stopped) {
        drawPipeline();
        onSelectionChange();
      }
    }
  }

  function sync(fresh) {
    data = fresh;
    const drafts = data.drafts || [];
    const liveIds = new Set(drafts.map((d) => d.draft_id));
    for (const id of [...selectedIds]) {
      if (!liveIds.has(id)) selectedIds.delete(id);
    }
    const sig = data.matrix_brief?.clip_sig || (drafts.length ? `drafts-${drafts.length}` : '');
    if (drafts.length > 0 && selectedSig !== sig) {
      selectedSig = sig;
      const recs = drafts.filter((d) => d.recommended).map((d) => d.draft_id);
      selectedIds = new Set(recs.length ? recs : [drafts[0].draft_id]);
    }

    drawPipeline();
    drawBrief();
    drawMatrix();
    if (previewDraftId) {
      const activeDraft = drafts.find((d) => d.draft_id === previewDraftId);
      if (!activeDraft) closePreview();
      else {
        previewPlayer.setWatermark(data.project);
        if (!pvDirty && !pvModal.contains(document.activeElement)) {
          syncPreviewDetails(activeDraft);
        }
      }
    }
    maybeAutoCompose();
    onSelectionChange();
  }

  function maybeAutoCompose() {
    if (!data || composing || data.matrix_composing) return;
    const clips = data.clips || [];
    if (!clips.length) return;
    if (clips.some((c) => c.status !== 'ready' && c.status !== 'failed')) return;
    const ready = clips.filter((c) => c.status === 'ready' && !c.duplicate_of && c.duration_sec > 0);
    if (expectedComboCount(clips) === 0) return;
    if (data.stt_enabled && ready.some((c) => c.has_audio && ['none', ...TRANSCRIPT_PENDING].includes(c.transcript_status))) return;
    if (data.ai_scoring && data.ai_vision && !data.ai_vision.off && data.ai_vision.waiting?.length > 0) return;
    const hasComposeResult = (data.drafts?.length || 0) > 0 || (data.matrix_brief?.ditolak?.length || 0) > 0;
    if (data.clip_sig && data.matrix_brief?.clip_sig === data.clip_sig && hasComposeResult) return;
    if (!data.clip_sig || lastAutoAttemptSig === data.clip_sig) return;
    lastAutoAttemptSig = data.clip_sig;
    runCompose('', true);
  }

  function drawPipeline() {
    if (!data) {
      pipelineCard.hidden = true;
      return;
    }
    const clips = data.clips || [];
    if (!clips.length) {
      pipelineCard.hidden = true;
      return;
    }

    const readyAll = clips.filter((c) => c.status === 'ready');
    const failedNorm = clips.filter((c) => c.status === 'failed').length;
    pipeNorm.set(`${readyAll.length}/${clips.length}${failedNorm ? ` (${failedNorm} gagal)` : ''}`,
      readyAll.length, clips.length, failedNorm ? 'error' : '');

    const active = readyAll.filter((c) => !c.duplicate_of);
    const spoken = active.filter((c) => c.has_audio);
    const narrated = active.filter((c) => (c.transcript_segments?.length || 0) > 0).length;
    const visualOnly = active.length - narrated;
    if (!data.stt_enabled) {
      pipeStt.set(`Mode visual (${active.length} klip)`, 1, 1);
    } else if (spoken.some((c) => ['none', ...TRANSCRIPT_PENDING].includes(c.transcript_status))) {
      const doneSpoken = spoken.filter((c) => !['none', ...TRANSCRIPT_PENDING].includes(c.transcript_status)).length;
      pipeStt.set(`Memeriksa ${doneSpoken}/${spoken.length}`, doneSpoken, spoken.length);
    } else {
      pipeStt.set(`${narrated} narasi · ${visualOnly} visual`, 1, 1);
    }

    const vis = data.ai_vision;
    const showRetry = Boolean(data.ai_scoring && vis && !vis.off && vis.failed > 0 && !vis.waiting?.length);
    retryVisBtn.hidden = !showRetry;
    if (!data.ai_scoring) pipeVis.set('Tidak aktif', 1, 1);
    else if (vis?.off) pipeVis.set('Tanpa gambar AI', 1, 1, 'warn');
    else if (vis) {
      const text = `${vis.done}/${vis.total}${vis.failed ? ` (${vis.failed} gagal)` : ''}`;
      pipeVis.set(text, vis.done, vis.total, vis.failed ? 'warn' : '');
    } else {
      pipeVis.set('Menunggu klip…', 0, 1);
    }

    const expected = expectedComboCount(clips);
    const b = data.matrix_brief;
    const hasComposeResult = (data.drafts?.length || 0) > 0 || (b?.ditolak?.length || 0) > 0;
    if (composing || data.matrix_composing) {
      pipeComp.set(`Menyusun formula (${expected} calon)…`, null, 1);
    } else if (expected === 0) {
      pipeComp.set('Isi min. 2 segmen', 0, 1);
    } else if (b?.clip_sig === data.clip_sig && hasComposeResult) {
      const totPoss = b.total_kemungkinan || expected;
      const keptN = data.drafts?.length || 0;
      pipeComp.set(keptN < totPoss ? `${keptN} lolos / ${totPoss} calon` : `${keptN} kombinasi siap`, 1, 1);
    } else {
      pipeComp.set('Siap disusun', 0, 1);
    }

    const sttDone = !data.stt_enabled || !spoken.some((c) => ['none', ...TRANSCRIPT_PENDING].includes(c.transcript_status));
    const visDone = !data.ai_scoring || Boolean(vis && (vis.off || (vis.failed === 0 && !vis.waiting?.length && vis.done >= vis.total)));
    const compDone = expected === 0 || Boolean(b?.clip_sig === data.clip_sig && hasComposeResult && !composing && !data.matrix_composing);
    const allDone = readyAll.length === clips.length && failedNorm === 0 && sttDone && visDone && compDone && !composing && !data.matrix_composing;
    pipelineCard.hidden = Boolean(allDone && !showRetry && failedNorm === 0);
  }

  function copyBriefScript() {
    const b = data?.matrix_brief;
    if (!b) return;
    const parts = [];
    if (b.judul_brief) parts.push(`BRIEF: ${b.judul_brief}`);
    if (b.ringkasan) parts.push(b.ringkasan);
    if (b.produk_utama) parts.push(`Produk: ${b.produk_utama}`);
    if (b.formula?.length) {
      parts.push('', 'FORMULA VALID:', ...b.formula.map((f, i) => `${i + 1}. ${f.nama} (${f.pola}) — ${f.alasan}`));
    }
    if (b.naskah_klip?.length) {
      parts.push('', 'NASKAH KLIP:', ...b.naskah_klip.map((s) => `${s.segmen}: ${s.narasi || s.teks_layar || '-'}${s.teks_layar ? ` [Layar: ${s.teks_layar}]` : ''}`));
    }
    appendBrandScriptBlock(parts, data?.project);
    const fullCaption = formatBrandCaption(b.caption_utama, data?.project);
    if (fullCaption) parts.push('', `CAPTION:\n${fullCaption}`);
    copyText(parts.join('\n'), 'Brief & Script disalin.');
  }

  async function saveToBriefBank() {
    const b = data?.matrix_brief;
    if (!b) return;
    briefSaveBankBtn.disabled = true;
    briefSaveBankBtn.textContent = 'Menyimpan…';
    try {
      const timelines = data?.clip_timelines || {};
      const ready = (data?.clips || []).filter((c) => c.status === 'ready' && !c.duplicate_of && c.duration_sec > 0);
      const usedIds = new Set();
      for (const d of data?.drafts || []) {
        for (const s of d.segments || []) usedIds.add(s.clip_id);
      }
      const scriptMap = new Map();
      for (const s of b.naskah_klip || []) {
        const lbl = String(s.segmen || '').trim().toUpperCase();
        if (lbl) scriptMap.set(lbl, s);
      }
      const takeList = (segKey) => {
        const all = ready.filter((c) => c.segment === segKey);
        const picked = usedIds.size ? all.filter((c) => usedIds.has(c.id)) : all;
        const source = picked.length ? picked : all;
        return source.slice(0, 10).map((c) => {
          const lbl = String(c.label || '').trim().toUpperCase();
          const sc = scriptMap.get(lbl);
          const tl = timelines[c.id];
          const spoken = (c.transcript_segments || []).map((t) => t.text).filter(Boolean).join(' ').trim();
          const script = sc?.narasi || spoken || sc?.teks_layar || '';
          const vis = [
            tl?.gerakan_kamera ? `Kamera: ${tl.gerakan_kamera}` : '',
            tl?.timeline_visual?.[0]?.ringkasan || tl?.produk || c.original_name || '',
          ].filter(Boolean).join(' · ').slice(0, 280);
          return {
            script: script.slice(0, 580),
            visual: vis,
            duration_sec: Math.max(3, Math.min(60, Math.round(c.duration_sec || 5))),
          };
        }).filter((t) => t.script || t.visual);
      };
      const payload = {
        title: (b.judul_brief || data?.project?.name || 'Brief Matrix AI').trim().slice(0, 120),
        product: (b.produk_utama || data?.project?.brand_product || '').trim().slice(0, 120),
        audience: (b.target_audiens || '').trim().slice(0, 200),
        tone: (b.gaya_naskah || '').trim().slice(0, 80),
        notes: [b.ringkasan, b.catatan_visual].filter(Boolean).join('\n').slice(0, 1000),
        takes: {
          hooks: takeList('hook'),
          bodies: takeList('body'),
          ctas: takeList('cta'),
        },
      };
      const res = await api('POST', '/api/briefs', payload);
      if (res?.brief?.id) {
        await api('PUT', `/api/projects/${page.id}/brief`, { brief_id: res.brief.id });
      }
      toast('Brief & script disimpan ke Bank Script.');
      await page.refresh();
    } catch (err) {
      toast(err.message, 'error');
    } finally {
      briefSaveBankBtn.disabled = false;
      briefSaveBankBtn.textContent = 'Simpan ke Bank Script';
    }
  }

  function buildBriefClipRejectionMap(rejections) {
    const map = new Map();
    for (const r of rejections || []) {
      const target = String(r.target || '').trim().toUpperCase();
      if (!target) continue;
      if (r.jenis === 'klip' && !map.has(target)) {
        map.set(target, r.alasan);
      }
    }
    return map;
  }

  function drawBrief() {
    const b = data?.matrix_brief || null;
    const timelines = data?.clip_timelines || {};
    const ready = (data?.clips || []).filter((c) => c.status === 'ready' && !c.duplicate_of && c.duration_sec > 0);
    const hasTimelines = ready.length > 0 && Object.keys(timelines).length > 0;
    const hasBrief = Boolean(b && (b.ringkasan || b.formula?.length || b.ditolak?.length || (data?.drafts?.length || 0) > 0));
    briefCard.hidden = !hasBrief && !hasTimelines;
    if (briefCard.hidden) return;

    if (b) {
      briefTitle.textContent = b.judul_brief || 'Brief & Formula AI';
      briefProdTag.hidden = !b.produk_utama;
      briefProdTag.textContent = b.produk_utama || '';
      const totalPoss = b.total_kemungkinan || expectedComboCount(data?.clips || []);
      const keptN = b.jumlah_kombinasi ?? (data?.drafts?.length || 0);
      briefFilterBadge.hidden = !totalPoss;
      briefFilterBadge.textContent = totalPoss > keptN
        ? `${keptN} lolos dari ${totalPoss}`
        : `${keptN} kombinasi`;
      briefCopyBtn.hidden = false;
      briefSaveBankBtn.hidden = false;
      briefSummary.textContent = b.ringkasan || '';
      briefVisualNote.hidden = !b.catatan_visual;
      briefVisualNote.textContent = b.catatan_visual || '';

      if (b.formula?.length) {
        formulasBox.hidden = false;
        formulasBox.replaceChildren(...b.formula.map((f) =>
          h('div', { class: 'formula-row' },
            h('div', { class: 'formula-row-main' },
              h('strong', {}, f.nama || 'Formula'),
              f.pola ? h('span', { class: 'tag' }, f.pola) : null),
            f.alasan ? h('p', { class: 'small secondary' }, f.alasan) : null)));
      } else {
        formulasBox.hidden = true;
        formulasBox.replaceChildren();
      }

      const fullBriefCaption = formatBrandCaption(b.caption_utama || '', data?.project);
      if (fullBriefCaption) {
        captionBox.hidden = false;
        captionBox.replaceChildren(
          h('span', { class: 'caption-label' }, 'Caption'),
          h('span', { class: 'caption-text small' }, fullBriefCaption),
          h('button', {
            type: 'button',
            class: 'button small ghost',
            onclick: () => copyText(fullBriefCaption, 'Caption disalin.'),
          }, icon('copy', 13), 'Salin'));
      } else {
        captionBox.hidden = true;
        captionBox.replaceChildren();
      }
    } else {
      briefTitle.textContent = 'Analisa Timeline Video';
      briefProdTag.hidden = true;
      briefFilterBadge.hidden = true;
      briefCopyBtn.hidden = true;
      briefSaveBankBtn.hidden = true;
      briefSummary.textContent = 'Klip sedang dibaca per timestamp sebelum AI menyusun Brief & Formula.';
      briefVisualNote.hidden = true;
      formulasBox.hidden = true;
      formulasBox.replaceChildren();
      captionBox.hidden = true;
      captionBox.replaceChildren();
    }

    if (hasTimelines) {
      const drafts = data?.drafts || [];
      const usedClipIds = new Set();
      for (const d of drafts) {
        for (const seg of d.segments || []) usedClipIds.add(seg.clip_id);
      }
      const clipScriptsByLabel = new Map();
      for (const cs of b?.naskah_klip || []) {
        if (cs.segmen) clipScriptsByLabel.set(cs.segmen.toUpperCase(), cs);
      }
      const clipRejMap = buildBriefClipRejectionMap(b?.ditolak);
      const hasFilteredStatus = Boolean(b && (drafts.length > 0 || (b.ditolak?.length || 0) > 0));

      breakdownSummary.textContent = `Rincian Timestamp & Script Klip · ${ready.length} klip`;

      const groups = [
        ['hook', 'Hook'],
        ['body', 'Body'],
        ['cta', 'CTA'],
      ];
      const rows = [];
      for (const [segKey, segTitle] of groups) {
        const segClips = ready.filter((c) => c.segment === segKey);
        if (!segClips.length) continue;
        rows.push(h('div', { class: `bd-group-head b-${segKey}` },
          h('span', { class: 'seg-dot', 'aria-hidden': 'true' }),
          h('span', { class: 'bd-group-title' }, segTitle),
          h('span', { class: 'muted small' }, `${segClips.length} klip`)));
        for (const c of segClips) {
          rows.push(renderClipBreakdownRow(c, timelines[c.id], usedClipIds.has(c.id), hasFilteredStatus, clipScriptsByLabel.get(c.label.toUpperCase()), clipRejMap.get(c.label.toUpperCase())));
        }
      }
      breakdownBody.replaceChildren(...rows);
      breakdownDetails.hidden = false;
    } else {
      breakdownDetails.hidden = true;
      breakdownBody.replaceChildren();
    }
  }

  function renderClipBreakdownRow(c, tl, isUsed, hasFilteredStatus, clipScript, rejReason) {
    const excluded = hasFilteredStatus && !isUsed;
    const statusBadge = !hasFilteredStatus
      ? h('span', { class: 'bd-badge' }, 'Siap')
      : excluded
        ? h('span', { class: 'bd-badge is-excl' }, 'Disisihkan')
        : h('span', { class: 'bd-badge is-used' }, 'Lolos');

    const camTag = tl?.gerakan_kamera ? `[Kamera: ${tl.gerakan_kamera}] ` : '';
    const visualParts = (tl?.timeline_visual || []).map((ph) =>
      `${fmtTime(ph.mulai)}–${fmtTime(ph.selesai)}: ${ph.ringkasan || ph.fase}`);
    const speechText = tl?.timeline_ucapan?.length
      ? tl.timeline_ucapan.map((sp) => `[${fmtTime(sp.mulai)}] "${sp.teks}"`).join(' ')
      : '';

    const scriptParts = [];
    if (clipScript?.teks_layar) scriptParts.push(`Layar: "${clipScript.teks_layar}"`);
    if (clipScript?.narasi) scriptParts.push(`Narasi: "${clipScript.narasi}"`);

    const noteEl = excluded && rejReason
      ? h('div', { class: 'bd-note small muted' }, rejReason)
      : scriptParts.length
        ? h('div', { class: 'bd-note small' }, scriptParts.join(' · '))
        : speechText
          ? h('div', { class: 'bd-note small secondary' }, `Ucapan: ${speechText}`)
          : null;

    return h('div', { class: `bd-row${excluded ? ' is-excluded' : ''}` },
      h('div', { class: 'bd-row-id' },
        h('strong', {}, c.label),
        h('span', { class: 'muted small bd-dur' }, fmtSec(c.duration_sec)),
        tl?.produk ? h('span', { class: 'muted small bd-prod-txt', title: tl.produk }, tl.produk) : null),
      h('div', { class: 'bd-row-main' },
        (camTag || visualParts.length) ? h('div', { class: 'bd-vis small secondary' }, `${camTag}${visualParts.join(' · ')}`) : null,
        noteEl),
      h('div', { class: 'bd-row-status' }, statusBadge));
  }

  function drawMatrix() {
    const drafts = data?.drafts || [];
    const expected = expectedComboCount(data?.clips || []);
    const b = data?.matrix_brief;
    const totalPoss = b?.total_kemungkinan || expected;
    if (drafts.length && totalPoss > drafts.length) {
      matrixCount.textContent = `${drafts.length} lolos dari ${totalPoss}`;
    } else {
      matrixCount.textContent = drafts.length ? `${drafts.length} video` : (expected ? `${expected} calon` : '0 video');
    }
    const hasDrafts = drafts.length > 0;
    btnPickRec.disabled = !hasDrafts;
    btnPickAll.disabled = !hasDrafts;
    btnPickClear.disabled = !selectedIds.size;

    drawRejections(b?.ditolak);

    if (!hasDrafts) {
      emptyNote.hidden = false;
      emptyNote.textContent = (composing || data?.matrix_composing)
        ? 'AI sedang menganalisa video per timestamp, menyaring formula yang nyambung, dan menulis script…'
        : (b?.ditolak?.length > 0)
          ? 'Tidak ada kombinasi yang lolos formula AI saat ini. Lihat rincian di bawah atau sesuaikan Arahan AI.'
          : expected > 0
            ? 'Menunggu analisa visual & suara selesai untuk menyusun Matrix Formula AI.'
            : 'Unggah klip minimal di 2 kategori (Hook, Body, CTA) untuk menyusun Matrix Formula AI.';
      matrixBody.replaceChildren();
      return;
    }
    emptyNote.hidden = true;
    if (viewMode === 'matrix') renderMatrixGrid(drafts);
    else renderCardList(drafts);
  }

  function drawRejections(rejections) {
    if (!rejections?.length) {
      rejectionsBox.hidden = true;
      rejectionsBox.replaceChildren();
      return;
    }
    rejectionsBox.hidden = false;
    const attrs = { class: 'rej-details' };
    if (rejections.length <= 4) attrs.open = true;
    rejectionsBox.replaceChildren(
      h('details', attrs,
        h('summary', { class: 'rej-summary' },
          h('span', {}, `Disisihkan oleh Formula AI (${rejections.length})`),
          h('span', { class: 'muted small' }, 'Alasan penolakan otomatis')),
        h('div', { class: 'rej-rows' }, rejections.map((r) =>
          h('div', { class: 'rej-row' },
            h('span', { class: 'rej-pill' }, r.target || '-'),
            r.jenis ? h('span', { class: 'rej-kind muted small' }, r.jenis) : null,
            h('span', { class: 'rej-reason small secondary' }, r.alasan || ''))))));
  }

  function draftLookup(drafts) {
    const map = new Map();
    for (const d of drafts) {
      const segKey = (d.segments || []).map((s) => s.clip_id).join('-');
      if (segKey) map.set(segKey, d);
    }
    return map;
  }

  function renderMatrixGrid(drafts) {
    const ready = (data.clips || []).filter((c) => c.status === 'ready' && !c.duplicate_of && c.duration_sec > 0);
    const hooks = ready.filter((c) => c.segment === 'hook');
    const bodies = ready.filter((c) => c.segment === 'body');
    const ctas = ready.filter((c) => c.segment === 'cta');
    const byKey = draftLookup(drafts);
    const usedIds = new Set();
    for (const d of drafts) {
      for (const s of d.segments || []) usedIds.add(s.clip_id);
    }

    const rawRows = hooks.length ? hooks : bodies;
    const rows = rawRows.filter((r) => usedIds.has(r.id));
    let rawCols = [];
    if (hooks.length) {
      const bList = bodies.length ? bodies : [null];
      const cList = ctas.length ? ctas : [null];
      for (const b of bList) {
        for (const c of cList) {
          rawCols.push([b, c].filter(Boolean));
        }
      }
    } else {
      rawCols = ctas.map((c) => [c]);
    }
    const cols = rawCols.filter((colClips) =>
      rows.some((rowClip) => byKey.has([rowClip, ...colClips].map((c) => c.id).join('-'))));
    if (!rows.length || !cols.length) {
      renderCardList(drafts);
      return;
    }

    const headCells = [
      h('th', { class: 'mx-corner' }, hooks.length ? 'Hook \\ Body+CTA' : 'Body \\ CTA'),
      ...cols.map((col) => {
        const title = col.map((c) => `${c.label}: ${c.original_name}`).join(' + ');
        const subs = col.map((c, idx) =>
          h('span', { class: 'muted small mx-col-sub' }, `${idx > 0 ? '+ ' : ''}${shortName(c.original_name)}`));
        return h('th', { class: 'mx-col-head', title },
          h('strong', {}, col.map((c) => c.label).join(' + ')),
          ...subs);
      }),
    ];

    const bodyRows = rows.map((rowClip) => {
      const rowTh = h('th', { class: 'mx-row-head', title: `${rowClip.label}: ${rowClip.original_name}` },
        h('strong', {}, rowClip.label),
        h('span', { class: 'muted small mx-row-sub' }, shortName(rowClip.original_name)));
      const cells = cols.map((colClips) => {
        const key = [rowClip, ...colClips].map((c) => c.id).join('-');
        const d = byKey.get(key);
        if (!d) return h('td', { class: 'mx-cell is-empty' }, '—');
        return renderMatrixCell(d);
      });
      return h('tr', {}, rowTh, ...cells);
    });

    const table = h('table', { class: 'mx-table' },
      h('thead', {}, h('tr', {}, ...headCells)),
      h('tbody', {}, ...bodyRows));
    matrixBody.replaceChildren(h('div', { class: 'mx-scroll' }, table));
  }

  function renderMatrixCell(d) {
    const checked = selectedIds.has(d.draft_id);
    const out = outputForDraft(d);
    const dur = comboDurationSec(d);
    const scriptInfo = data?.matrix_brief?.naskah_kombinasi?.[d.combo_key];
    const cls = ['mx-cell'];
    if (checked) cls.push('is-checked');
    if (d.recommended) cls.push('is-rec');
    if (out?.status === 'done') cls.push('is-done');

    const check = h('input', {
      type: 'checkbox',
      checked,
      'aria-label': `Pilih ${d.name}`,
      onchange: () => toggleDraft(d.draft_id, check.checked),
    });
    const scorePill = h('span', {
      class: d.recommended ? 'mx-score is-rec' : 'mx-score',
      title: d.reason || d.name,
    }, d.recommended ? [icon('star', 11), String(d.score || '-')] : String(d.score || '-'));
    const playBtn = h('button', {
      type: 'button',
      class: 'mx-play',
      title: `Putar pratinjau & lihat script ${d.name}`,
      'aria-label': `Putar pratinjau ${d.name}`,
      onclick: () => openPreview(d),
    }, icon('play', 12));

    let statusEl;
    if (out?.status === 'done') {
      statusEl = h('button', { type: 'button', class: 'link small mx-status is-done', onclick: onOpenOutputs }, 'Selesai');
    } else if (out?.status === 'queued' || out?.status === 'rendering') {
      statusEl = h('span', { class: 'mx-status is-busy' }, out.status === 'rendering' ? 'Dirender…' : 'Antri…');
    } else if (out?.status === 'failed') {
      statusEl = h('span', { class: 'mx-status is-fail', title: out.error || '' }, 'Gagal');
    } else {
      statusEl = null;
    }

    const shortTitle = stripComboPrefix(d.name);
    const tooltip = [d.name, scriptInfo?.formula ? `Formula: ${scriptInfo.formula}` : '', d.reason].filter(Boolean).join('\n');
    return h('td', { class: cls.join(' '), title: tooltip },
      h('div', { class: 'mx-cell-top' }, check, scorePill, playBtn),
      shortTitle ? h('div', { class: 'mx-cell-title small' }, shortTitle) : null,
      h('div', { class: 'mx-cell-bot' },
        h('span', { class: 'muted mx-dur' }, fmtSec(dur)),
        statusEl));
  }

  function formatScriptCopyText(d) {
    const scriptInfo = data?.matrix_brief?.naskah_kombinasi?.[d.combo_key];
    const parts = [d.name];
    if (scriptInfo?.formula) parts.push(`Formula: ${scriptInfo.formula}`);
    if (scriptInfo?.baris?.length) {
      parts.push('', 'TIMELINE & SCRIPT:');
      for (const ln of scriptInfo.baris) {
        const line = [`[${fmtTime(ln.mulai_dtk)}–${fmtTime(ln.selesai_dtk)}] ${ln.segmen}`];
        if (ln.teks_layar) line.push(`Layar: "${ln.teks_layar}"`);
        if (ln.narasi) line.push(`${ln.suara_asli ? 'Ucapan' : 'Narasi'}: "${ln.narasi}"`);
        parts.push(line.join(' · '));
      }
    }
    appendBrandScriptBlock(parts, data?.project);
    const fullCaption = formatBrandCaption(scriptInfo?.caption || data?.matrix_brief?.caption_utama || '', data?.project);
    if (fullCaption) parts.push('', `CAPTION:\n${fullCaption}`);
    return parts.join('\n');
  }

  function renderCardList(drafts) {
    const ready = readyClipsMap();
    const cards = drafts.map((d) => {
      const checked = selectedIds.has(d.draft_id);
      const out = outputForDraft(d);
      const first = ready.get(d.segments?.[0]?.clip_id);
      const dur = comboDurationSec(d);
      const scriptInfo = data?.matrix_brief?.naskah_kombinasi?.[d.combo_key] || null;
      const cls = ['card', 'mx-card'];
      if (checked) cls.push('is-checked');
      if (d.recommended) cls.push('is-rec');

      const check = h('input', {
        type: 'checkbox',
        checked,
        onchange: () => toggleDraft(d.draft_id, check.checked),
      });
      const flow = (d.segments || []).map((seg, i) => {
        const lbl = ready.get(seg.clip_id)?.label || '?';
        const tr = i + 1 < d.segments.length && seg.transition?.type ? `→${seg.transition.type}→` : (i + 1 < d.segments.length ? '→' : '');
        return lbl + tr;
      }).join(' ');
      const statusText = out?.status === 'done' ? 'Selesai dirender'
        : out?.status === 'rendering' ? 'Dirender…'
          : out?.status === 'queued' ? 'Dalam antrean'
            : out?.status === 'failed' ? 'Gagal'
              : fmtSec(dur);

      const scriptPreview = scriptInfo?.baris?.length
        ? h('div', { class: 'mx-card-scripts small' }, scriptInfo.baris.map((ln) => {
            const text = ln.teks_layar || ln.narasi || ln.visual || '-';
            return h('div', { class: 'mx-card-srow' },
              h('span', { class: 'bd-ts' }, fmtTime(ln.mulai_dtk)),
              h('strong', {}, ln.segmen),
              h('span', {}, text));
          }))
        : null;

      const cardCaption = formatBrandCaption(scriptInfo?.caption || '', data?.project);
      return h('article', { class: cls.join(' ') },
        h('div', { class: 'mx-card-top' },
          h('label', { class: 'check' }, check, h('strong', {}, d.name)),
          h('span', { class: d.recommended ? 'mx-score is-rec' : 'mx-score' },
            d.recommended ? [icon('star', 11), String(d.score)] : String(d.score || '-'))),
        h('div', { class: 'mx-card-mid' },
          h('button', { type: 'button', class: 'mx-card-thumb', onclick: () => openPreview(d), 'aria-label': `Putar ${d.name}` },
            clipThumb(first),
            h('span', { class: 'draft-play', 'aria-hidden': 'true' })),
          h('div', { class: 'mx-card-info' },
            h('p', { class: 'muted small' }, scriptInfo?.formula ? `${flow} · ${scriptInfo.formula}` : flow),
            d.reason ? h('p', { class: 'small secondary' }, d.reason) : null,
            h('p', { class: 'muted small' }, statusText))),
        scriptPreview,
        cardCaption ? h('p', { class: 'muted small mx-card-caption' }, `Caption: ${cardCaption}`) : null,
        h('div', { class: 'mx-card-actions' },
          h('button', { type: 'button', class: 'button small ghost', onclick: () => copyText(formatScriptCopyText(d), `Script ${d.name} disalin.`) }, icon('copy', 13), 'Salin Script'),
          h('button', { type: 'button', class: 'button small', onclick: () => openPreview(d) }, icon('play', 12), 'Pratinjau')));
    });
    matrixBody.replaceChildren(h('div', { class: 'mx-cards' }, ...cards));
  }

  function openPreview(d) {
    const ready = readyClipsMap();
    if (!d?.segments?.length || d.segments.some((s) => !ready.has(s.clip_id))) {
      toast('Media klip untuk draf ini belum siap.', 'warn');
      return;
    }
    previewDraftId = d.draft_id;
    previewPlayer.captions(data.stt_enabled ? data.captions : {});
    previewPlayer.showSubtitles(withSubtitles());
    previewPlayer.set(d.segments, data.project, ready, 0, true);
    syncPreviewDetails(d);
    pvModal.hidden = false;
  }

  function cleanLayerText(val) {
    return String(val || '').replace(/\{/g, '(').replace(/\}/g, ')').replace(/\\/g, '/').replace(/[\u0000-\u001F\u007F]/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 60);
  }

  function markPreviewDirty() {
    pvDirty = true;
    pvSaveBtn.hidden = false;
    pvSaveBtn.disabled = pvSaving;
  }

  function refreshCaptionPreview() {
    const raw = pvCaptionInput.value.trim();
    const withBrand = formatBrandCaption(raw, data?.project);
    if (withBrand && withBrand !== raw) {
      pvCaptionBrand.hidden = false;
      pvCaptionBrand.textContent = `Pratinjau + Brand: ${withBrand}`;
    } else {
      pvCaptionBrand.hidden = true;
      pvCaptionBrand.textContent = '';
    }
  }

  function updatePreviewSegmentLayer(segIdx, rawText, position) {
    const seg = pvSegments[segIdx];
    if (!seg) return;
    const layers = Array.isArray(seg.layers) ? [...seg.layers] : [];
    const textIdx = layers.findIndex((l) => l.type === 'text');
    const existing = textIdx >= 0 ? layers[textIdx] : null;
    const cleaned = cleanLayerText(rawText);
    const otherLayers = layers.filter((l) => l.type !== 'text');
    if (cleaned) {
      const incoming = segIdx > 0 ? overlap(pvSegments[segIdx - 1]) : 0;
      const maxEnd = advance(seg);
      const avail = Math.max(1, maxEnd - incoming);
      const pad = Math.min(5, Math.max(0, Math.floor(avail / 6)));
      const startFrame = Math.min(maxEnd - 1, Math.max(incoming, existing ? existing.start_frame : incoming + pad));
      const maxDur = Math.max(1, maxEnd - startFrame);
      const durFrames = existing
        ? Math.min(Math.max(1, existing.duration_frames), maxDur)
        : Math.max(1, Math.min(maxDur, maxEnd - startFrame - pad));
      otherLayers.push({
        type: 'text',
        start_frame: startFrame,
        duration_frames: durFrames,
        position: position || existing?.position || 'bottom',
        style: existing?.style || 'headline',
        text: cleaned,
      });
    }
    seg.layers = otherLayers;
    markPreviewDirty();
    const fps = data?.project?.fps || 30;
    const curFrame = Math.round(previewPlayer.time() * fps);
    previewPlayer.set(pvSegments, data.project, readyClipsMap(), curFrame, previewPlayer.playing());
  }

  function closePreview() {
    previewDraftId = 0;
    pvSegments = [];
    pvDirty = false;
    pvSaveBtn.hidden = true;
    previewPlayer.clear();
    pvModal.hidden = true;
  }

  function stepPreview(delta) {
    const drafts = data?.drafts || [];
    if (!drafts.length || !previewDraftId) return;
    const idx = drafts.findIndex((d) => d.draft_id === previewDraftId);
    if (idx < 0) return;
    const nextIdx = (idx + delta + drafts.length) % drafts.length;
    openPreview(drafts[nextIdx]);
  }

  function copyPreviewScript() {
    const d = (data?.drafts || []).find((x) => x.draft_id === previewDraftId);
    if (!d) return;
    copyText(formatScriptCopyText(d), 'Script & Caption disalin.');
  }

  function syncPreviewDetails(d) {
    const drafts = data?.drafts || [];
    const idx = drafts.findIndex((x) => x.draft_id === d.draft_id);
    const scriptInfo = data?.matrix_brief?.naskah_kombinasi?.[d.combo_key] || null;
    pvSegments = JSON.parse(JSON.stringify(d.segments || []));
    pvDirty = false;
    pvSaveBtn.hidden = true;
    pvSaveBtn.disabled = false;
    pvSaveBtn.textContent = 'Simpan Teks';
    pvTitle.textContent = d.name;
    pvScore.textContent = d.score ? String(d.score) : '';
    pvScore.hidden = !d.score;
    pvBadge.hidden = !d.recommended;
    pvFormula.hidden = !scriptInfo?.formula;
    pvFormula.textContent = scriptInfo?.formula || '';
    pvReason.textContent = d.reason || 'Susunan timeline otomatis dari analisis klip.';
    pvReason.hidden = !pvReason.textContent;
    pvSelectCheck.checked = selectedIds.has(d.draft_id);
    pvPrevBtn.disabled = drafts.length < 2;
    pvNextBtn.disabled = drafts.length < 2;
    if (idx >= 0) pvTitle.title = `Video ${idx + 1} dari ${drafts.length}`;

    const out = outputForDraft(d);
    const busy = out && (out.status === 'queued' || out.status === 'rendering');
    pvRenderBtn.disabled = Boolean(busy);
    pvRenderBtn.replaceChildren(
      icon('play', 14),
      busy ? (out.status === 'rendering' ? 'Dirender…' : 'Dalam antrean…')
        : out?.status === 'done' ? 'Render ulang' : 'Render MP4');

    const ready = readyClipsMap();
    const fps = data?.project?.fps || 30;
    let atFrames = 0;
    const rows = pvSegments.map((seg, i) => {
      const c = ready.get(seg.clip_id);
      const startAt = atFrames / fps;
      const stepFrames = advance(seg);
      const endAt = (atFrames + stepFrames) / fps;
      atFrames += stepFrames;

      const sLine = scriptInfo?.baris?.[i] || null;
      const speechTag = c && (c.transcript_segments?.length || 0) > 0 ? 'Ucapan asli' : 'Visual';
      const existingLayer = (seg.layers || []).find((l) => l.type === 'text') || null;
      const headLine = `${i + 1}. ${c?.label || '?'} (${fmtTime(startAt)}–${fmtTime(endAt)}) · ${speechTag}`;
      const posSelect = h('select', { class: 'pv-pos-select', 'aria-label': `Posisi teks segmen ${i + 1}` },
        h('option', { value: 'bottom', selected: (existingLayer?.position || 'bottom') === 'bottom' }, 'Bawah'),
        h('option', { value: 'center', selected: existingLayer?.position === 'center' }, 'Tengah'),
        h('option', { value: 'top', selected: existingLayer?.position === 'top' }, 'Atas'));
      const textInput = h('input', {
        type: 'text',
        class: 'pv-layer-input',
        maxlength: '60',
        value: existingLayer?.text || '',
        placeholder: 'Teks layar (kosongkan = tanpa teks)',
        'aria-label': `Teks layar segmen ${i + 1}`,
        oninput() { updatePreviewSegmentLayer(i, textInput.value, posSelect.value); },
      });
      posSelect.onchange = () => updatePreviewSegmentLayer(i, textInput.value, posSelect.value);
      const tr = i + 1 < pvSegments.length && seg.transition?.type
        ? h('span', { class: 'muted small' }, `Transisi: ${transitionNames[seg.transition.type] || seg.transition.type} (${(seg.transition.frames / fps).toFixed(2).replace('.', ',')} dtk)`)
        : null;
      return h('div', { class: 'pv-seg-item' },
        h('strong', { class: 'small' }, headLine),
        h('div', { class: 'pv-layer-edit' }, textInput, posSelect),
        sLine?.narasi ? h('span', { class: 'small muted' }, `${sLine.suara_asli ? 'Ucapan' : 'Narasi'}: "${sLine.narasi}"`) : null,
        tr);
    });
    pvTimelineInfo.replaceChildren(...rows);

    pvCaptionInput.value = scriptInfo?.caption || data?.matrix_brief?.caption_utama || '';
    refreshCaptionPreview();
  }

  async function savePreviewEdits() {
    const d = (data?.drafts || []).find((x) => x.draft_id === previewDraftId);
    if (!d || pvSaving) return false;
    pvSaving = true;
    pvSaveBtn.disabled = true;
    pvSaveBtn.textContent = 'Menyimpan…';
    const captionVal = pvCaptionInput.value.trim();
    try {
      const saved = await api('PUT', `/api/projects/${page.id}/drafts/${d.draft_id}`, {
        draft_id: d.draft_id,
        name: d.name,
        revision: d.revision,
        segments: pvSegments,
        caption: captionVal,
      });
      d.revision = saved.revision;
      d.segments = saved.segments || pvSegments;
      if (d.combo_key && data?.matrix_brief) {
        if (!data.matrix_brief.naskah_kombinasi) data.matrix_brief.naskah_kombinasi = {};
        const prevScript = data.matrix_brief.naskah_kombinasi[d.combo_key] || { kode: d.combo_key, baris: [] };
        prevScript.caption = captionVal;
        if (Array.isArray(prevScript.baris)) {
          pvSegments.forEach((seg, idx) => {
            if (prevScript.baris[idx]) {
              const txt = (seg.layers || []).find((l) => l.type === 'text')?.text || '';
              prevScript.baris[idx].teks_layar = txt;
            }
          });
        }
        data.matrix_brief.naskah_kombinasi[d.combo_key] = prevScript;
      }
      pvDirty = false;
      pvSaveBtn.hidden = true;
      pvSaveBtn.textContent = 'Simpan Teks';
      toast('Teks & caption disimpan.');
      await page.refresh();
      return true;
    } catch (e) {
      toast(e.message, 'error');
      return false;
    } finally {
      pvSaving = false;
      pvSaveBtn.disabled = false;
      if (pvDirty) pvSaveBtn.textContent = 'Simpan Teks';
    }
  }

  async function renderPreviewed() {
    const d = (data?.drafts || []).find((x) => x.draft_id === previewDraftId);
    if (!d) return;
    if (pvDirty) {
      const savedOK = await savePreviewEdits();
      if (!savedOK) return;
    }
    pvRenderBtn.disabled = true;
    try {
      const res = await api('POST', `/api/projects/${page.id}/drafts/render-batch`, {
        drafts: [{ draft_id: d.draft_id, revision: d.revision }],
        subtitles: withSubtitles(),
      });
      toast(res.queued ? `"${d.name}" masuk antrean render.` : `"${d.name}" sudah tersedia di Unduh.`);
      await page.refresh();
    } catch (e) {
      toast(e.message, 'error');
    } finally {
      if (!disposed && !page.stopped) {
        const cur = (data?.drafts || []).find((x) => x.draft_id === previewDraftId);
        if (cur && !pvDirty) syncPreviewDetails(cur);
      }
    }
  }
}
