import { sentenceCase } from './machining.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const WCS_OPTIONS = ['G54', 'G55', 'G56', 'G57', 'G58', 'G59'];

// Map normalized height t in [0, 1] to a dark-theme elevation color ramp:
// deep slate-blue (#1e3a8a) -> teal (#0d9488) -> warm amber (#f59e0b) -> bright orange-red (#ef4444)
const ELEVATION_STOPS = [
  [0.00, [30, 58, 138]],
  [0.33, [13, 148, 136]],
  [0.67, [245, 158, 11]],
  [1.00, [239, 68, 68]],
];

export function elevationColorRGB(t) {
  const value = Number.isFinite(t) ? Math.max(0, Math.min(1, t)) : 0.5;
  for (let i = 0; i < ELEVATION_STOPS.length - 1; i++) {
    const [t0, c0] = ELEVATION_STOPS[i];
    const [t1, c1] = ELEVATION_STOPS[i + 1];
    if (value >= t0 && value <= t1) {
      const f = (value - t0) / (t1 - t0);
      return [
        Math.round(c0[0] + (c1[0] - c0[0]) * f),
        Math.round(c0[1] + (c1[1] - c0[1]) * f),
        Math.round(c0[2] + (c1[2] - c0[2]) * f),
      ];
    }
  }
  return [239, 68, 68];
}

function marchingSquaresContours(zGrid, nx, ny, minZ, rawSpan, padL, padT, cellW, cellH) {
  if (!(rawSpan > 1e-4) || nx < 2 || ny < 2) return [];
  const levels = [0.167, 0.333, 0.5, 0.667, 0.833];
  const segments = [];
  const interp = (a, b, va, vb, level) => {
    const d = vb - va;
    const f = Math.abs(d) > 1e-12 ? Math.max(0, Math.min(1, (level - va) / d)) : 0.5;
    return a + (b - a) * f;
  };
  const pushSeg = (p1, p2) => {
    segments.push(
      `<line x1="${p1[0].toFixed(1)}" y1="${p1[1].toFixed(1)}" x2="${p2[0].toFixed(1)}" y2="${p2[1].toFixed(1)}" stroke="#f8fafc" stroke-opacity="0.42" stroke-width="1" stroke-linecap="round"/>`
    );
  };

  for (const frac of levels) {
    const level = minZ + frac * rawSpan;
    for (let row = 0; row < ny - 1; row++) {
      const r0 = zGrid[row] || [];
      const r1 = zGrid[row + 1] || [];
      const y0 = padT + (ny - 1 - row + 0.5) * cellH;
      const y1 = padT + (ny - 2 - row + 0.5) * cellH;
      for (let col = 0; col < nx - 1; col++) {
        const bl = Number(r0[col]);
        const br = Number(r0[col + 1]);
        const tr = Number(r1[col + 1]);
        const tl = Number(r1[col]);
        if (!Number.isFinite(bl) || !Number.isFinite(br) || !Number.isFinite(tr) || !Number.isFinite(tl)) continue;

        const mask = (bl >= level ? 1 : 0) | (br >= level ? 2 : 0) | (tr >= level ? 4 : 0) | (tl >= level ? 8 : 0);
        if (mask === 0 || mask === 15) continue;

        const x0 = padL + (col + 0.5) * cellW;
        const x1 = padL + (col + 1.5) * cellW;
        const e0 = [interp(x0, x1, bl, br, level), y0];
        const e1 = [x1, interp(y0, y1, br, tr, level)];
        const e2 = [interp(x0, x1, tl, tr, level), y1];
        const e3 = [x0, interp(y0, y1, bl, tl, level)];

        switch (mask) {
          case 1:
          case 14:
            pushSeg(e3, e0);
            break;
          case 2:
          case 13:
            pushSeg(e0, e1);
            break;
          case 3:
          case 12:
            pushSeg(e3, e1);
            break;
          case 4:
          case 11:
            pushSeg(e1, e2);
            break;
          case 5: {
            const center = (bl + br + tr + tl) * 0.25;
            if (center >= level) {
              pushSeg(e3, e2);
              pushSeg(e0, e1);
            } else {
              pushSeg(e3, e0);
              pushSeg(e1, e2);
            }
            break;
          }
          case 6:
          case 9:
            pushSeg(e0, e2);
            break;
          case 7:
          case 8:
            pushSeg(e3, e2);
            break;
          case 10: {
            const center = (bl + br + tr + tl) * 0.25;
            if (center >= level) {
              pushSeg(e3, e0);
              pushSeg(e1, e2);
            } else {
              pushSeg(e3, e2);
              pushSeg(e0, e1);
            }
            break;
          }
          default:
            break;
        }
      }
    }
  }
  return segments;
}

