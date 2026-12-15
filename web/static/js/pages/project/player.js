import { NILAI, NILAI_CLASS, PV_AROUND, TOP_N } from '../../constants.js';
import { h, toast } from '../../lib/dom.js';
import { fmtClock, num, num2 } from '../../lib/format.js';
import { clamp, hashStr } from '../../lib/util.js';
import {
  cutTimes, frameStep, mapTime, nearestCut, nextCut, normSegs,
  pointerTime, prevCut, segmentAt, segsTotal, timeToFrac,
} from './playback.js';

// Warna titik penanda sambungan di timeline pratinjau.
const CUT_CLASS = { kuat: 'cut-kuat', cukup: 'cut-cukup', lemah: 'cut-lemah', tak_dinilai: 'cut-tak' };
const PV_MAX_H = 360; // tinggi maksimal video pratinjau (px)

// makePlayer membangun pemutar pratinjau kombinasi sekali per halaman.
// Video, timeline, dan state-nya tinggal di closure ini; polling hanya
// memanggil sync(), yang menyentuh video hanya bila segmen kombinasi yang
// diputar berubah (mis. klip dinormalisasi ulang). Jadi posisi dan status
// putar tidak pernah di-reset oleh polling.
// Pratinjau dirakit server tanpa encode (concat -c copy), sama dengan
// hasil render kecuali subtitle, yang tampil sebagai track WebVTT.
export function makePlayer(page) {
  let key = null; // combo key yang sedang dimuat; null = tertutup
  let combo = null; // baris ai_combos terakhir untuk key
  let segs = [];
  let cuts = [];
  let total = 0;
  let srcSig = null; // tanda segmen video yang sedang dimuat
  let blockSig = null;
  let cutSig = null;
  let trackSig = null;
  let reviewSig = null;
  let pending = null; // { t, play }: diterapkan saat metadata video siap
  let stopAt = null; // "Putar sambungan": jeda di waktu ini
  let raf = 0;
  let activeSeg = -2;
  let activeCut = -2;
  let scrub = null; // { id, play } selama strip diseret
  let subsOn = true;

  const video = h('video', {
    class: 'pv-video', playsinline: true, preload: 'auto',
    onclick: () => togglePlay(),
    onloadedmetadata: () => {
      if (pending) {
        video.currentTime = clamp(pending.t, 0, Math.max(0, video.duration - 0.05));
        if (pending.play) video.play().catch(() => {});
        pending = null;
      }
      tick();
    },
    onloadeddata: () => setStatus(''),
    onerror: () => showError(),
    onplay: () => {
      drawPlayBtn();
      startLoop();
    },
    onpause: () => {
      stopAt = null;
      drawPlayBtn();
      stopLoop();
      tick();
    },
    onended: () => {
      drawPlayBtn();
      stopLoop();
      tick();
    },
    onseeked: () => tick(),
    ontimeupdate: () => {
      // Cadangan bila requestAnimationFrame tertahan (tab di latar):
      // "Putar sambungan" tetap berhenti di dekat stopAt.
      if (stopAt != null && video.currentTime >= stopAt) video.pause();
      if (!raf) tick();
    },
  });
  const status = h('p', { class: 'pv-status', role: 'status', hidden: true });
  const marker = h('span', { class: 'pv-marker', hidden: true, 'aria-hidden': true });
  const stage = h('div', { class: 'pv-stage' }, video, marker, status);

  const seq = h('span', { class: 'pv-seq' });
  const closeBtn = h('button', { type: 'button', class: 'button small', onclick: () => close() }, 'Tutup');

  // Timeline: blok segmen selebar durasinya, penanda sambungan, playhead.
  const blocks = h('div', { class: 'pv-blocks' });
  const marks = h('div', { class: 'pv-marks' });
  const playhead = h('div', { class: 'pv-playhead' });
  const timeline = h('div', {
    class: 'pv-timeline',
    onpointerdown: (e) => {
      if (e.button !== 0 || !srcSig) return;
      e.preventDefault();
      el.focus({ preventScroll: true });
      timeline.setPointerCapture(e.pointerId);
      scrub = { id: e.pointerId, play: !video.paused && !video.ended };
      if (scrub.play) video.pause();
      scrubTo(e);
    },
    onpointermove: (e) => {
      if (scrub && e.pointerId === scrub.id) scrubTo(e);
    },
    onpointerup: endScrub,
    onpointercancel: endScrub,
    onlostpointercapture: endScrub,
  }, blocks, marks, playhead);

  const playBtn = h('button', { type: 'button', class: 'button small pv-play', onclick: () => togglePlay() }, 'Putar');
  const prevCutBtn = h('button', { type: 'button', class: 'button small', title: 'Sambungan sebelumnya ([)', onclick: () => jumpCut(-1) }, '⟨ Sambungan sebelumnya');
  const nextCutBtn = h('button', { type: 'button', class: 'button small', title: 'Sambungan berikutnya (])', onclick: () => jumpCut(1) }, 'Sambungan berikutnya ⟩');
  const playCutBtn = h('button', {
    type: 'button', class: 'button small',
    title: `Putar ${PV_AROUND} detik sebelum sampai ${PV_AROUND} detik sesudah sambungan terdekat (S)`,
    onclick: () => playCut(nearestCut(cuts, now())),
  }, 'Putar sambungan');
  const timeEl = h('span', { class: 'pv-time' }, fmtClock(0), ' / ', fmtClock(0));
  const cutInfo = h('p', { class: 'small pv-cutinfo' });
  const trackProduct = h('input', { type: 'checkbox', onchange: () => tick() });
  const trackLabel = h('label', { class: 'check small' }, trackProduct, 'Tandai perkiraan posisi produk saat terlacak');
  const reviewBody = h('div', { class: 'pv-reviews small' });
  const reviews = h('details', { class: 'pv-review', hidden: true },
    h('summary', {}, 'Analisis klip dan saran potong'), trackLabel, reviewBody);

  const subsToggle = h('input', {
    type: 'checkbox', checked: true,
    onchange: () => {
      subsOn = subsToggle.checked;
      for (const t of video.querySelectorAll('track')) t.track.mode = subsOn ? 'showing' : 'hidden';
    },
  });
  const subsBoxEl = h('div', { class: 'pv-subs', hidden: true },
    h('label', { class: 'check' }, subsToggle, 'Subtitle'),
    h('span', { class: 'muted small' }, 'Subtitle pratinjau; tampilan akhir mengikuti gaya render.'));

  const prevComboBtn = h('button', { type: 'button', class: 'button small', onclick: () => stepCombo(-1) }, '‹ Kombinasi sebelumnya');
  const nextComboBtn = h('button', { type: 'button', class: 'button small', onclick: () => stepCombo(1) }, 'Kombinasi berikutnya ›');
  const selBox = h('input', {
    type: 'checkbox',
    onchange: () => {
      if (combo) page.setSelected([combo], selBox.checked);
    },
  });

  const el = h('div', {
    class: 'pv', tabindex: '0', role: 'group', hidden: true, 'aria-label': 'Pratinjau kombinasi',
    onkeydown: onKey,
  },
  h('div', { class: 'pv-head' }, h('strong', {}, 'Pratinjau'), seq, closeBtn),
  stage,
  timeline,
  h('div', { class: 'pv-controls' }, playBtn, prevCutBtn, nextCutBtn, playCutBtn, timeEl),
  cutInfo,
  subsBoxEl,
  reviews,
  h('div', { class: 'pv-nav' },
    prevComboBtn,
    h('button', { onclick: () => page.drafts.fromCombo(combo) }, 'Edit sebagai draf'),
    h('label', { class: 'check pv-pick' }, selBox, 'Pilih untuk render'),
    nextComboBtn),
  h('p', { class: 'muted small' }, 'Pratinjau tidak membuat video final. Render dimulai setelah kamu menekan Render pilihan.'));

  return {
    el,
    key: () => key,
    // open memutar kombinasi dari awal dan menggulir pemutar ke layar.
    open(k) {
      const c = (page.data?.ai_combos || []).find((x) => x.key === k);
      if (!c) return;
      page.drafts.pause();
      const first = el.hidden;
      el.hidden = false;
      if (first) sizeStage();
      load(c, 0, true);
      page.drawTop();
      el.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
      el.focus({ preventScroll: true });
    },
    sync,
    close,
    dispose: stopMedia,
  };

  // now: posisi yang sedang ditampilkan (termasuk posisi yang menunggu
  // metadata video).
  function now() {
    return pending ? pending.t : video.currentTime || 0;
  }

  function fps() {
    return page.data?.project?.fps || 30;
  }

  // sizeStage: tinggi maksimal PV_MAX_H dengan rasio proyek.
  function sizeStage() {
    const p = page.data?.project;
    if (!p?.width || !p?.height) return;
    stage.style.width = `min(100%, ${Math.round((PV_MAX_H * p.width) / p.height)}px)`;
    video.style.aspectRatio = `${p.width} / ${p.height}`;
  }

  function setStatus(text, error) {
    status.textContent = text;
    status.hidden = !text;
    status.classList.toggle('error', Boolean(error));
  }

  // showError mengambil pesan error server (mis. 404 kombinasi tidak
  // berlaku, 409 klip belum siap), karena elemen video tidak membawa isi
  // response. URL pratinjau tidak diminta ulang: bila rakitan gagal,
  // permintaan kedua akan menjalankan ffmpeg lagi. Endpoint preview.vtt
  // memvalidasi proyek dan kombinasi dengan cara yang sama tanpa merakit
  // video; bila ia lolos, kegagalannya ada di rakitan atau pemutaran.
  async function showError() {
    const src = video.getAttribute('src');
    if (!src) return;
    let msg = 'Pratinjau gagal dimuat atau tidak bisa diputar di browser ini. Coba lagi sebentar.';
    try {
      const res = await fetch(src.replace('/preview?', '/preview.vtt?'), { cache: 'no-store' });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        msg = d.error || `Pratinjau gagal dimuat (${res.status}).`;
      }
    } catch {
      msg = 'Tidak bisa terhubung ke server.';
    }
    if (video.getAttribute('src') === src) setStatus(msg, true);
  }

  function stopMedia() {
    stopLoop();
    pending = null;
    stopAt = null;
    video.pause();
    if (video.hasAttribute('src')) {
      video.removeAttribute('src');
      video.load(); // hentikan unduhan
    }
    srcSig = null;
  }

  function close() {
    if (!key) return;
    stopMedia();
    key = null;
    combo = null;
    el.hidden = true;
    if (!page.suggestPanel.hidden) page.drawTop(); // hapus sorotan baris
  }

  // load memuat kombinasi c dan menempatkan playhead di t. Video hanya
  // dimuat ulang bila segmennya berubah.
  function load(c, t, play) {
    key = c.key;
    combo = c;
    segs = normSegs(c.segments);
    cuts = cutTimes(segs);
    total = segsTotal(segs);
    if (!c.segments?.length) {
      stopMedia();
      setStatus('Klip belum selesai diproses.', false);
    } else {
      const sig = page.playSig(c);
      if (sig !== srcSig) {
        stopLoop();
        stopAt = null;
        srcSig = sig;
        pending = { t, play };
        setStatus('Menyiapkan pratinjau…');
        video.src = `/api/projects/${page.id}/preview?combo=${encodeURIComponent(c.key)}&v=${sig}`;
      } else {
        seek(t);
        if (play) video.play().catch(() => {});
      }
    }
    drawStatic();
    tick();
  }

  // sync dipanggil setiap draw: memperbarui isi tanpa mengganggu video.
  function sync() {
    if (!key) return;
    const c = (page.data.ai_combos || []).find((x) => x.key === key);
    if (!c) {
      close();
      toast('Kombinasi yang diputar tidak berlaku lagi karena klipnya berubah.', 'warn');
      return;
    }
    combo = c;
    if (page.playSig(c) !== srcSig) {
      // Klip dinormalisasi ulang atau baru siap: muat ulang, pertahankan posisi.
      const ns = normSegs(c.segments);
      const playing = (!video.paused && !video.ended) || Boolean(pending?.play);
      load(c, mapTime(segs, ns, now()), playing);
      return;
    }
    drawStatic();
  }

  // drawStatic memperbarui bagian yang hanya berubah bila data berubah.
  function drawStatic() {
    const list = page.data.ai_combos || [];
    const i = list.findIndex((x) => x.key === key);
    prevComboBtn.disabled = i <= 0;
    nextComboBtn.disabled = i < 0 || i >= list.length - 1;
    selBox.checked = page.selected.has(key);
    selBox.disabled = page.rendering || !combo.segments?.length;
    el.setAttribute('aria-label', `Pratinjau kombinasi ${combo.label}`);
    const ready = srcSig != null;
    for (const b of [playBtn, prevCutBtn, nextCutBtn, playCutBtn]) b.disabled = !ready;
    playCutBtn.disabled = !ready || cuts.length === 0;
    drawBlocks();
    drawCuts();
    drawTrack();
    drawReviews();
    activeSeg = -2; // gambar ulang sorotan, label, dan info sambungan
    activeCut = -2;
    tick();
  }

  function drawBlocks() {
    const clips = segs.map((s) => page.data.clips.find((c) => c.id === s.clip_id));
    const sig = JSON.stringify([segs.map((s) => [s.clip_id, s.label, s.duration]), clips.map((c) => Boolean(c?.has_card))]);
    if (sig === blockSig) return;
    blockSig = sig;
    blocks.replaceChildren(...segs.map((s, i) => {
      const b = h('div', { class: 'pv-block', title: `${s.label} · ${num.format(s.duration)} dtk` },
        h('span', { class: 'pv-block-label' }, s.label, ' ', h('span', { class: 'pv-block-dur' }, `${num.format(s.duration)} dtk`)));
      // Lebar persis sebanding durasi supaya titik sambungan dan playhead
      // (posisi dari timeToFrac) jatuh tepat di batas blok.
      b.style.flex = `0 0 ${(timeToFrac(s.start + s.duration, total) - timeToFrac(s.start, total)) * 100}%`;
      // Frame pertama = kuadran kiri atas kartu visual 2×2.
      if (clips[i]?.has_card) b.style.backgroundImage = `url("/api/clips/${Number(s.clip_id)}/card")`;
      else b.classList.add('plain');
      return b;
    }));
  }

  function drawCuts() {
    const vals = cuts.map((_, i) => combo.cuts?.[i] ?? null);
    const sig = JSON.stringify([cuts, vals]);
    if (sig === cutSig) return;
    cutSig = sig;
    marks.replaceChildren(...cuts.map((t, i) => {
      const v = vals[i];
      const dot = h('span', {
        class: `pv-dot ${CUT_CLASS[v?.nilai] || 'cut-none'}`,
        title: cutTitle(v),
        onpointerdown: (e) => {
          if (e.button !== 0) return;
          e.stopPropagation();
          e.preventDefault();
          el.focus({ preventScroll: true });
          seek(t);
        },
      });
      const m = h('div', { class: 'pv-cut' }, dot);
      m.style.left = `${timeToFrac(t, total) * 100}%`;
      return m;
    }));
  }

  function cutTitle(v) {
    if (!v || !v.nilai) return page.data.ai_ranking ? 'Sambungan ini belum dinilai AI.' : 'Sambungan';
    if (v.nilai === 'tak_dinilai') return v.alasan || 'Tidak dinilai.';
    return `Menurut AI: ${v.alasan || NILAI[v.nilai] || v.nilai}`;
  }

  // drawTrack memasang subtitle pratinjau (WebVTT dari transkrip yang
  // sudah diedit) bila ada klip dengan transkrip. Track diganti hanya bila
  // transkrip atau segmennya berubah.
  function drawTrack() {
    const clips = segs.map((s) => page.data.clips.find((c) => c.id === s.clip_id));
    const has = srcSig != null && page.data.stt_enabled
      && clips.some((c) => c?.transcript_status === 'done' && c.transcript_segments?.length);
    const sig = has
      ? hashStr(JSON.stringify([srcSig, clips.map((c) => (c?.transcript_status === 'done' ? c.transcript_segments : null))]))
      : null;
    subsBoxEl.hidden = !has;
    if (sig === trackSig) return;
    trackSig = sig;
    for (const t of video.querySelectorAll('track')) t.remove();
    if (!sig) return;
    const tr = h('track', {
      kind: 'subtitles', srclang: 'id', label: 'Subtitle (perkiraan)', default: subsOn,
      src: `/api/projects/${page.id}/preview.vtt?combo=${encodeURIComponent(key)}&v=${sig}`,
    });
    video.append(tr);
    tr.track.mode = subsOn ? 'showing' : 'hidden';
  }

  function drawReviews() {
    const list = segs.map((s) => page.data.ai_reviews?.[s.clip_id]);
    const sig = JSON.stringify([srcSig, segs.map((s) => s.label), list]);
    if (sig === reviewSig) return;
    reviewSig = sig;
    reviews.hidden = !srcSig || !list.some(Boolean);
    trackLabel.hidden = !list.some((r) => r?.gerak?.lintasan?.some((p) => p.selesai > p.mulai));
    reviewBody.replaceChildren(...list.flatMap((r, i) => r ? [clipReview(segs[i], r)] : []));
  }

  function clipReview(s, r) {
    const row = (...items) => h('div', { class: 'pv-review-row' }, ...items);
    const button = (text, onclick) => h('button', { type: 'button', class: 'button small', onclick }, text);
    const play = (from, to) => playRange(s.start + Math.max(0, from), s.start + Math.min(s.duration, to));
    const around = (text, at) => button(`${text} ${num2.format(at)} dtk`, () => play(at - 0.6, at + 0.8));
    const box = h('section', {}, row(h('strong', {}, s.label), r.visual_saja && 'Visual saja', r.produk));
    const q = r.kreatif;
    if (q) {
      box.append(row(`Hook ${q.hook}/5 · Daya tarik ${q.daya_tarik}/5 · Komposisi ${q.komposisi}/5 · Potensi retensi ${q.retensi}/5`));
      if (q.alasan) box.append(h('div', { class: 'muted' }, q.alasan));
    }
    const m = r.gerak;
    if (m) {
      box.append(row(`Gerak aktif ${m.aktif}% · ${num2.format(m.fps)} fps`,
        m.puncak > 0 && around('Puncak', m.puncak),
        (m.peralihan || []).filter((t) => t !== m.puncak).slice(0, 3).map((t) => around('Peralihan', t))));
    }
    const states = {
      terlihat: 'terlihat di sampel',
      terlacak: 'diperkirakan terlihat dari pelacakan',
      periksa: 'tidak terlihat di sampel, cek lagi',
      belum_pasti: 'belum pasti',
    };
    if (r.sinkronisasi?.length) {
      box.append(h('strong', {}, 'Produk saat kalimat diucapkan'), h('span', { class: 'muted' },
        'Waktu dihitung dari awal klip. Sampel produk terdekat bisa berada di luar rentang kalimat.'));
    } else {
      box.append(h('span', { class: 'muted' }, r.visual_saja
        ? 'Sinkronisasi belum bisa diperiksa tanpa transkrip.'
        : 'Belum ada nama produk yang cocok antara gambar dan transkrip.'));
    }
    for (const a of r.sinkronisasi || []) {
      box.append(row(`“${a.produk}” · ${states[a.status] || states.belum_pasti}`,
        button(`Putar ${num2.format(a.mulai)}–${num2.format(a.selesai)} dtk`, () => play(a.mulai, a.selesai)),
        a.terlihat != null && around('Cek produk', a.terlihat)));
    }
    const cut = r.potongan;
    if (cut) {
      const trims = [cut.buang_awal > 0 && `awal ${num2.format(cut.buang_awal)} dtk`,
        cut.buang_akhir > 0 && `akhir ${num2.format(cut.buang_akhir)} dtk`].filter(Boolean);
      box.append(row(h('strong', {}, `Saran pangkas ${trims.join(' dan ')}`), cut.alasan.join(', ')),
        row(button('Coba potongan', () => play(cut.buang_awal, s.duration - cut.buang_akhir)),
          button('Siapkan pesan ke Asisten', () => page.asisten.suggest(`Usulkan potong ${s.label} sesuai saran otomatis yang saya lihat di pratinjau. Pangkas ${trims.join(' dan ')}. Jika saran berubah, beri tahu saya dulu.`))));
      box.append(h('span', { class: 'muted' }, 'Mencoba tidak mengubah klip. Jika potongan disetujui di Asisten, hasil render lama yang memakai klip ini akan diproses ulang.'));
    }
    return box;
  }

  function drawMarker(s, t) {
    const at = s && t - s.start;
    const path = trackProduct.checked && s && page.data.ai_reviews?.[s.clip_id]?.gerak?.lintasan
      ?.find((p) => at >= p.mulai && at <= p.selesai && p.selesai > p.mulai);
    if (!path) {
      if (!marker.hidden) marker.hidden = true;
      return;
    }
    if (marker.hidden) marker.hidden = false;
    const f = (at - path.mulai) / (path.selesai - path.mulai);
    const coord = (i) => `${path.dari[i] + (path.ke[i] - path.dari[i]) * f}%`;
    marker.style.left = coord(0);
    marker.style.top = coord(1);
  }

  // tick memperbarui playhead, waktu, segmen aktif, dan sambungan aktif.
  function tick() {
    if (!key) return;
    const t = now();
    playhead.style.left = `${timeToFrac(t, total) * 100}%`;
    timeEl.textContent = `${fmtClock(t)} / ${fmtClock(total)}`;
    const si = segmentAt(segs, t);
    drawMarker(segs[si], t);
    if (si !== activeSeg) {
      activeSeg = si;
      [...blocks.children].forEach((b, i) => b.classList.toggle('active', i === si));
      seq.replaceChildren(...segs.flatMap((s, i) => [
        i > 0 ? ' → ' : null,
        i === si ? h('strong', {}, s.label) : h('span', {}, s.label),
      ]).filter(Boolean));
    }
    const ci = nearestCut(cuts, t);
    if (ci !== activeCut) {
      activeCut = ci;
      [...marks.children].forEach((m, i) => m.classList.toggle('active', i === ci));
      drawCutInfo(ci);
    }
  }

  function drawCutInfo(ci) {
    if (ci < 0) {
      cutInfo.replaceChildren();
      cutInfo.hidden = true;
      return;
    }
    cutInfo.hidden = false;
    const v = combo.cuts?.[ci] ?? null;
    const parts = [h('span', { class: 'muted' }, `Sambungan ${ci + 1}: ${segs[ci].label} → ${segs[ci + 1].label}`)];
    if (v?.nilai) {
      parts.push(' · ', h('span', { class: NILAI_CLASS[v.nilai] || 'nilai-cukup' }, NILAI[v.nilai] || v.nilai));
      if (v.alasan) parts.push(' · ', v.nilai === 'tak_dinilai' ? v.alasan : `Menurut AI: ${v.alasan}`);
    } else if (page.data.ai_ranking) {
      parts.push(' · ', h('span', { class: 'muted' }, 'belum dinilai AI'));
    }
    cutInfo.replaceChildren(...parts);
  }

  function drawPlayBtn() {
    playBtn.textContent = !video.paused && !video.ended ? 'Jeda' : 'Putar';
  }

  function loop() {
    raf = 0;
    if (stopAt != null && video.currentTime >= stopAt) video.pause();
    tick();
    if (!video.paused && !video.ended) raf = requestAnimationFrame(loop);
  }

  function startLoop() {
    if (!raf) raf = requestAnimationFrame(loop);
  }

  function stopLoop() {
    cancelAnimationFrame(raf);
    raf = 0;
  }

  function seek(t) {
    if (!srcSig) return;
    stopAt = null;
    const max = Number.isFinite(video.duration) ? Math.min(video.duration, total || video.duration) : total;
    const v = clamp(t, 0, Math.max(0, max - 0.01));
    if (pending) pending.t = v;
    else if (video.readyState > 0) video.currentTime = v;
    tick();
  }

  function togglePlay() {
    if (!srcSig) return;
    if (pending) {
      pending.play = !pending.play;
      return;
    }
    if (video.paused || video.ended) {
      if (video.ended || now() >= total - 0.05) video.currentTime = 0;
      video.play().catch(() => {});
    } else {
      video.pause();
    }
  }

  function jumpCut(dir) {
    const i = dir < 0 ? prevCut(cuts, now()) : nextCut(cuts, now());
    if (i >= 0) seek(cuts[i]);
  }

  // playCut memutar PV_AROUND detik sebelum sampai sesudah sambungan i,
  // lalu berhenti: cara tercepat menilai nyambung atau tidak.
  function playCut(i) {
    if (i < 0 || !srcSig) return;
    playRange(cuts[i] - PV_AROUND, cuts[i] + PV_AROUND);
  }

  function playRange(start, end) {
    if (!srcSig || start >= end) return;
    seek(start);
    stopAt = Math.min(total, end);
    if (pending) pending.play = true;
    else video.play().catch(() => {});
  }

  function scrubTo(e) {
    const r = blocks.getBoundingClientRect();
    seek(pointerTime(e.clientX, r.left, r.width, total));
  }

  function endScrub(e) {
    if (!scrub || e.pointerId !== scrub.id) return;
    const play = scrub.play;
    scrub = null;
    if (timeline.hasPointerCapture?.(e.pointerId)) timeline.releasePointerCapture(e.pointerId);
    if (play) video.play().catch(() => {});
  }

  // stepCombo pindah ke kombinasi sebelum/berikutnya (urutan Top) dengan
  // posisi relatif yang sama, mis. sambungan ke-1 ke sambungan ke-1.
  function stepCombo(dir) {
    const list = page.data.ai_combos || [];
    const i = list.findIndex((x) => x.key === key);
    const next = list[i + dir];
    if (i < 0 || !next) return;
    const playing = (!video.paused && !video.ended) || Boolean(pending?.play);
    const t = mapTime(segs, normSegs(next.segments), now());
    load(next, t, playing);
    // Baris yang diputar harus terlihat di daftar Top.
    const ni = i + dir;
    if (ni >= page.topLimit) page.topLimit = Math.ceil((ni + 1) / TOP_N) * TOP_N;
    page.drawTop();
  }

  // Keyboard hanya saat fokus di dalam pemutar (handler di container).
  function onKey(e) {
    if (e.ctrlKey || e.metaKey || e.altKey || !key) return;
    const control = e.target !== el && /^(BUTTON|INPUT|SELECT|TEXTAREA|A|SUMMARY)$/.test(e.target.tagName);
    switch (e.key) {
      case ' ':
      case 'Spacebar':
        if (control) return; // spasi pada tombol/checkbox tetap menekan tombol itu
        togglePlay();
        break;
      case 'ArrowLeft':
      case 'ArrowRight': {
        const dir = e.key === 'ArrowLeft' ? -1 : 1;
        if (e.shiftKey) seek(now() + dir);
        else {
          if (!video.paused) video.pause();
          seek(frameStep(now(), fps(), dir));
        }
        break;
      }
      case '[':
        jumpCut(-1);
        break;
      case ']':
        jumpCut(1);
        break;
      case 's':
      case 'S':
        playCut(nearestCut(cuts, now()));
        break;
      default:
        return;
    }
    e.preventDefault();
  }
}
