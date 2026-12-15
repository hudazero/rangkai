import { aiBadge, badge, checkTag } from '../../components/badges.js';
import {
  AI_NO_SCORE, FIT_TITLE, HOLD_MS, PAGE_SIZE, PICK_TABS, TRANSCRIPT_PENDING,
} from '../../constants.js';
import { api } from '../../lib/api.js';
import { h, keyboardIn, toast } from '../../lib/dom.js';
import { fmtDuration, fmtFit, fmtSize } from '../../lib/format.js';
import { byDesc } from '../../lib/util.js';

const OUTPUT_STATUS = {
  queued: 'Antri',
  rendering: 'Dirender',
  done: 'Selesai',
  failed: 'Gagal',
};
// Urutan kartu bila AI aktif: yang cocok di atas, yang tidak cocok di bawah.
// Output tanpa penilaian (mis. kombinasi lama) paling bawah.
const AI_RANK = { good: 0, unsure: 1, pending: 2, unscored: 3, failed: 4, bad: 5 };
const AI_RANK_NONE = 6;
// Ringkasan di atas daftar hasil, mis. "AI: 40 cocok · 20 cek dulu".
const AI_SUMMARY = [['good', 'cocok'], ['unsure', 'cek dulu'], ['bad', 'tidak cocok'], ['unscored', 'tidak dinilai'], ['pending', 'menunggu'], ['failed', 'gagal dinilai']];
const MAX_PICK_IDS = 5000; // batas server per request /picks
const PICK_SETTLE_MS = 15000; // batas menunggu polling membawa pilihan yang baru disimpan
const PICK_GAP_MS = 400; // klik Simpan/Buang/Batal sedekat ini dari klik pilihan sebelumnya diabaikan
// Grid Video hanya membuat kartu untuk status ini; output queued diringkas
// di satu baris antrian (render berjalan satu per satu).
const SHOWN_OUTPUT = new Set(['rendering', 'done', 'failed']);
// Output yang pernah dirender lalu diantrikan ulang (mis. klipnya dipotong
// lewat Asisten) tetap punya kartu walau statusnya queued, supaya tidak
// "hilang" dari grid sampai mulai dirender. Kartu ini juga tetap dihitung
// di baris antrian (drawQueueLine), karena memang masih menunggu render.
// render_rev output baru mulai dari 0 (DEFAULT kolom) dan naik setiap kali
// diantrikan ulang, jadi > 0 berarti pernah diantrikan ulang.
function isRerender(o) {
  return (o.status === 'queued' || o.status === 'rendering') && Number(o.render_rev) > 0;
}

