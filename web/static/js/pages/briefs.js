import { icon } from '../components/icons.js';
import { syncNavbar } from '../components/navbar.js';
import { api } from '../lib/api.js';
import { app, h, toast } from '../lib/dom.js';
import { fmtDate } from '../lib/format.js';

const SECTIONS = [
  { key: 'hooks', prefix: 'H', title: '01 Hook', cls: 'is-hook' },
  { key: 'bodies', prefix: 'B', title: '02 Body', cls: 'is-body' },
  { key: 'ctas', prefix: 'C', title: '03 CTA', cls: 'is-cta' },
];

function emptyTake() {
  return { label: '', script: '', visual: '', duration_sec: 5 };
}

function emptyBrief() {
  return {
    id: 0,
    title: '',
    product: '',
    audience: '',
    tone: '',
    notes: '',
    takes: { hooks: [emptyTake()], bodies: [emptyTake()], ctas: [emptyTake()] },
  };
}

function cloneBrief(b) {
  if (!b) return emptyBrief();
  const normList = (arr) => (Array.isArray(arr) && arr.length ? arr.map((t) => ({
    label: t.label || '',
    script: t.script || '',
    visual: t.visual || '',
    duration_sec: Number(t.duration_sec) || 5,
  })) : []);
  return {
    id: b.id || 0,
    title: b.title || '',
    product: b.product || '',
    audience: b.audience || '',
    tone: b.tone || '',
    notes: b.notes || '',
    created_at: b.created_at || '',
    updated_at: b.updated_at || '',
    takes: {
      hooks: normList(b.takes?.hooks),
      bodies: normList(b.takes?.bodies),
      ctas: normList(b.takes?.ctas),
    },
  };
}

function formatBriefCopyText(b) {
  const parts = [`BRIEF: ${b.title || 'Tanpa Judul'}`];
  if (b.product) parts.push(`Produk: ${b.product}`);
  if (b.audience) parts.push(`Audiens: ${b.audience}`);
  if (b.tone) parts.push(`Gaya: ${b.tone}`);
  if (b.notes) parts.push(`Catatan: ${b.notes}`);
  for (const sec of SECTIONS) {
    const items = b.takes?.[sec.key] || [];
    if (!items.length) continue;
    parts.push('', `${sec.title.toUpperCase()}:`);
    items.forEach((t, i) => {
      const lbl = t.label || `${sec.prefix}${i + 1}`;
      const head = `${lbl} (${t.duration_sec || 5} dtk)`;
      const lines = [];
      if (t.script) lines.push(`Naskah: "${t.script}"`);
      if (t.visual) lines.push(`Visual: ${t.visual}`);
      parts.push(`${head} — ${lines.join(' · ') || '-'}`);
    });
  }
  return parts.join('\n');
}

function selectedBriefIdFromHash() {
  const qIdx = location.hash.indexOf('?');
  if (qIdx < 0) return 0;
  const params = new URLSearchParams(location.hash.slice(qIdx + 1));
  const id = Number(params.get('id'));
  return Number.isFinite(id) && id > 0 ? id : 0;
}

