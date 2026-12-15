import { api } from '../lib/api.js';
import { app, h, toast } from '../lib/dom.js';
import { fmtDate } from '../lib/format.js';

const PRESETS = [
  { label: 'Vertikal 9:16 (TikTok, Reels, Shorts)', w: 1080, h: 1920 },
  { label: 'Portrait 4:5 (feed Instagram)', w: 1080, h: 1350 },
  { label: 'Persegi 1:1', w: 1080, h: 1080 },
  { label: 'Landscape 16:9 (YouTube)', w: 1920, h: 1080 },
];

export async function listPage(isCurrent) {
  app.replaceChildren(h('p', { class: 'muted' }, 'Memuat…'));
  let projects;
  try {
    ({ projects } = await api('GET', '/api/projects'));
  } catch (e) {
    if (isCurrent()) app.replaceChildren(h('p', { class: 'error', role: 'alert' }, e.message));
    return;
  }
  if (!isCurrent()) return;

  const list = projects.length
    ? h('div', { class: 'project-grid' }, projects.map((p) =>
        h('a', { class: 'card project-card', href: `#/p/${p.id}` },
          h('strong', {}, p.name),
          h('span', { class: 'muted' }, `${p.width}×${p.height} · ${p.fps} fps`),
          h('span', { class: 'muted small' }, fmtDate(p.created_at)))))
    : h('p', { class: 'muted' }, 'Belum ada proyek. Buat yang pertama di atas.');

  app.replaceChildren(
    h('section', { class: 'card' }, h('h2', {}, 'Proyek baru'), createForm()),
    h('section', {}, h('h2', {}, 'Proyek'), list),
  );
}

function createForm() {
  const name = h('input', { name: 'name', required: true, maxlength: '100', placeholder: 'mis. Serum Glow — Desember', autocomplete: 'off' });
  const preset = h('select', { name: 'preset' },
    PRESETS.map((p, i) => h('option', { value: String(i) }, `${p.label} — ${p.w}×${p.h}`)));
  const fps = h('select', { name: 'fps' },
    [24, 25, 30, 60].map((f) => h('option', { value: String(f), selected: f === 30 }, `${f} fps`)));
  const trim = h('input', { type: 'checkbox', name: 'trim_silence', checked: true });
  const submit = h('button', { type: 'submit', class: 'primary' }, 'Buat proyek');

  return h('form', {
    class: 'create-form',
    onsubmit: async (e) => {
      e.preventDefault();
      const p = PRESETS[Number(preset.value)];
      submit.disabled = true;
      try {
        const project = await api('POST', '/api/projects', {
          name: name.value.trim(), width: p.w, height: p.h, fps: Number(fps.value), trim_silence: trim.checked,
        });
        location.hash = `#/p/${project.id}`;
      } catch (err) {
        toast(err.message, 'error');
        submit.disabled = false;
      }
    },
  },
  h('label', {}, 'Nama proyek', name),
  h('label', {}, 'Format video', preset),
  h('label', {}, 'FPS', fps),
  submit,
  h('label', { class: 'check full' }, trim,
    h('span', {}, 'Pangkas jeda senyap di awal dan akhir setiap klip ',
      h('span', { class: 'muted' }, '(disarankan, supaya sambungan antar klip tidak ada jeda kosong)'))),
  h('p', { class: 'muted small full' }, 'Format, FPS, dan pilihan pangkas jeda tidak bisa diubah setelah proyek dibuat. Semua klip akan dipotong ke ukuran ini tanpa bar hitam, dan volume suaranya disamakan.'));
}
