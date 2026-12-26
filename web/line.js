// The hanging line: a curve slung between two posts with a bead riding it.
// hang(el, p, progress) draws it with the bead at p (0..1); with progress the
// stretch behind the bead is drawn solid, like a progress bar.
window.hang = (root, p, progress) => {
  const W = root.clientWidth;
  if (!W) return;
  const q = (s) => root.querySelector(s);
  const x0 = 7, x1 = W - 7, y0 = 9, sag = +(root.dataset.sag || 15);
  const xc = (x0 + x1) / 2, yc = y0 + 2 * sag;
  const t = Math.min(1, Math.max(0, p || 0));
  const bx = x0 + (x1 - x0) * t, by = y0 + 4 * sag * t * (1 - t);
  q('.rest').setAttribute('d', `M${x0},${y0} Q${xc},${yc} ${x1},${y0}`);
  q('.done').setAttribute('d', progress ? `M${x0},${y0} Q${x0 + (xc - x0) * t},${y0 + (yc - y0) * t} ${bx},${by}` : '');
  q('.a').setAttribute('cx', x0); q('.a').setAttribute('cy', y0);
  q('.b').setAttribute('cx', x1); q('.b').setAttribute('cy', y0);
  q('.bead').setAttribute('cx', bx); q('.bead').setAttribute('cy', by);
};