export function surfaceHeatmapSVG(grid, opts = {}) {
  if (!grid || !Array.isArray(grid.z_mm) || !grid.z_mm.length) {
    return '<div class="empty"><strong>No surface map selected</strong>Probe a grid to inspect Z elevation contours.</div>';
  }
  const ny = grid.ny || grid.z_mm.length;
  const nx = grid.nx || (grid.z_mm[0]?.length || 0);
  if (!nx || !ny) return '';

  let zSum = 0;
  let zCount = 0;
  let computedMin = Infinity;
  let computedMax = -Infinity;
  for (let row = 0; row < ny; row++) {
    const zRow = grid.z_mm[row] || [];
    for (let col = 0; col < nx; col++) {
      const z = Number(zRow[col]);
      if (!Number.isFinite(z)) continue;
      zSum += z;
      zCount++;
      if (z < computedMin) computedMin = z;
      if (z > computedMax) computedMax = z;
    }
  }
  const minZ = Number.isFinite(grid.min_z_mm) ? grid.min_z_mm : (zCount ? computedMin : 0);
  const maxZ = Number.isFinite(grid.max_z_mm) ? grid.max_z_mm : (zCount ? computedMax : 0);
  const meanZ = zCount ? zSum / zCount : (minZ + maxZ) / 2;
  const rawSpan = Math.max(0, maxZ - minZ);
  const span = Math.max(rawSpan, 1e-6);

  const xStart = Number.isFinite(grid.origin_x_mm) ? grid.origin_x_mm : 0;
  const yStart = Number.isFinite(grid.origin_y_mm) ? grid.origin_y_mm : 0;
  const widthX = Number.isFinite(grid.width_x_mm) && grid.width_x_mm > 0 ? grid.width_x_mm : 0;
  const heightY = Number.isFinite(grid.height_y_mm) && grid.height_y_mm > 0 ? grid.height_y_mm : 0;
  const xEnd = xStart + widthX;
  const yEnd = yStart + heightY;
  const dx = nx > 1 ? widthX / (nx - 1) : 0;
  const dy = ny > 1 ? heightY / (ny - 1) : 0;

  // Preserve physical XY aspect ratio clamped to [0.45, 2.4].
  const rawAspect = widthX > 0 && heightY > 0 ? widthX / heightY : nx / ny;
  const aspect = Math.max(0.45, Math.min(2.4, rawAspect));
  const maxPlotW = 360;
  const maxPlotH = 260;
  let plotW = maxPlotW;
  let plotH = plotW / aspect;
  if (plotH > maxPlotH) {
    plotH = maxPlotH;
    plotW = plotH * aspect;
  }
  plotW = Math.round(plotW * 10) / 10;
  plotH = Math.round(plotH * 10) / 10;

  const padL = 46;
  const padR = 78;
  const padT = 18;
  const padB = 34;
  const W = Math.round((padL + plotW + padR) * 10) / 10;
  const H = Math.round((padT + plotH + padB) * 10) / 10;
  const cellW = plotW / nx;
  const cellH = plotH / ny;

  const rects = [];
  const labels = [];
  const showCellValues = nx <= 8 && ny <= 8;
  const labelFontSize = 11;

  for (let row = 0; row < ny; row++) {
    const zRow = grid.z_mm[row] || [];
    // Flip Y so row 0 (OriginY) sits at the bottom and row ny-1 sits at the top.
    const y = padT + (ny - 1 - row) * cellH;
    const physY = yStart + row * dy;
    for (let col = 0; col < nx; col++) {
      const z = Number(zRow[col]);
      const finiteZ = Number.isFinite(z);
      const t = finiteZ ? (z - minZ) / span : 0.5;
      const [r, g, b] = elevationColorRGB(t);
      const x = padL + col * cellW;
      const physX = xStart + col * dx;
      const rawDelta = finiteZ ? z - meanZ : 0;
      const delta = Math.abs(rawDelta) < 1e-9 ? 0 : rawDelta;
      const zStr = finiteZ ? z.toFixed(4) : '';
      const deltaStr = delta.toFixed(4);
      rects.push(
        `<rect class="hm-cell" data-hm-cell="1" data-row="${row}" data-col="${col}" data-x="${physX.toFixed(2)}" data-y="${physY.toFixed(2)}" data-z="${zStr}" data-delta="${deltaStr}" x="${x.toFixed(1)}" y="${y.toFixed(1)}" width="${(cellW + 0.4).toFixed(1)}" height="${(cellH + 0.4).toFixed(1)}" fill="rgb(${r},${g},${b})" stroke="#0b0b0d" stroke-width="0.8"/>`
      );
      if (showCellValues && finiteZ) {
        const displayVal = z.toFixed(3);
        const cx = x + cellW / 2;
        const cy = y + cellH / 2;
        const pillW = Math.min(Math.max(cellW - 3, 28), Math.max(40, displayVal.length * 6.8 + 8));
        const pillH = Math.min(Math.max(cellH - 3, 14), 17);
        labels.push(
          `<g pointer-events="none"><rect x="${(cx - pillW / 2).toFixed(1)}" y="${(cy - pillH / 2).toFixed(1)}" width="${pillW.toFixed(1)}" height="${pillH.toFixed(1)}" rx="3" fill="#0b0b0d" fill-opacity="0.72"/><text x="${cx.toFixed(1)}" y="${(cy + 3.8).toFixed(1)}" text-anchor="middle" fill="#f8fafc" font-size="${labelFontSize}" font-weight="700" font-family="monospace">${displayVal}</text></g>`
        );
      }
    }
  }

  const contours = marchingSquaresContours(grid.z_mm, nx, ny, minZ, rawSpan, padL, padT, cellW, cellH);

  // Optional G-code XY footprint overlay.
  let programOverlay = '';
  let coveragePill = '';
  const pb = opts?.programBounds;
  if (
    pb &&
    Number.isFinite(pb.minX) &&
    Number.isFinite(pb.maxX) &&
    Number.isFinite(pb.minY) &&
    Number.isFinite(pb.maxY) &&
    widthX > 0 &&
    heightY > 0
  ) {
    const tol = 1e-3;
    const inside = pb.minX >= xStart - tol && pb.maxX <= xEnd + tol && pb.minY >= yStart - tol && pb.maxY <= yEnd + tol;
    const mapX = px => padL + ((px - xStart) / widthX) * plotW;
    const mapY = py => padT + (1 - (py - yStart) / heightY) * plotH;
    const x0 = Math.max(padL, Math.min(padL + plotW, mapX(pb.minX)));
    const x1 = Math.max(padL, Math.min(padL + plotW, mapX(pb.maxX)));
    const yTop = Math.max(padT, Math.min(padT + plotH, mapY(pb.maxY)));
    const yBot = Math.max(padT, Math.min(padT + plotH, mapY(pb.minY)));
    const ovW = x1 - x0;
    const ovH = yBot - yTop;
    if (ovW > 0.5 && ovH > 0.5) {
      programOverlay = `<rect class="hm-program-bounds" x="${x0.toFixed(1)}" y="${yTop.toFixed(1)}" width="${ovW.toFixed(1)}" height="${ovH.toFixed(1)}" fill="#64e3a4" fill-opacity="0.06" stroke="#64e3a4" stroke-width="1.4" stroke-dasharray="4 3" pointer-events="none"/>`;
    }
    coveragePill = `<div class="metro-heatmap-coverage"><span class="badge ${inside ? '' : 'warn'}">${inside ? 'Program XY inside map' : 'Program extends outside map'}</span></div>`;
  }

  const barX = padL + plotW + 14;
  const barW = 14;
  const prefix = opts?.idPrefix ? `${String(opts.idPrefix).replace(/[^a-zA-Z0-9_-]/g, '')}-` : '';
  const gradId = `${prefix}surf-grad-${esc(grid.id || 'active').replace(/[^a-zA-Z0-9_-]/g, '')}`;
  const defaultReadout = `Hover or click any point · Range ${rawSpan.toFixed(3)} mm · Mean ${meanZ.toFixed(3)} mm`;

  return `<div class="metro-heatmap-wrap" data-heatmap-root>
    <svg class="metro-heatmap-svg" viewBox="0 0 ${W} ${H}" role="img" aria-label="2D Z elevation heatmap">
      <defs>
        <linearGradient id="${gradId}" x1="0" y1="1" x2="0" y2="0">
          <stop offset="0%" stop-color="#1e3a8a"/>
          <stop offset="33%" stop-color="#0d9488"/>
          <stop offset="67%" stop-color="#f59e0b"/>
          <stop offset="100%" stop-color="#ef4444"/>
        </linearGradient>
      </defs>
      ${rects.join('')}
      ${contours.length ? `<g class="hm-contours" pointer-events="none">${contours.join('')}</g>` : ''}
      ${programOverlay}
      ${labels.join('')}
      <rect x="${padL}" y="${padT}" width="${plotW}" height="${plotH}" fill="none" stroke="#46464a" stroke-width="1" pointer-events="none"/>
      <text x="${padL}" y="${H - 10}" fill="#c8c3bc" font-size="11" font-family="monospace">X ${xStart.toFixed(1)}</text>
      <text x="${padL + plotW}" y="${H - 10}" text-anchor="end" fill="#c8c3bc" font-size="11" font-family="monospace">X ${xEnd.toFixed(1)} mm</text>
      <text x="${padL - 6}" y="${padT + plotH}" text-anchor="end" fill="#c8c3bc" font-size="11" font-family="monospace">${yStart.toFixed(0)}</text>
      <text x="${padL - 6}" y="${padT + 10}" text-anchor="end" fill="#c8c3bc" font-size="11" font-family="monospace">${yEnd.toFixed(0)}</text>
      <rect x="${barX}" y="${padT}" width="${barW}" height="${plotH}" rx="2" fill="url(#${gradId})" stroke="#46464a" stroke-width="0.8"/>
      <text x="${barX + barW + 6}" y="${padT + 10}" fill="#f3f0eb" font-size="11" font-family="monospace">${maxZ.toFixed(3)}</text>
      <text x="${barX + barW + 6}" y="${padT + plotH / 2 + 4}" fill="#c8c3bc" font-size="11" font-family="monospace">${((minZ + maxZ) / 2).toFixed(3)}</text>
      <text x="${barX + barW + 6}" y="${padT + plotH}" fill="#f3f0eb" font-size="11" font-family="monospace">${minZ.toFixed(3)}</text>
    </svg>
    <div class="metro-heatmap-readout mono" data-heatmap-readout data-default-text="${esc(defaultReadout)}">${esc(defaultReadout)}</div>
    ${coveragePill}
  </div>`;
}

