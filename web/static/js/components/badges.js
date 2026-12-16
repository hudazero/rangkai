import { h } from '../lib/dom.js';

export function badge(status, labels) {
  return h('span', { class: `badge s-${status}` }, labels[status] || status);
}
