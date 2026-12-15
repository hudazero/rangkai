import { aiBadge, checkTag } from '../../components/badges.js';
import { AI_STATE, FIT_TITLE, HOLD_MS, NILAI, NILAI_CLASS, TOP_N } from '../../constants.js';
import { api } from '../../lib/api.js';
import { h, keyboardIn, toast } from '../../lib/dom.js';
import { fmtFit } from '../../lib/format.js';
import { hashStr } from '../../lib/util.js';

// Status output untuk baris Top kombinasi.
const TOP_OUTPUT = { done: 'Sudah dirender', queued: 'Dalam antrian', rendering: 'Sedang dirender', failed: 'Gagal' };

export function makeCombos(page) {
  const selected = new Map();
  let topHoldUntil = 0; // urutan Top ditahan sampai waktu ini (setelah klik/ketuk)
  let hoverTop = false; // kursor mouse/pen ada di atas daftar Top
  const openSlots = new Set(); // "asal-kandidat" yang <details>-nya terbuka
  const slotRows = new Map(); // id klip asal → { el, update }
  const topRows = new Map(); // combo key → { el, update }
  let arranging = false; // request "Susun kombinasi" sedang berjalan
  let comboKeys = new Set(); // combo key pada draw terakhir (deteksi set kombinasi berganti)

  const suggestNote = h('p', { class: 'muted small suggest-note', hidden: true });
  const slotList = h('div', { class: 'slot-list' });
  const slotBox = h('div', { class: 'suggest-part', hidden: true },
    h('h3', {}, 'Urutan lanjutan'),
    h('p', { class: 'muted small' }, 'Klip berikutnya diurutkan dari yang paling nyambung menurut AI. Klik untuk melihat alasannya.'),
    slotList);
  // Urutan baris Top ditahan selama kursor atau fokus keyboard ada di
  // daftar, dan sebentar setelah klik/ketuk (lihat drawTop).
  const topList = h('div', {
    class: 'top-list', role: 'group', 'aria-label': 'Top kombinasi',
    onpointerenter: (e) => { hoverTop = e.pointerType !== 'touch'; },
    onpointerleave: () => {
      if (!hoverTop) return;
      hoverTop = false;
      setTimeout(thawTop);
    },
    onpointerdown: () => { topHoldUntil = Date.now() + HOLD_MS; },
    onfocusout: (e) => {
      if (!topList.contains(e.relatedTarget)) setTimeout(thawTop);
    },
  });
  const topHint = h('p', { class: 'muted small' });
  const topMoreBtn = h('button', {
    class: 'more', hidden: true,
    onclick: () => {
      page.topLimit += TOP_N;
      drawTop();
    },
  }, `Tampilkan ${TOP_N} lagi`);
  const topCount = h('p', { class: 'muted small', hidden: true });
  const allBtn = h('button', { type: 'button', class: 'link', onclick: toggleAll });
  // Sebelum disusun: hanya jumlah kombinasi dan tombol "Susun kombinasi".
  // AI belum menilai apa pun untuk proyek yang belum disusun.
  const arrangeInfo = h('p', {});
  const arrangeHint = h('p', { class: 'muted small' });
  const arrangeBtn = h('button', { class: 'primary', onclick: arrangeCombos }, 'Susun kombinasi');
  const arrangeBox = h('div', { class: 'arrange', hidden: true }, h('div', {}, arrangeInfo, arrangeHint), arrangeBtn);
  const arrangedBox = h('div', { class: 'suggest-body', hidden: true },
    slotBox,
    h('div', { class: 'suggest-part' }, h('h3', {}, 'Pratinjau dan pilih kombinasi'), topHint, topList, topMoreBtn),
    h('div', { class: 'suggest-foot' }, topCount, allBtn, page.renderSelBtn));
  const suggestPanel = h('section', { class: 'card suggest', hidden: true },
    h('h2', {}, 'Kombinasi klasik'),
    page.player.el,
    suggestNote,
    arrangeBox,
    arrangedBox);

  return { selected, selectedInOrder, drawTop, setSelected, suggestPanel, playSig, drawSuggest };

  // drawSuggest menampilkan panel Kombinasi bila sudah ada kombinasi yang
  // bisa dibuat (minimal dua segmen berisi klip), walaupun belum ada output.
  // Sebelum disusun, panel hanya berisi jumlah kombinasi dan tombol Susun.
  function drawSuggest() {
    if (!page.data) return;
    const combos = page.data.ai_combos || [];
    const keys = new Set(combos.map((c) => c.key));
    if (comboKeys.size > 0 && keys.size > 0 && ![...comboKeys].some((k) => keys.has(k))) {
      page.topLimit = TOP_N;
    }
    if (keys.size > 0) comboKeys = keys; // set kosong tidak menghapus pembanding
    const before = selected.size;
    for (const key of selected.keys()) {
      if (!keys.has(key)) selected.delete(key);
    }
    for (const c of combos) {
      if (selected.has(c.key) && selected.get(c.key) !== segSig(c)) selected.delete(c.key);
    }
    if (selected.size < before) toast('Sebagian pilihan berubah atau tidak tersedia. Periksa kembali sebelum render.', 'warn');
    suggestPanel.hidden = !(page.data.combo_total > 0);
    if (suggestPanel.hidden) {
      page.player.close();
    } else {
      const arranged = page.isArranged();
      arrangeBox.hidden = arranged;
      arrangedBox.hidden = !arranged;
      if (arranged) {
        drawSlots();
        drawTop();
      } else {
        drawArrange();
        page.player.close();
      }
      drawSuggestNote();
      page.player.sync();
    }
  }

  function segSig(c) {
    return hashStr(JSON.stringify([c.key, (c.segments || []).map((s) => [s.clip_id, s.duration, s.media_revision])]));
  }

  function playSig(c) {
    const gains = (c.segments || []).map((s) => page.data.clips.find((x) => x.id === s.clip_id)?.edit_gain_db || 0);
    return hashStr(segSig(c) + gains.join());
  }

  function shownCombos() {
    return (page.data?.ai_combos || []).filter((c) => topRows.has(c.key) && c.segments?.length);
  }

  function setSelected(combos, on) {
    if (page.rendering) return;
    topHoldUntil = Date.now() + HOLD_MS;
    for (const c of combos) {
      if (on && c.segments?.length) selected.set(c.key, segSig(c));
      else selected.delete(c.key);
    }
    drawTop();
    page.drawRenderBar();
    page.player.sync();
  }

  function toggleAll() {
    const shown = shownCombos();
    setSelected(shown, shown.some((c) => !selected.has(c.key)));
  }

  function drawArrange() {
    arrangeInfo.textContent = `${page.data.combo_total} kombinasi bisa dibuat dari klip ini.`;
    arrangeHint.textContent = page.data.ai_scoring
      ? 'AI menerima sampel gambar dan transkrip yang tersedia. Klip tanpa transkrip bisa dinilai dari gambar jika model mendukung. Buka pratinjau untuk mengecek analisis sebelum memilih render.'
      : 'Setelah disusun, kombinasi bisa diputar dulu, lalu render yang kamu pilih.';
    const waiting = Object.keys(page.uploading).length > 0
      || page.data.clips.some((c) => c.status !== 'ready' && c.status !== 'failed');
    arrangeBtn.disabled = waiting || arranging;
    arrangeBtn.title = waiting ? 'Tunggu semua klip selesai diproses' : '';
  }

  async function arrangeCombos() {
    arranging = true;
    arrangeBtn.disabled = true;
    try {
      const res = await api('POST', `/api/projects/${page.id}/arrange`);
      if (page.stopped) return;
      if (res?.ai) toast('AI mulai menyusun kombinasi. Saran muncul bertahap.');
    } catch (e) {
      toast(e.message, 'error');
    }
    arranging = false;
    if (!page.stopped) page.refresh();
  }

  // selectedInOrder: combo key yang dicentang, dalam urutan saran.
  function selectedInOrder() {
    return (page.data?.ai_combos || []).filter((c) => selected.has(c.key)).map((c) => c.key);
  }

  function drawSuggestNote() {
    const parts = [];
    let warn = false;
    if (!page.isArranged()) {
      suggestNote.hidden = true; // keterangan ada di arrangeHint
      return;
    }
    if (!page.data.ai_scoring) parts.push('Penilaian AI mati; urutan sesuai daftar klip.');
    else {
      if (page.data.ai_paused) {
        parts.push(page.data.ai_paused);
        warn = true;
      }
      const p = page.data.ai_progress;
      if (p?.visual_clips) parts.push(`Deskripsi visual AI tersedia untuk ${p.visual_clips} klip.`);
      else if (p?.total && p.done === p.total) parts.push('Tidak ada deskripsi visual AI untuk sambungan ini.');
      if (p && p.done < p.total) parts.push(`AI menyusun kombinasi… ${p.done} dari ${p.total} sambungan dinilai.`);
    }
    suggestNote.className = warn ? 'small suggest-note warn' : 'muted small suggest-note';
    suggestNote.textContent = parts.join(' ');
    suggestNote.hidden = parts.length === 0;
  }

  // drawSlots menampilkan urutan lanjutan setiap klip asal (hook dulu, lalu
  // body; urutan dari server). Baris dan item diperbarui di tempat, dikunci
  // id klip, supaya <details> yang terbuka tidak tertutup oleh polling.
  function drawSlots() {
    const slots = page.data.ai_ranking ? page.data.ai_slots || [] : [];
    slotBox.hidden = slots.length === 0;
    const seen = new Set();
    slots.forEach((s, i) => {
      seen.add(s.clip_id);
      let row = slotRows.get(s.clip_id);
      if (!row) {
        row = makeSlotRow(s.clip_id);
        slotRows.set(s.clip_id, row);
      }
      row.update(s);
      if (slotList.children[i] !== row.el) slotList.insertBefore(row.el, slotList.children[i] ?? null);
    });
    for (const [cid, row] of slotRows) {
      if (!seen.has(cid)) {
        row.el.remove();
        slotRows.delete(cid);
      }
    }
  }

  function makeSlotRow(from) {
    const head = h('span', { class: 'slot-from' });
    const list = h('div', { class: 'slot-items' });
    const note = h('span', { class: 'muted small slot-note' });
    const el = h('div', { class: 'slot-row' }, head, list, note);
    const items = new Map(); // id klip kandidat → { el, update }
    return {
      el,
      update(s) {
        head.textContent = `${s.label} →`;
        const shown = s.state === 'ranked' ? s.items || [] : [];
        if (s.state === 'pending') note.textContent = 'Menunggu AI…';
        else if (s.state === 'ranked') note.textContent = shown.length ? '' : 'Belum ada klip lanjutan.';
        else note.textContent = s.note || AI_STATE[s.state] || s.state;
        note.hidden = !note.textContent;
        const seen = new Set();
        shown.forEach((it, i) => {
          seen.add(it.clip_id);
          let item = items.get(it.clip_id);
          if (!item) {
            item = makeSlotItem(`${from}-${it.clip_id}`);
            items.set(it.clip_id, item);
          }
          item.update(it);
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

  // makeSlotItem membuat satu kandidat dalam urutan lanjutan. Alasan dan
  // kutipan berasal dari AI (kutipan transkrip), jadi hanya lewat textContent.
  function makeSlotItem(openKey) {
    const name = h('span', {});
    const check = checkTag();
    const weak = h('span', { class: 'muted small' }, 'bukti tidak ditemukan');
    const reason = h('p', {});
    const quote = h('p', { class: 'muted' });
    const el = h('details', {
      class: 'slot-item',
      open: openSlots.has(openKey),
      ontoggle: (e) => (e.target.open ? openSlots.add(openKey) : openSlots.delete(openKey)),
    },
    h('summary', {}, name, check, weak),
    h('div', { class: 'slot-detail small' }, reason, quote));
    let sig = null;
    return {
      el,
      update(it) {
        const key = JSON.stringify(it);
        if (key === sig) return;
        sig = key;
        name.className = NILAI_CLASS[it.nilai] || 'nilai-cukup';
        name.textContent = `${it.label} · ${NILAI[it.nilai] || it.nilai}`;
        check.hidden = !it.konflik;
        weak.hidden = !it.diturunkan;
        // Alasan tak_dinilai ditulis sistem (mis. klip tanpa suara), bukan AI.
        if (!it.alasan) {
          reason.className = 'muted';
          reason.textContent = 'Tanpa alasan.';
        } else {
          reason.className = '';
          reason.textContent = it.nilai === 'tak_dinilai' ? it.alasan : `Menurut AI: ${it.alasan}`;
        }
        quote.hidden = !it.kutipan_a && !it.kutipan_b;
        const evidence = (text, visual) => text ? (visual ? `Visual: ${text}` : `“${text}”`) : '…';
        quote.textContent = `${evidence(it.kutipan_a, it.visual_a)} → ${evidence(it.kutipan_b, it.visual_b)}`;
      },
    };
  }

  // drawTop menampilkan baris Top kombinasi (urutan saran dari server).
  // Baris diperbarui di tempat, dikunci combo key. Selama urutan ditahan,
  // baris yang sudah tampil tidak dipindah dan baris baru ditambahkan di
  // akhir; urutan diterapkan lagi saat kursor/fokus keluar (thawTop) atau
  // pada polling berikutnya.
  function drawTop() {
    const combos = page.data.ai_combos || [];
    const byKey = new Map(combos.map((c) => [c.key, c]));
    const visible = combos.filter((c, i) => i < page.topLimit || selected.has(c.key) || page.player.key() === c.key);
    const frozen = topFrozen();
    const shown = new Set(visible.map((c) => c.key));
    for (const [key, row] of topRows) {
      if (shown.has(key)) continue;
      const c = byKey.get(key);
      if (c && frozen) {
        row.update(c);
        row.el.classList.toggle('is-playing', key === page.player.key());
        continue;
      }
      row.el.remove();
      topRows.delete(key);
    }
    const order = [];
    for (const c of visible) {
      let row = topRows.get(c.key);
      if (!row) {
        row = makeTopRow(c.key);
        topRows.set(c.key, row);
      }
      row.update(c);
      row.el.classList.toggle('is-playing', c.key === page.player.key());
      order.push(row.el);
    }
    if (frozen) {
      for (const el of order) {
        if (el.parentNode !== topList) topList.append(el);
      }
    } else {
      order.forEach((el, i) => {
        if (topList.children[i] !== el) topList.insertBefore(el, topList.children[i] ?? null);
      });
    }
    topHint.textContent = 'Putar pratinjau untuk memeriksa sambungan. Centang video yang kamu suka, lalu tekan Render pilihan.';
    const rest = combos.length - visible.length;
    topMoreBtn.hidden = rest <= 0;
    topCount.hidden = topRows.size >= page.data.combo_total;
    topCount.textContent = `${topRows.size} dari ${page.data.combo_total} kombinasi ditampilkan.`;
    const ready = shownCombos();
    allBtn.disabled = !ready.length || page.rendering;
    allBtn.textContent = ready.length && ready.every((c) => selected.has(c.key))
      ? 'Batalkan pilihan' : `Pilih yang tampil (${ready.length})`;
  }

  // topFrozen: urutan Top ditahan selama kursor mouse/pen ada di atasnya,
  // fokus keyboard ada di dalamnya, atau sebentar setelah klik/ketuk.
  function topFrozen() {
    return (hoverTop && topList.matches(':hover')) || keyboardIn(topList) || Date.now() < topHoldUntil;
  }

  function thawTop() {
    if (page.data && !page.stopped && !suggestPanel.hidden) drawTop();
  }

  function makeTopRow(key) {
    let current;
    const box = h('input', {
      type: 'checkbox',
      onchange: () => setSelected([current], box.checked),
    });
    const label = h('strong', {});
    const badgeBox = h('span', {});
    const fit = h('span', { class: 'muted small', title: FIT_TITLE });
    const check = checkTag();
    const out = h('span', { class: 'small top-out' });
    // Tombol di dalam <label> tidak ikut mengubah checkbox saat diklik.
    const playBtn = h('button', {
      type: 'button', class: 'button small top-play',
      onclick: (e) => {
        e.preventDefault();
        topHoldUntil = Date.now() + HOLD_MS;
        page.player.open(key);
      },
    }, 'Pratinjau');
    const draftBtn = h('button', {
      type: 'button', class: 'button small',
      onclick: (e) => {
        e.preventDefault();
        page.drafts.fromCombo(current);
      },
    }, 'Buat draf');
    const el = h('label', { class: 'top-row' }, box, label, badgeBox, fit, check, out, draftBtn, playBtn);
    let sig = null;
    return {
      el,
      update(c) {
        current = c;
        box.checked = selected.has(key);
        box.disabled = page.rendering || !c.segments?.length;
        const ai = page.data.ai_scoring ? c.ai : null;
        const ranking = Boolean(page.data.ai_ranking);
        const ready = Array.isArray(c.segments) && c.segments.length > 0;
        const next = JSON.stringify([c.label, ai, c.output_status, ranking, ready]);
        if (next === sig) return;
        sig = next;
        label.textContent = c.label;
        box.setAttribute('aria-label', `Pilih ${c.label}`);
        draftBtn.disabled = playBtn.disabled = !ready;
        playBtn.title = ready ? `Putar pratinjau ${c.label} tanpa render` : 'Klip belum selesai diproses.';
        badgeBox.replaceChildren(aiBadge(ai));
        fit.hidden = !ai || (!ranking && ai.creative == null);
        fit.textContent = [ranking && fmtFit(ai?.kecocokan), ai?.creative != null && `Kreatif ${ai.creative}/100`].filter(Boolean).join(' · ');
        fit.title = [ranking && FIT_TITLE, ai?.creative != null && 'Nilai kreatif merangkum daya tarik, komposisi, potensi retensi dan kekuatan pembuka untuk klip Hook.'].filter(Boolean).join(' ');
        check.hidden = !ai?.cek_dulu;
        out.className = c.output_status === 'failed' ? 'small top-out error' : 'muted small top-out';
        out.textContent = TOP_OUTPUT[c.output_status] || '';
      },
    };
  }
}