const boundHeatmapRoots = new WeakSet();

function formatHeatmapCellReadout(cell) {
  const col = Number(cell.dataset.col);
  const row = Number(cell.dataset.row);
  const x = cell.dataset.x ?? '0';
  const y = cell.dataset.y ?? '0';
  const z = cell.dataset.z ?? '—';
  const deltaNum = Number(cell.dataset.delta);
  const sign = Number.isFinite(deltaNum) && deltaNum >= 0 ? '+' : '';
  const deltaStr = cell.dataset.delta ?? '0.0000';
  return `Pt (${col + 1}, ${row + 1}) · X ${x} mm · Y ${y} mm · Z ${z} mm · Δ ${sign}${deltaStr} mm`;
}

function restoreHeatmapReadout(hmRoot) {
  if (!hmRoot) return;
  const readout = hmRoot.querySelector('[data-heatmap-readout]');
  if (!readout) return;
  const pinned = hmRoot.querySelector('[data-hm-cell].is-selected');
  if (pinned) {
    readout.textContent = formatHeatmapCellReadout(pinned);
  } else if (readout.dataset.defaultText) {
    readout.textContent = readout.dataset.defaultText;
  }
}

export function attachHeatmapInteractions(root) {
  if (!root || typeof root.addEventListener !== 'function') return;
  if (boundHeatmapRoots.has(root) || root.dataset?.hmBound === '1') return;
  boundHeatmapRoots.add(root);
  if (root.dataset) root.dataset.hmBound = '1';

  root.addEventListener('pointermove', e => {
    const cell = e.target?.closest?.('[data-hm-cell]');
    if (cell && root.contains(cell)) {
      const hmRoot = cell.closest('[data-heatmap-root]');
      const readout = hmRoot?.querySelector('[data-heatmap-readout]');
      if (readout) readout.textContent = formatHeatmapCellReadout(cell);
      return;
    }
    const hmRoot = e.target?.closest?.('[data-heatmap-root]');
    if (hmRoot && root.contains(hmRoot)) {
      restoreHeatmapReadout(hmRoot);
    }
  });

  root.addEventListener('click', e => {
    const cell = e.target?.closest?.('[data-hm-cell]');
    if (!cell || !root.contains(cell)) return;
    const hmRoot = cell.closest('[data-heatmap-root]');
    if (!hmRoot) return;
    const wasSelected = cell.classList.contains('is-selected');
    for (const prev of hmRoot.querySelectorAll('[data-hm-cell].is-selected')) {
      prev.classList.remove('is-selected');
      prev.setAttribute('stroke', '#0b0b0d');
      prev.setAttribute('stroke-width', '0.8');
    }
    if (!wasSelected) {
      cell.classList.add('is-selected');
      cell.setAttribute('stroke', '#f8fafc');
      cell.setAttribute('stroke-width', '1.8');
      const readout = hmRoot.querySelector('[data-heatmap-readout]');
      if (readout) readout.textContent = formatHeatmapCellReadout(cell);
    } else {
      restoreHeatmapReadout(hmRoot);
    }
  });

  root.addEventListener('pointerout', e => {
    const svg = e.target?.closest?.('.metro-heatmap-svg');
    if (!svg || !root.contains(svg)) return;
    if (e.relatedTarget && svg.contains(e.relatedTarget)) return;
    restoreHeatmapReadout(svg.closest('[data-heatmap-root]'));
  });

  root.addEventListener('pointerleave', () => {
    for (const hmRoot of root.querySelectorAll?.('[data-heatmap-root]') || []) {
      restoreHeatmapReadout(hmRoot);
    }
    if (root.matches?.('[data-heatmap-root]')) {
      restoreHeatmapReadout(root);
    }
  });
}

