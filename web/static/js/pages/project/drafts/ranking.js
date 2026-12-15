const goalNames = { balanced: 'Balanced', viral: 'Viral', sales: 'Sales', ugc: 'UGC',
  storytelling: 'Storytelling', showcase: 'Product Showcase' };
const roleNames = { hook: 'Hook', body: 'Body', cta: 'CTA' };
const arcBody = { menepati: 'ditepati', sebagian: 'ditepati sebagian', meleset: 'belum dijawab' };
const arcCTA = { nyambung: 'terhubung', lemah: 'kurang terhubung', lepas: 'tidak terhubung' };
const seconds = new Intl.NumberFormat('id-ID', { maximumFractionDigits: 2 });

export function draftRanking({ h, api, toast, refresh, endpoint, button, row, openDraft }) {
  const aspectNames = { hook: 'Hook', cerita: 'Cerita', visual: 'Visual', retensi: 'Retensi',
    pesan: 'Pesan', sinkron: 'Audio dan gambar', cta: 'CTA', potongan: 'Potongan' };
  const choices = h('div', { class: 'tl-rank-picks' });
  const status = h('span', { class: 'muted small', role: 'status' });
  const results = h('div', { class: 'tl-rank-results' });
  const checkVisual = h('input', { type: 'checkbox', checked: true, onchange: () => reset() });
  const goal = h('select', { 'aria-label': 'Tujuan konten', onchange: () => { if (result) show(); } },
    Object.entries(goalNames).map(([value, text]) => h('option', { value }, text)));
  const chosen = new Map();
  const render = button('Render pilihan', renderChosen, { class: 'primary' });
  const subtitles = h('input', { type: 'checkbox' });
  const subLabel = h('label', { class: 'check' }, subtitles, 'Sertakan subtitle');
  const exports = h('div', { class: 'tl-row', hidden: true }, render, subLabel);
  const submit = button('Nilai pilihan', rank);
  const cancel = button('Batalkan', () => stop('Penilaian dibatalkan.'), { hidden: true });
  const note = h('div', { class: 'muted small' });
  const el = h('details', { class: 'tl-ranking', hidden: true },
    h('summary', {}, 'Ranking draf AI'), note, choices,
    h('label', { class: 'check' }, checkVisual, 'Cek gambar sambungan pada 5 draf teratas yang memiliki sambungan'),
    h('div', { class: 'small muted' }, 'Jika dicentang, AI menerima hingga 12 pasangan gambar dalam 3 lembar. Penilaian gambar bisa menambah biaya.'),
    row(h('label', {}, 'Tujuan konten', goal), submit, cancel, status), results, exports);
  let data, pending, lookup, timer, running = false, restored = false, basis, menu, sources, result, rendering, disposed;
  const picked = new Map();
  const selection = () => data.drafts.filter((d) => picked.get(d.draft_id) === d.revision);
  function controls() {
    const count = picked.size, busy = !!pending || running;
    submit.textContent = busy ? 'Menilai…' : 'Nilai pilihan (' + count + ')';
    submit.disabled = busy || !count || count > data.draft_rank_limit || !!basis;
    cancel.hidden = !busy;
    choices.inert = busy;
    checkVisual.disabled = goal.disabled = busy;
    render.textContent = rendering ? 'Mengantrekan…' : 'Render pilihan (' + chosen.size + ')';
    render.disabled = rendering || !chosen.size;
    results.inert = !!rendering;
    subLabel.hidden = !data.stt_enabled;
    exports.hidden = !result;
  }
  function reset(message = '') {
    basis = null;
    sources = result = null;
    chosen.clear();
    results.replaceChildren();
    status.textContent = message;
    controls();
  }
  function drawChoices() {
    const previous = new Map(picked);
    picked.clear();
    choices.replaceChildren(...data.drafts.map((d) => {
      const checkbox = h('input', { type: 'checkbox', onchange() {
        if (checkbox.checked && picked.size >= data.draft_rank_limit) {
          checkbox.checked = false;
          status.textContent = 'Maksimal ' + data.draft_rank_limit + ' draf per penilaian.';
          return;
        }
        if (checkbox.checked) picked.set(d.draft_id, d.revision);
        else picked.delete(d.draft_id);
        reset();
      } });
      if (previous.get(d.draft_id) === d.revision) {
        checkbox.checked = true;
        picked.set(d.draft_id, d.revision);
      }
      return h('label', { class: 'check' }, checkbox, d.name + ' · D' + d.draft_id + '-v' + d.revision);
    }));
    note.textContent = 'Pilih hingga ' + data.draft_rank_limit + ' revisi tersimpan. AI menilai transkrip, teks, dan metadata yang tersedia tanpa render. Hasil tersimpan dan dipakai lagi selama draf dan bahannya tidak berubah.';
    controls();
  }
  function show() {
    const drafts = new Map(data.drafts.map((d) => [d.draft_id, d]));
    const labels = new Map(data.clips.map((c) => [c.id, c.label]));
    const weights = result.goals[goal.value];
    const scoreOf = (r) => r.scores[goal.value];
    const ranks = [...result.ranks].sort((a, b) => !!a.conflicts - !!b.conflicts || !!a.provisional - !!b.provisional ||
      scoreOf(b) - scoreOf(a) || b.evidence - a.evidence || a.draft_id - b.draft_id);
    const order = new Map(ranks.map((r, i) => [r.draft_id, i]));
    results.replaceChildren(...ranks.map((r, i) => {
      const d = drafts.get(r.draft_id);
      const heading = (i + 1) + '. ' + scoreOf(r) + '/100' + (r.provisional ? ' (sementara)' : '') +
        ' · bukti ' + r.evidence + '% · ' + d.name + ' · D' + d.draft_id + '-v' + d.revision;
      const open = (index, join = false) => openDraft(d.draft_id, d.revision, index, join);
      const choose = h('input', { type: 'checkbox', checked: chosen.has(r.draft_id), 'aria-label': 'Pilih ' + d.name + ' untuk dirender',
        onchange() {
          if (choose.checked) chosen.set(r.draft_id, d);
          else chosen.delete(r.draft_id);
          controls();
        } });
      const parts = r.parts.map((p) => (labels.get(p.clip_id) ?? '?') + ' (' + seconds.format(p.in) + '–' + seconds.format(p.out) + ')');
      const joins = r.joins || [];
      const scored = joins.filter((j) => j.score != null).length;
      const conflicts = r.conflicts || [];
      const issues = (r.arc?.issues || []).filter((is) => is.visual || !conflicts.some((c) =>
        c.segment_a === is.segment && c.quote_a === is.quote_a && c.quote_b === is.quote_b));
      const linked = new Set([...issues.map((is) => is.segment), ...conflicts.flatMap((c) => [c.segment_a, c.segment_b])]);
      const story = [
        r.arc?.summary && 'Alur: ' + r.arc.summary,
        r.arc?.promise && 'Janji pembuka: “' + r.arc.promise + '”' + (arcBody[r.arc.body] ? ' (' + arcBody[r.arc.body] + ')' : ''),
        arcCTA[r.arc?.cta] && 'CTA ' + arcCTA[r.arc.cta] + ' dengan isi',
      ].filter(Boolean);
      return h('div', { class: 'tl-rank-item' }, row(h('label', { class: 'check' }, choose, h('strong', {}, heading)),
        button('Buka draf', () => open(0)),
        r.review_segment && !linked.has(r.review_segment) ? button('Cek segmen ' + r.review_segment, () => open(r.review_segment - 1)) : null),
      h('span', { class: 'muted small' }, parts.join(' → ') + ' · ' + seconds.format(r.duration_sec) + ' detik'),
      h('span', {}, r.reason),
      conflicts.map((c) => row(h('strong', { class: 'error' }, 'Tidak direkomendasikan · ' + c.title),
        button('Putar segmen ' + c.segment_a, () => open(c.segment_a - 1)),
        c.segment_b !== c.segment_a && button('Putar segmen ' + c.segment_b, () => open(c.segment_b - 1)),
        h('span', {}, '“' + c.quote_a + '” / “' + c.quote_b + '”'))),
      story.length > 0 && h('span', { class: 'muted' }, story.join(' · ')),
      issues.map((is) => row(
        button('Cek segmen ' + is.segment, () => open(is.segment - 1)),
        h('span', {}, (is.other_segment ? 'Segmen ' + Math.min(is.segment, is.other_segment) + ' dan ' + Math.max(is.segment, is.other_segment) + ': ' : '') +
          is.reason + (is.visual ? ' (dari deskripsi gambar)' : '')))),
      r.warnings?.length > 0 && h('span', { class: 'muted' }, 'Cek dulu · ' + r.warnings.join(' · ')),
      r.provisional && h('span', { class: 'muted small' }, 'Bukti belum cukup, jadi draf ini ditempatkan setelah draf yang buktinya lebih lengkap.'),
      r.aspects && h('details', {},
        h('summary', {}, 'Rincian skor · Keyakinan ' + r.confidence),
        h('div', { class: 'tl-rank-aspects' }, Object.entries(aspectNames).map(([key, name]) => {
          const value = r.aspects[key];
          return [h('span', {}, name + ' · bobot ' + weights[key] + '%'),
            h('meter', { min: 0, max: 100, value: value ?? 0, 'aria-label': name }),
            h('span', {}, value ?? '—')];
        })),
        h('span', { class: 'muted small' }, 'Keyakinan mengikuti kelengkapan bukti, bukan mutu video.')),
      joins.length ? h('details', { class: 'tl-join-review' },
        h('summary', {}, 'Gambar sambungan · ' + scored + '/' + r.join_count + ' dinilai'),
        h('span', { class: 'muted small' }, r.visual_updated
          ? 'Nilai sambungan sudah diperhitungkan dalam skor visual.'
          : 'Bukti belum cukup untuk memperbarui skor keseluruhan.'),
        joins.map((j) => row(
          button('Putar ' + j.after + ' → ' + (j.after + 1), () => open(j.after - 1, true)),
          h('strong', {}, j.score == null ? 'Belum pasti' : j.score + '/100'),
          h('span', {}, j.reason)))) : null);
    }), ...variations(ranks, order, drafts, scoreOf));
    controls();
  }
  function variations(ranks, order, drafts, scoreOf) {
    const groups = (result.variations || []).map((v) => ({ role: v.role,
      ranks: v.draft_ids.map((id) => ranks[order.get(id)]).filter((r) => !r.provisional && !r.conflicts)
        .sort((a, b) => order.get(a.draft_id) - order.get(b.draft_id)) }))
      .filter((v) => v.ranks.length > 1)
      .sort((a, b) => order.get(a.ranks[0].draft_id) - order.get(b.ranks[0].draft_id));
    return groups.length ? [h('strong', {}, 'Best Variations · uji A/B'), ...groups.map((v) =>
      h('div', { class: 'tl-rank-item' },
        h('span', {}, 'Hanya ' + roleNames[v.role] + ' yang berbeda. Bagian lain sama.'),
        v.ranks.map((r) => {
          const d = drafts.get(r.draft_id);
          return row(h('strong', {}, scoreOf(r) + '/100 · ' + d.name + ' · D' + d.draft_id + '-v' + d.revision),
            button('Buka draf', () => openDraft(d.draft_id, d.revision)));
        })))] : [];
  }
  async function renderChosen() {
    if (rendering || !chosen.size) return;
    const queue = result.ranks.map((r) => chosen.get(r.draft_id)).filter(Boolean);
    const subs = data.stt_enabled && subtitles.checked;
    if (!confirm('Render ' + queue.length + ' draf terpilih' + (subs ? ' dengan subtitle?' : ' tanpa subtitle?') + '\n' +
      queue.map((d) => d.name + ' · v' + d.revision).join('\n'))) return;
    rendering = true;
    controls();
    let queued = 0, ready = 0;
    const failed = [];
    for (const d of queue) {
      if (disposed) return;
      try {
        const answer = await api('POST', endpoint + '/' + d.draft_id + '/render', { revision: d.revision, subtitles: subs });
        if (answer.queued) queued++;
        else ready++;
        chosen.delete(d.draft_id);
      } catch (e) {
        failed.push(d.name + ': ' + e.message);
      }
    }
    rendering = false;
    if (disposed) return;
    toast([queued && queued + ' draf masuk antrean render.', ready && ready + ' draf sudah ada di Hasil.', ...failed]
      .filter(Boolean).join(' '), failed.length ? 'warn' : 'info');
    if (result) show();
    else controls();
    await refresh();
  }
  function accept(answer, message) {
    sources = new Set(answer.clip_ids);
    basis = evidenceKey(data, sources);
    result = answer;
    show();
    status.textContent = message + ' Ganti tujuan untuk mengurutkan ulang tanpa memanggil AI. Tanda — berarti aspek tidak dinilai.';
  }
  async function rank() {
    if (submit.disabled) return;
    const drafts = selection().map(({ draft_id, revision }) => ({ draft_id, revision }));
    lookup?.abort();
    const request = pending = new AbortController();
    status.textContent = checkVisual.checked ? 'Menilai cerita dan memeriksa gambar sambungan…' : 'Menilai cerita dan metadata…';
    controls();
    try {
      const answer = await api('POST', endpoint + '/rank', { drafts, check_visual: checkVisual.checked, goal: goal.value }, request.signal);
      if (!request.signal.aborted) accept(answer, 'Urutan untuk revisi terpilih.');
    } catch (e) {
      if (!request.signal.aborted) {
        pending = null;
        reset(e.message);
        if (!e.status || e.status === 409) restore();
      }
    } finally {
      if (pending === request) pending = null;
      controls();
    }
  }
  async function stop(message) {
    clearTimeout(timer);
    lookup?.abort();
    pending?.abort();
    const request = pending = new AbortController();
    reset(message);
    try {
      await api('DELETE', endpoint + '/rank', undefined, request.signal);
      running = false;
    } catch (e) {
      if (!request.signal.aborted) status.textContent = e.message;
    } finally {
      if (pending === request) pending = null;
      controls();
      if (running && !request.signal.aborted) timer = setTimeout(restore, 3000);
    }
  }
  async function restore() {
    clearTimeout(timer);
    lookup?.abort();
    const request = lookup = new AbortController();
    let last;
    try {
      last = await api('GET', endpoint + '/rank', undefined, request.signal);
    } catch {
      if (running && !request.signal.aborted) timer = setTimeout(restore, 3000);
      return;
    }
    if (request.signal.aborted || pending) return;
    const waited = running;
    running = last.running;
    const usable = last.ranks && last.drafts.every((ref) => data.drafts.some((d) => d.draft_id === ref.draft_id && d.revision === ref.revision)) &&
      (!picked.size || picked.size === last.drafts.length && last.drafts.every((ref) => picked.get(ref.draft_id) === ref.revision));
    if (running) {
      status.textContent = 'Penilaian sebelumnya masih berjalan…';
      timer = setTimeout(restore, 3000);
    } else if (usable && !basis) {
      for (const ref of last.drafts) picked.set(ref.draft_id, ref.revision);
      drawChoices();
      checkVisual.checked = last.check_visual;
      goal.value = last.goal;
      accept(last, 'Hasil terakhir dimuat tanpa memanggil AI lagi.');
    } else if (waited) {
      reset('Penilaian sebelumnya selesai. Pilih draf untuk menilai lagi.');
    }
    controls();
  }
  return {
    el,
    sync(fresh, key) {
      data = fresh;
      el.hidden = !data.draft_rank_limit || !data.drafts.length;
      if (((pending || basis) && selection().length !== picked.size) || (basis && basis !== evidenceKey(data, sources))) {
        (pending ? stop : reset)('Revisi atau bahan berubah. Pilih revisi terbaru dan nilai ulang.');
      }
      if (menu !== key) {
        menu = key;
        drawChoices();
      }
      if (!restored && !el.hidden) {
        restored = true;
        restore();
      }
    },
    dispose() {
      disposed = true;
      clearTimeout(timer);
      running = false;
      lookup?.abort();
      pending?.abort();
    },
  };
}

export function evidenceKey(data, ids) {
  return JSON.stringify(data.clips.filter((c) => ids.has(c.id)).map((c) => [c.id, c.status, c.duplicate_of, c.media_revision,
    c.edit_gain_db, c.transcript_status, c.transcript_segments, data.ai_reviews?.[c.id]]));
}
