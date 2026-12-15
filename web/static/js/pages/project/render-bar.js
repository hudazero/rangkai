import { SEGMENTS, TRANSCRIPT_PENDING } from '../../constants.js';
import { api } from '../../lib/api.js';
import { h, toast } from '../../lib/dom.js';

export function makeRenderBar(page) {
  let renderOk = false; // render diizinkan (hasil drawRenderBar terakhir)

  const renderInfo = h('p', { class: 'render-info' });
  const renderNote = h('p', { class: 'muted small', hidden: true });
  const subsKey = `rangkai:subtitles:${page.id}`;
  let subsInit = false;
  const subsBox = h('input', {
    type: 'checkbox',
    onchange: () => {
      try { localStorage.setItem(subsKey, subsBox.checked ? '1' : '0'); } catch { /* mode privat */ }
      drawRenderBar();
    },
  });
  const subsLabel = h('label', { class: 'check', hidden: true, title: 'Ucapan di setiap klip ditranskrip lalu ditampilkan sebagai teks di video.' },
    subsBox, 'Subtitle otomatis');
  const renderSelBtn = h('button', {
    class: 'primary', disabled: true,
    onclick: startRender,
  }, 'Render pilihan (0)');

  return { renderSelBtn, drawRenderBar, renderInfo, renderNote, subsLabel, drawSubtitles };

  function drawRenderBar() {
    const ready = { hook: 0, body: 0, cta: 0 };
    let pending = 0;
    let failed = 0;
    for (const c of page.data.clips) {
      if (c.status === 'ready') ready[c.segment]++;
      else if (c.status === 'failed') failed++;
      else pending++;
    }
    const dups = page.data.clips.filter((c) => c.duplicate_of != null);
    const filled = SEGMENTS.filter((s) => ready[s.key] > 0);
    const total = filled.length >= 2 ? filled.reduce((n, s) => n * ready[s.key], 1) : 0;
    const formula = filled.map((s) => `${ready[s.key]} ${s.name}`).join(' × ');

    let msg;
    let ok = false;
    if (Object.keys(page.uploading).length > 0) msg = 'Menunggu upload selesai…';
    else if (pending > 0) msg = `Menunggu ${pending} klip selesai diproses…`;
    else if (failed > 0) msg = `${failed} klip gagal diproses. Hapus dulu klip tersebut, lalu upload ulang.`;
    else if (dups.length === 1) {
      msg = `${dups[0].label} mirip ${page.clipLabel(dups[0].duplicate_of)} (rekaman yang sama). `
        + 'Hapus salah satu, atau klik "Bukan duplikat" bila memang berbeda.';
    } else if (dups.length > 1) {
      msg = `${dups.length} klip terdeteksi duplikat (${dups.map((c) => c.label).join(', ')}). `
        + 'Hapus salinannya, atau klik "Bukan duplikat" bila memang berbeda.';
    }
    else if (total === 0) msg = 'Isi minimal dua segmen (mis. Hook dan Body) untuk menyusun kombinasi.';
    else {
      msg = `${formula} = ${total} kombinasi`;
      ok = true;
    }

    const notes = [];
    const subs = withSubtitles();
    if (ok && subs) {
      const readyClips = page.data.clips.filter((c) => c.status === 'ready');
      const txFailed = readyClips.filter((c) => c.transcript_status === 'failed');
      const txWaiting = readyClips.filter((c) => c.has_audio && (c.transcript_status === 'none' || TRANSCRIPT_PENDING.includes(c.transcript_status)));
      if (txFailed.length) {
        msg = `Transkrip ${txFailed.map((c) => c.label).join(', ')} gagal. Ulangi transkripnya, atau matikan subtitle.`;
        ok = false;
      } else if (txWaiting.length) {
        notes.push(`Render dengan subtitle akan menunggu transkrip ${txWaiting.length} klip selesai.`);
      }
    }
    if (ok) {
      const flip = (page.data.ai_combos || []).filter((c) => page.selected.has(c.key) && c.output_id && c.output_subtitles !== subs).length;
      if (flip) notes.push(`${flip} video yang sudah ada akan dirender ulang ${subs ? 'dengan' : 'tanpa'} subtitle.`);
    }
    renderInfo.textContent = msg;
    renderNote.textContent = notes.join(' ');
    renderNote.hidden = notes.length === 0;
    renderOk = ok;
    renderSelBtn.textContent = page.rendering ? 'Mengantrekan…' : `Render pilihan (${page.selected.size})`;
    renderSelBtn.disabled = !page.selected.size || !renderOk || page.rendering;
    renderSelBtn.title = !renderOk ? renderInfo.textContent : !page.selected.size ? 'Centang kombinasi yang ingin dirender.' : '';
    subsBox.disabled = page.rendering;
  }

  function drawSubtitles() {
    if (!subsInit) {
      subsInit = true;
      let saved = null;
      try { saved = localStorage.getItem(subsKey); } catch { /* mode privat */ }
      // Tanpa pilihan tersimpan, ikuti render terakhir proyek ini.
      subsBox.checked = saved != null ? saved === '1' : page.data.outputs.some((o) => o.subtitles);
    }
    subsLabel.hidden = !page.data.stt_enabled;
  }

  function withSubtitles() {
    return Boolean(page.data?.stt_enabled && subsBox.checked);
  }

  async function startRender() {
    if (!page.data || !page.isArranged() || !renderOk || page.rendering || page.stopped) return;
    const keys = page.selectedInOrder();
    if (!keys.length || keys.length !== page.selected.size) return;
    page.rendering = true;
    try {
      drawRenderBar();
      page.drawTop();
      page.player.sync();
      const body = { combo_keys: keys };
      if (page.data.stt_enabled) body.subtitles = withSubtitles();
      const res = await api('POST', `/api/projects/${page.id}/render`, body);
      let msg = `${res.queued} dari ${res.total} video masuk antrian.`;
      if (res.removed > 0) msg += ` ${res.removed} video lama dihapus karena kombinasinya tidak berlaku lagi.`;
      if (res.kept_stale > 0) msg += ` ${res.kept_stale} video lama yang disimpan tetap ada.`;
      if (res.ai_pending > 0) msg += ` AI masih menilai ${res.ai_pending} sambungan untuk pilihan ini.`;
      toast(msg);
      for (const k of keys) page.selected.delete(k);
    } catch (e) {
      toast(e.message, 'error');
    } finally {
      page.rendering = false;
      if (!page.stopped && page.data) {
        drawRenderBar();
        page.drawTop();
        page.player.sync();
        page.refresh();
      }
    }
  }
}