export function stockEdgeDiagramSVG(edge = 'front_y') {
  const validEdges = ['front_y', 'back_y', 'left_x', 'right_x'];
  const key = validEdges.includes(edge) ? edge : 'front_y';
  const markerId = `edge-arrow-${key}`;

  // Stock block geometry inside 220x96 top-view canvas.
  const bx = 64;
  const by = 34;
  const bw = 92;
  const bh = 38;

  let edgeLine = '';
  let p1 = [0, 0];
  let p2 = [0, 0];
  let arrows = '';
  let spanGuide = '';
  let p1Label = [0, 0];
  let p2Label = [0, 0];
  let stockLabelY = by + bh / 2 + 3;
  let caption = '';

  if (key === 'front_y') {
    edgeLine = `<line x1="${bx}" y1="${by + bh}" x2="${bx + bw}" y2="${by + bh}" stroke="#ff8a36" stroke-width="2.6"/>`;
    p1 = [bx + 22, by + bh];
    p2 = [bx + bw - 22, by + bh];
    arrows = `
      <line x1="${p1[0]}" y1="89" x2="${p1[0]}" y2="${by + bh + 4}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="${p2[0]}" y1="89" x2="${p2[0]}" y2="${by + bh + 4}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
    `;
    p1Label = [p1[0] - 11, 86];
    p2Label = [p2[0] + 11, 86];
    spanGuide = `<line x1="${p1[0]}" y1="${by + bh - 8}" x2="${p2[0]}" y2="${by + bh - 8}" stroke="#b4b0aa" stroke-width="0.9" stroke-dasharray="3 2"/>
      <text x="${(p1[0] + p2[0]) / 2}" y="${by + bh - 11}" text-anchor="middle" fill="#b4b0aa" font-size="7.5" font-family="monospace">span</text>`;
    stockLabelY = by + 13;
    caption = 'Front (−Y) · probe +Y';
  } else if (key === 'back_y') {
    edgeLine = `<line x1="${bx}" y1="${by}" x2="${bx + bw}" y2="${by}" stroke="#ff8a36" stroke-width="2.6"/>`;
    p1 = [bx + 22, by];
    p2 = [bx + bw - 22, by];
    arrows = `
      <line x1="${p1[0]}" y1="17" x2="${p1[0]}" y2="${by - 4}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="${p2[0]}" y1="17" x2="${p2[0]}" y2="${by - 4}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
    `;
    p1Label = [p1[0] - 11, 25];
    p2Label = [p2[0] + 11, 25];
    spanGuide = `<line x1="${p1[0]}" y1="${by + 8}" x2="${p2[0]}" y2="${by + 8}" stroke="#b4b0aa" stroke-width="0.9" stroke-dasharray="3 2"/>
      <text x="${(p1[0] + p2[0]) / 2}" y="${by + 17}" text-anchor="middle" fill="#b4b0aa" font-size="7.5" font-family="monospace">span</text>`;
    stockLabelY = by + bh - 8;
    caption = 'Back (+Y) · probe −Y';
  } else if (key === 'left_x') {
    edgeLine = `<line x1="${bx}" y1="${by}" x2="${bx}" y2="${by + bh}" stroke="#ff8a36" stroke-width="2.6"/>`;
    p1 = [bx, by + 9];
    p2 = [bx, by + bh - 9];
    arrows = `
      <line x1="42" y1="${p1[1]}" x2="${bx - 5}" y2="${p1[1]}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="42" y1="${p2[1]}" x2="${bx - 5}" y2="${p2[1]}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
    `;
    p1Label = [34, p1[1] + 3];
    p2Label = [34, p2[1] + 3];
    spanGuide = `<line x1="${bx + 9}" y1="${p1[1]}" x2="${bx + 9}" y2="${p2[1]}" stroke="#b4b0aa" stroke-width="0.9" stroke-dasharray="3 2"/>
      <text x="${bx + 13}" y="${(p1[1] + p2[1]) / 2 + 2.5}" fill="#b4b0aa" font-size="7.5" font-family="monospace">span</text>`;
    caption = 'Left (−X) · probe +X';
  } else {
    edgeLine = `<line x1="${bx + bw}" y1="${by}" x2="${bx + bw}" y2="${by + bh}" stroke="#ff8a36" stroke-width="2.6"/>`;
    p1 = [bx + bw, by + 9];
    p2 = [bx + bw, by + bh - 9];
    arrows = `
      <line x1="178" y1="${p1[1]}" x2="${bx + bw + 5}" y2="${p1[1]}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="178" y1="${p2[1]}" x2="${bx + bw + 5}" y2="${p2[1]}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
    `;
    p1Label = [188, p1[1] + 3];
    p2Label = [188, p2[1] + 3];
    spanGuide = `<line x1="${bx + bw - 9}" y1="${p1[1]}" x2="${bx + bw - 9}" y2="${p2[1]}" stroke="#b4b0aa" stroke-width="0.9" stroke-dasharray="3 2"/>
      <text x="${bx + bw - 13}" y="${(p1[1] + p2[1]) / 2 + 2.5}" text-anchor="end" fill="#b4b0aa" font-size="7.5" font-family="monospace">span</text>`;
    caption = 'Right (+X) · probe −X';
  }

  return `<svg class="edge-diagram-svg" viewBox="0 0 220 96" role="img" aria-label="Stock edge probing diagram: ${esc(caption)}">
    <defs>
      <marker id="${markerId}" viewBox="0 0 8 8" refX="6.5" refY="4" markerWidth="5.5" markerHeight="5.5" orient="auto-start-reverse">
        <path d="M1 1.2 L7 4 L1 6.8 Z" fill="#64e3a4"/>
      </marker>
    </defs>
    <rect x="0.5" y="0.5" width="219" height="95" rx="6" fill="#101013" stroke="#363639" stroke-width="1"/>
    <text x="10" y="12" fill="#9a9690" font-size="7.5" font-family="monospace">TOP VIEW</text>
    <text x="210" y="12" text-anchor="end" fill="#b4b0aa" font-size="7.5" font-family="monospace">${esc(caption)}</text>
    <rect x="${bx}" y="${by}" width="${bw}" height="${bh}" rx="2" fill="#29231b" stroke="#8a7452" stroke-width="1.2"/>
    <text x="${bx + bw / 2}" y="${stockLabelY}" text-anchor="middle" fill="#b4a080" font-size="8" font-family="monospace">STOCK</text>
    ${edgeLine}
    ${spanGuide}
    ${arrows}
    <circle cx="${p1[0]}" cy="${p1[1]}" r="3" fill="#64e3a4" stroke="#0b0b0d" stroke-width="1"/>
    <circle cx="${p2[0]}" cy="${p2[1]}" r="3" fill="#64e3a4" stroke="#0b0b0d" stroke-width="1"/>
    <text x="${p1Label[0]}" y="${p1Label[1]}" text-anchor="middle" fill="#f3f0eb" font-size="7.5" font-weight="700" font-family="monospace">P1</text>
    <text x="${p2Label[0]}" y="${p2Label[1]}" text-anchor="middle" fill="#f3f0eb" font-size="7.5" font-weight="700" font-family="monospace">P2</text>
    <g stroke="#706d68" stroke-width="1">
      <line x1="10" y1="86" x2="22" y2="86"/>
      <line x1="10" y1="86" x2="10" y2="74"/>
    </g>
    <text x="25" y="88.5" fill="#9a9690" font-size="7" font-family="monospace">+X</text>
    <text x="7.5" y="70.5" fill="#9a9690" font-size="7" font-family="monospace">+Y</text>
  </svg>`;
}

