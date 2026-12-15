import { badge } from '../../components/badges.js';
import { api, checkDisk, upload } from '../../lib/api.js';
import { h, toast } from '../../lib/dom.js';
import { fmtDuration, fmtGain, fmtTime, num, num2 } from '../../lib/format.js';

const CLIP_STATUS = {
  uploading: 'Mengupload',
  queued: 'Antri',
  processing: 'Diproses',
  ready: 'Siap',
  failed: 'Gagal',
};

function clipSummary(c) {
  const parts = [fmtDuration(c.duration_sec)];
  if (c.status === 'ready') {
    if (!c.has_audio) parts.push('tanpa audio');
    const cut = (c.trim_start_sec || 0) + (c.trim_end_sec || 0);
    if (cut >= 0.05) parts.push(`jeda ${num.format(cut)} dtk dipangkas`);
  }
  return parts.filter(Boolean).join(' · ');
}

function clipTooltip(c) {
  if (c.status !== 'ready') return null;
  const lines = [];
  if (c.src_width) lines.push(`Asli: ${c.src_width}×${c.src_height}, ${num.format(c.src_fps)} fps`);
  if (c.trim_start_sec || c.trim_end_sec) {
    lines.push(`Dipangkas: ${num.format(c.trim_start_sec)} dtk di awal, ${num.format(c.trim_end_sec)} dtk di akhir`);
  }
  if (c.loudness_lufs != null) lines.push(`Kenyaringan asli ${num.format(c.loudness_lufs)} LUFS, disamakan ke −14 LUFS`);
  if (c.visual_error) lines.push(`Cek visual gagal: ${c.visual_error}`);
  return lines.join('\n') || null;
}

// hasManualCut: klip punya jendela potong manual (edit_start/edit_end).
// Server lama tanpa field ini menghasilkan undefined, jadi dianggap tidak.
function hasManualCut(c) {
  return c.edit_start != null || c.edit_end != null;
}

// editFlags membuat lencana redup untuk potongan dan volume manual.
function editFlags(c) {
  const flags = [];
  if (hasManualCut(c)) {
    const start = Number(c.trim_start_sec) || 0;
    const end = start + (Number(c.duration_sec) || 0);
    flags.push(h('span', {
      class: 'vis-flag info',
      title: `Bagian file asli yang dipakai: ${num2.format(start)}–${num2.format(end)} dtk. Kembalikan lewat Asisten ("kembalikan potongan ${c.label}").`,
    }, 'Dipotong manual'));
  }
  const gain = Number(c.edit_gain_db) || 0;
  if (gain !== 0) {
    flags.push(h('span', {
      class: 'vis-flag info',
      title: 'Volume klip diubah lewat Asisten, di atas penyamaan kenyaringan otomatis.',
    }, `Volume ${fmtGain(gain)}`));
  }
  return flags;
}

