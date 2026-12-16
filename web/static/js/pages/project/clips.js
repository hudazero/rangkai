import { icon } from '../../components/icons.js';
import { api, checkDisk, upload } from '../../lib/api.js';
import { h, toast } from '../../lib/dom.js';
import { fmtDuration, fmtTime, num, num2 } from '../../lib/format.js';
import { clipThumb } from './thumb.js';

const CLIP_STATUS = {
  uploading: 'Upload',
  queued: 'Antri',
  processing: 'Proses',
  ready: 'Siap',
  failed: 'Gagal',
};

const SYNC_STATUS = {
  terlihat: 'terlihat di frame',
  terlacak: 'terlacak di klip',
  periksa: 'perlu cek visual',
  belum_pasti: 'belum pasti',
};

function fmtClock(sec) {
  if (!sec || sec < 0) return '0:00';
  const total = Math.round(sec);
  const m = Math.floor(total / 60);
  const s = total % 60;
  return `${m}:${String(s).padStart(2, '0')}`;
}

function shortClipName(name) {
  if (!name) return '';
  return name
    .replace(/\.(mp4|mov|webm|mkv|m4v|avi|3gp)$/i, '')
    .replace(/_(1080p|720p|4k)$/i, '')
    .replace(/_[0-9a-f]{6,10}$/i, '')
    .replace(/_/g, ' ')
    .trim() || name;
}

function clipTooltip(c) {
  if (c.status !== 'ready') return null;
  const lines = [];
  if (c.src_width) lines.push(`Asli: ${c.src_width}×${c.src_height}, ${num.format(c.src_fps)} fps`);
  if (c.trim_start_sec || c.trim_end_sec) {
    lines.push(`Dipangkas: ${num.format(c.trim_start_sec)} dtk di awal, ${num.format(c.trim_end_sec)} dtk di akhir`);
  }
  if (c.loudness_lufs != null) lines.push(`Kenyaringan asli ${num.format(c.loudness_lufs)} LUFS`);
  if (c.visual_error) lines.push(`Cek visual gagal: ${c.visual_error}`);
  return lines.join('\n') || null;
}