export function probeCalibrationCard(state, { fmt, date }, opts = {}) {
  const cal = state.probeCalibration;
  const idle = state.status?.connected && !state.status?.stale && state.status?.report?.state === 'Idle';
  const probe3d = (state.toolLibrary || []).find(t => Number(t.number) === 999990);
  const nominalBall = Number.isFinite(Number(probe3d?.diameter_mm)) && Number(probe3d.diameter_mm) > 0
    ? Number(probe3d.diameter_mm).toFixed(2)
    : '2.00';

  const summary = cal ? `<div class="metro-kpi-grid">
    <div class="metric"><div class="metric-label">Calibrated Ball Ø</div><div class="metric-value">${fmt(cal.calibrated_ball_diameter_mm, 4)}<span class="metric-unit">mm</span></div></div>
    <div class="metric"><div class="metric-label">Effective X / Y Ø</div><div class="metric-value">${fmt(cal.effective_ball_x_mm, 3)} / ${fmt(cal.effective_ball_y_mm, 3)}</div></div>
    <div class="metric"><div class="metric-label">X / Y Runout</div><div class="metric-value">${fmt(cal.x_runout_offset_mm, 4)} / ${fmt(cal.y_runout_offset_mm, 4)}<span class="metric-unit">mm</span></div></div>
  </div>
  <p class="fine">Reference: <strong>${esc(cal.reference_kind || 'manual')}</strong> · Measured span ${fmt(cal.measured_span_x_mm, 3)} × ${fmt(cal.measured_span_y_mm, 3)} mm · Calibrated ${esc(date(cal.calibrated_at))}</p>`
    : '<div class="empty compact">No saved 3D probe calibration yet — run a ring bore or gauge block cycle below to measure effective ball Ø and stylus runout.</div>';

  return `<section class="panel" aria-labelledby="metro-cal-title">
    <div class="panel-head">
      <h2 id="metro-cal-title">3D Probe Calibration (T999990)</h2>
      <div class="actions">
        <span class="badge ${cal ? 'good' : 'neutral'}">${cal ? 'Calibrated' : 'Uncalibrated'}</span>
        ${opts.closable ? '<button type="button" class="quiet" data-action="close-probe-cal">Close</button>' : ''}
      </div>
    </div>
    ${summary}
    <p class="fine">Position the 3D probe stylus centered inside the ring bore or ~5 mm above the gauge block before running.</p>
    <form id="probe-cal-form" class="section-space">
      <div class="form-grid three">
        <div>
          <label for="cal-ref-kind">Reference gauge</label>
          <select id="cal-ref-kind" name="reference_kind">
            <option value="ring">Precision ring bore (inside)</option>
            <option value="block">Precision gauge block (outside)</option>
          </select>
        </div>
        <div>
          <label for="cal-known-x">Known X / Ø (mm)</label>
          <input id="cal-known-x" name="known_x_mm" type="number" min="5" max="150" step="0.001" value="25.000" required>
        </div>
        <div>
          <label for="cal-known-y">Known Y (mm)</label>
          <input id="cal-known-y" name="known_y_mm" type="number" min="5" max="150" step="0.001" value="25.000" required>
        </div>
      </div>
      <details class="probe-cal-advanced">
        <summary>Advanced options</summary>
        <div class="form-grid three">
          <div>
            <label for="cal-nominal-ball">Nominal ball Ø (mm)</label>
            <input id="cal-nominal-ball" name="nominal_ball_diameter_mm" type="number" min="0.5" max="10" step="0.01" value="${esc(nominalBall)}" required>
          </div>
          <div>
            <label for="cal-depth">Probe depth (mm)</label>
            <input id="cal-depth" name="probe_depth_mm" type="number" min="1" max="30" step="0.5" value="4" required>
          </div>
          <div>
            <label for="cal-search">Search distance (mm)</label>
            <input id="cal-search" name="search_mm" type="number" min="1" max="50" step="0.5" value="16" required>
          </div>
          <div>
            <label for="cal-clearance">Clearance (mm)</label>
            <input id="cal-clearance" name="clearance_mm" type="number" min="1" max="50" step="0.5" value="5" required>
          </div>
          <div>
            <label for="cal-feed">Feed (mm/min)</label>
            <input id="cal-feed" name="feed_mm_min" type="number" min="10" max="300" step="5" value="30" required>
          </div>
        </div>
      </details>
      <div class="actions section-space">
        <button type="submit" ${idle ? '' : 'disabled'}>Run probe calibration</button>
      </div>
    </form>
  </section>`;
}

const FAI_KINDS = [
  ['bore_diameter', 'Bore Ø (inside)'],
  ['boss_width', 'Boss width (outside)'],
  ['pocket_width', 'Pocket / slot width (inside)'],
  ['web_width', 'Web width (outside)'],
  ['surface_z', 'Z surface height'],
];

export function buildFaiProbeSpecFromRow(kind, nominal, wcs, axis, prevSpec = null) {
  const prev = prevSpec && typeof prevSpec === 'object' ? { ...prevSpec } : {};
  const base = {
    probe_depth_mm: 4,
    clearance_mm: 5,
    search_distance_mm: 15,
    feed_mm_min: 60,
    ...prev,
    wcs: wcs || prev.wcs || 'G54',
    set_origin: false,
  };
  if (kind === 'bore_diameter') {
    delete base.axis;
    delete base.feature;
    return { ...base, routine: 'bore_center', expected_diameter_mm: nominal };
  }
  if (kind === 'boss_width') {
    delete base.feature;
    const ax = axis || prev.axis || 'X';
    return {
      ...base,
      routine: 'boss_center',
      axis: ax,
      expected_width_mm: ax === 'X' ? nominal : (Number.isFinite(prev.expected_width_mm) ? prev.expected_width_mm : nominal),
      expected_length_mm: ax === 'Y' ? nominal : (Number.isFinite(prev.expected_length_mm) ? prev.expected_length_mm : nominal),
    };
  }
  if (kind === 'pocket_width') {
    return { ...base, routine: 'web_pocket', axis: axis || prev.axis || 'X', feature: 'pocket', expected_diameter_mm: nominal };
  }
  if (kind === 'web_width') {
    return { ...base, routine: 'web_pocket', axis: axis || prev.axis || 'X', feature: 'web', expected_diameter_mm: nominal };
  }
  delete base.axis;
  delete base.feature;
  return { ...base, routine: 'z_surface', plate_thickness_mm: Number.isFinite(prev.plate_thickness_mm) ? prev.plate_thickness_mm : 0 };
}

