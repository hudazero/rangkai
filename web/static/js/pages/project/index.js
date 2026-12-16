import { SEGMENTS, TRANSCRIPT_PENDING } from '../../constants.js';
import { icon } from '../../components/icons.js';
import { getCachedProjects, syncNavbar } from '../../components/navbar.js';
import { api, uploadWatermarkLogo } from '../../lib/api.js';
import { hasBrandTags, normalizeHashtags } from '../../lib/branding.js';
import { app, h, toast } from '../../lib/dom.js';
import { makeClips } from './clips.js';
import { makeMatrixView } from './matrix-view.js';
import { makeOutputs } from './outputs.js';

function aspectName(w, hVal) {
  if (!w || !hVal) return '';
  if (w * 16 === hVal * 9) return '9:16';
  if (w * 5 === hVal * 4) return '4:5';
  if (w === hVal) return '1:1';
  if (w * 9 === hVal * 16) return '16:9';
  return `${w}:${hVal}`;
}

export function projectPage(id, isCurrent) {
  const page = {
    id,
    stopped: false,
    data: null,
    uploading: {},
    rendering: false,
    refresh,
  };
  const clips = makeClips(page);
  Object.assign(page, clips, makeOutputs(page));

  let timer = null;
  let refreshSeq = 0;
  let activeStep = 'upload';
  let autoSteppedCombo = false;
  let subsLoaded = false;
  let subsOn = true;
  let allProjects = getCachedProjects();
  const subsKey = `rangkai:subtitles:${id}`;
  const sideKey = 'rangkai:sidebar_collapsed';
  let sideCollapsed = false;
  let brandingTimer = null;
  let brandingSeq = 0;
  let wmKindUI = 'none';
  try { sideCollapsed = localStorage.getItem(sideKey) === '1'; } catch {}

  const projectSwitcher = h('select', {
    class: 'vc-proj-switcher',
    'aria-label': 'Pindah proyek',
    onchange() {
      const val = projectSwitcher.value;
      if (val === '__all__') {
        location.hash = '#/';
      } else if (Number(val) > 0 && Number(val) !== id) {
        location.hash = `#/p/${Number(val)}`;
      }
    },
  }, h('option', { value: String(id) }, 'Memuat proyek…'));

  const uploadCount = h('span', { class: 'vc-step-count', hidden: true });
  const stepUpload = stepBtn('1', 'Upload', () => goStep('upload'), uploadCount);
  const briefCount = h('span', { class: 'vc-step-count', hidden: true });
  const stepBrief = stepBtn('2', 'Brief & Script', () => goStep('brief'), briefCount);
  const comboCount = h('span', { class: 'vc-step-count', hidden: true });
  const stepCombo = stepBtn('3', 'Matrix', () => goStep('combo'), comboCount);
  const downloadCount = h('span', { class: 'vc-step-count', hidden: true });
  const stepDownload = stepBtn('4', 'Unduh', () => goStep('download'), downloadCount);

  const toggleSideBtn = h('button', {
    type: 'button',
    class: 'button small ghost',
    'aria-controls': 'vc-sidebar',
    'aria-expanded': String(!sideCollapsed),
    title: 'Tampilkan atau sembunyikan Pengaturan',
    onclick: toggleSidebar,
  }, icon('panel-right', 15), 'Pengaturan');

  const topbar = h('header', { class: 'vc-topbar' },
    h('div', { class: 'vc-top-left' },
      h('a', { href: '#/', class: 'vc-brand' }, 'Rangkai'),
      h('span', { class: 'vc-sep', 'aria-hidden': 'true' }, '/'),
      projectSwitcher),
    h('nav', { class: 'vc-steps', 'aria-label': 'Langkah Studio' },
      stepUpload,
      stepBrief,
      stepCombo,
      stepDownload),
    h('div', { class: 'vc-top-right' },
      h('a', { href: '#/briefs', class: 'button small ghost' }, 'Bank Script'),
      h('a', { href: '#/new', class: 'button small ghost' }, icon('plus', 14), 'Proyek Baru'),
      toggleSideBtn));

  const sideFormat = h('span', { class: 'vc-pill' }, '—');
  const sideFps = h('span', { class: 'vc-pill muted-pill' }, '—');
  const sideSizeNote = h('span', { class: 'muted small vc-size-note' });
  const sideTrim = h('span', { class: 'muted small' });
  const subCheck = h('input', {
    type: 'checkbox',
    onchange() { setSubtitles(subCheck.checked); },
  });
  const subField = h('label', { class: 'check vc-check', hidden: true }, subCheck, 'Subtitle suara otomatis');
  const instructionInput = h('textarea', {
    rows: '3',
    maxlength: '1000',
    placeholder: 'Mis. fokus produk DetoGreen saja, durasi ringkas, atau utamakan hook pegang botol',
    oninput() { syncInstructionState(); },
  });
  const recomposeBtn = h('button', {
    type: 'button',
    class: 'button vc-side-btn',
    onclick: onRecompose,
  }, 'Susun Ulang Formula');
  const analyzeBtn = h('button', {
    type: 'button',
    class: 'button small vc-side-btn',
    onclick: onAnalyzeVisual,
  }, 'Analisis Ulang Visual');
  const deleteBtn = h('button', {
    type: 'button',
    class: 'button small danger ghost vc-side-btn',
    onclick: deleteProject,
  }, 'Hapus proyek');

  const collapseSideBtn = h('button', {
    type: 'button',
    class: 'button small ghost vc-side-collapse',
    title: 'Sembunyikan Pengaturan',
    'aria-label': 'Sembunyikan panel Pengaturan',
    onclick: toggleSidebar,
  }, icon('chevron-right', 15));

  const wmStatusPill = h('span', { class: 'vc-pill muted-pill' }, 'Mati');
  const wmKindButtons = {
    none: h('button', { type: 'button', class: 'vc-seg-btn', 'aria-pressed': 'true', onclick: () => setWatermarkKind('none') }, 'Mati'),
    text: h('button', { type: 'button', class: 'vc-seg-btn', 'aria-pressed': 'false', onclick: () => setWatermarkKind('text') }, 'Teks'),
    logo: h('button', { type: 'button', class: 'vc-seg-btn', 'aria-pressed': 'false', onclick: () => setWatermarkKind('logo') }, 'Logo'),
  };
  const wmTextInput = h('input', {
    type: 'text',
    maxlength: '48',
    placeholder: 'Mis. @tokokamu',
    oninput() { queueBrandingSave(450); },
    onkeydown(e) {
      if (e.key === 'Enter') {
        e.preventDefault();
        saveBrandingNow();
      }
    },
  });
  const wmTextRow = h('label', { class: 'vc-side-field', hidden: true },
    h('span', { class: 'vc-side-label' }, 'Teks watermark'),
    wmTextInput);

  const wmFileInput = h('input', {
    type: 'file',
    accept: 'image/png,image/jpeg,image/gif',
    hidden: true,
    onchange() {
      const f = wmFileInput.files?.[0];
      wmFileInput.value = '';
      if (f) onUploadLogo(f);
    },
  });
  const wmUploadBtn = h('button', {
    type: 'button',
    class: 'button small vc-side-btn',
    onclick: () => wmFileInput.click(),
  }, 'Unggah Logo PNG/JPG');
  const wmLogoImg = h('img', { class: 'vc-wm-thumb', alt: '' });
  const wmDelLogoBtn = h('button', {
    type: 'button',
    class: 'button small ghost danger',
    onclick: onDeleteLogo,
  }, 'Hapus');
  const wmLogoPreview = h('div', { class: 'vc-wm-preview', hidden: true },
    wmLogoImg,
    h('span', { class: 'muted small' }, 'Logo tersimpan'),
    wmDelLogoBtn);
  const wmLogoRow = h('div', { class: 'vc-side-field', hidden: true },
    wmFileInput,
    wmUploadBtn,
    wmLogoPreview);

  const wmPosSelect = h('select', {
    'aria-label': 'Posisi watermark',
    onchange() { saveBrandingNow(); },
  },
  h('option', { value: 'top-right' }, 'Kanan Atas'),
  h('option', { value: 'top-left' }, 'Kiri Atas'),
  h('option', { value: 'bottom-right' }, 'Kanan Bawah'),
  h('option', { value: 'bottom-left' }, 'Kiri Bawah'));
  const wmOpacityVal = h('output', { class: 'muted small vc-opacity-out' }, '75%');
  const wmOpacityInput = h('input', {
    type: 'range',
    min: '15',
    max: '100',
    step: '5',
    value: '75',
    'aria-label': 'Transparansi watermark',
    oninput() {
      wmOpacityVal.textContent = `${wmOpacityInput.value}%`;
      queueBrandingSave(250);
    },
  });
  const wmPosOpacityBox = h('div', { class: 'vc-wm-opts', hidden: true },
    h('label', { class: 'vc-side-field' },
      h('span', { class: 'vc-side-label' }, 'Posisi pojok'),
      wmPosSelect),
    h('label', { class: 'vc-side-field' },
      h('div', { class: 'vc-range-head' },
        h('span', { class: 'vc-side-label' }, 'Transparansi'),
        wmOpacityVal),
      wmOpacityInput));

  const wmGroup = h('details', { class: 'vc-side-group' },
    h('summary', { class: 'vc-group-sum' }, h('span', {}, 'Watermark'), wmStatusPill),
    h('div', { class: 'vc-group-body' },
      h('div', { class: 'vc-seg', role: 'group', 'aria-label': 'Jenis watermark' },
        wmKindButtons.none, wmKindButtons.text, wmKindButtons.logo),
      wmTextRow,
      wmLogoRow,
      wmPosOpacityBox));

  const brandStatusPill = h('span', { class: 'vc-pill muted-pill' }, 'Kosong');
  const autofillBrandBtn = h('button', {
    type: 'button',
    class: 'link small vc-autofill-btn',
    hidden: true,
    onclick: autofillFromBrief,
  }, 'Isi dari Brief AI');
  const brandNameInput = h('input', {
    type: 'text',
    maxlength: '60',
    placeholder: 'Mis. @detogreen.id',
    oninput() { queueBrandingSave(450); },
  });
  const brandProductInput = h('input', {
    type: 'text',
    maxlength: '100',
    placeholder: 'Mis. DetoGreen Teh Herbal',
    oninput() { queueBrandingSave(450); },
  });
  const brandHashtagsInput = h('input', {
    type: 'text',
    maxlength: '160',
    placeholder: '#detogreen #tehherbal',
    oninput() { queueBrandingSave(450); },
  });
  const brandGroup = h('details', { class: 'vc-side-group' },
    h('summary', { class: 'vc-group-sum' }, h('span', {}, 'Tag Produk & Brand'), brandStatusPill),
    h('div', { class: 'vc-group-body' },
      autofillBrandBtn,
      h('label', { class: 'vc-side-field' },
        h('span', { class: 'vc-side-label' }, 'Akun / Brand'),
        brandNameInput),
      h('label', { class: 'vc-side-field' },
        h('span', { class: 'vc-side-label' }, 'Nama Produk / SKU'),
        brandProductInput),
      h('label', { class: 'vc-side-field' },
        h('span', { class: 'vc-side-label' }, 'Hashtag'),
        brandHashtagsInput)));

  const sidebar = h('aside', { id: 'vc-sidebar', class: 'vc-sidebar' },
    h('div', { class: 'vc-side-section' },
      h('div', { class: 'vc-side-head' },
        h('h2', { class: 'vc-side-heading' }, 'Pengaturan'),
        collapseSideBtn),
      h('div', { class: 'vc-format-box' },
        h('div', { class: 'vc-format-row' }, sideFormat, sideFps, sideSizeNote),
        sideTrim),
      subField),
    h('label', { class: 'vc-side-field' },
      h('span', { class: 'vc-side-label' }, 'Arahan AI (opsional)'),
      instructionInput),
    recomposeBtn,
    wmGroup,
    brandGroup,
    h('details', { class: 'vc-advanced' },
      h('summary', {}, 'Lanjutan'),
      h('div', { class: 'vc-advanced-body' }, analyzeBtn, deleteBtn)));

  const pausedBanner = h('div', { class: 'banner warn', role: 'alert', hidden: true });
  const guideSummary = h('summary', { class: 'script-guide-sum' });
  const guideBody = h('div', { class: 'script-guide-body' });
  const guideCard = h('details', { class: 'card script-guide-card', hidden: true }, guideSummary, guideBody);
  const buckets = Object.fromEntries(SEGMENTS.map((s, idx) => [s.key, page.makeBucket(s, idx + 1)]));
  const bucketsSection = h('section', { class: 'buckets' }, SEGMENTS.map((s) => buckets[s.key].el));

  const matrix = makeMatrixView(page, {
    onSelectionChange: syncBottomBar,
    onOpenOutputs: () => goStep('download'),
    withSubtitles,
  });

  const workView = h('div', { class: 'vc-work' }, guideCard, bucketsSection, matrix.el);
  const backToMatrixBtn = h('button', {
    type: 'button',
    class: 'button small ghost',
    onclick: () => goStep('combo'),
  }, icon('arrow-left', 14), 'Kembali ke Matrix');
  const downloadView = h('div', { class: 'vc-downloads', hidden: true },
    h('section', { class: 'card' },
      h('div', { class: 'outputs-head' },
        page.outputsTitle,
        page.progress,
        h('div', { class: 'outputs-head-actions' }, backToMatrixBtn, page.zipLink)),
      page.queueLine,
      page.outputsEmpty,
      page.outputsGrid,
      page.moreBtn));

  const bottomText = h('span', { class: 'secondary small vc-bottom-count' }, '0 video dipilih');
  const bottomViewDone = h('button', {
    type: 'button',
    class: 'link small',
    hidden: true,
    onclick: () => goStep('download'),
  }, 'Lihat hasil');
  const bottomZip = h('a', { class: 'button disabled', 'aria-disabled': 'true' }, icon('download', 14), 'Unduh ZIP (0)');
  const renderBatchBtn = h('button', {
    type: 'button',
    class: 'button primary',
    disabled: true,
    onclick: onRenderBatch,
  }, icon('play', 14), 'Render terpilih (0)');
  const bottombar = h('footer', { class: 'vc-bottombar' },
    h('div', { class: 'vc-bottom-left' }, bottomText, bottomViewDone),
    h('div', { class: 'vc-bottom-right' }, bottomZip, renderBatchBtn));

  const mainEl = h('div', { class: 'vc-main' },
    pausedBanner,
    workView,
    downloadView);
  const shellEl = h('div', { class: 'vc-shell' }, mainEl, sidebar);

  app.classList.add('with-vc');
  app.replaceChildren(
    topbar,
    shellEl,
    bottombar,
    clips.modalEl,
    matrix.modalEl);

  applySidebarState();

  if (!allProjects.length) {
    api('GET', '/api/projects')
      .then((res) => {
        if (page.stopped) return;
        allProjects = res?.projects || [];
        renderProjectSwitcher();
      })
      .catch(() => {});
  } else {
    renderProjectSwitcher();
  }

  applyStep();
  refresh();

  const dispose = () => {
    page.stopped = true;
    clearTimeout(timer);
    clearTimeout(brandingTimer);
    clips.dispose();
    matrix.dispose();
    for (const v of page.outputsGrid.querySelectorAll('video')) v.pause();
    app.classList.remove('with-vc');
  };
  return dispose;

  function toggleSidebar() {
    sideCollapsed = !sideCollapsed;
    try { localStorage.setItem(sideKey, sideCollapsed ? '1' : '0'); } catch {}
    applySidebarState();
  }

  async function unlinkBrief() {
    try {
      await api('PUT', `/api/projects/${id}/brief`, { brief_id: null });
      toast('Panduan Bank Script dilepas dari proyek.');
      await refresh();
    } catch (e) {
      toast(e.message, 'error');
    }
  }

  function syncGuideCard(sb) {
    if (!sb) {
      guideCard.hidden = true;
      guideBody.replaceChildren();
      return;
    }
    guideCard.hidden = false;
    const hN = sb.takes?.hooks?.length || 0;
    const bN = sb.takes?.bodies?.length || 0;
    const cN = sb.takes?.ctas?.length || 0;
    guideSummary.replaceChildren(
      h('span', { class: 'tag' }, 'Bank Script'),
      h('strong', {}, sb.title),
      sb.product ? h('span', { class: 'muted small' }, sb.product) : null,
      h('span', { class: 'muted small guide-sum-meta' }, `${hN}H · ${bN}B · ${cN}C`));

    const cols = [
      ['hooks', '01 Hook', 'is-hook'],
      ['bodies', '02 Body', 'is-body'],
      ['ctas', '03 CTA', 'is-cta'],
    ].map(([k, title, cls]) => {
      const items = sb.takes?.[k] || [];
      return h('div', { class: 'guide-col' },
        h('div', { class: `guide-col-head ${cls}` }, h('strong', {}, title), h('span', { class: 'muted small' }, `${items.length} varian`)),
        ...items.map((t) => h('div', { class: 'guide-take' },
          h('div', { class: 'guide-take-top' }, h('strong', { class: 'small' }, t.label), h('span', { class: 'muted small' }, `${t.duration_sec || 5} dtk`)),
          t.script ? h('p', { class: 'small' }, `"${t.script}"`) : null,
          t.visual ? h('p', { class: 'muted small' }, t.visual) : null)));
    });

    guideBody.replaceChildren(
      h('div', { class: 'guide-top-meta' },
        sb.notes ? h('p', { class: 'small secondary' }, sb.notes) : h('span', { class: 'muted small' }, sb.audience ? `Audiens: ${sb.audience}` : ''),
        h('div', { class: 'guide-actions' },
          h('a', { href: `#/briefs?id=${sb.id}`, class: 'button small ghost' }, 'Edit di Bank Script'),
          h('button', { type: 'button', class: 'button small ghost', onclick: unlinkBrief }, 'Lepas'))),
      h('div', { class: 'guide-grid' }, ...cols));
  }

  function applySidebarState() {
    shellEl.classList.toggle('is-side-collapsed', sideCollapsed);
    bottombar.classList.toggle('is-side-collapsed', sideCollapsed);
    sidebar.hidden = sideCollapsed;
    toggleSideBtn.setAttribute('aria-expanded', String(!sideCollapsed));
    toggleSideBtn.classList.toggle('is-open', !sideCollapsed);
  }

  function stepBtn(num, label, onclick, extra) {
    return h('button', { type: 'button', class: 'vc-step', onclick },
      h('span', { class: 'vc-step-num' }, num),
      label,
      extra);
  }

  function renderProjectSwitcher() {
    const active = page.data?.project;
    const list = [...allProjects];
    if (active?.id && !list.some((x) => x.id === active.id)) {
      list.unshift(active);
    } else if (active?.id) {
      const idx = list.findIndex((x) => x.id === active.id);
      if (idx >= 0) list[idx] = { ...list[idx], ...active };
    }
    const opts = list.length
      ? list.map((x) => h('option', { value: String(x.id), selected: x.id === id }, x.name))
      : [h('option', { value: String(id), selected: true }, active?.name || `Proyek #${id}`)];
    projectSwitcher.replaceChildren(
      ...opts,
      h('option', { value: '__all__' }, '← Semua Proyek'));
  }

  function withSubtitles() {
    return Boolean(page.data?.stt_enabled && subsOn);
  }

  function setSubtitles(val) {
    subsOn = Boolean(val);
    try { localStorage.setItem(subsKey, subsOn ? '1' : '0'); } catch {}
    const on = withSubtitles();
    subCheck.checked = on;
    matrix.setSubtitles(on);
  }

  function goStep(step) {
    if (step !== activeStep) {
      if (step === 'download') {
        page.pauseClips(true);
        matrix.pause();
      } else {
        for (const v of page.outputsGrid.querySelectorAll('video')) v.pause();
      }
      activeStep = step;
      applyStep();
    }
    if (step === 'upload') bucketsSection.scrollIntoView({ behavior: 'smooth', block: 'start' });
    else if (step === 'brief') {
      const target = matrix.briefEl && !matrix.briefEl.hidden ? matrix.briefEl : !guideCard.hidden ? guideCard : matrix.el;
      target.scrollIntoView({ behavior: 'smooth', block: 'start' });
    } else if (step === 'combo') {
      const target = matrix.matrixEl || matrix.el;
      target.scrollIntoView({ behavior: 'smooth', block: 'start' });
    } else if (step === 'download') downloadView.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }

  function applyStep() {
    const isDl = activeStep === 'download';
    workView.hidden = isDl;
    downloadView.hidden = !isDl;
    stepUpload.classList.toggle('is-active', activeStep === 'upload');
    stepBrief.classList.toggle('is-active', activeStep === 'brief');
    stepCombo.classList.toggle('is-active', activeStep === 'combo');
    stepDownload.classList.toggle('is-active', isDl);
  }

  async function refresh() {
    clearTimeout(timer);
    const mySeq = ++refreshSeq;
    let fresh;
    try {
      fresh = await api('GET', `/api/projects/${id}`);
    } catch (e) {
      if (page.stopped || !isCurrent() || mySeq !== refreshSeq) return;
      if (!page.data) {
        dispose();
        app.replaceChildren(h('p', { class: 'error', role: 'alert' }, e.message), h('a', { href: '#/' }, '← Kembali'));
        return;
      }
      toast(e.message, 'error');
      schedule(5000);
      return;
    }
    if (page.stopped || !isCurrent() || mySeq !== refreshSeq) return;
    page.data = fresh;
    draw();
    schedule(isBusy() ? 1500 : 5000);
  }

  function schedule(ms) {
    clearTimeout(timer);
    if (!page.stopped) timer = setTimeout(refresh, ms);
  }

  function isBusy() {
    return Object.keys(page.uploading).length > 0
      || page.data.clips.some((c) => c.status !== 'ready' && c.status !== 'failed')
      || (page.data.stt_enabled && page.data.clips.some((c) => c.status === 'ready' && !c.duplicate_of && c.has_audio && ['none', ...TRANSCRIPT_PENDING].includes(c.transcript_status)))
      || page.data.outputs.some((o) => o.status === 'queued' || o.status === 'rendering')
      || Boolean(page.data.ai_vision?.waiting?.length)
      || matrix.isComposing();
  }

  function syncInstructionState() {
    const busyCompose = matrix.isComposing();
    const activeInst = (page.data?.matrix_brief?.instruksi || '').trim();
    const curInst = instructionInput.value.trim();
    const isDirty = Boolean(curInst && curInst !== activeInst);
    recomposeBtn.classList.toggle('primary', isDirty && !busyCompose && matrix.canCompose());
  }

  function draw() {
    const p = page.data.project;
    document.title = `${p.name} — Rangkai`;
    syncNavbar({ hash: location.hash, activeProject: p });
    allProjects = getCachedProjects();
    renderProjectSwitcher();

    sideFormat.textContent = aspectName(p.width, p.height);
    sideSizeNote.textContent = `${p.width}×${p.height}`;
    sideFps.textContent = `${p.fps} fps`;
    sideTrim.textContent = `Pangkas jeda senyap ${p.trim_silence ? 'aktif' : 'nonaktif'}`;

    const clipTotal = page.data.clips.filter((c) => c.status === 'ready' && !c.duplicate_of).length;
    uploadCount.hidden = clipTotal === 0;
    uploadCount.textContent = clipTotal ? String(clipTotal) : '';

    const formulaN = page.data.matrix_brief?.formula?.length || 0;
    const visDone = page.data.ai_vision?.done || 0;
    const sb = page.data.script_brief || null;
    const sbTakeCount = sb ? (sb.takes?.hooks?.length || 0) + (sb.takes?.bodies?.length || 0) + (sb.takes?.ctas?.length || 0) : 0;
    briefCount.hidden = formulaN === 0 && visDone === 0 && sbTakeCount === 0;
    briefCount.textContent = formulaN > 0 ? String(formulaN) : (visDone ? String(visDone) : (sbTakeCount ? String(sbTakeCount) : ''));

    syncGuideCard(sb);

    const draftTotal = page.data.drafts?.length || 0;
    comboCount.hidden = draftTotal === 0;
    comboCount.textContent = draftTotal ? String(draftTotal) : '';

    if (!subsLoaded) {
      subsLoaded = true;
      let stored = null;
      try { stored = localStorage.getItem(subsKey); } catch {}
      subsOn = stored != null ? stored === '1' : Boolean(page.data.stt_enabled);
      subCheck.checked = withSubtitles();
    }
    subField.hidden = !page.data.stt_enabled;
    if (page.data.matrix_brief?.instruksi && !instructionInput.value && document.activeElement !== instructionInput) {
      instructionInput.value = page.data.matrix_brief.instruksi;
    }
    syncBrandingControls(p, page.data.matrix_brief);

    pausedBanner.hidden = !page.data.queue_paused;
    pausedBanner.textContent = page.data.queue_paused || '';

    for (const s of SEGMENTS) {
      buckets[s.key].update(page.data.clips.filter((c) => c.segment === s.key));
    }
    matrix.sync(page.data);
    if (!autoSteppedCombo && activeStep === 'upload' && ((page.data.drafts?.length || 0) > 0 || (page.data.matrix_brief?.ditolak?.length || 0) > 0)) {
      autoSteppedCombo = true;
      activeStep = 'combo';
      applyStep();
    }
    page.drawOutputs();
    syncBottomBar();
  }

  function syncBottomBar() {
    const sel = matrix.selectedCount();
    const tot = matrix.totalCount();
    const busyCompose = matrix.isComposing();
    const outs = page.data?.outputs || [];
    const done = outs.filter((o) => o.status === 'done').length;
    const queued = outs.filter((o) => o.status === 'queued' || o.status === 'rendering').length;

    const parts = [`${sel} dari ${tot} dipilih`];
    if (queued > 0) parts.push(`${queued} antri/proses`);
    if (done > 0) parts.push(`${done} selesai`);
    bottomText.textContent = parts.join(' · ');

    bottomViewDone.hidden = outs.length === 0;
    bottomViewDone.textContent = outs.length > 0 ? `Lihat hasil (${outs.length})` : '';

    downloadCount.hidden = outs.length === 0;
    downloadCount.textContent = outs.length ? String(outs.length) : '';

    if (done > 0) {
      bottomZip.href = `/api/projects/${id}/download.zip`;
      bottomZip.className = 'button';
      bottomZip.removeAttribute('aria-disabled');
      bottomZip.replaceChildren(icon('download', 14), `Unduh ZIP (${done})`);
    } else {
      bottomZip.removeAttribute('href');
      bottomZip.className = 'button disabled';
      bottomZip.setAttribute('aria-disabled', 'true');
      bottomZip.replaceChildren(icon('download', 14), 'Unduh ZIP (0)');
    }

    recomposeBtn.disabled = busyCompose || !matrix.canCompose();
    recomposeBtn.textContent = busyCompose ? 'Menyusun Formula…' : 'Susun Ulang Formula';
    syncInstructionState();

    renderBatchBtn.disabled = page.rendering || busyCompose || sel === 0;
    renderBatchBtn.replaceChildren(
      icon('play', 14),
      page.rendering ? 'Mengirim…' : `Render terpilih (${sel})`);
  }

  async function onRecompose() {
    if (!page.data) return;
    await matrix.recompose(instructionInput.value.trim());
    syncInstructionState();
  }

  async function onAnalyzeVisual() {
    analyzeBtn.disabled = true;
    try {
      await api('POST', `/api/projects/${id}/drafts/analyze`);
      toast('Analisis visual ulang dimulai.');
      await refresh();
    } catch (e) {
      toast(e.message, 'error');
    } finally {
      analyzeBtn.disabled = false;
    }
  }

  async function onRenderBatch() {
    const refs = matrix.selectedRefs();
    if (!refs.length || page.rendering) return;
    page.rendering = true;
    syncBottomBar();
    try {
      const res = await api('POST', `/api/projects/${id}/drafts/render-batch`, {
        drafts: refs,
        subtitles: withSubtitles(),
      });
      if (page.stopped) return;
      const msg = res.queued > 0
        ? `${res.queued} video masuk antrean render${res.existing > 0 ? ` (${res.existing} sudah pernah dirender)` : ''}.`
        : `${res.existing} video sudah tersedia di Unduh.`;
      toast(msg);
      await refresh();
      goStep('download');
    } catch (e) {
      if (!page.stopped) toast(e.message, 'error');
    } finally {
      page.rendering = false;
      if (!page.stopped) syncBottomBar();
    }
  }

  async function deleteProject() {
    if (!confirm(`Hapus proyek "${page.data?.project.name ?? ''}" beserta semua klip dan videonya? Tindakan ini tidak bisa dibatalkan.`)) return;
    try {
      await api('DELETE', `/api/projects/${id}`);
      location.hash = '#/';
    } catch (e) {
      toast(e.message, 'error');
    }
  }

  function brandingInputsFocused() {
    const active = document.activeElement;
    return active === wmTextInput
      || active === wmPosSelect
      || active === wmOpacityInput
      || active === brandNameInput
      || active === brandProductInput
      || active === brandHashtagsInput;
  }

  function syncBrandingUI(p, brief) {
    const rev = Number(p?.watermark_logo_rev) || 0;
    for (const [k, btn] of Object.entries(wmKindButtons)) {
      btn.setAttribute('aria-pressed', String(wmKindUI === k));
    }
    wmTextRow.hidden = wmKindUI !== 'text';
    wmLogoRow.hidden = wmKindUI !== 'logo';
    wmPosOpacityBox.hidden = wmKindUI === 'none';

    wmLogoPreview.hidden = rev <= 0;
    if (rev > 0) {
      const logoSrc = `/api/projects/${id}/watermark/logo?rev=${rev}`;
      if (wmLogoImg.getAttribute('src') !== logoSrc) wmLogoImg.src = logoSrc;
      wmUploadBtn.textContent = 'Ganti Logo';
    } else {
      wmLogoImg.removeAttribute('src');
      wmUploadBtn.textContent = 'Unggah Logo PNG/JPG';
    }

    const activeKind = p?.watermark_kind || 'none';
    if (activeKind === 'text' && p?.watermark_text) {
      wmStatusPill.textContent = 'Teks';
      wmStatusPill.className = 'vc-pill';
    } else if (activeKind === 'logo' && rev > 0) {
      wmStatusPill.textContent = 'Logo';
      wmStatusPill.className = 'vc-pill';
    } else {
      wmStatusPill.textContent = 'Mati';
      wmStatusPill.className = 'vc-pill muted-pill';
    }

    const branded = hasBrandTags(p);
    brandStatusPill.textContent = branded ? 'Aktif' : 'Kosong';
    brandStatusPill.className = branded ? 'vc-pill' : 'vc-pill muted-pill';
    autofillBrandBtn.hidden = !String(brief?.produk_utama || '').trim();
  }

  function syncBrandingControls(p, brief) {
    if (!p) return;
    if (!brandingTimer && !brandingInputsFocused()) {
      wmKindUI = p.watermark_kind || 'none';
      wmTextInput.value = p.watermark_text || '';
      wmPosSelect.value = p.watermark_pos || 'top-right';
      const op = Number(p.watermark_opacity) || 75;
      wmOpacityInput.value = String(op);
      wmOpacityVal.textContent = `${op}%`;
      brandNameInput.value = p.brand_name || '';
      brandProductInput.value = p.brand_product || '';
      brandHashtagsInput.value = p.brand_hashtags || '';
    }
    syncBrandingUI(p, brief);
  }

  function setWatermarkKind(kind) {
    wmKindUI = kind;
    syncBrandingUI(page.data?.project, page.data?.matrix_brief);
    if (kind === 'text') {
      wmGroup.open = true;
      wmTextInput.focus();
      if (wmTextInput.value.trim()) saveBrandingNow();
      return;
    }
    if (kind === 'logo') {
      wmGroup.open = true;
      if ((Number(page.data?.project?.watermark_logo_rev) || 0) > 0) saveBrandingNow();
      return;
    }
    saveBrandingNow();
  }

  function queueBrandingSave(delayMs = 450) {
    clearTimeout(brandingTimer);
    brandingTimer = setTimeout(() => {
      brandingTimer = null;
      saveBrandingNow();
    }, delayMs);
  }

  function applyBrandingResponse(res) {
    if (!page.data || !res?.project) return;
    page.data.project = res.project;
    page.data.watermark_key = res.watermark_key || '';
    if (!brandingInputsFocused() && !brandingTimer) {
      wmKindUI = res.project.watermark_kind || 'none';
      brandHashtagsInput.value = res.project.brand_hashtags || '';
    }
    syncBrandingUI(page.data.project, page.data.matrix_brief);
    matrix.sync(page.data);
    page.drawOutputs();
    syncBottomBar();
  }

  async function saveBrandingNow() {
    clearTimeout(brandingTimer);
    brandingTimer = null;
    if (!page.data?.project || page.stopped) return;
    const rev = Number(page.data.project.watermark_logo_rev) || 0;
    let sendKind = wmKindUI;
    if (sendKind === 'text' && !wmTextInput.value.trim()) sendKind = 'none';
    if (sendKind === 'logo' && rev <= 0) sendKind = page.data.project.watermark_kind === 'text' ? 'text' : 'none';
    const seq = ++brandingSeq;
    try {
      const res = await api('PUT', `/api/projects/${id}/branding`, {
        watermark_kind: sendKind,
        watermark_text: wmTextInput.value.trim(),
        watermark_pos: wmPosSelect.value || 'top-right',
        watermark_opacity: Number(wmOpacityInput.value) || 75,
        brand_name: brandNameInput.value.trim(),
        brand_product: brandProductInput.value.trim(),
        brand_hashtags: brandHashtagsInput.value.trim(),
      });
      if (page.stopped || seq !== brandingSeq) return;
      applyBrandingResponse(res);
    } catch (e) {
      if (!page.stopped && seq === brandingSeq) toast(e.message, 'error');
    }
  }

  async function onUploadLogo(file) {
    if (page.stopped) return;
    wmUploadBtn.disabled = true;
    const prevLabel = wmUploadBtn.textContent;
    wmUploadBtn.textContent = 'Mengunggah…';
    try {
      const res = await uploadWatermarkLogo(id, file);
      if (page.stopped) return;
      wmKindUI = 'logo';
      if (page.data) {
        page.data.project = res.project;
        page.data.watermark_key = res.watermark_key || '';
      }
      const posMismatch = (wmPosSelect.value || 'top-right') !== (res.project?.watermark_pos || 'top-right');
      const opMismatch = (Number(wmOpacityInput.value) || 75) !== (Number(res.project?.watermark_opacity) || 75);
      if (posMismatch || opMismatch) {
        await saveBrandingNow();
      } else {
        applyBrandingResponse(res);
      }
      toast('Logo watermark tersimpan.');
    } catch (e) {
      if (!page.stopped) toast(e.message, 'error');
    } finally {
      wmUploadBtn.disabled = false;
      if (!page.stopped) syncBrandingUI(page.data?.project, page.data?.matrix_brief);
      else wmUploadBtn.textContent = prevLabel;
    }
  }

  async function onDeleteLogo() {
    if (page.stopped) return;
    wmDelLogoBtn.disabled = true;
    try {
      const res = await api('DELETE', `/api/projects/${id}/watermark/logo`);
      if (page.stopped) return;
      wmKindUI = res.project?.watermark_kind || 'none';
      applyBrandingResponse(res);
      toast('Logo watermark dihapus.');
    } catch (e) {
      if (!page.stopped) toast(e.message, 'error');
    } finally {
      wmDelLogoBtn.disabled = false;
    }
  }

  function autofillFromBrief() {
    const prod = String(page.data?.matrix_brief?.produk_utama || '').trim();
    if (!prod) return;
    const shortProd = prod.split(/[;,]/)[0].trim();
    brandProductInput.value = shortProd;
    const firstWord = shortProd.split(/\s+/)[0].replace(/[^a-zA-Z0-9._]/g, '');
    if (!brandNameInput.value.trim() && firstWord.length >= 2) {
      brandNameInput.value = `@${firstWord.toLowerCase()}`;
    }
    if (!brandHashtagsInput.value.trim() && firstWord.length >= 2) {
      brandHashtagsInput.value = normalizeHashtags(`#${firstWord.toLowerCase()}`);
    }
    brandGroup.open = true;
    saveBrandingNow();
  }
}