export function makeOutputs(page) {
  const outputCards = new Map(); // id output → { el, update, playing, dispose }
  // Tab dan paging hasil hanya di memori: kembali ke "Belum dipilih" saat
  // halaman dibuka lagi.
  let tab = 'none';
  let limit = PAGE_SIZE;
  // Pilihan yang belum terlihat di data server. Ditimpakan ke hasil polling
  // supaya kartu tidak sempat kembali ke tab lama: selama request-nya belum
  // selesai, dan sesudahnya sampai polling membawa nilai yang sama (polling
  // yang sudah berjalan sebelum request selesai masih membawa nilai lama).
  const pickOverrides = new Map(); // id output → { pick, seq, settledAt }
  let pickSeq = 0;
  let pickChain = Promise.resolve(); // request /picks dikirim berurutan
  let lastPickAt = 0; // waktu setPick terakhir, untuk menolak klik ganda
  let hoverGrid = false; // kursor mouse/pen ada di atas grid hasil

  const outputsTitle = h('h2', {}, 'Hasil');
  const progress = h('progress', { max: '1', value: '0', hidden: true });
  const zipLink = h('a', { class: 'button disabled', 'aria-disabled': 'true' }, 'Unduh semua (ZIP)');
  const zipKeepLink = h('a', { class: 'button disabled', 'aria-disabled': 'true' }, 'Unduh pilihan (ZIP)');
  const tabBtns = Object.fromEntries(PICK_TABS.map(([key, name]) => [key, h('button', {
    type: 'button',
    onclick: () => {
      tab = key;
      limit = PAGE_SIZE;
      if (page.data) drawOutputs();
    },
  }, name)]));
  const aiNote = h('p', { class: 'muted small ai-note', hidden: true });
  const bulkBtn = h('button', {
    class: 'button small bulk', hidden: true, onclick: keepAllGood,
    title: 'Pindahkan semua video belum dipilih yang berlabel Cocok ke tab Disimpan. Bisa dibatalkan per video.',
  });
  const outputsTools = h('div', { class: 'outputs-tools', hidden: true },
    h('div', { class: 'tabs', role: 'group', 'aria-label': 'Pilihan video' }, PICK_TABS.map(([key]) => tabBtns[key])),
    aiNote,
    bulkBtn);
  // Urutan kartu dibekukan selama kursor atau fokus keyboard ada di grid
  // (lihat drawOutputs), lalu diterapkan lagi begitu keduanya keluar.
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
  const outputsEmpty = h('p', { class: 'muted' }, 'Belum ada video. Susun kombinasi, lihat pratinjau, lalu render pilihanmu.');
  const queueLine = h('p', { class: 'queue-line small', hidden: true, role: 'status' });
  const tabEmpty = h('p', { class: 'muted', hidden: true }, 'Belum ada video di tab ini.');
  const moreBtn = h('button', {
    class: 'more', hidden: true,
    onclick: () => {
      limit += PAGE_SIZE;
      drawOutputs();
    },
  });

  return { outputsTitle, progress, zipLink, zipKeepLink, outputsTools, outputsEmpty, queueLine, tabEmpty, outputsGrid, moreBtn, drawOutputs };

  function drawOutputs() {
    const all = page.data.outputs;
    const now = Date.now();
    for (const o of all) {
      // serverPick dicatat sekali per data baru; o.pick bisa ditimpa pilihan
      // yang belum terlihat di server.
      if (o.serverPick === undefined) o.serverPick = o.pick || 'none';
      const ov = pickOverrides.get(o.id);
      if (ov?.settledAt && ov.pick === o.serverPick) pickOverrides.delete(o.id);
      o.pick = pickOverrides.get(o.id)?.pick ?? o.serverPick;
    }
    for (const [oid, ov] of pickOverrides) {
      // Jaring pengaman bila server tetap berbeda (mis. diubah dari tab lain).
      if (ov.settledAt && now - ov.settledAt > PICK_SETTLE_MS) pickOverrides.delete(oid);
    }
    const aiOn = Boolean(page.data.ai_scoring);
    // Kartu hanya untuk output yang sedang/sudah dirender; yang masih antri
    // diringkas di queueLine. Progres judul tetap menghitung semuanya.
    const outputs = shownOutputs();
    const done = all.filter((o) => o.status === 'done').length;
    outputsTitle.textContent = all.length ? `Hasil (${done}/${all.length} selesai)` : 'Hasil';
    progress.hidden = all.length === 0 || done === all.length;
    progress.value = all.length ? done / all.length : 0;
    outputsEmpty.hidden = all.length > 0;
    outputsEmpty.textContent = 'Belum ada video. Ekspor draf yang sudah ditinjau atau render pilihan dari kombinasi klasik.';
    outputsTools.hidden = outputs.length === 0;
    drawQueueLine();

    drawZipLinks();

    // Hitungan tab dari semua output yang tampil (bukan yang masih antri),
    // bukan hanya halaman yang tampil.
    const counts = { none: 0, keep: 0, drop: 0 };
    for (const o of outputs) counts[o.pick] = (counts[o.pick] || 0) + 1;
    for (const [key, name] of PICK_TABS) {
      const b = tabBtns[key];
      b.textContent = `${name} (${counts[key]})`;
      b.classList.toggle('active', key === tab);
      b.setAttribute('aria-pressed', String(key === tab));
    }

    drawAINote();
    const good = aiOn && tab === 'none' ? goodUnpicked().length : 0;
    bulkBtn.hidden = good === 0;
    bulkBtn.textContent = `Simpan semua yang cocok (${good})`;

    const list = outputs.filter((o) => o.pick === tab);
    if (aiOn) {
      // Sama dengan urutan saran di server: label → kecocokan → skor → id.
      const rank = (o) => AI_RANK[o.ai?.state] ?? AI_RANK_NONE;
      list.sort((a, b) => rank(a) - rank(b)
        || byDesc(a.ai?.kecocokan, b.ai?.kecocokan)
        || byDesc(a.ai?.score, b.ai?.score)
        || byDesc(a.ai?.creative, b.ai?.creative)
        || a.id - b.id);
    }
    const visible = list.slice(0, limit);

    // Kartu diperbarui di tempat supaya video tidak ter-reset. Node kartu
    // hanya dipindah bila posisinya salah: memindah node yang terpasang
    // berarti melepasnya dari DOM, sehingga fokus, layar penuh, dan seleksi
    // teks di dalamnya hilang.
    // - Kartu yang sibuk (video diputar, layar penuh, atau baru dijeda atau
    //   selesai) dan kartu yang memegang fokus tidak dipindah, dan tidak
    //   dihapus oleh polling selama outputnya masih di tab ini.
    // - Urutan dibekukan selama ada kartu sibuk, kursor ada di atas grid,
    //   atau fokus keyboard ada di dalam grid, supaya kartu tidak bergeser
    //   saat label AI berdatangan. Selama beku, kartu lama yang masih di tab
    //   ini tetap tampil dan kartu baru hanya ditambahkan di akhir sampai
    //   batas halaman. Urutan diterapkan lagi saat kursor/fokus keluar
    //   (thaw) atau pada polling berikutnya.
    const held = new Set(); // id output
    let busy = false;
    for (const [oid, card] of outputCards) {
      if (card.busy()) busy = true;
      else if (!card.focused()) continue;
      held.add(oid);
    }
    const frozen = busy || pointerInGrid() || keyboardInGrid();
    const byId = new Map(outputs.map((o) => [o.id, o]));
    const shown = new Set(visible.map((o) => o.id));
    for (const [oid, card] of outputCards) {
      if (shown.has(oid)) continue;
      const o = byId.get(oid);
      if (o && o.pick === tab && (frozen || held.has(oid))) {
        card.update(o, waitingTranscript(o));
        continue;
      }
      // Dibuang dari DOM dan dari peta supaya <video>-nya tidak terus memuat.
      card.dispose();
      card.el.remove();
      outputCards.delete(oid);
    }
    let room = limit - outputsGrid.children.length;
    const order = [];
    for (const o of visible) {
      let card = outputCards.get(o.id);
      if (!card) {
        if (frozen && room-- <= 0) continue; // ditambahkan setelah urutan dibuka lagi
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

    tabEmpty.hidden = !(outputs.length > 0 && list.length === 0);
    const rest = list.length - limit;
    moreBtn.hidden = rest <= 0;
    moreBtn.textContent = rest > PAGE_SIZE ? `Tampilkan ${PAGE_SIZE} lagi (sisa ${rest})` : `Tampilkan ${rest} lagi`;
  }

  function shownOutputs() {
    return page.data.outputs.filter((o) => SHOWN_OUTPUT.has(o.status) || isRerender(o));
  }

  // drawQueueLine meringkas output yang masih antri dalam satu baris.
  // queued_count/queued_next dari server; dihitung sendiri bila tidak ada.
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

  // arrange menyusun anak outputsGrid mengikuti order dengan memindah node
  // hanya bila posisinya salah (pola yang sama dengan makeBucket). Node di
  // pinned tidak pernah dilepas dari DOM dan tetap di indeksnya sekarang;
  // kartu lain disusun di sekitarnya. Setiap anak grid ada di order atau
  // di pinned (kartu lain sudah dihapus oleh drawOutputs).
  function arrange(order, pinned) {
    const target = order.filter((el) => !pinned.has(el));
    [...outputsGrid.children].forEach((el, i) => {
      if (pinned.has(el)) target.splice(i, 0, el);
    });
    const kids = outputsGrid.children; // live
    target.forEach((el, i) => {
      if (pinned.has(el)) {
        // Urutan relatif node tersemat tidak pernah berubah, jadi node di
        // depannya pasti tidak tersemat: geser ke belakang, nanti ditata.
        while (kids[i] !== el) outputsGrid.append(kids[i]);
      } else if (kids[i] !== el) {
        outputsGrid.insertBefore(el, kids[i] ?? null);
      }
    });
  }

  // pointerInGrid: kursor mouse/pen ada di atas grid. :hover menjaga bila
  // pointerleave sempat terlewat.
  function pointerInGrid() {
    return hoverGrid && outputsGrid.matches(':hover');
  }

  // keyboardInGrid: fokus keyboard ada di dalam grid. Kartu yang memegang
  // fokus karena klik mouse tetap tidak dipindah (lihat drawOutputs).
  function keyboardInGrid() {
    return keyboardIn(outputsGrid);
  }

  // thaw menerapkan lagi urutan kartu setelah kursor/fokus keluar grid.
  function thaw() {
    if (page.data && !page.stopped) drawOutputs();
  }

  // drawZipLinks memperbarui kedua tautan ZIP. "Unduh pilihan" nonaktif
  // selama ada pilihan yang belum tersimpan di server (request /picks masih
  // berjalan), supaya ZIP tidak dibuat dari pilihan lama atau dibalas 409.
  function drawZipLinks() {
    const outputs = page.data.outputs;
    const done = outputs.filter((o) => o.status === 'done').length;
    setZipLink(zipLink, done > 0 ? `/api/projects/${page.id}/download.zip` : null,
      done > 0 ? `Unduh semua (ZIP, ${done} video)` : 'Unduh semua (ZIP)');
    const kept = outputs.filter((o) => o.status === 'done' && o.pick === 'keep').length;
    const saving = [...pickOverrides.values()].some((ov) => !ov.settledAt);
    setZipLink(zipKeepLink, kept > 0 && !saving ? `/api/projects/${page.id}/download.zip?pick=keep` : null,
      kept > 0 ? `Unduh pilihan (ZIP, ${kept} video)` : 'Unduh pilihan (ZIP)');
  }

  function setZipLink(a, href, text) {
    if (href) {
      a.href = href;
      a.className = 'button';
      a.removeAttribute('aria-disabled');
    } else {
      a.removeAttribute('href');
      a.className = 'button disabled';
      a.setAttribute('aria-disabled', 'true');
    }
    a.textContent = text;
  }

  // drawAINote menampilkan alasan penilaian AI dijeda, atau ringkasan label
  // semua video. Tidak tampil bila AI mati.
  function drawAINote() {
    let text = '';
    if (page.data.ai_scoring && page.data.ai_paused) {
      text = page.data.ai_paused;
    } else if (page.data.ai_scoring) {
      const n = {};
      for (const o of shownOutputs()) {
        if (o.ai) n[o.ai.state] = (n[o.ai.state] || 0) + 1;
      }
      const parts = AI_SUMMARY.filter(([st]) => n[st] > 0).map(([st, word]) => `${n[st]} ${word}`);
      if (parts.length) text = `AI: ${parts.join(' · ')}`;
    }
    aiNote.className = page.data.ai_paused ? 'small ai-note warn' : 'muted small ai-note';
    aiNote.textContent = text;
    aiNote.hidden = !text;
  }

  function waitingTranscript(o) {
    return o.subtitles && o.status === 'queued'
      && [o.hook_clip_id, o.body_clip_id, o.cta_clip_id].some((cid) =>
        TRANSCRIPT_PENDING.includes(page.data.clips.find((c) => c.id === cid)?.transcript_status));
  }

  // goodUnpicked mengembalikan semua video belum dipilih yang dinilai Cocok,
  // dari semua output yang punya kartu (bukan yang masih antri), bukan hanya
  // halaman yang tampil.
  function goodUnpicked() {
    return shownOutputs().filter((o) => o.pick === 'none' && o.ai?.state === 'good');
  }

  async function keepAllGood() {
    const ids = goodUnpicked().map((o) => o.id);
    if (!ids.length) return;
    // Tanpa confirm(): setiap video bisa dikembalikan lewat tombol Batal.
    if (await setPick(ids, 'keep')) toast(`${ids.length} video dipindah ke Disimpan.`);
  }

  // setPick mengubah pilihan secara optimistis: kartu langsung pindah tab,
  // lalu server diberi tahu. Bila gagal, data dimuat ulang dari server.
  async function setPick(ids, pick) {
    lastPickAt = Date.now();
    const seq = ++pickSeq;
    for (const oid of ids) pickOverrides.set(oid, { pick, seq });
    drawOutputs();
    const req = pickChain.then(async () => {
      for (let i = 0; i < ids.length; i += MAX_PICK_IDS) {
        await api('POST', `/api/projects/${page.id}/picks`, { output_ids: ids.slice(i, i + MAX_PICK_IDS), pick });
      }
    });
    pickChain = req.catch(() => {});
    let ok = true;
    try {
      await req;
    } catch (e) {
      ok = false;
      toast(e.message, 'error');
    }
    for (const oid of ids) {
      const ov = pickOverrides.get(oid);
      if (ov?.seq !== seq) continue; // sudah ditimpa klik yang lebih baru
      if (ok) ov.settledAt = Date.now();
      else pickOverrides.delete(oid);
    }
    if (!ok && !page.stopped) {
      drawOutputs(); // kembalikan ke nilai server yang terakhir diketahui
      page.refresh();
    } else if (!page.stopped) {
      drawZipLinks(); // "Unduh pilihan" aktif lagi bila semua sudah tersimpan
    }
    return ok;
  }

  function makeOutputCard() {
    const label = h('strong', {});
    const subTag = h('span', { class: 'tag', title: 'Dengan subtitle', hidden: true }, 'SUB');
    const staleTag = h('span', {
      class: 'tag-stale', hidden: true,
      title: 'Kombinasi ini tidak berlaku lagi karena klipnya berubah. Render berikutnya menghapusnya, kecuali yang ditandai Simpan.',
    }, 'Kombinasi lama');
    const rerenderTag = h('span', {
      class: 'vis-flag info', hidden: true,
      // render_rev naik bukan hanya karena klip diedit: juga saat output gagal
      // dirender ulang, subtitle diubah, atau transkrip berubah.
      title: 'Video ini diantrikan untuk dirender ulang (klip, transkrip, atau subtitle berubah, atau render sebelumnya gagal). Pilihan Simpan/Buang tetap berlaku.',
    }, 'Dirender ulang');
    const status = h('span', {});
    const info = h('span', { class: 'muted small' });
    const media = h('div', { class: 'media' });
    const aiLine = h('div', { class: 'ai-line' });
    const aiReasons = h('ul', { class: 'ai-reasons small' });
    const aiBox = h('div', { class: 'ai-box', hidden: true }, aiLine, aiReasons);
    const pickBox = h('div', { class: 'pick-actions' });
    const actions = h('div', { class: 'actions' });
    const errorText = h('p', { class: 'error small', hidden: true });
    const el = h('div', { class: 'card output-card' },
      h('div', { class: 'output-head' }, h('span', {}, label, ' ', subTag, ' ', staleTag, ' ', rerenderTag), status), media, info, aiBox, errorText,
      h('div', { class: 'output-foot' }, pickBox, actions));
    let version = null;
    let aiKey = null;
    let pickShown = null;
    let outputId = null;
    let stoppedAt = 0; // waktu video terakhir dijeda atau selesai

    const video = () => media.querySelector('video');
    const markStopped = () => { stoppedAt = Date.now(); };

    // drawAI menampilkan label AI, kecocokan, dan alasannya. Dibangun ulang
    // hanya bila isinya berubah. Output kombinasi lama tidak dinilai (ai
    // null dari server), tetapi tetap diberi keterangan bila AI aktif.
    function drawAI(o) {
      const stale = Boolean(o.stale);
      const ai = page.data.ai_scoring && !stale ? o.ai : null;
      const ranking = Boolean(page.data.ai_ranking);
      const lines = [];
      if (ai) {
        const pairs = (ai.pairs || []).map((key) => page.data.ai_pairs?.[key]).filter(Boolean);
        if (AI_NO_SCORE.includes(ai.state)) {
          const note = pairs.find((p) => p.state === ai.state)?.note;
          if (note) lines.push(note);
        }
        for (const p of pairs) {
          for (const reason of p.reasons || []) lines.push(`${p.label}: ${reason}`);
        }
      }
      const staleNote = stale && Boolean(page.data.ai_scoring);
      const key = JSON.stringify([ai?.state, ai?.score, ai?.creative, ai?.visual_only, lines, ai?.kecocokan, ai?.cek_dulu, stale, ranking, staleNote]);
      if (key === aiKey) return;
      aiKey = key;
      aiBox.hidden = !ai && !staleNote;
      if (staleNote) {
        aiLine.replaceChildren(h('span', { class: 'muted small' }, 'Tidak dinilai (kombinasi lama)'));
        aiReasons.replaceChildren();
        aiReasons.hidden = true;
        return;
      }
      if (!ai) {
        aiLine.replaceChildren();
        aiReasons.replaceChildren();
        return;
      }

      // replaceChildren mengubah null menjadi teks "null"; buang dulu.
      aiLine.replaceChildren(...[
        aiBadge(ai),
        ai.creative != null ? h('span', { class: 'muted small' }, `Kreatif ${ai.creative}/100`) : null,
        ranking ? h('span', { class: 'muted small', title: FIT_TITLE }, fmtFit(ai.kecocokan)) : null,
        ai.cek_dulu ? checkTag() : null,
      ].filter(Boolean));

      const items = lines.slice(0, 3).map((line) => h('li', {}, line));
      if (lines.length > 3) items.push(h('li', { class: 'muted' }, `+${lines.length - 3} lainnya`));
      aiReasons.replaceChildren(...items);
      aiReasons.hidden = lines.length === 0;
      if (lines.length > 3) aiReasons.title = lines.join('\n');
      else aiReasons.removeAttribute('title');
    }

    // drawPick menampilkan tombol pilihan. Dibangun ulang hanya bila
    // pilihannya berubah, supaya klik tidak hilang karena polling.
    function drawPick(pick) {
      if (pick === pickShown) return;
      pickShown = pick;
      const btn = (to, text, cls, title) => h('button', {
        class: `button small ${cls}`, title,
        onclick: (e) => {
          // Kartu ini langsung pindah tab dan kartu berikutnya naik ke
          // posisinya, jadi klik kedua dari klik ganda (atau klik beruntun)
          // akan memilih kartu itu tanpa disadari. Abaikan.
          if (e.detail > 1 || Date.now() - lastPickAt < PICK_GAP_MS) return;
          setPick([outputId], to);
        },
      }, text);
      const keep = () => btn('keep', 'Simpan', 'pick-keep', 'Pindahkan ke tab Disimpan');
      const drop = () => btn('drop', 'Buang', 'pick-drop', 'Pindahkan ke tab Dibuang');
      const undo = () => btn('none', 'Batal', 'pick-undo', 'Kembalikan ke Belum dipilih');
      if (pick === 'keep') pickBox.replaceChildren(drop(), undo());
      else if (pick === 'drop') pickBox.replaceChildren(keep(), undo());
      else pickBox.replaceChildren(keep(), drop());
    }

    return {
      el,
      // busy: video sedang diputar, sedang layar penuh, atau baru dijeda
      // atau selesai (kurang dari HOLD_MS), mis. pengguna sedang memutuskan
      // Simpan atau Buang.
      busy() {
        const fs = document.fullscreenElement || document.webkitFullscreenElement;
        if (fs && el.contains(fs)) return true;
        const v = video();
        if (!v) return false;
        return (!v.paused && !v.ended) || Boolean(v.webkitDisplayingFullscreen)
          || Date.now() - stoppedAt < HOLD_MS;
      },
      // focused: fokus (tombol, tautan, atau kontrol video) ada di kartu ini.
      focused() {
        return el.contains(document.activeElement);
      },
      // dispose menghentikan unduhan video sebelum kartu dibuang.
      dispose() {
        const v = video();
        if (!v) return;
        v.pause();
        v.removeAttribute('src');
        v.load();
      },
      update(o, waitingTranscript) {
        outputId = o.id;
        label.textContent = o.label;
        subTag.hidden = !o.subtitles;
        staleTag.hidden = !o.stale;
        const rerender = isRerender(o);
        rerenderTag.hidden = !rerender;
        status.replaceChildren(badge(o.status, OUTPUT_STATUS));
        // Kartu render ulang belum punya video baru: tanpa pemutar, hanya teks.
        if (waitingTranscript) info.textContent = 'Menunggu transkrip…';
        else if (rerender && o.status === 'queued') info.textContent = 'Menunggu giliran render ulang…';
        else if (rerender) info.textContent = 'Sedang dirender ulang…';
        else info.textContent = [fmtDuration(o.duration_sec), fmtSize(o.size_bytes)].filter(Boolean).join(' · ');
        errorText.hidden = o.status !== 'failed';
        errorText.textContent = o.error || '';
        // AI dan pilihan diperbarui sebelum cek versi: mengubah pilihan
        // tidak mengubah updated_at, jadi video tidak dimuat ulang.
        drawAI(o);
        drawPick(o.pick);

        const v = o.status === 'done' ? o.updated_at : null;
        if (v === version) return;
        version = v;
        if (v) {
          const src = `/api/outputs/${o.id}/file?v=${encodeURIComponent(v)}`;
          // #t=0.1 membuat browser menampilkan frame pertama sebagai sampul.
          media.replaceChildren(h('video', {
            src: `${src}#t=0.1`, controls: true, preload: 'metadata', playsinline: true,
            onpause: markStopped, onended: markStopped,
          }));
          actions.replaceChildren(h('a', { class: 'button small', href: `/api/outputs/${o.id}/file?download=1`, download: o.filename }, 'Unduh'));
        } else {
          media.replaceChildren(h('div', { class: 'placeholder' }, o.status === 'failed' ? '✕' : '…'));
          actions.replaceChildren();
        }
      },
    };
  }
}