export function blankFaiFeature(index = 1, wcs = 'G54') {
  return {
    id: `feat-${index}`,
    name: `Feature ${index}`,
    kind: 'bore_diameter',
    nominal_mm: 20.0,
    tolerance_plus_mm: 0.05,
    tolerance_minus_mm: 0.05,
    probe_spec: buildFaiProbeSpecFromRow('bore_diameter', 20.0, wcs, 'X'),
  };
}

export function blankFaiPlanFromContext(setupSheets = []) {
  const sheet = Array.isArray(setupSheets) && setupSheets.length ? setupSheets[0] : null;
  const activeOp = sheet?.operations?.find(o => o.status === 'in_progress')
    || sheet?.operations?.find(o => o.status === 'pending')
    || sheet?.operations?.[0]
    || null;
  const defaultWcs = activeOp?.wcs || 'G54';
  return {
    id: '',
    name: sheet?.name ? `${sheet.name} — FAI` : 'First-Article Inspection',
    part_number: sheet?.part_number || '',
    setup_sheet_id: sheet?.id || '',
    source: 'manual',
    notes: '',
    features: [blankFaiFeature(1, defaultWcs)],
  };
}

function parseFaiDraftList(raw) {
  try {
    const parsed = JSON.parse(raw || '[]');
    return Array.isArray(parsed) ? parsed : [];
  } catch {
    return null;
  }
}

function faiKindLabel(kind) {
  return ({
    bore_diameter: 'Bore Ø',
    boss_diameter: 'Boss Ø',
    pocket_width: 'Pocket width',
    web_width: 'Web width',
    boss_width: 'Boss width',
    surface_z: 'Surface Z',
    corner_xy: 'Corner XY',
  })[kind] || FAI_KINDS.find(([id]) => id === kind)?.[1] || kind || '—';
}

function faiSourceLabel(source) {
  const s = String(source || '').trim().toLowerCase();
  if (s === 'solidcraft') return 'SolidCraft CAD';
  if (s === 'camcraft') return 'CamCraft CAM';
  if (s === 'agent') return 'Agent-staged';
  if (s === 'manual') return 'Custom';
  return source ? sentenceCase(source) : 'Agent-staged';
}

function formatSignedMM(value, fmt, digits = 4) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  const sign = n < 0 ? '−' : '+';
  return `${sign}${fmt(Math.abs(n), digits)}`;
}

function virtualYieldBadgeClass(pct) {
  const n = Number(pct);
  if (!Number.isFinite(n)) return 'neutral';
  if (n >= 95) return 'good';
  if (n >= 80) return 'warn';
  return 'bad';
}

function formatVirtualPrediction(feat, fmt) {
  const hasDev = Number.isFinite(feat?.predicted_deviation_mm);
  const hasYield = Number.isFinite(feat?.predicted_yield_pct);
  if (!hasDev && !hasYield) return '—';
  const parts = [];
  if (hasDev) {
    parts.push(`${formatSignedMM(feat.predicted_deviation_mm, fmt, 4)} mm`);
  }
  if (hasYield) {
    parts.push(`${Number(feat.predicted_yield_pct).toFixed(1)}%`);
  }
  return parts.join(' · ');
}