export function makeClips(page) {
  // Editor transkrip dibangun ulang bila data klipnya berubah; yang sedang
  // diketik dan yang sedang dibuka disimpan di sini supaya tidak hilang.
  const txOpen = new Set(); // id klip
  const txDrafts = new Map(); // id klip → { sig, values }

  return { clipLabel, makeBucket };

  function makeBucket(seg) {
    const count = h('span', { class: 'muted small' });
    const list = h('ul', { class: 'clips' });
    const bar = h('progress', { max: '1', value: '0', hidden: true });
    const input = h('input', {
      type: 'file', multiple: true, accept: 'video/*', class: 'sr-only',
      'aria-label': `Pilih video untuk ${seg.name}`,
      onchange: () => {
        sendFiles([...input.files]);
        input.value = '';
      },
    });
    const drop = h('label', {
      class: 'drop',
      ondragover: (e) => { e.preventDefault(); drop.classList.add('over'); },
      ondragleave: () => drop.classList.remove('over'),
      ondrop: (e) => {
        e.preventDefault();
        drop.classList.remove('over');
        sendFiles([...e.dataTransfer.files]);
      },
    }, input, h('span', {}, 'Tarik video ke sini'), h('span', { class: 'muted small' }, 'atau klik untuk memilih'));

    const el = h('div', { class: `card bucket b-${seg.key}` },
      h('div', { class: 'bucket-head' },
        h('h3', {}, seg.name), count),
      h('p', { class: 'muted small' }, seg.hint),
      drop, bar, list);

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
      if (page.data) {
        page.drawRenderBar();
        page.drawSuggest(); // tombol Susun menunggu upload selesai
      }
      try {
        const diskMsg = await checkDisk(files);
        if (diskMsg) throw new Error(diskMsg);
        const res = await upload(page.id, seg.key, files, (p) => { bar.value = p; });
        let msg = `${res.clips.length} klip ${seg.name} diupload. Sedang diproses…`;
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

    // Polling memanggil update tiap beberapa detik. Setiap klip hanya
    // dibangun ulang bila datanya berubah, dan elemennya tidak dipindah bila
    // urutannya sama, supaya klik, hover, dan ketikan tidak terputus.
    const items = new Map(); // id klip → { el, key }
    return {
      el,
      update(clips) {
        count.textContent = clips.length ? `${clips.length} klip` : '';
        const seen = new Set();
        clips.forEach((c, i) => {
          seen.add(c.id);
          const key = JSON.stringify([c, c.duplicate_of != null ? clipLabel(c.duplicate_of) : '', similarTo(c), page.data.stt_enabled]);
          let item = items.get(c.id);
          if (!item || item.key !== key) {
            const fresh = { el: clipItem(c), key };
            if (item) item.el.replaceWith(fresh.el);
            items.set(c.id, (item = fresh));
          }
          if (list.children[i] !== item.el) list.insertBefore(item.el, list.children[i] ?? null);
        });
        for (const [cid, item] of items) {
          if (!seen.has(cid)) {
            item.el.remove();
            items.delete(cid);
          }
        }
      },
    };
  }

  function clipItem(c) {
    const cls = ['clip'];
    if (c.duplicate_of != null) cls.push('is-dup');
    if (c.has_card) cls.push('has-card');
    // Kartu visual: 4 frame klip. Klik membukanya di tab baru.
    const card = c.has_card
      ? h('a', { class: 'clip-card-link', href: `/api/clips/${c.id}/card`, target: '_blank', rel: 'noopener' },
          h('img', { class: 'clip-card', loading: 'lazy', alt: `Kartu visual ${c.label}`, src: `/api/clips/${c.id}/card` }))
      : null;
    // Bendera visual hanya peringatan; tidak memengaruhi penilaian AI.
    const similar = similarTo(c);
    const flags = [
      c.black_start ? h('span', { class: 'vis-flag', title: '1 detik pertama klip gelap.' }, 'Awal hitam') : null,
      c.frozen_end ? h('span', { class: 'vis-flag', title: 'Gambar diam di akhir klip.' }, 'Akhir beku') : null,
      ...editFlags(c),
      similar ? h('span', {
        class: 'vis-flag info',
        title: similar.speech
          ? 'Klip ini tetap bisa dipakai. Hindari menjadikan klip berucapan mirip sebagai dua versi berbeda.'
          : 'Klip ini tetap bisa dipakai. Gambarnya mirip, jadi keduanya baru terasa sebagai versi berbeda bila ucapannya berbeda.',
      }, similar.text) : null,
    ].filter(Boolean);
    const manualCut = hasManualCut(c);
    return h('li', { class: cls.join(' ') },
      h('span', { class: 'clip-label' }, c.label),
      card,
      h('div', { class: 'clip-body' },
        h('span', { class: 'clip-name', title: c.original_name }, c.original_name),
        h('span', { class: 'muted small', title: clipTooltip(c) }, clipSummary(c)),
        flags.length ? h('span', { class: 'vis-flags' }, flags) : null,
        c.duplicate_of != null ? h('span', { class: 'dup small' },
          `Mirip ${clipLabel(c.duplicate_of)}`,
          h('button', { class: 'link', onclick: () => notDuplicate(c) }, 'Bukan duplikat')) : null,
        c.status === 'failed' && c.error ? h('span', { class: 'error small clip-error', title: c.error }, c.error) : null,
        c.status === 'failed' && manualCut
          ? h('span', { class: 'muted small' }, 'Minta Asisten mengembalikan potongan klip ini.') : null),
      badge(c.status, CLIP_STATUS),
      h('button', {
        class: 'icon ghost', title: `Hapus ${c.label}`, 'aria-label': `Hapus ${c.label}`,
        onclick: () => deleteClip(c),
      }, '✕'),
      transcriptView(c));
  }

  // transcriptView menampilkan status transkrip klip, atau editornya bila
  // sudah selesai. Tidak tampil bila STT mati atau klip tanpa audio.
  function transcriptView(c) {
    if (!page.data.stt_enabled || c.status !== 'ready') return null;
    const row = (...children) => h('div', { class: 'transcript small' }, ...children);
    switch (c.transcript_status) {
      case 'queued':
        return row(h('span', { class: 'muted' }, 'Transkrip: antri…'));
      case 'processing':
        return row(h('span', { class: 'muted' }, 'Transkrip: sedang dibuat…'));
      case 'none':
        if (!c.has_audio) return null;
        return row(h('span', { class: 'muted' }, 'Belum ada transkrip. '),
          h('button', { class: 'link', onclick: () => retryTranscript(c) }, 'Buat transkrip'));
      case 'failed':
        return row(h('span', { class: 'error clip-error', title: c.transcript_error }, `Transkrip gagal: ${c.transcript_error}`),
          h('button', { class: 'link', onclick: () => retryTranscript(c) }, 'Ulangi'));
      case 'done':
        return transcriptEditor(c);
      default:
        return null; // skipped: klip tanpa audio
    }
  }

  function transcriptEditor(c) {
    const segs = c.transcript_segments;
    if (!segs.length) {
      return h('div', { class: 'transcript small' },
        h('span', { class: 'muted' }, 'Tidak ada ucapan terdeteksi, jadi klip ini tanpa subtitle. '),
        h('button', { class: 'link', onclick: () => retryTranscript(c) }, 'Transkrip ulang'));
    }
    const original = segs.map((s) => s.text);
    const sig = JSON.stringify(original);
    const draft = txDrafts.get(c.id);
    const values = draft?.sig === sig ? draft.values : original;

    const saveBtn = h('button', { class: 'button small primary', disabled: true }, 'Simpan');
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

    const meta = [c.transcript_lang, `${segs.length} baris`, c.transcript_edited ? 'diedit' : ''].filter(Boolean).join(', ');
    return h('details', {
      class: 'transcript small',
      open: txOpen.has(c.id),
      ontoggle: (e) => (e.target.open ? txOpen.add(c.id) : txOpen.delete(c.id)),
    },
    h('summary', {}, h('span', {}, `Transkrip (${meta})`), h('span', { class: 'muted preview' }, original.join(' '))),
    h('div', { class: 'segments' }, segs.map((s, i) =>
      h('label', { class: 'segment' }, h('span', { class: 'muted time' }, fmtTime(s.start)), inputs[i]))),
    h('p', { class: 'muted' }, 'Betulkan kata yang salah dengar, mis. nama produk. Kosongkan baris untuk membuangnya dari subtitle.'),
    h('div', { class: 'actions' }, saveBtn,
      h('button', { class: 'button small', onclick: () => retryTranscript(c) }, 'Transkrip ulang')));
  }

  function usedBySubtitled(c) {
    return page.data.outputs.some((o) => o.subtitles && [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].includes(c.id));
  }

  async function saveTranscript(c, values, btn) {
    btn.disabled = true;
    try {
      await api('PUT', `/api/clips/${c.id}/transcript`, { segments: values.map((text) => ({ text })) });
      txDrafts.delete(c.id);
      toast(usedBySubtitled(c)
        ? `Transkrip ${c.label} disimpan. Video bersubtitle yang memakai klip ini dirender ulang.`
        : `Transkrip ${c.label} disimpan.`);
    } catch (e) {
      toast(e.message, 'error');
      btn.disabled = false;
    }
    page.refresh();
  }

  async function retryTranscript(c) {
    if (c.transcript_status === 'done') {
      const lost = c.transcript_edited || txDrafts.has(c.id) ? ' Teks yang sudah diedit akan diganti.' : '';
      if (!confirm(`Buat ulang transkrip ${c.label}?${lost}`)) return;
    }
    try {
      await api('POST', `/api/clips/${c.id}/transcript/retry`);
      txDrafts.delete(c.id);
      toast(`Transkrip ${c.label} sedang dibuat ulang.`);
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
    const used = page.data.outputs.some((o) => [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].includes(c.id));
    const msg = used
      ? `Hapus klip ${c.label} (${c.original_name})?\nVideo hasil yang memakai klip ini juga ikut terhapus.`
      : `Hapus klip ${c.label} (${c.original_name})?`;
    if (!confirm(msg)) return;
    try {
      await api('DELETE', `/api/clips/${c.id}`);
      page.refresh();
    } catch (e) {
      toast(e.message, 'error');
    }
  }
}
