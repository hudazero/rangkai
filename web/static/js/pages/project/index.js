import { PV_AROUND, SEGMENTS, TOP_N, TRANSCRIPT_PENDING } from '../../constants.js';
import { api } from '../../lib/api.js';
import { app, h, toast } from '../../lib/dom.js';
import { assistantPanel } from './assistant.js';
import { makeClips } from './clips.js';
import { makeCombos } from './combos.js';
import { draftPanel } from './drafts/index.js';
import { makeOutputs } from './outputs.js';
import { makePlayer } from './player.js';
import { makeRenderBar } from './render-bar.js';

export function projectPage(id, isCurrent) {
  const page = {
    id,
    stopped: false,
    data: null,
    uploading: {}, // segment → progres 0..1
    rendering: false, // request render sedang berjalan
    topLimit: TOP_N,
    refresh,
    isArranged,
  };
  Object.assign(page, makeRenderBar(page), makeClips(page), makeOutputs(page));
  page.player = makePlayer(page);
  Object.assign(page, makeCombos(page));

  let timer = null;
  let refreshSeq = 0; // nomor request GET proyek terbaru

  const title = h('h2', {}, 'Memuat…');
  const meta = h('p', { class: 'muted' });
  const deleteBtn = h('button', { class: 'danger ghost', onclick: deleteProject }, 'Hapus proyek');
  const pausedBanner = h('div', { class: 'banner warn', role: 'alert', hidden: true });

  const buckets = Object.fromEntries(SEGMENTS.map((s) => [s.key, page.makeBucket(s)]));
  const drafts = draftPanel(id, { h, api, toast, refresh, closePlayer: page.player.close, suggest: (text) => asisten.suggest(text), previewSeconds: PV_AROUND });

  // Panel Asisten di kolom kanan (layar lebar) atau di bawah isi proyek
  // (layar sempit). draw() tidak pernah menyentuh panel.
  const asisten = assistantPanel(id, { onRefresh: () => { if (!page.stopped) refresh(); }, onEnabled: drafts.setAI });
  Object.assign(page, { drafts, asisten });
  app.classList.add('with-asisten');
  app.replaceChildren(h('div', { class: 'project-layout' },
    h('div', { class: 'project-main' },
      h('div', { class: 'page-head' },
        h('div', {}, h('a', { href: '#/', class: 'muted small' }, '← Semua proyek'), title, meta),
        deleteBtn),
      pausedBanner,
      h('section', { class: 'buckets' }, SEGMENTS.map((s) => buckets[s.key].el)),
      drafts.el,
      h('section', { class: 'card render-bar' },
        h('div', {}, page.renderInfo, page.renderNote),
        h('div', { class: 'render-actions' }, page.subsLabel)),
      page.suggestPanel,
      h('section', {},
        h('div', { class: 'outputs-head' }, page.outputsTitle, page.progress, h('div', { class: 'zip-links' }, page.zipLink, page.zipKeepLink)),
        page.outputsTools,
        page.outputsEmpty,
        page.queueLine,
        page.tabEmpty,
        page.outputsGrid,
        page.moreBtn),
    ),
    asisten.el));

  refresh();
  const dispose = () => {
    page.stopped = true;
    clearTimeout(timer);
    // Video yang dilepas dari DOM tetap berbunyi bila tidak dijeda.
    page.player.dispose();
    drafts.dispose();
    asisten.dispose();
    app.classList.remove('with-asisten');
  };
  dispose.canLeave = drafts.canLeave;
  return dispose;

  async function refresh() {
    clearTimeout(timer);
    // Response dari request yang lebih lama (mis. polling yang sudah
    // berjalan sebelum "Susun kombinasi") dibuang supaya tidak menimpa data
    // yang lebih baru; request terbaru yang menggambar dan menjadwalkan.
    const mySeq = ++refreshSeq;
    let fresh;
    try {
      fresh = await api('GET', `/api/projects/${id}`);
    } catch (e) {
      if (page.stopped || !isCurrent() || mySeq !== refreshSeq) return;
      if (!page.data) {
        asisten.dispose();
        app.classList.remove('with-asisten');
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
      || page.data.clips.some((c) => c.status === 'ready' && TRANSCRIPT_PENDING.includes(c.transcript_status))
      || page.data.outputs.some((o) => o.status === 'queued' || o.status === 'rendering')
      || Boolean(page.data.ai_progress && page.data.ai_progress.done < page.data.ai_progress.total);
  }

  // isArranged: kombinasi sudah disusun (atau proyek sudah punya output).
  // Server lama tanpa field arranged dianggap sudah disusun.
  function isArranged() {
    return page.data?.arranged !== false;
  }

  function draw() {
    const p = page.data.project;
    title.textContent = p.name;
    document.title = `${p.name} — Rangkai`;
    meta.textContent = `${p.width}×${p.height} · ${p.fps} fps · pangkas jeda ${p.trim_silence ? 'aktif' : 'nonaktif'}`;
    pausedBanner.hidden = !page.data.queue_paused;
    pausedBanner.textContent = page.data.queue_paused || '';
    page.drawSubtitles();

    for (const s of SEGMENTS) {
      buckets[s.key].update(page.data.clips.filter((c) => c.segment === s.key));
    }
    drafts.sync(page.data);
    page.drawSuggest();
    page.drawRenderBar();
    page.drawOutputs();
  }

  async function deleteProject() {
    if (!confirm(`Hapus proyek "${page.data?.project.name ?? ''}" beserta semua klip dan videonya? Tindakan ini tidak bisa dibatalkan.`)) return;
    try {
      await api('DELETE', `/api/projects/${id}`);
      dispose.canLeave = null;
      location.hash = '#/';
    } catch (e) {
      toast(e.message, 'error');
    }
  }
}