function stagedPlansPanel(state, { fmt, date }) {
  const idle = state.status?.connected && !state.status?.stale && state.status?.report?.state === 'Idle';
  const plans = Array.isArray(state.faiPlans) ? state.faiPlans : [];
  const sheets = Array.isArray(state.setupSheets) ? state.setupSheets : [];
  const draft = state.faiPlanDraft;
  const runningId = state.faiRunningPlanId || '';

  const cards = plans.length
    ? `<div class="fai-plan-list">${plans.map(plan => {
        const pid = esc(plan.id);
        const isRunning = runningId === plan.id;
        const linkedSheet = plan.setup_sheet_id ? sheets.find(s => s.id === plan.setup_sheet_id) : null;
        const feats = Array.isArray(plan.features) ? plan.features : [];
        const hasPred = feats.some(f => Number.isFinite(f.predicted_deviation_mm) || Number.isFinite(f.predicted_yield_pct));
        const yieldBadge = Number.isFinite(plan.virtual_yield_pct)
          ? `<span class="badge ${virtualYieldBadgeClass(plan.virtual_yield_pct)}">Virtual FAI ${Number(plan.virtual_yield_pct).toFixed(1)}%</span>`
          : '';
        const runTitle = idle
          ? `Run all ${feats.length} probe feature(s) on the machine`
          : 'Connect and idle the mill with the 3D touch probe to run inspection';
        return `<article class="fai-plan-card" data-fai-plan-id="${pid}">
          <div class="fai-plan-head">
            <div class="fai-plan-heading">
              <h3>${esc(plan.name)}</h3>
              <div class="fai-plan-meta">
                ${plan.part_number ? `<span class="badge neutral">${esc(plan.part_number)}</span>` : ''}
                <span class="badge">${esc(faiSourceLabel(plan.source))}</span>
                ${yieldBadge}
                <span class="badge neutral">${feats.length} feature${feats.length === 1 ? '' : 's'}</span>
                ${linkedSheet ? `<span class="badge neutral">Sheet: ${esc(linkedSheet.part_number || linkedSheet.name)}</span>` : ''}
              </div>
            </div>
            <div class="actions fai-plan-actions">
              <button type="button" data-action="run-saved-fai-plan" data-plan-id="${pid}" title="${esc(runTitle)}" ${idle && !runningId ? '' : 'disabled'}>${isRunning ? 'Probing…' : 'Run inspection'}</button>
              <button type="button" class="secondary" data-action="edit-fai-plan" data-plan-id="${pid}">Edit</button>
              <button type="button" class="danger" data-action="delete-fai-plan" data-plan-id="${pid}">Delete</button>
            </div>
          </div>
          ${plan.notes ? `<p class="fai-plan-notes">${esc(plan.notes)}</p>` : ''}
          <div class="table-wrap"><table>
            <thead><tr><th>Feature</th><th>Kind</th><th>WCS</th><th class="num">Nominal (mm)</th><th class="num">Tol (−/+)</th>${hasPred ? '<th class="num">Virtual FAI</th>' : ''}</tr></thead>
            <tbody>${feats.map(f => `<tr>
              <td><strong>${esc(f.name || f.id)}</strong>${f.notes ? `<span class="job-subline">${esc(f.notes)}</span>` : ''}</td>
              <td class="mono nowrap">${esc(faiKindLabel(f.kind))}</td>
              <td class="mono nowrap">${esc(f.probe_spec?.wcs || 'G54')}</td>
              <td class="mono num">${fmt(f.nominal_mm, 3)}</td>
              <td class="mono num">−${fmt(f.tolerance_minus_mm, 3)} / +${fmt(f.tolerance_plus_mm, 3)}</td>
              ${hasPred ? `<td class="mono num">${esc(formatVirtualPrediction(f, fmt))}</td>` : ''}
            </tr>`).join('')}</tbody>
          </table></div>
          ${plan.updated_at ? `<p class="fine fai-plan-foot">Staged ${esc(date(plan.updated_at))}</p>` : ''}
        </article>`;
      }).join('')}</div>`
    : `<div class="empty compact"><strong>No inspection plans staged yet</strong>Ask your agent to derive and stage CAD features from SolidCraft or CamCraft via <code>save_fai_plan</code>, or use <em>+ New custom plan</em> above to build one from your active setup sheet.</div>`;

  let builderMarkup = '';
  if (draft) {
    const parsedFeatures = parseFaiDraftList(state.faiFeaturesDraft);
    const visualRows = Array.isArray(parsedFeatures)
      ? `<div class="fai-builder-list" id="fai-visual-builder">
          ${parsedFeatures.map((f, idx) => {
            const kind = f.kind || 'bore_diameter';
            const axis = f.probe_spec?.axis || 'X';
            const wcs = f.probe_spec?.wcs || 'G54';
            const needsAxis = kind === 'pocket_width' || kind === 'web_width' || kind === 'boss_width';
            return `<div class="fai-feature-row" data-fai-row="${idx}">
              <div class="fai-feature-head">
                <strong>Feature ${idx + 1}</strong>
                <button type="button" class="quiet" data-action="fai-remove-feature" data-index="${idx}" ${parsedFeatures.length <= 1 ? 'disabled' : ''}>Remove</button>
              </div>
              <div class="form-grid three">
                <div><label for="fai-f-${idx}-name">Name</label><input id="fai-f-${idx}-name" type="text" data-fai-field="name" value="${esc(f.name || '')}" required></div>
                <div><label for="fai-f-${idx}-kind">Kind</label><select id="fai-f-${idx}-kind" data-fai-field="kind">${FAI_KINDS.map(([id, label]) => `<option value="${id}" ${kind === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}</select></div>
                <div><label for="fai-f-${idx}-wcs">WCS</label><select id="fai-f-${idx}-wcs" data-fai-field="wcs">${WCS_OPTIONS.map(w => `<option value="${w}" ${wcs === w ? 'selected' : ''}>${w}</option>`).join('')}</select></div>
              </div>
              <div class="form-grid three">
                <div><label for="fai-f-${idx}-nominal">Nominal (mm)</label><input id="fai-f-${idx}-nominal" type="number" step="0.001" data-fai-field="nominal_mm" value="${esc(f.nominal_mm ?? 20)}"></div>
                <div><label for="fai-f-${idx}-tolp">+Tol (mm)</label><input id="fai-f-${idx}-tolp" type="number" min="0" step="0.001" data-fai-field="tolerance_plus_mm" value="${esc(f.tolerance_plus_mm ?? 0.05)}"></div>
                <div><label for="fai-f-${idx}-tolm">−Tol (mm)</label><input id="fai-f-${idx}-tolm" type="number" min="0" step="0.001" data-fai-field="tolerance_minus_mm" value="${esc(f.tolerance_minus_mm ?? 0.05)}"></div>
              </div>
              ${needsAxis ? `<div class="form-grid"><div><label for="fai-f-${idx}-axis">Axis</label><select id="fai-f-${idx}-axis" data-fai-field="axis"><option value="X" ${axis === 'X' ? 'selected' : ''}>X axis</option><option value="Y" ${axis === 'Y' ? 'selected' : ''}>Y axis</option></select></div></div>` : ''}
            </div>`;
          }).join('')}
          <div class="actions">
            <button type="button" class="secondary" data-action="fai-add-feature">+ Add feature</button>
          </div>
        </div>`
      : '<p class="fine">Custom JSON active below (fix JSON syntax to re-enable visual builder).</p>';

    const saveRunTitle = idle
      ? 'Save this plan and immediately run 3D probe inspection on the machine'
      : 'Connect and idle the mill with the 3D touch probe to run immediately';
    builderMarkup = `<form id="fai-run-form" class="fai-editor-box">
      <div class="panel-head">
        <h3>${draft.id ? 'Edit inspection plan' : 'New custom inspection plan'}</h3>
        <button type="button" class="quiet" data-action="cancel-fai-plan">Cancel</button>
      </div>
      <div class="form-grid">
        <div>
          <label for="fai-name">Inspection plan name</label>
          <input id="fai-name" name="name" type="text" value="${esc(draft.name || '')}" placeholder="e.g. Op 2 Workstop First Article" required>
        </div>
        <div>
          <label for="fai-part-number">Part number (optional)</label>
          <input id="fai-part-number" name="part_number" type="text" value="${esc(draft.part_number || '')}" placeholder="e.g. CNCDECK-002">
        </div>
      </div>
      <div class="field">
        <label for="fai-notes">Notes (optional)</label>
        <input id="fai-notes" name="notes" type="text" value="${esc(draft.notes || '')}" placeholder="CAD / probing notes or tolerances">
      </div>
      ${visualRows}
      <details class="section-space" id="fai-json-details" ${parsedFeatures === null ? 'open' : ''}>
        <summary>Advanced: edit raw features JSON</summary>
        <div class="field">
          <label for="fai-features-json">Features JSON array</label>
          <textarea id="fai-features-json" name="features_json" rows="8" spellcheck="false">${esc(state.faiFeaturesDraft || '[]')}</textarea>
        </div>
      </details>
      <div class="actions section-space">
        <button type="submit">Save plan</button>
        <button type="button" class="secondary" data-action="save-and-run-fai-plan" title="${esc(saveRunTitle)}" ${idle && !runningId ? '' : 'disabled'}>Save &amp; run now</button>
        <button type="button" class="quiet" data-action="cancel-fai-plan">Cancel</button>
      </div>
    </form>`;
  }

  return `<section class="panel" id="fai-plans-panel" aria-labelledby="metro-fai-plans-title">
    <div class="panel-head">
      <div>
        <h2 id="metro-fai-plans-title">Inspection Plans</h2>
        <p class="fine fai-panel-sub">CAD-derived plans staged by your agent (or custom plans) ready for one-click 3D probe verification.</p>
      </div>
      <div class="actions">
        <span class="badge neutral">${plans.length} staged</span>
        ${draft ? '' : '<button type="button" class="secondary" data-action="new-fai-plan">+ New custom plan</button>'}
      </div>
    </div>
    ${builderMarkup}
    ${cards}
  </section>`;
}

function faiReportsPanel(state, { fmt, date }) {
  const reports = Array.isArray(state.faiReports) ? state.faiReports : [];
  const cutters = (state.toolLibrary || []).filter(t => t.number >= 1 && t.number <= 99).sort((a, b) => a.number - b.number);
  const defaultWearTool = state.status?.report?.tool?.[0] >= 1 && state.status?.report?.tool?.[0] <= 99
    ? state.status.report.tool[0]
    : (cutters[0]?.number || 1);

  const visibleReports = reports.slice(0, 6);
  const reportsMarkup = visibleReports.length ? visibleReports.map(rep => {
    const feats = Array.isArray(rep.features) ? rep.features : [];
    const hasPred = feats.some(f => Number.isFinite(f.predicted_deviation_mm) || Number.isFinite(f.predicted_yield_pct));
    return `
    <div class="metro-fai-report">
      <div class="panel-head">
        <div>
          <strong>${esc(rep.name)}</strong>
          ${rep.part_number ? `<span class="badge neutral">${esc(rep.part_number)}</span>` : ''}
        </div>
        <div class="actions">
          <span class="badge ${rep.passed ? 'good' : 'bad'}">${rep.passed ? 'PASS' : 'FAIL'} · ${rep.pass_count}/${rep.pass_count + rep.fail_count}</span>
          <button type="button" class="quiet" data-action="export-fai-csv" data-report-id="${esc(rep.id)}">Export CSV</button>
          <button type="button" class="quiet" data-action="export-fai-md" data-report-id="${esc(rep.id)}">Export MD</button>
          <small class="fine">${esc(date(rep.completed_at || rep.created_at))}</small>
        </div>
      </div>
      <div class="table-wrap"><table>
        <thead><tr><th>Feature</th><th>Kind</th><th class="num">Nominal</th>${hasPred ? '<th class="num">Virtual Pred</th>' : ''}<th class="num">Measured</th><th class="num">Deviation</th><th class="num">Tol (−/+)</th><th class="num">Radial Comp</th><th>Result</th></tr></thead>
        <tbody>${feats.map((f, idx) => {
          const hasComp = Number.isFinite(f.suggested_radial_comp_mm) && Math.abs(f.suggested_radial_comp_mm) >= 0.0005 && cutters.length > 0;
          const compSelectId = `fai-comp-tool-${esc(rep.id)}-${idx}`;
          const compAction = hasComp
            ? `<div class="actions">
                <select id="${compSelectId}" class="fai-comp-tool-sel" aria-label="Cutter for wear comp">${cutters.map(c => `<option value="${esc(c.number)}" ${c.number === defaultWearTool ? 'selected' : ''}>T${esc(c.number)}</option>`).join('')}</select>
                <button type="button" class="secondary" data-action="apply-fai-wear-comp" data-tool-select="${compSelectId}" data-radial-comp="${esc(f.suggested_radial_comp_mm)}">Apply comp</button>
              </div>`
            : '';
          return `<tr>
          <td><strong>${esc(f.name)}</strong>${f.error ? `<span class="job-error">${esc(sentenceCase(f.error))}</span>` : ''}</td>
          <td class="mono nowrap">${esc(faiKindLabel(f.kind))}</td>
          <td class="mono num">${fmt(f.nominal_mm, 3)}</td>
          ${hasPred ? `<td class="mono num">${esc(formatVirtualPrediction(f, fmt))}</td>` : ''}
          <td class="mono num">${fmt(f.measured_mm, 3)}</td>
          <td class="mono num ${f.pass ? 'good' : 'bad'}">${formatSignedMM(f.deviation_mm, fmt, 4)}</td>
          <td class="mono num">−${fmt(f.tolerance_minus_mm, 3)} / +${fmt(f.tolerance_plus_mm, 3)}</td>
          <td class="mono num">${formatSignedMM(f.suggested_radial_comp_mm, fmt, 4)} mm${compAction}</td>
          <td><span class="badge ${f.pass ? 'good' : 'bad'}">${f.pass ? 'Pass' : 'Fail'}</span></td>
        </tr>`;
        }).join('')}</tbody>
      </table></div>
    </div>`;
  }).join('') + (reports.length > visibleReports.length ? `<p class="fine">Showing latest ${visibleReports.length} of ${reports.length} inspection reports.</p>` : '')
    : '<div class="empty compact">No FAI reports yet — run any staged plan above (or trigger <code>run_fai_plan</code> over MCP) to capture live 3D probe measurements and radial wear compensation.</div>';

  return `<section class="panel" id="fai-reports-panel" aria-labelledby="metro-fai-title">
    <div class="panel-head">
      <h2 id="metro-fai-title">Inspection Reports</h2>
      <span class="badge neutral">${reports.length} report${reports.length === 1 ? '' : 's'}</span>
    </div>
    ${reportsMarkup}
  </section>`;
}

export function metrologyView(state, helpers) {
  return `<div class="metrology-console">
    ${stagedPlansPanel(state, helpers)}
    ${faiReportsPanel(state, helpers)}
    <section class="panel metro-workflow-callout">
      <p class="fine">Looking for 3D probing, stock skew, or Z height maps? Open <a href="#setup?tab=probe">Setup &amp; stock → Locate &amp; 3D Probe</a>. For G-code XY rotation or Z-warp transforms, open <a href="#prepare">Prepare &amp; simulate</a>.</p>
    </section>
  </div>`;
}
