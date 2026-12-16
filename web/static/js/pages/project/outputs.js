import { badge } from '../../components/badges.js';
import { icon } from '../../components/icons.js';
import { HOLD_MS, PAGE_SIZE, TRANSCRIPT_PENDING } from '../../constants.js';
import { api } from '../../lib/api.js';
import { formatBrandCaption } from '../../lib/branding.js';
import { h, keyboardIn, toast } from '../../lib/dom.js';
import { fmtDuration, fmtSize } from '../../lib/format.js';

const OUTPUT_STATUS = {
  queued: 'Antri',
  rendering: 'Dirender',
  done: 'Selesai',
  failed: 'Gagal',
};

const SHOWN_OUTPUT = new Set(['rendering', 'done', 'failed']);

function isRerender(o) {
  return (o.status === 'queued' || o.status === 'rendering') && Number(o.render_rev) > 0;
}

export function makeOutputs(page) {
  const outputCards = new Map();
  let limit = PAGE_SIZE;
  let hoverGrid = false;

  const outputsTitle = h('h2', {}, 'Hasil');
  const progress = h('progress', { max: '1', value: '0', hidden: true });
  const zipLink = h('a', { class: 'button disabled', 'aria-disabled': 'true' }, icon('download', 14), 'Unduh semua (ZIP)');
  const outputsGrid = h('div', {
    class: 'outputs',
    onpointerenter: (e) => { hoverGrid = e.pointerType !== 'touch'; },
    onpointerleave: () => {
      if (!hoverGrid) return;
      hoverGrid = false;
      setTimeout(thaw);
    },
    onfocusout: (e) => {
      if (!outputsGrid.contains(e.relatedTarget)) setTimeout(thaw);
    },
  });
  const outputsEmpty = h('p', { class: 'muted' }, 'Belum ada video hasil render. Pilih kombinasi lalu klik Render terpilih di bawah.');
  const queueLine = h('p', { class: 'queue-line small', hidden: true, role: 'status' });
  const moreBtn = h('button', {
    class: 'more', hidden: true,
    onclick: () => {
      limit += PAGE_SIZE;
      drawOutputs();
    },
  });

  return { outputsTitle, progress, zipLink, outputsEmpty, queueLine, outputsGrid, moreBtn, drawOutputs };

  function drawOutputs() {
    const all = page.data.outputs;
    const list = shownOutputs();
    const done = all.filter((o) => o.status === 'done').length;
    outputsTitle.textContent = all.length ? `Hasil (${done}/${all.length} selesai)` : 'Hasil';
    progress.hidden = all.length === 0 || done === all.length;
    progress.value = all.length ? done / all.length : 0;
    outputsEmpty.hidden = all.length > 0;
    drawQueueLine();
    drawZipLink(done);

    const visible = list.slice(0, limit);
    const held = new Set();
    let busy = false;
    for (const [oid, card] of outputCards) {
      if (card.busy()) busy = true;
      else if (!card.focused()) continue;
      held.add(oid);
    }
    const frozen = busy || pointerInGrid() || keyboardInGrid();
    const byId = new Map(list.map((o) => [o.id, o]));
    const shown = new Set(visible.map((o) => o.id));
    for (const [oid, card] of outputCards) {
      if (shown.has(oid)) continue;
      const o = byId.get(oid);
      if (o && (frozen || held.has(oid))) {
        card.update(o, waitingTranscript(o));
        continue;
      }
      card.dispose();
      card.el.remove();
      outputCards.delete(oid);
    }
    let room = limit - outputsGrid.children.length;
    const order = [];
    for (const o of visible) {
      let card = outputCards.get(o.id);
      if (!card) {
        if (frozen && room-- <= 0) continue;
        card = makeOutputCard();
        outputCards.set(o.id, card);
      }
      card.update(o, waitingTranscript(o));
      order.push(card.el);
    }
    if (frozen) {
      for (const el of order) {
        if (el.parentNode !== outputsGrid) outputsGrid.append(el);
      }
    } else {
      const pinned = new Set();
      for (const oid of held) {
        const card = outputCards.get(oid);
        if (card) pinned.add(card.el);
      }
      arrange(order, pinned);
    }

    const rest = list.length - limit;
    moreBtn.hidden = rest <= 0;
    moreBtn.textContent = rest > PAGE_SIZE ? `Tampilkan ${PAGE_SIZE} lagi (sisa ${rest})` : `Tampilkan ${rest} lagi`;
  }

  function shownOutputs() {
    return page.data.outputs
      .filter((o) => SHOWN_OUTPUT.has(o.status) || isRerender(o))
      .sort((a, b) => b.id - a.id);
  }

  function drawQueueLine() {
    const queued = page.data.outputs.filter((o) => o.status === 'queued');
    const n = Number.isFinite(page.data.queued_count) ? page.data.queued_count : queued.length;
    queueLine.hidden = !(n > 0);
    if (!(n > 0)) return;
    let text = `Antrian render: ${n} video menunggu`;
    if (page.data.queued_next) text += ` (berikutnya: ${page.data.queued_next})`;
    text += '.';
    if (queued.some(waitingTranscript)) text += ' Sebagian menunggu transkrip selesai.';
    queueLine.textContent = text;
  }

  function arrange(order, pinned) {
    const target = order.filter((el) => !pinned.has(el));
    [...outputsGrid.children].forEach((el, i) => {
      if (pinned.has(el)) target.splice(i, 0, el);
    });
    const kids = outputsGrid.children;
    target.forEach((el, i) => {
      if (pinned.has(el)) {
        while (kids[i] !== el) outputsGrid.append(kids[i]);
      } else if (kids[i] !== el) {
        outputsGrid.insertBefore(el, kids[i] ?? null);
      }
    });
  }

  function pointerInGrid() {
    return hoverGrid && outputsGrid.matches(':hover');
  }

  function keyboardInGrid() {
    return keyboardIn(outputsGrid);
  }

  function thaw() {
    if (page.data && !page.stopped) drawOutputs();
  }

  function drawZipLink(done) {
    if (done > 0) {
      zipLink.href = `/api/projects/${page.id}/download.zip`;
      zipLink.className = 'button';
      zipLink.removeAttribute('aria-disabled');
      zipLink.replaceChildren(icon('download', 14), `Unduh semua (ZIP, ${done})`);
    } else {
      zipLink.removeAttribute('href');
      zipLink.className = 'button disabled';
      zipLink.setAttribute('aria-disabled', 'true');
      zipLink.replaceChildren(icon('download', 14), 'Unduh semua (ZIP)');
    }
  }

  function waitingTranscript(o) {
    if (!o.subtitles || o.status !== 'queued') return false;
    const ids = [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].filter(Boolean);
    const clips = ids.length
      ? page.data.clips.filter((c) => ids.includes(c.id))
      : page.data.clips.filter((c) => c.status === 'ready' && c.has_audio);
    return clips.some((c) => TRANSCRIPT_PENDING.includes(c.transcript_status));
  }

  function resolveTitle(o) {
    const m = String(o.label || '').match(/^D(\d+)-v(\d+)/);
    if (m) {
      const d = (page.data?.drafts || []).find((x) => x.draft_id === Number(m[1]));
      if (d?.name) return { title: d.name, sub: o.label, draft: d };
    }
    return { title: o.label, sub: '', draft: null };
  }

  function makeOutputCard() {
    const label = h('strong', {});
    const subLabel = h('span', { class: 'muted small', hidden: true });
    const subTag = h('span', { class: 'tag', title: 'Dengan subtitle', hidden: true }, 'SUB');
    const wmTag = h('span', { class: 'tag', title: 'Dengan watermark', hidden: true }, 'WM');
    const rerenderTag = h('span', {
      class: 'vis-flag info', hidden: true,
      title: 'Video ini diantrikan untuk dirender ulang (klip, transkrip, atau subtitle berubah, atau render sebelumnya gagal).',
    }, 'Dirender ulang');
    const status = h('span', {});
    const info = h('span', { class: 'muted small' });
    const media = h('div', { class: 'media' });
    const downloadLink = h('a', { class: 'button small', hidden: true }, icon('download', 14), 'Unduh');
    const copyCapBtn = h('button', { type: 'button', class: 'button small ghost', hidden: true, onclick: copyOutputCaption }, icon('copy', 13), 'Salin Caption');
    const delBtn = h('button', { type: 'button', class: 'button small ghost danger', onclick: removeOutput }, 'Hapus');
    const actions = h('div', { class: 'actions' }, downloadLink, copyCapBtn, delBtn);
    const errorText = h('p', { class: 'error small', hidden: true });
    const el = h('div', { class: 'card output-card' },
      h('div', { class: 'output-head' },
        h('div', { class: 'output-title' }, h('span', {}, label, ' ', subTag, ' ', wmTag, ' ', rerenderTag), subLabel),
        status),
      media, info, errorText,
      h('div', { class: 'output-foot' }, actions));
    let version = null;
    let outputId = null;
    let outputName = '';
    let cardCaption = '';
    let deleting = false;
    let stoppedAt = 0;

    const video = () => media.querySelector('video');
    const markStopped = () => { stoppedAt = Date.now(); };

    function copyOutputCaption() {
      if (!cardCaption) return;
      navigator.clipboard?.writeText(cardCaption).then(
        () => toast('Caption disalin.'),
        () => toast('Gagal menyalin caption.', 'error'),
      );
    }

    async function removeOutput() {
      if (!outputId || deleting) return;
      if (!confirm(`Hapus hasil render "${outputName}"? File MP4 akan dihapus dari penyimpanan.`)) return;
      deleting = true;
      delBtn.disabled = true;
      try {
        await api('DELETE', `/api/outputs/${outputId}`);
        toast('Video hasil dihapus.');
        if (!page.stopped) page.refresh();
      } catch (e) {
        toast(e.message, 'error');
        deleting = false;
        delBtn.disabled = false;
      }
    }

    return {
      el,
      busy() {
        const fs = document.fullscreenElement || document.webkitFullscreenElement;
        if (fs && el.contains(fs)) return true;
        const v = video();
        if (!v) return false;
        return (!v.paused && !v.ended) || Boolean(v.webkitDisplayingFullscreen)
          || Date.now() - stoppedAt < HOLD_MS;
      },
      focused() {
        return el.contains(document.activeElement);
      },
      dispose() {
        const v = video();
        if (!v) return;
        v.pause();
        v.removeAttribute('src');
        v.load();
      },
      update(o, waitingTx) {
        outputId = o.id;
        const { title, sub, draft } = resolveTitle(o);
        outputName = title;
        label.textContent = title;
        subLabel.textContent = sub;
        subLabel.hidden = !sub;
        subTag.hidden = !o.subtitles;
        wmTag.hidden = !/-W[0-9a-f]{8}/.test(o.label || '');
        const baseCaption = (draft && page.data?.matrix_brief?.naskah_kombinasi?.[draft.combo_key]?.caption)
          || page.data?.matrix_brief?.caption_utama
          || '';
        cardCaption = formatBrandCaption(baseCaption, page.data?.project);
        copyCapBtn.hidden = !cardCaption;
        const rerender = isRerender(o);
        rerenderTag.hidden = !rerender;
        status.replaceChildren(badge(o.status, OUTPUT_STATUS));
        if (waitingTx) info.textContent = 'Menunggu transkrip…';
        else if (rerender && o.status === 'queued') info.textContent = 'Menunggu giliran render ulang…';
        else if (rerender) info.textContent = 'Sedang dirender ulang…';
        else info.textContent = [fmtDuration(o.duration_sec), fmtSize(o.size_bytes)].filter(Boolean).join(' · ');
        errorText.hidden = o.status !== 'failed';
        errorText.textContent = o.error || '';

        if (o.status === 'done') {
          downloadLink.href = `/api/outputs/${o.id}/file?download=1`;
          downloadLink.download = o.filename;
          downloadLink.hidden = false;
        } else {
          downloadLink.hidden = true;
          downloadLink.removeAttribute('href');
        }
        delBtn.disabled = deleting;

        const v = o.status === 'done' ? o.updated_at : null;
        if (v === version) return;
        version = v;
        if (v) {
          const src = `/api/outputs/${o.id}/file?v=${encodeURIComponent(v)}`;
          media.replaceChildren(h('video', {
            src: `${src}#t=0.1`, controls: true, preload: 'metadata', playsinline: true,
            onpause: markStopped, onended: markStopped,
          }));
        } else {
          media.replaceChildren(h('div', { class: 'placeholder' }, o.status === 'failed' ? icon('close', 18) : '…'));
        }
      },
    };
  }
}