export function makeClips(page) {
  const txDrafts = new Map();
  let modalClipId = 0;
  let modalRev = -1;
  let modalGain = 0;

  const modalTitle = h('h3', {});
  const modalMeta = h('p', { class: 'muted small' });
  const modalVideo = h('video', { controls: true, playsinline: true, preload: 'metadata' });
  const modalCardLink = h('a', { class: 'button small', target: '_blank', rel: 'noopener', hidden: true }, 'Lihat 4 frame');
  const modalReviewBox = h('div', { class: 'clip-modal-section' });
  const modalTxBox = h('div', { class: 'clip-modal-section' });
  const modalCloseBtn = h('button', { type: 'button', class: 'button small', onclick: closeClipModal }, 'Tutup');
  const modalBox = h('div', {
    class: 'card vc-modal-card clip-modal-card',
    role: 'dialog',
    'aria-modal': 'true',
    onclick: (e) => e.stopPropagation(),
  },
  h('div', { class: 'vc-modal-head' },
    h('div', {}, modalTitle, modalMeta),
    h('div', { class: 'vc-modal-head-actions' }, modalCardLink, modalCloseBtn)),
  h('div', { class: 'clip-modal-grid' },
    h('div', { class: 'clip-modal-video' }, modalVideo),
    h('div', { class: 'clip-modal-info' }, modalReviewBox, modalTxBox)));
  const modalEl = h('div', { class: 'vc-modal', hidden: true, onclick: closeClipModal }, modalBox);

  const onKeyDown = (e) => {
    if (e.key === 'Escape' && !modalEl.hidden) closeClipModal();
  };
  document.addEventListener('keydown', onKeyDown);

  return {
    clipLabel,
    makeBucket,
    modalEl,
    pauseClips,
    dispose() {
      document.removeEventListener('keydown', onKeyDown);
      closeClipModal();
    },
  };

  function pauseClips(stop = false) {
    if (stop) {
      closeClipModal();
      return;
    }
    modalVideo.pause();
  }

  function closeClipModal() {
    modalClipId = 0;
    modalRev = -1;
    modalGain = 0;
    modalVideo.pause();
    modalVideo.removeAttribute('src');
    modalVideo.load();
    modalEl.hidden = true;
  }

  function clipMediaUrl(c) {
    const rev = c.media_revision || 0;
    const gain = c.edit_gain_db || 0;
    return `/api/projects/${page.id}/clips/${c.id}/media?rev=${rev}&gain=${gain}`;
  }

  function openClipModal(c) {
    if (c.status !== 'ready') return;
    modalClipId = c.id;
    modalRev = c.media_revision || 0;
    modalGain = c.edit_gain_db || 0;
    modalVideo.src = clipMediaUrl(c);
    syncClipModal(c);
    modalEl.hidden = false;
    modalVideo.play().catch(() => {});
  }

  function syncClipModal(c) {
    modalTitle.textContent = `${c.label} · ${c.original_name}`;
    const metaParts = [fmtDuration(c.duration_sec)];
    if (c.src_width) metaParts.push(`${c.src_width}×${c.src_height}`);
    if (!c.has_audio) metaParts.push('tanpa trek audio');
    else if (c.transcript_status === 'done' && !c.transcript_segments?.length) metaParts.push('tanpa narasi suara');
    else if (c.transcript_segments?.length) metaParts.push(`${c.transcript_segments.length} baris ucapan`);
    modalMeta.textContent = metaParts.filter(Boolean).join(' · ');
    modalMeta.title = clipTooltip(c) || '';

    const rev = c.media_revision || 0;
    if (c.has_card) {
      modalCardLink.href = `/api/clips/${c.id}/card?v=${rev}`;
      modalCardLink.hidden = false;
    } else {
      modalCardLink.hidden = true;
      modalCardLink.removeAttribute('href');
    }

    const revData = page.data?.ai_reviews?.[c.id] || null;
    modalReviewBox.replaceChildren(
      h('h4', {}, 'Analisis Visual Timeline'),
      renderReviewContent(c, revData),
    );
    modalTxBox.replaceChildren(
      h('h4', {}, 'Suara & Transkrip'),
      transcriptView(c),
    );
  }

  function renderReviewContent(c, rev) {
    const tl = page.data?.clip_timelines?.[c.id] || null;
    if (!rev && !tl?.timeline_visual?.length) {
      const msg = page.data?.ai_scoring
        ? (page.data?.ai_vision?.off ? 'Model AI tidak mendukung analisis gambar.' : 'Menunggu analisis visual klip dari AI.')
        : 'Penilaian AI visual tidak aktif di server.';
      return h('p', { class: 'muted small' }, msg);
    }
    const items = [];
    const prod = tl?.produk || rev?.produk || '';
    if (prod) items.push(h('p', { class: 'small' }, h('strong', {}, 'Produk / Merek: '), prod));
    if (tl?.teks_layar) items.push(h('p', { class: 'small' }, h('strong', {}, 'Teks di layar: '), tl.teks_layar));
    if (tl?.gerakan_kamera) items.push(h('p', { class: 'small' }, h('strong', {}, 'Gerak kamera: '), tl.gerakan_kamera));
    if (tl?.timeline_visual?.length) {
      const visRows = tl.timeline_visual.map((ph) => {
        const spanLabel = `${fmtTime(ph.mulai)}–${fmtTime(ph.selesai)}`;
        const visTag = ph.produk_terlihat === 'terlihat' ? ' · produk terlihat'
          : ph.produk_terlihat === 'absen' ? ' · tanpa produk' : '';
        return h('div', { class: 'clip-phase-row small' },
          h('span', { class: 'clip-phase-time muted' }, `${spanLabel} · ${ph.fase}${visTag}`),
          h('span', {}, ph.ringkasan || '-'));
      });
      items.push(h('div', { class: 'clip-phase-list' }, ...visRows));
    }
    const cr = tl?.skor_kreatif || rev?.kreatif;
    if (cr && cr.hook) {
      items.push(h('p', { class: 'small' },
        `Skor visual: Hook ${cr.hook}/5 · Daya tarik ${cr.daya_tarik}/5 · Komposisi ${cr.komposisi}/5 · Retensi ${cr.retensi}/5`,
        cr.alasan ? ` — ${cr.alasan}` : ''));
    }
    const gerak = tl?.gerak_aktif_pct ?? rev?.gerak?.aktif;
    if (gerak != null) {
      items.push(h('p', { class: 'muted small' }, `Gerak aktif: ${Math.round(gerak)}%`));
    }
    if (rev?.sinkronisasi?.length) {
      const mentions = rev.sinkronisasi.slice(0, 3).map((m) =>
        `«${m.produk}» (${fmtTime(m.mulai)}–${fmtTime(m.selesai)}): ${SYNC_STATUS[m.status] || m.status}`);
      items.push(h('p', { class: 'muted small' }, `Sinkronisasi: ${mentions.join('; ')}`));
    }
    if (rev?.potongan && ((rev.potongan.buang_awal || 0) > 0 || (rev.potongan.buang_akhir || 0) > 0)) {
      const cutParts = [];
      if (rev.potongan.buang_awal > 0) cutParts.push(`awal ${num2.format(rev.potongan.buang_awal)} dtk`);
      if (rev.potongan.buang_akhir > 0) cutParts.push(`akhir ${num2.format(rev.potongan.buang_akhir)} dtk`);
      const reason = rev.potongan.alasan?.length ? ` (${rev.potongan.alasan.join(', ')})` : '';
      items.push(h('p', { class: 'small' }, `Potong otomatis AI: ${cutParts.join(' & ')}${reason}.`));
    }
    if (!items.length) return h('p', { class: 'muted small' }, 'Data visual tercatat.');
    return h('div', { class: 'clip-review-body' }, items);
  }

  function makeBucket(seg, index = 1) {
    const count = h('span', { class: 'muted small bucket-summary' });
    const tiles = h('div', { class: 'clip-tiles' });
    const bar = h('progress', { max: '1', value: '0', hidden: true });
    const input = h('input', {
      type: 'file', multiple: true, accept: 'video/*', class: 'sr-only',
      'aria-label': `Tambah video untuk ${seg.name}`,
      onchange: () => {
        sendFiles([...input.files]);
        input.value = '';
      },
    });
    const addTile = h('label', { class: 'clip-add', title: `Upload video ${seg.name}` },
      input,
      icon('plus', 16),
      h('span', { class: 'clip-add-text' }, 'Tambah'));
    tiles.append(addTile);

    const el = h('div', {
      class: `card bucket b-${seg.key}`,
      ondragover: (e) => { e.preventDefault(); el.classList.add('over'); },
      ondragleave: () => el.classList.remove('over'),
      ondrop: (e) => {
        e.preventDefault();
        el.classList.remove('over');
        if (e.dataTransfer?.files?.length) sendFiles([...e.dataTransfer.files]);
      },
    },
    h('div', { class: 'bucket-head' },
      h('h3', { title: seg.hint }, h('span', { class: 'seg-dot', 'aria-hidden': 'true' }), seg.name),
      count),
    bar,
    tiles);

    async function sendFiles(files) {
      files = files.filter((f) => f.type.startsWith('video/') || /\.(mp4|mov|m4v|webm|mkv|avi|3gp)$/i.test(f.name));
      if (!files.length) {
        toast('Pilih file video.', 'error');
        return;
      }
      if (page.uploading[seg.key] !== undefined) {
        toast(`Tunggu upload ${seg.name} sebelumnya selesai.`, 'error');
        return;
      }
      page.uploading[seg.key] = 0;
      bar.hidden = false;
      bar.value = 0;
      try {
        const diskMsg = await checkDisk(files);
        if (diskMsg) throw new Error(diskMsg);
        const res = await upload(page.id, seg.key, files, (p) => { bar.value = p; });
        let msg = `${res.clips.length} klip ${seg.name} diupload.`;
        if (res.skipped?.length) {
          msg += `\n${res.skipped.length} file dilewati:\n` + res.skipped.map((f) => `• ${f.reason}`).join('\n');
        }
        toast(msg, res.skipped?.length ? 'warn' : 'info');
      } catch (e) {
        toast(e.message, 'error');
      } finally {
        delete page.uploading[seg.key];
        bar.hidden = true;
        if (!page.stopped) page.refresh();
      }
    }

    const items = new Map();
    return {
      el,
      update(clips) {
        const totalSec = clips.reduce((sum, c) => sum + (c.status === 'ready' ? (c.duration_sec || 0) : 0), 0);
        count.textContent = clips.length
          ? `${clips.length} klip · ${fmtClock(totalSec)}`
          : '0 klip';
        el.classList.toggle('has-clips', clips.length > 0);
        const seen = new Set();
        clips.forEach((c, i) => {
          seen.add(c.id);
          const revData = page.data.ai_reviews?.[c.id] || null;
          const key = JSON.stringify([c, c.duplicate_of != null ? clipLabel(c.duplicate_of) : '', similarTo(c), page.data.stt_enabled, Boolean(revData)]);
          let item = items.get(c.id);
          if (!item || item.key !== key) {
            const fresh = { el: clipTile(c, revData), key };
            if (item) item.el.replaceWith(fresh.el);
            items.set(c.id, (item = fresh));
          }
          if (tiles.children[i] !== item.el) tiles.insertBefore(item.el, addTile);
          if (modalClipId === c.id) {
            if (c.status !== 'ready') closeClipModal();
            else {
              const nextRev = c.media_revision || 0;
              const nextGain = c.edit_gain_db || 0;
              if (nextRev !== modalRev || nextGain !== modalGain) {
                modalRev = nextRev;
                modalGain = nextGain;
                modalVideo.src = clipMediaUrl(c);
              }
              syncClipModal(c);
            }
          }
        });
        for (const [cid, item] of items) {
          if (!seen.has(cid)) {
            if (modalClipId === cid) closeClipModal();
            item.el.remove();
            items.delete(cid);
          }
        }
        if (tiles.lastElementChild !== addTile) tiles.append(addTile);
      },
    };
  }

  function clipTile(c, revData) {
    const cls = ['clip-tile'];
    if (c.duplicate_of != null) cls.push('is-dup');
    if (c.status === 'failed') cls.push('is-failed');

    let modeTag = null;
    if (c.status === 'ready') {
      const hasSpeech = (c.transcript_segments?.length || 0) > 0;
      const pendingTx = c.has_audio && (c.transcript_status === 'queued' || c.transcript_status === 'processing');
      if (pendingTx) {
        modeTag = h('span', { class: 'clip-tile-mode is-busy' }, 'Cek suara');
      } else if (hasSpeech) {
        modeTag = h('span', { class: 'clip-tile-mode is-speech', title: 'Punya ucapan terdeteksi' }, 'Narasi');
      } else {
        modeTag = h('span', { class: 'clip-tile-mode is-visual', title: 'Tanpa narasi; AI pakai visual' }, 'Visual');
      }
    } else {
      modeTag = h('span', { class: `clip-tile-mode is-${c.status}` }, CLIP_STATUS[c.status] || c.status);
    }

    const hasAI = c.status === 'ready' && Boolean(revData);
    const labelEl = h('span', {
      class: hasAI ? 'clip-tile-label has-ai' : 'clip-tile-label',
      title: hasAI ? `${c.label} · Sudah dianalisis visual 3×3 AI` : c.label,
    }, c.label);

    const delBtn = h('button', {
      type: 'button',
      class: 'clip-tile-del',
      title: `Hapus ${c.label}`,
      'aria-label': `Hapus ${c.label}`,
      onclick: (e) => {
        e.stopPropagation();
        deleteClip(c);
      },
    }, icon('close', 12));

    const cardBtn = h('button', {
      type: 'button',
      class: 'clip-tile-card',
      disabled: c.status !== 'ready',
      title: c.status === 'ready' ? `Pratinjau & detail ${c.label} (${c.original_name})` : (c.error || c.original_name),
      onclick: () => openClipModal(c),
    },
    clipThumb(c),
    h('span', { class: 'clip-tile-top' }, labelEl),
    h('span', { class: 'clip-tile-bot' },
      modeTag,
      c.status === 'ready' ? h('span', { class: 'clip-tile-dur' }, fmtClock(c.duration_sec)) : null));

    const frame = h('div', { class: 'clip-tile-frame' }, cardBtn, delBtn);

    const extra = c.duplicate_of != null
      ? h('button', { type: 'button', class: 'link small clip-dup-btn', onclick: () => notDuplicate(c) }, `Dup ${clipLabel(c.duplicate_of)}`)
      : c.status === 'failed' && c.error
        ? h('span', { class: 'error small clip-tile-err', title: c.error }, 'Gagal proses')
        : null;

    return h('div', { class: cls.join(' ') },
      frame,
      h('span', { class: 'clip-tile-name', title: c.original_name }, shortClipName(c.original_name)),
      extra);
  }

  function transcriptView(c) {
    if (!page.data.stt_enabled) {
      return h('p', { class: 'muted small' }, 'Transkrip otomatis tidak aktif; AI menyusun berdasarkan visual timeline.');
    }
    switch (c.transcript_status) {
      case 'queued':
        return h('p', { class: 'muted small' }, 'Sedang antri deteksi suara & transkrip…');
      case 'processing':
        return h('p', { class: 'muted small' }, 'Sedang memeriksa suara & membuat transkrip…');
      case 'none':
      case 'skipped':
        if (!c.has_audio) {
          return h('p', { class: 'muted small' }, 'Tanpa trek suara — AI menyusun klip ini murni dari visual timeline.');
        }
        return h('div', { class: 'tx-inline-row' },
          h('span', { class: 'muted small' }, 'Belum ada transkrip.'),
          h('button', { type: 'button', class: 'link small', onclick: () => retryTranscript(c) }, 'Deteksi suara'));
      case 'failed':
        return h('div', { class: 'tx-inline-row' },
          h('span', { class: 'error small', title: c.transcript_error }, `Gagal: ${c.transcript_error}`),
          h('button', { type: 'button', class: 'link small', onclick: () => retryTranscript(c) }, 'Ulangi'));
      case 'done':
        return transcriptEditor(c);
      default:
        return h('p', { class: 'muted small' }, '-');
    }
  }

  function transcriptEditor(c) {
    const segs = c.transcript_segments;
    if (!segs.length) {
      return h('div', { class: 'tx-inline-row' },
        h('span', { class: 'muted small' }, 'Tanpa narasi ucapan — disusun dari visual timeline.'),
        c.has_audio ? h('button', { type: 'button', class: 'link small', onclick: () => retryTranscript(c) }, 'Cek ulang') : null);
    }
    const original = segs.map((s) => s.text);
    const sig = JSON.stringify(original);
    const draft = txDrafts.get(c.id);
    const values = draft?.sig === sig ? draft.values : original;

    const saveBtn = h('button', { type: 'button', class: 'button small primary', disabled: true }, 'Simpan transkrip');
    const inputs = segs.map((s, i) => h('input', {
      value: values[i], maxlength: '500', 'aria-label': `Baris ${i + 1} transkrip ${c.label}`,
      oninput: changed,
    }));
    function changed() {
      const now = inputs.map((x) => x.value);
      const dirty = now.some((v, i) => v !== original[i]);
      if (dirty) txDrafts.set(c.id, { sig, values: now });
      else txDrafts.delete(c.id);
      saveBtn.disabled = !dirty;
    }
    saveBtn.onclick = () => saveTranscript(c, inputs.map((x) => x.value), saveBtn);
    if (values !== original) changed();

    return h('div', { class: 'tx-editor' },
      h('div', { class: 'segments' }, segs.map((s, i) =>
        h('label', { class: 'segment' }, h('span', { class: 'muted time' }, fmtTime(s.start)), inputs[i]))),
      h('div', { class: 'actions' },
        saveBtn,
        h('button', { type: 'button', class: 'button small', onclick: () => retryTranscript(c) }, 'Transkrip ulang')));
  }

  async function saveTranscript(c, values, btn) {
    btn.disabled = true;
    try {
      await api('PUT', `/api/clips/${c.id}/transcript`, { segments: values.map((text) => ({ text })) });
      txDrafts.delete(c.id);
      toast(`Transkrip ${c.label} disimpan.`);
    } catch (e) {
      toast(e.message, 'error');
      btn.disabled = false;
    }
    page.refresh();
  }

  async function retryTranscript(c) {
    try {
      await api('POST', `/api/clips/${c.id}/transcript/retry`);
      txDrafts.delete(c.id);
      toast(`Deteksi ulang suara ${c.label} dimulai.`);
    } catch (e) {
      toast(e.message, 'error');
    }
    page.refresh();
  }

  function similarTo(c) {
    const labels = { ucapan: [], gambar: [] };
    for (const pair of page.data.similar || []) {
      if (pair.a === c.id || pair.b === c.id) labels[pair.basis]?.push(clipLabel(pair.a === c.id ? pair.b : pair.a));
    }
    const text = [
      labels.ucapan.length ? `Ucapan mirip ${labels.ucapan.join(', ')}` : '',
      labels.gambar.length ? `Gambar mirip ${labels.gambar.join(', ')}` : '',
    ].filter(Boolean).join(' · ');
    return text ? { text, speech: labels.ucapan.length > 0 } : null;
  }

  function clipLabel(clipId) {
    return page.data.clips.find((x) => x.id === clipId)?.label ?? 'klip lain';
  }

  async function notDuplicate(c) {
    try {
      await api('POST', `/api/clips/${c.id}/not-duplicate`);
      toast(`${c.label} ditandai bukan duplikat.`);
    } catch (e) {
      toast(e.message, 'error');
    }
    page.refresh();
  }

  async function deleteClip(c) {
    if (!confirm(`Hapus klip ${c.label} (${c.original_name})?`)) return;
    try {
      await api('DELETE', `/api/clips/${c.id}`);
      page.refresh();
    } catch (e) {
      toast(e.message, 'error');
    }
  }
}
