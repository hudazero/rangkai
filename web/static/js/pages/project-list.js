import { syncNavbar } from '../components/navbar.js';
import { api } from '../lib/api.js';
import { app, h, toast } from '../lib/dom.js';
import { fmtDate } from '../lib/format.js';

const PRESETS = [
  { label: '9:16 Vertikal', w: 1080, h: 1920 },
  { label: '4:5 Potret', w: 1080, h: 1350 },
  { label: '1:1 Persegi', w: 1080, h: 1080 },
  { label: '16:9 Lanskap', w: 1920, h: 1080 },
];

export async function listPage(isCurrent) {
  document.title = 'Proyek — Rangkai';
  app.replaceChildren(h('p', { class: 'muted' }, 'Memuat…'));
  let projects = [];
  try {
    const projRes = await api('GET', '/api/projects');
    projects = projRes.projects || [];
    syncNavbar({ hash: location.hash, projects });
  } catch (e) {
    if (isCurrent()) app.replaceChildren(h('p', { class: 'error', role: 'alert' }, e.message));
    return;
  }
  if (!isCurrent()) return;

  const list = projects.length
    ? h('section', { class: 'card' }, h('h2', {}, `Daftar Proyek (${projects.length})`),
        h('div', { class: 'project-rows' }, projects.map((p) =>
          h('a', { class: 'project-row', href: `#/p/${p.id}` },
            h('strong', {}, p.name),
            h('span', { class: 'project-spec' }, `${p.width}×${p.height} · ${p.fps} fps`),
            h('span', { class: 'muted small project-date' }, fmtDate(p.created_at))))))
    : null;

  app.replaceChildren(h('div', { class: list ? 'home' : 'home is-empty' },
    h('section', { class: 'card' }, h('h2', {}, 'Proyek baru'), createForm()),
    list || ''));
}

function createForm() {
  const name = h('input', { name: 'name', required: true, maxlength: '100', placeholder: 'Mis. Teh Herbal DetoGreen', autocomplete: 'off' });
  if (location.hash.startsWith('#/new')) {
    requestAnimationFrame(() => name.focus());
  }

  const preset = h('select', { name: 'preset' },
    PRESETS.map((p, i) => h('option', { value: String(i) }, p.label)));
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
        const body = {
          name: name.value.trim(),
          width: p.w,
          height: p.h,
          fps: Number(fps.value),
          trim_silence: trim.checked,
        };
        const project = await api('POST', '/api/projects', body);
        location.hash = `#/p/${project.id}`;
      } catch (err) {
        toast(err.message, 'error');
        submit.disabled = false;
      }
    },
  },
  h('label', {}, 'Nama proyek', name),
  h('div', { class: 'create-pair' }, h('label', {}, 'Format', preset), h('label', {}, 'FPS', fps)),
  h('label', { class: 'check' }, trim, 'Pangkas jeda senyap otomatis'),
  submit,
  h('span', { class: 'muted small' }, 'Format & FPS dikunci setelah proyek dibuat.'));
}
