const NS = 'http://www.w3.org/2000/svg';

const SHAPES = {
  play: [
    ['polygon', { points: '5,3 14,8 5,13', fill: 'currentColor', stroke: 'none' }],
  ],
  grid: [
    ['rect', { x: '2.25', y: '2.25', width: '4.75', height: '4.75', rx: '1' }],
    ['rect', { x: '9', y: '2.25', width: '4.75', height: '4.75', rx: '1' }],
    ['rect', { x: '2.25', y: '9', width: '4.75', height: '4.75', rx: '1' }],
    ['rect', { x: '9', y: '9', width: '4.75', height: '4.75', rx: '1' }],
  ],
  list: [
    ['line', { x1: '3', y1: '4', x2: '13', y2: '4' }],
    ['line', { x1: '3', y1: '8', x2: '13', y2: '8' }],
    ['line', { x1: '3', y1: '12', x2: '10', y2: '12' }],
  ],
  copy: [
    ['rect', { x: '5.5', y: '5.5', width: '8', height: '8', rx: '1.5' }],
    ['path', { d: 'M3.5 10.5H3a1 1 0 0 1-1-1v-6a1 1 0 0 1 1-1h6a1 1 0 0 1 1 1v.5' }],
  ],
  star: [
    ['polygon', { points: '8,1.8 9.9,5.7 14.2,6.3 11.1,9.3 11.8,13.6 8,11.6 4.2,13.6 4.9,9.3 1.8,6.3 6.1,5.7', fill: 'currentColor', 'stroke-width': '1' }],
  ],
  check: [
    ['polyline', { points: '3,8.5 6.5,12 13,4.5' }],
  ],
  close: [
    ['line', { x1: '3.5', y1: '3.5', x2: '12.5', y2: '12.5' }],
    ['line', { x1: '12.5', y1: '3.5', x2: '3.5', y2: '12.5' }],
  ],
  plus: [
    ['line', { x1: '8', y1: '3', x2: '8', y2: '13' }],
    ['line', { x1: '3', y1: '8', x2: '13', y2: '8' }],
  ],
  download: [
    ['path', { d: 'M8 2.5v7.5' }],
    ['polyline', { points: '5,7.5 8,10.5 11,7.5' }],
    ['path', { d: 'M2.5 12v1a1 1 0 0 0 1 1h9a1 1 0 0 0 1-1v-1' }],
  ],
  'arrow-left': [
    ['line', { x1: '13', y1: '8', x2: '3', y2: '8' }],
    ['polyline', { points: '7,4 3,8 7,12' }],
  ],
  'panel-right': [
    ['rect', { x: '2', y: '2.5', width: '12', height: '11', rx: '1.5' }],
    ['line', { x1: '10', y1: '2.5', x2: '10', y2: '13.5' }],
  ],
  'chevron-right': [
    ['polyline', { points: '6,4 10,8 6,12' }],
  ],
};

export function icon(name, size = 15) {
  const svg = document.createElementNS(NS, 'svg');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('width', String(size));
  svg.setAttribute('height', String(size));
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.6');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('focusable', 'false');
  svg.classList.add('ico');
  for (const [tag, attrs] of SHAPES[name] || []) {
    const node = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs)) {
      node.setAttribute(k, v);
    }
    svg.appendChild(node);
  }
  return svg;
}
