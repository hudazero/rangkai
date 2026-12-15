export const app = document.getElementById('app');
const toastEl = document.getElementById('toast');

export function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

let toastTimer;
export function toast(msg, kind = 'info') {
  toastEl.textContent = msg;
  toastEl.className = `show ${kind}`;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { toastEl.className = ''; }, kind === 'info' ? 3500 : 8000);
}

// keyboardIn: fokus keyboard ada di dalam el. Fokus karena klik mouse
// (mis. tombol play video atau checkbox) tidak dihitung, supaya urutan
// tidak beku selama fokus tertinggal di sana.
export function keyboardIn(el) {
  const a = document.activeElement;
  if (!a || !el.contains(a)) return false;
  try {
    return a.matches(':focus-visible');
  } catch {
    return true; // browser lama tanpa :focus-visible
  }
}