export function briefsPage(isCurrent) {
  let disposed = false;
  let briefs = [];
  let llmEnabled = false;
  let editing = emptyBrief();
  let generating = false;
  let saving = false;
  let creatingProject = false;
  let deleting = false;

  const listWrap = h('div', { class: 'briefs-list' });
  const listCount = h('span', { class: 'muted small' });
  const editorWrap = h('div', { class: 'card brief-editor-card' });

  const aiProduct = h('input', { type: 'text', maxlength: '120', placeholder: 'Mis. Madu Hutan Asli Sumbawa' });
  const aiAudience = h('input', { type: 'text', maxlength: '200', placeholder: 'Mis. Pekerja kantoran sering begadang' });
  const aiTone = h('input', { type: 'text', maxlength: '80', placeholder: 'Mis. Santai, jujur ala review teman' });
  const aiNotes = h('textarea', { rows: 2, maxlength: '600', placeholder: 'Sudut pandang, syarat rekaman, atau pantangan klaim (opsional)' });
  const countSelect = (label) => {
    const sel = h('select', { 'aria-label': `Jumlah ${label}` },
      [1, 2, 3, 4, 5].map((n) => h('option', { value: String(n), selected: n === 3 }, String(n))));
    return { sel, el: h('label', { class: 'brief-count-field' }, h('span', { class: 'muted small' }, label), sel) };
  };
  const cntHook = countSelect('Hook');
  const cntBody = countSelect('Body');
  const cntCTA = countSelect('CTA');
  const aiGenBtn = h('button', { type: 'submit', class: 'button primary' }, 'Buat Brief AI');
  const aiHint = h('p', { class: 'muted small', hidden: true }, 'Model LLM belum dikonfigurasi di .env; gunakan + Brief Manual.');
  const newManualBtn = h('button', {
    type: 'button',
    class: 'button small ghost',
    onclick: () => {
      editing = emptyBrief();
      renderList();
      renderEditor();
    },
  }, icon('plus', 14), 'Brief Manual');

  const factoryForm = h('form', {
    class: 'brief-factory-form',
    onsubmit: async (e) => {
      e.preventDefault();
      const prod = aiProduct.value.trim();
      if (!prod) {
        toast('Nama produk wajib diisi.', 'error');
        aiProduct.focus();
        return;
      }
      if (generating) return;
      generating = true;
      aiGenBtn.disabled = true;
      aiGenBtn.textContent = 'Menyusun Brief AI…';
      try {
        const res = await api('POST', '/api/briefs/generate', {
          product: prod,
          audience: aiAudience.value.trim(),
          tone: aiTone.value.trim(),
          notes: aiNotes.value.trim(),
          hook_count: Number(cntHook.sel.value) || 3,
          body_count: Number(cntBody.sel.value) || 3,
          cta_count: Number(cntCTA.sel.value) || 3,
          save: true,
        });
        if (disposed || !isCurrent()) return;
        if (res?.brief) {
          briefs = [res.brief, ...briefs.filter((b) => b.id !== res.brief.id)];
          editing = cloneBrief(res.brief);
          toast('Brief AI berhasil dibuat & disimpan.');
          renderList();
          renderEditor();
        }
      } catch (err) {
        if (!disposed) toast(err.message, 'error');
      } finally {
        generating = false;
        aiGenBtn.disabled = !llmEnabled;
        aiGenBtn.textContent = 'Buat Brief AI';
      }
    },
  },
  h('label', { class: 'brief-field' }, h('span', {}, 'Nama Produk'), aiProduct),
  h('label', { class: 'brief-field' }, h('span', {}, 'Target Audiens'), aiAudience),
  h('label', { class: 'brief-field' }, h('span', {}, 'Gaya Bahasa'), aiTone),
  h('label', { class: 'brief-field' }, h('span', {}, 'Catatan Produksi'), aiNotes),
  h('div', { class: 'brief-counts-row' }, cntHook.el, cntBody.el, cntCTA.el),
  h('div', { class: 'brief-factory-actions' }, aiGenBtn, newManualBtn),
  aiHint);

  const factoryCard = h('section', { class: 'card brief-factory-card' },
    h('div', { class: 'briefs-card-head' },
      h('h2', {}, 'Pabrik Brief AI'),
      h('span', { class: 'tag' }, 'Hook · Body · CTA')),
    factoryForm);

  const listCard = h('section', { class: 'card briefs-list-card' },
    h('div', { class: 'briefs-card-head' },
      h('h2', {}, 'Daftar Bank Script'),
      listCount),
    listWrap);

  const root = h('div', { class: 'briefs-page' },
    h('div', { class: 'briefs-head' },
      h('div', {},
        h('h1', {}, 'Bank Script & Pabrik Brief'),
        h('p', { class: 'muted small' }, 'Susun panduan naskah Hook–Body–CTA siap rekam atau simpan formula terbaik dari Studio.')),
      h('a', { href: '#/', class: 'button small ghost' }, icon('arrow-left', 14), 'Daftar Proyek')),
    h('div', { class: 'briefs-layout' },
      h('div', { class: 'briefs-side' }, factoryCard, listCard),
      editorWrap));

  function renderList() {
    listCount.textContent = `${briefs.length} brief`;
    if (!briefs.length) {
      listWrap.replaceChildren(h('p', { class: 'muted small' }, 'Belum ada brief tersimpan. Buat lewat Pabrik Brief AI atau klik Brief Manual.'));
      return;
    }
    const items = briefs.map((b) => {
      const hN = b.takes?.hooks?.length || 0;
      const bN = b.takes?.bodies?.length || 0;
      const cN = b.takes?.ctas?.length || 0;
      const active = editing.id === b.id;
      return h('button', {
        type: 'button',
        class: `brief-list-item${active ? ' is-active' : ''}`,
        onclick: () => {
          editing = cloneBrief(b);
          renderList();
          renderEditor();
        },
      },
      h('div', { class: 'brief-item-top' },
        h('strong', {}, b.title),
        b.product ? h('span', { class: 'tag' }, b.product) : null),
      h('div', { class: 'brief-item-meta muted small' },
        `${hN}H · ${bN}B · ${cN}C${b.updated_at ? ` · ${fmtDate(b.updated_at)}` : ''}`));
    });
    listWrap.replaceChildren(...items);
  }

  function renderEditor() {
    const edTitle = h('input', { type: 'text', maxlength: '120', value: editing.title, placeholder: 'Mis. DetoGreen Seri Ritual Pagi', oninput: () => { editing.title = edTitle.value; } });
    const edProduct = h('input', { type: 'text', maxlength: '120', value: editing.product, placeholder: 'Nama produk atau SKU', oninput: () => { editing.product = edProduct.value; } });
    const edAudience = h('input', { type: 'text', maxlength: '200', value: editing.audience, placeholder: 'Target penonton', oninput: () => { editing.audience = edAudience.value; } });
    const edTone = h('input', { type: 'text', maxlength: '80', value: editing.tone, placeholder: 'Gaya penyampaian', oninput: () => { editing.tone = edTone.value; } });
    const edNotes = h('textarea', { rows: 2, maxlength: '1000', placeholder: 'Arahan umum rekaman, properti, atau catatan visual', oninput: () => { editing.notes = edNotes.value; } }, editing.notes);

    const sections = SECTIONS.map((sec) => {
      const items = editing.takes[sec.key] || [];
      const rowsBox = h('div', { class: 'takes-list' });

      const redrawRows = () => {
        if (!items.length) {
          rowsBox.replaceChildren(h('p', { class: 'muted small' }, `Belum ada varian ${sec.title.slice(3)}.`));
          return;
        }
        rowsBox.replaceChildren(...items.map((tk, idx) => {
          const lblText = `${sec.prefix}${idx + 1}`;
          const scriptIn = h('textarea', {
            rows: 2,
            maxlength: '600',
            placeholder: 'Kalimat ucapan di depan kamera / voiceover (kosongkan bila murni B-roll visual)',
            oninput: () => { tk.script = scriptIn.value; },
          }, tk.script);
          const visIn = h('input', {
            type: 'text',
            maxlength: '300',
            value: tk.visual,
            placeholder: 'Arahan pose tangan, produk & gerakan kamera yang perlu direkam',
            oninput: () => { tk.visual = visIn.value; },
          });
          const durIn = h('input', {
            type: 'number',
            min: '3',
            max: '60',
            value: String(tk.duration_sec || 5),
            'aria-label': `Durasi ${lblText} detik`,
            oninput: () => { tk.duration_sec = Math.max(3, Math.min(60, Number(durIn.value) || 5)); },
          });
          const delBtn = h('button', {
            type: 'button',
            class: 'button small ghost danger take-del-btn',
            title: `Hapus ${lblText}`,
            onclick: () => {
              items.splice(idx, 1);
              redrawRows();
            },
          }, icon('close', 13));

          return h('div', { class: 'take-row' },
            h('div', { class: 'take-row-head' },
              h('span', { class: `take-badge ${sec.cls}` }, lblText),
              h('label', { class: 'take-dur-lbl muted small' }, 'Durasi', durIn, 'dtk'),
              delBtn),
            h('label', { class: 'brief-field' }, h('span', { class: 'muted small' }, 'Naskah / Ucapan'), scriptIn),
            h('label', { class: 'brief-field' }, h('span', { class: 'muted small' }, 'Arahan Visual Kamera'), visIn));
        }));
      };
      redrawRows();

      const addBtn = h('button', {
        type: 'button',
        class: 'button small ghost',
        onclick: () => {
          if (items.length >= 10) {
            toast('Maksimal 10 varian per bagian.', 'warn');
            return;
          }
          items.push(emptyTake());
          redrawRows();
        },
      }, icon('plus', 13), 'Tambah Varian');

      return h('section', { class: 'takes-group' },
        h('div', { class: 'takes-group-head' }, h('h3', {}, sec.title), addBtn),
        rowsBox);
    });

    const saveBtn = h('button', { type: 'button', class: 'button primary', onclick: () => saveBrief() }, editing.id ? 'Simpan Perubahan' : 'Simpan ke Bank Script');
    const copyBtn = h('button', {
      type: 'button',
      class: 'button small ghost',
      onclick: () => {
        navigator.clipboard?.writeText(formatBriefCopyText(editing)).then(
          () => toast('Naskah brief disalin.'),
          () => toast('Gagal menyalin brief.', 'error'),
        );
      },
    }, icon('copy', 14), 'Salin Naskah');
    const createProjBtn = h('button', { type: 'button', class: 'button small', onclick: () => createProjectFromBrief() }, icon('play', 13), 'Buat Proyek dari Brief');
    const delBriefBtn = editing.id > 0
      ? h('button', { type: 'button', class: 'button small ghost danger', onclick: () => deleteCurrentBrief() }, 'Hapus')
      : null;

    async function persistBrief(quiet = false) {
      if (saving) return null;
      const title = edTitle.value.trim();
      if (!title) {
        toast('Judul brief wajib diisi.', 'error');
        edTitle.focus();
        return null;
      }
      saving = true;
      saveBtn.disabled = true;
      const payload = {
        title,
        product: edProduct.value.trim(),
        audience: edAudience.value.trim(),
        tone: edTone.value.trim(),
        notes: edNotes.value.trim(),
        takes: editing.takes,
      };
      try {
        const res = editing.id > 0
          ? await api('PUT', `/api/briefs/${editing.id}`, payload)
          : await api('POST', '/api/briefs', payload);
        if (disposed || !isCurrent()) return null;
        if (res?.brief) {
          editing = cloneBrief(res.brief);
          const idx = briefs.findIndex((b) => b.id === res.brief.id);
          if (idx >= 0) briefs[idx] = res.brief;
          else briefs = [res.brief, ...briefs];
          if (!quiet) toast('Brief disimpan ke Bank Script.');
          renderList();
          renderEditor();
          return res.brief;
        }
      } catch (err) {
        if (!disposed) toast(err.message, 'error');
      } finally {
        saving = false;
        saveBtn.disabled = false;
      }
      return null;
    }

    function saveBrief() {
      return persistBrief(false);
    }

    async function createProjectFromBrief() {
      if (creatingProject) return;
      creatingProject = true;
      createProjBtn.disabled = true;
      createProjBtn.textContent = 'Membuat Proyek…';
      try {
        let briefId = editing.id;
        if (!briefId) {
          const saved = await persistBrief(true);
          if (!saved?.id) return;
          briefId = saved.id;
        }
        const projName = (editing.title || editing.product || 'Proyek Brief').trim().slice(0, 100);
        const proj = await api('POST', '/api/projects', {
          name: projName,
          width: 1080,
          height: 1920,
          fps: 30,
          trim_silence: true,
        });
        await api('PUT', `/api/projects/${proj.id}/brief`, { brief_id: briefId });
        if (!disposed && isCurrent()) {
          location.hash = `#/p/${proj.id}`;
        }
      } catch (err) {
        if (!disposed) toast(err.message, 'error');
      } finally {
        creatingProject = false;
        createProjBtn.disabled = false;
        createProjBtn.replaceChildren(icon('play', 13), 'Buat Proyek dari Brief');
      }
    }

    async function deleteCurrentBrief() {
      if (!editing.id || deleting) return;
      deleting = true;
      try {
        await api('DELETE', `/api/briefs/${editing.id}`);
        if (disposed || !isCurrent()) return;
        briefs = briefs.filter((b) => b.id !== editing.id);
        editing = briefs.length ? cloneBrief(briefs[0]) : emptyBrief();
        toast('Brief dihapus.');
        renderList();
        renderEditor();
      } catch (err) {
        if (!disposed) toast(err.message, 'error');
      } finally {
        deleting = false;
      }
    }

    editorWrap.replaceChildren(
      h('div', { class: 'brief-editor-head' },
        h('div', {},
          h('h2', {}, editing.id ? 'Editor Script Modular' : 'Brief Baru'),
          editing.id ? h('span', { class: 'muted small' }, `ID #${editing.id}`) : null),
        h('div', { class: 'brief-editor-actions' }, copyBtn, createProjBtn, delBriefBtn, saveBtn)),
      h('div', { class: 'brief-meta-grid' },
        h('label', { class: 'brief-field' }, h('span', {}, 'Judul Brief'), edTitle),
        h('label', { class: 'brief-field' }, h('span', {}, 'Produk / SKU'), edProduct),
        h('label', { class: 'brief-field' }, h('span', {}, 'Target Audiens'), edAudience),
        h('label', { class: 'brief-field' }, h('span', {}, 'Gaya Bahasa'), edTone),
        h('label', { class: 'brief-field brief-field-full' }, h('span', {}, 'Catatan Produksi'), edNotes)),
      h('div', { class: 'brief-sections' }, ...sections));
  }

  document.title = 'Bank Script — Rangkai';
  app.classList.remove('with-vc');
  app.replaceChildren(h('p', { class: 'muted' }, 'Memuat Bank Script…'));

  Promise.all([
    api('GET', '/api/briefs'),
    api('GET', '/api/projects').catch(() => ({ projects: [] })),
  ]).then(([briefRes, projRes]) => {
    if (disposed || !isCurrent()) return;
    briefs = briefRes?.briefs || [];
    llmEnabled = Boolean(briefRes?.llm_enabled);
    aiGenBtn.disabled = !llmEnabled;
    aiHint.hidden = llmEnabled;
    syncNavbar({ hash: location.hash, projects: projRes?.projects || [] });
    const wantId = selectedBriefIdFromHash();
    const initial = (wantId && briefs.find((b) => b.id === wantId)) || briefs[0] || null;
    editing = cloneBrief(initial);
    app.replaceChildren(root);
    renderList();
    renderEditor();
  }).catch((err) => {
    if (disposed || !isCurrent()) return;
    app.replaceChildren(h('p', { class: 'error', role: 'alert' }, err.message), h('a', { href: '#/' }, '← Kembali'));
  });

  return () => {
    disposed = true;
  };
}
