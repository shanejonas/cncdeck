const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const WCS_OPTIONS = ['G54', 'G55', 'G56', 'G57', 'G58', 'G59'];
const EDGES = [
  ['front_y', 'Front edge (−Y, probe +Y along X)'],
  ['back_y', 'Back edge (+Y, probe −Y along X)'],
  ['left_x', 'Left edge (−X, probe +X along Y)'],
  ['right_x', 'Right edge (+X, probe −X along Y)'],
];

export const SAMPLE_FAI_FEATURES_JSON = JSON.stringify([
  {
    id: 'bore-1',
    name: 'Bearing Bore Ø20',
    kind: 'bore_diameter',
    nominal_mm: 20.0,
    tolerance_plus_mm: 0.025,
    tolerance_minus_mm: 0.025,
    probe_spec: {
      routine: 'bore_center',
      wcs: 'G54',
      set_origin: false,
      expected_diameter_mm: 20.0,
      probe_depth_mm: 4,
      clearance_mm: 5,
      search_distance_mm: 15,
      feed_mm_min: 60,
    },
  },
  {
    id: 'pocket-1',
    name: 'Center Slot Width X',
    kind: 'pocket_width',
    nominal_mm: 30.0,
    tolerance_plus_mm: 0.05,
    tolerance_minus_mm: 0.05,
    probe_spec: {
      routine: 'web_pocket',
      wcs: 'G54',
      set_origin: false,
      axis: 'X',
      feature: 'pocket',
      expected_diameter_mm: 30.0,
      probe_depth_mm: 4,
      clearance_mm: 5,
      search_distance_mm: 15,
      feed_mm_min: 60,
    },
  },
], null, 2);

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

function srgbLinear(channel) {
  const v = channel / 255;
  return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
}

function relativeLuminance(r, g, b) {
  return 0.2126 * srgbLinear(r) + 0.7152 * srgbLinear(g) + 0.0722 * srgbLinear(b);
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
      `<line x1="${p1[0].toFixed(1)}" y1="${p1[1].toFixed(1)}" x2="${p2[0].toFixed(1)}" y2="${p2[1].toFixed(1)}" stroke="#f8fafc" stroke-opacity="0.5" stroke-width="1.05" stroke-linecap="round"/>`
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
  const labelFontSize = cellW < 34 || cellH < 20 ? 7.5 : 9;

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
        const textFill = relativeLuminance(r, g, b) < 0.42 ? '#f8fafc' : '#09110d';
        labels.push(
          `<text x="${(x + cellW / 2).toFixed(1)}" y="${(y + cellH / 2 + labelFontSize * 0.34).toFixed(1)}" text-anchor="middle" fill="${textFill}" font-size="${labelFontSize}" font-weight="700" font-family="monospace" pointer-events="none">${z.toFixed(3)}</text>`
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
      <text x="${padL}" y="${H - 12}" fill="#b4b0aa" font-size="10" font-family="monospace">X ${xStart.toFixed(1)}</text>
      <text x="${padL + plotW}" y="${H - 12}" text-anchor="end" fill="#b4b0aa" font-size="10" font-family="monospace">X ${xEnd.toFixed(1)} mm</text>
      <text x="${padL - 6}" y="${padT + plotH}" text-anchor="end" fill="#b4b0aa" font-size="10" font-family="monospace">${yStart.toFixed(0)}</text>
      <text x="${padL - 6}" y="${padT + 9}" text-anchor="end" fill="#b4b0aa" font-size="10" font-family="monospace">${yEnd.toFixed(0)}</text>
      <rect x="${barX}" y="${padT}" width="${barW}" height="${plotH}" rx="2" fill="url(#${gradId})" stroke="#46464a" stroke-width="0.8"/>
      <text x="${barX + barW + 6}" y="${padT + 9}" fill="#f3f0eb" font-size="9.5" font-family="monospace">${maxZ.toFixed(3)}</text>
      <text x="${barX + barW + 6}" y="${padT + plotH / 2 + 3}" fill="#b4b0aa" font-size="9.5" font-family="monospace">${((minZ + maxZ) / 2).toFixed(3)}</text>
      <text x="${barX + barW + 6}" y="${padT + plotH}" fill="#f3f0eb" font-size="9.5" font-family="monospace">${minZ.toFixed(3)}</text>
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

  const summary = cal ? `<div class="metro-kpi-grid">
    <div class="metric"><div class="metric-label">Calibrated Ball Ø</div><div class="metric-value">${fmt(cal.calibrated_ball_diameter_mm, 4)}<span class="metric-unit">mm</span></div></div>
    <div class="metric"><div class="metric-label">Effective X / Y Ø</div><div class="metric-value">${fmt(cal.effective_ball_x_mm, 3)} / ${fmt(cal.effective_ball_y_mm, 3)}</div></div>
    <div class="metric"><div class="metric-label">X / Y Runout</div><div class="metric-value">${fmt(cal.x_runout_offset_mm, 4)} / ${fmt(cal.y_runout_offset_mm, 4)}<span class="metric-unit">mm</span></div></div>
  </div>
  <p class="fine">Reference: <strong>${esc(cal.reference_kind || 'manual')}</strong> · Measured span ${fmt(cal.measured_span_x_mm, 3)} × ${fmt(cal.measured_span_y_mm, 3)} mm · Calibrated ${esc(date(cal.calibrated_at))}</p>`
    : '<div class="empty"><strong>No saved 3D probe calibration</strong>Run a ring bore or gauge block cycle below to measure effective ball diameter and stylus runout.</div>';

  return `<section class="panel" aria-labelledby="metro-cal-title">
    <div class="panel-head">
      <h2 id="metro-cal-title">3D Probe Calibration (T999990)</h2>
      <div class="actions">
        <span class="badge ${cal ? '' : 'neutral'}">${cal ? 'Calibrated' : 'Uncalibrated'}</span>
        ${opts.closable ? '<button type="button" class="quiet" data-action="close-probe-cal">Close</button>' : ''}
      </div>
    </div>
    ${summary}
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
        <div>
          <label for="cal-nominal-ball">Nominal ball Ø (mm)</label>
          <input id="cal-nominal-ball" name="nominal_ball_diameter_mm" type="number" min="0.5" max="10" step="0.01" value="2.00" required>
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
      <div class="actions">
        <button type="submit" ${idle ? '' : 'disabled'}>Run probe calibration</button>
      </div>
    </form>
  </section>`;
}

function stockAngleCard(state, { fmt, date }) {
  const idle = state.status?.connected && !state.status?.stale && state.status?.report?.state === 'Idle';
  const res = state.stockAngleResult;
  const resultBox = res ? `<div class="result section-space">
    <div class="panel-head">
      <strong>Measured skew: <span class="mono">${res.angle_degrees >= 0 ? '+' : ''}${fmt(res.angle_degrees, 4)}°</span></strong>
      <span class="badge ${res.applied ? '' : 'warn'}">${res.applied ? 'Applied to ' + esc(res.wcs) : 'Measured only'}</span>
    </div>
    <dl class="kv">
      <dt>Edge / WCS</dt><dd class="mono">${esc(res.edge)} · ${esc(res.wcs)}</dd>
      <dt>Point 1</dt><dd class="mono">${(res.point1_machine_mm || []).map(v => fmt(v, 3)).join(', ')} mm</dd>
      <dt>Point 2</dt><dd class="mono">${(res.point2_machine_mm || []).map(v => fmt(v, 3)).join(', ')} mm</dd>
      ${res.rotation_command ? `<dt>WCS command</dt><dd class="mono"><code>${esc(res.rotation_command)}</code></dd>` : ''}
    </dl>
    ${res.note ? `<p class="fine">${esc(res.note)}</p>` : ''}
    <p class="fine">Measured ${esc(date(res.measured_at))}</p>
  </div>` : '';

  return `<section class="panel" aria-labelledby="metro-angle-title">
    <div class="panel-head">
      <h2 id="metro-angle-title">Skewed-Stock Rotation</h2>
      <span class="badge neutral">G10 L2 R</span>
    </div>
    <p>Probe two points along a stock edge to measure part skew and optionally write WCS coordinate rotation.</p>
    <form id="stock-angle-form">
      <div class="form-grid">
        <div>
          <label for="angle-wcs">WCS</label>
          <select id="angle-wcs" name="wcs">
            ${WCS_OPTIONS.map(w => `<option value="${w}">${w}</option>`).join('')}
          </select>
        </div>
        <div>
          <label for="angle-edge">Probed edge</label>
          <select id="angle-edge" name="edge">
            ${EDGES.map(([id, label]) => `<option value="${id}">${esc(label)}</option>`).join('')}
          </select>
        </div>
        <div>
          <label for="angle-span">Span between contacts (mm)</label>
          <input id="angle-span" name="span_mm" type="number" min="5" max="250" step="1" value="50" required>
        </div>
        <div>
          <label for="angle-search">Search distance (mm)</label>
          <input id="angle-search" name="search_mm" type="number" min="1" max="50" step="0.5" value="12" required>
        </div>
        <div>
          <label for="angle-feed">Feed (mm/min)</label>
          <input id="angle-feed" name="feed_mm_min" type="number" min="10" max="300" step="5" value="40" required>
        </div>
        <div class="probe-origin-toggle">
          <label class="inline-check">
            <input id="angle-apply" name="apply_rotation" type="checkbox">
            <span>Apply <code>G10 L2 R</code> rotation to WCS</span>
          </label>
        </div>
      </div>
      <div class="actions">
        <button type="submit" ${idle ? '' : 'disabled'}>Measure stock angle</button>
      </div>
    </form>
    ${resultBox}
    ${hostRotateSection(state, { fmt })}
  </section>`;
}

function hostRotateSection(state, { fmt }) {
  const measuredAngle = state.stockAngleResult?.angle_degrees;
  const draft = state.gcodeRotateDraft || {};
  const angleVal = draft.angle_degrees !== undefined
    ? draft.angle_degrees
    : (Number.isFinite(measuredAngle) ? Number(measuredAngle.toFixed(4)) : 1.5);
  const originX = draft.origin_x ?? 0;
  const originY = draft.origin_y ?? 0;
  const gcodeText = draft.gcode ?? '';
  const rot = state.gcodeRotateResult;
  const rep = rot?.report;

  const output = rot ? `<div class="result section-space">
    <div class="panel-head">
      <strong>Rotated G-code ready (${rep?.angle_degrees >= 0 ? '+' : ''}${fmt(rep?.angle_degrees, 4)}°)</strong>
      <div class="actions">
        <button type="button" class="secondary" data-action="copy-rotated-gcode">Copy G-code</button>
        <button type="button" class="secondary" data-action="download-rotated-gcode">Download rotated .nc</button>
      </div>
    </div>
    <dl class="kv">
      <dt>Origin XY</dt><dd class="mono">${(rep?.origin_xy_mm || [originX, originY]).map(v => fmt(v, 3)).join(', ')} mm</dd>
      <dt>Moves rotated</dt><dd class="mono">${esc(rep?.rotated_moves ?? 0)}</dd>
      <dt>G17 arcs rotated</dt><dd class="mono">${esc(rep?.rotated_arcs ?? 0)}</dd>
      <dt>G53 skipped</dt><dd class="mono">${esc(rep?.skipped_machine_moves ?? 0)}</dd>
    </dl>
    ${rep?.notes?.length ? `<ul class="bullet-list">${rep.notes.slice(0, 6).map(n => `<li>${esc(n)}</li>`).join('')}</ul>` : ''}
    <details><summary>Preview rotated G-code</summary><pre>${esc((rot.program || '').slice(0, 8000))}</pre></details>
  </div>` : '';

  return `<div class="metro-host-rotate section-space">
    <div class="panel-head">
      <h3>Rotate G-code XY (Host-Side)</h3>
      ${Number.isFinite(measuredAngle) ? `<button type="button" class="quiet" data-action="use-measured-skew">Use measured ${measuredAngle >= 0 ? '+' : ''}${fmt(measuredAngle, 3)}°</button>` : '<span class="badge neutral">Carvera G10 L2 R fallback</span>'}
    </div>
    <p class="fine">Rotates XY work moves and G17 I/J arc centers on the host when Smoothieware firmware does not support G10 L2 R rotation.</p>
    <form id="gcode-rotate-form">
      <div class="form-grid three">
        <div>
          <label for="rotate-angle-deg">Angle (° CCW)</label>
          <input id="rotate-angle-deg" name="angle_degrees" type="number" min="-360" max="360" step="any" value="${esc(angleVal)}" required>
        </div>
        <div>
          <label for="rotate-origin-x">Origin X (mm)</label>
          <input id="rotate-origin-x" name="origin_x" type="number" step="any" value="${esc(originX)}" required>
        </div>
        <div>
          <label for="rotate-origin-y">Origin Y (mm)</label>
          <input id="rotate-origin-y" name="origin_y" type="number" step="any" value="${esc(originY)}" required>
        </div>
      </div>
      <div class="field">
        <label for="rotate-program">G-code to rotate</label>
        <textarea id="rotate-program" name="gcode" rows="4" spellcheck="false" placeholder="G21 G90 G17 G54&#10;G0 X10 Y10 Z5&#10;G1 Z-1 F120&#10;G1 X50 Y10 F400&#10;G2 X50 Y30 I0 J10 F350&#10;M30" required>${esc(gcodeText)}</textarea>
      </div>
      <div class="actions">
        <button type="submit" class="secondary">Rotate G-code XY</button>
      </div>
    </form>
    ${output}
  </div>`;
}

const FAI_KINDS = [
  ['bore_diameter', 'Bore Ø (inside)'],
  ['boss_width', 'Boss width (outside)'],
  ['pocket_width', 'Pocket / slot width (inside)'],
  ['web_width', 'Web width (outside)'],
  ['z_height', 'Z surface height'],
];

export function buildFaiProbeSpecFromRow(kind, nominal, wcs, axis) {
  const base = { wcs: wcs || 'G54', set_origin: false, probe_depth_mm: 4, clearance_mm: 5, search_distance_mm: 15, feed_mm_min: 60 };
  if (kind === 'bore_diameter') return { ...base, routine: 'bore_center', expected_diameter_mm: nominal };
  if (kind === 'boss_width') return { ...base, routine: 'boss_center', expected_width_mm: nominal, expected_length_mm: nominal };
  if (kind === 'pocket_width') return { ...base, routine: 'web_pocket', axis: axis || 'X', feature: 'pocket', expected_diameter_mm: nominal };
  if (kind === 'web_width') return { ...base, routine: 'web_pocket', axis: axis || 'X', feature: 'web', expected_diameter_mm: nominal };
  return { ...base, routine: 'z_surface', plate_thickness_mm: 0 };
}

export function blankFaiFeature(index = 1) {
  return {
    id: `feat-${index}`,
    name: `Feature ${index}`,
    kind: 'bore_diameter',
    nominal_mm: 20.0,
    tolerance_plus_mm: 0.05,
    tolerance_minus_mm: 0.05,
    probe_spec: buildFaiProbeSpecFromRow('bore_diameter', 20.0, 'G54', 'X'),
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

function faiCard(state, { fmt, date }) {
  const idle = state.status?.connected && !state.status?.stale && state.status?.report?.state === 'Idle';
  const reports = Array.isArray(state.faiReports) ? state.faiReports : [];
  const cutters = (state.toolLibrary || []).filter(t => t.number >= 1 && t.number <= 99).sort((a, b) => a.number - b.number);
  const defaultWearTool = state.status?.report?.tool?.[0] >= 1 && state.status?.report?.tool?.[0] <= 99
    ? state.status.report.tool[0]
    : (cutters[0]?.number || 1);

  const reportsMarkup = reports.length ? reports.slice(0, 6).map(rep => `
    <div class="metro-fai-report">
      <div class="panel-head">
        <div>
          <strong>${esc(rep.name)}</strong>
          ${rep.part_number ? `<span class="badge neutral">${esc(rep.part_number)}</span>` : ''}
        </div>
        <div class="actions">
          <span class="badge ${rep.passed ? '' : 'bad'}">${rep.passed ? 'PASS' : 'FAIL'} · ${rep.pass_count}/${rep.pass_count + rep.fail_count}</span>
          <button type="button" class="quiet" data-action="export-fai-csv" data-report-id="${esc(rep.id)}">Export CSV</button>
          <button type="button" class="quiet" data-action="export-fai-md" data-report-id="${esc(rep.id)}">Export MD</button>
          <small class="fine">${esc(date(rep.completed_at || rep.created_at))}</small>
        </div>
      </div>
      <div class="table-wrap"><table>
        <thead><tr><th>Feature</th><th>Kind</th><th>Nominal</th><th>Measured</th><th>Deviation</th><th>Tol (−/+)</th><th>Radial Comp</th><th>Result</th></tr></thead>
        <tbody>${(rep.features || []).map((f, idx) => {
          const hasComp = Number.isFinite(f.suggested_radial_comp_mm) && Math.abs(f.suggested_radial_comp_mm) >= 0.0005 && cutters.length > 0;
          const compSelectId = `fai-comp-tool-${esc(rep.id)}-${idx}`;
          const compAction = hasComp
            ? `<div class="actions">
                <select id="${compSelectId}" class="fai-comp-tool-sel" aria-label="Cutter for wear comp">${cutters.map(c => `<option value="${esc(c.number)}" ${c.number === defaultWearTool ? 'selected' : ''}>T${esc(c.number)}</option>`).join('')}</select>
                <button type="button" class="secondary" data-action="apply-fai-wear-comp" data-tool-select="${compSelectId}" data-radial-comp="${esc(f.suggested_radial_comp_mm)}">Apply comp</button>
              </div>`
            : '';
          return `<tr>
          <td><strong>${esc(f.name)}</strong>${f.error ? `<span class="job-error">${esc(f.error)}</span>` : ''}</td>
          <td class="mono">${esc(f.kind)}</td>
          <td class="mono">${fmt(f.nominal_mm, 3)}</td>
          <td class="mono">${fmt(f.measured_mm, 3)}</td>
          <td class="mono ${f.pass ? 'good' : 'bad'}">${f.deviation_mm >= 0 ? '+' : ''}${fmt(f.deviation_mm, 4)}</td>
          <td class="mono">−${fmt(f.tolerance_minus_mm, 3)} / +${fmt(f.tolerance_plus_mm, 3)}</td>
          <td class="mono">${f.suggested_radial_comp_mm >= 0 ? '+' : ''}${fmt(f.suggested_radial_comp_mm, 4)} mm${compAction}</td>
          <td><span class="badge ${f.pass ? '' : 'bad'}">${f.pass ? 'Pass' : 'Fail'}</span></td>
        </tr>`;
        }).join('')}</tbody>
      </table></div>
    </div>
  `).join('') : '<div class="empty"><strong>No FAI reports yet</strong>Build features visually below and run a first-article inspection to verify machined bores, bosses, webs, and pockets.</div>';

  const parsedFeatures = parseFaiDraftList(state.faiFeaturesDraft || SAMPLE_FAI_FEATURES_JSON);
  const visualRows = Array.isArray(parsedFeatures)
    ? `<div class="fai-builder-list" id="fai-visual-builder">
        ${parsedFeatures.map((f, idx) => {
          const kind = f.kind || 'bore_diameter';
          const axis = f.probe_spec?.axis || 'X';
          const wcs = f.probe_spec?.wcs || 'G54';
          const needsAxis = kind === 'pocket_width' || kind === 'web_width';
          return `<div class="fai-feature-row" data-fai-row="${idx}">
            <div class="fai-feature-head">
              <strong>Feature ${idx + 1}</strong>
              <button type="button" class="quiet" data-action="fai-remove-feature" data-index="${idx}" ${parsedFeatures.length <= 1 ? 'disabled' : ''}>Remove</button>
            </div>
            <div class="form-grid three">
              <div><label>Name</label><input type="text" data-fai-field="name" value="${esc(f.name || '')}" required></div>
              <div><label>Kind</label><select data-fai-field="kind">${FAI_KINDS.map(([id, label]) => `<option value="${id}" ${kind === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}</select></div>
              <div><label>WCS</label><select data-fai-field="wcs">${WCS_OPTIONS.map(w => `<option value="${w}" ${wcs === w ? 'selected' : ''}>${w}</option>`).join('')}</select></div>
            </div>
            <div class="form-grid three">
              <div><label>Nominal (mm)</label><input type="number" step="0.001" data-fai-field="nominal_mm" value="${esc(f.nominal_mm ?? 20)}"></div>
              <div><label>+Tol (mm)</label><input type="number" min="0" step="0.001" data-fai-field="tolerance_plus_mm" value="${esc(f.tolerance_plus_mm ?? 0.05)}"></div>
              <div><label>−Tol (mm)</label><input type="number" min="0" step="0.001" data-fai-field="tolerance_minus_mm" value="${esc(f.tolerance_minus_mm ?? 0.05)}"></div>
            </div>
            ${needsAxis ? `<div class="form-grid"><div><label>Axis</label><select data-fai-field="axis"><option value="X" ${axis === 'X' ? 'selected' : ''}>X axis</option><option value="Y" ${axis === 'Y' ? 'selected' : ''}>Y axis</option></select></div></div>` : ''}
          </div>`;
        }).join('')}
        <div class="actions">
          <button type="button" class="secondary" data-action="fai-add-feature">+ Add feature</button>
          <button type="button" class="quiet" data-action="load-sample-fai">Reset sample features</button>
        </div>
      </div>`
    : '<p class="fine">Custom JSON active below (fix JSON syntax to re-enable visual builder).</p>';

  return `<section class="panel" aria-labelledby="metro-fai-title">
    <div class="panel-head">
      <h2 id="metro-fai-title">First-Article Inspection (FAI)</h2>
      <span class="badge neutral">${reports.length} reports</span>
    </div>
    ${reportsMarkup}
    <details class="section-space" id="fai-runner-details" ${reports.length === 0 ? 'open' : ''}>
      <summary>Run a new First-Article Inspection plan</summary>
      <form id="fai-run-form" class="section-space">
        <div class="form-grid">
          <div>
            <label for="fai-name">Inspection plan name</label>
            <input id="fai-name" name="name" type="text" value="Motor Mount First Article" required>
          </div>
          <div>
            <label for="fai-part-number">Part number (optional)</label>
            <input id="fai-part-number" name="part_number" type="text" placeholder="e.g. MM-204-REV-B">
          </div>
        </div>
        ${visualRows}
        <details class="section-space" id="fai-json-details">
          <summary>Advanced: edit raw features JSON</summary>
          <div class="field">
            <label for="fai-features-json">Features JSON array</label>
            <textarea id="fai-features-json" name="features_json" rows="8" spellcheck="false" required>${esc(state.faiFeaturesDraft || SAMPLE_FAI_FEATURES_JSON)}</textarea>
          </div>
        </details>
        <div class="actions section-space">
          <button type="submit" ${idle ? '' : 'disabled'}>Run FAI inspection</button>
        </div>
      </form>
    </details>
  </section>`;
}

function surfaceMapCard(state, { fmt, date }) {
  const idle = state.status?.connected && !state.status?.stale && state.status?.report?.state === 'Idle';
  const maps = Array.isArray(state.surfaceMaps) ? state.surfaceMaps : [];
  const selectedId = state.selectedSurfaceMapId && maps.some(m => m.id === state.selectedSurfaceMapId)
    ? state.selectedSurfaceMapId
    : maps[0]?.id || '';
  const selectedMap = maps.find(m => m.id === selectedId) || null;
  const review = state.surfaceMapReview;
  const warp = state.surfaceWarpResult;

  const reviewBox = review ? `<div class="probe-review-box section-space">
    <div class="panel-head">
      <h3>Reviewed surface map plan</h3>
      <span class="badge warn">Expires ${esc(date(review.expires_at))}</span>
    </div>
    <dl class="kv">
      <dt>Grid</dt><dd class="mono">${esc(review.spec?.nx)} × ${esc(review.spec?.ny)} (${esc(review.total_points)} probe points)</dd>
      <dt>Area (${esc(review.spec?.wcs)})</dt><dd class="mono">(${fmt(review.spec?.origin_x_mm, 1)}, ${fmt(review.spec?.origin_y_mm, 1)}) · ${fmt(review.spec?.width_x_mm, 1)} × ${fmt(review.spec?.height_y_mm, 1)} mm</dd>
      <dt>Est. duration</dt><dd class="mono">${Math.round(review.estimated_duration_sec || 0)} s</dd>
      <dt>Active tool</dt><dd class="mono">T${esc(review.active_tool)} (TLO ${fmt(review.tlo_mm, 3)} mm)</dd>
    </dl>
    <label class="inline-check section-space">
      <input id="surface-run-confirm" type="checkbox">
      <span>The 3D probe is installed, the area is clear, and the machine is safe for motion.</span>
    </label>
    <div class="actions">
      <button type="button" id="surface-run-submit" data-action="run-surface-map" disabled>Run surface probe</button>
      <button type="button" class="secondary" data-action="clear-surface-review">Discard review</button>
    </div>
  </div>` : '';

  const mapStats = selectedMap ? `<div class="metro-kpi-grid section-space">
    <div class="metric"><div class="metric-label">Min Z</div><div class="metric-value">${fmt(selectedMap.min_z_mm, 4)}<span class="metric-unit">mm</span></div></div>
    <div class="metric"><div class="metric-label">Max Z</div><div class="metric-value">${fmt(selectedMap.max_z_mm, 4)}<span class="metric-unit">mm</span></div></div>
    <div class="metric"><div class="metric-label">Total Range (Runout)</div><div class="metric-value">${fmt(selectedMap.range_z_mm, 4)}<span class="metric-unit">mm</span></div></div>
  </div>` : '';

  const warpOutput = warp ? `<div class="result section-space">
    <div class="panel-head">
      <strong>G-code warped to surface map</strong>
      <div class="actions">
        <button type="button" class="secondary" data-action="copy-warped-gcode">Copy G-code</button>
        <button type="button" class="secondary" data-action="download-warped-gcode">Download .nc</button>
      </div>
    </div>
    <dl class="kv">
      <dt>Lines</dt><dd class="mono">${esc(warp.report?.original_lines)} → ${esc(warp.report?.output_lines)}</dd>
      <dt>Subdivided moves</dt><dd class="mono">${esc(warp.report?.subdivided_moves)}</dd>
      <dt>Warped Z points</dt><dd class="mono">${esc(warp.report?.warped_points)}</dd>
      <dt>Z offset range</dt><dd class="mono">${fmt(warp.report?.min_offset_mm, 4)} to ${fmt(warp.report?.max_offset_mm, 4)} mm</dd>
    </dl>
    <details><summary>Preview warped G-code</summary><pre>${esc((warp.program || '').slice(0, 8000))}</pre></details>
  </div>` : '';

  return `<section class="panel" aria-labelledby="metro-surface-title">
    <div class="panel-head">
      <h2 id="metro-surface-title">Z Auto-Leveling Surface Maps &amp; G-code Warping</h2>
      <span class="badge neutral">${maps.length} maps</span>
    </div>
    <div class="grid equal">
      <div>
        <h3>Probe new height map</h3>
        <form id="surface-map-review-form">
          <div class="form-grid three">
            <div>
              <label for="sm-wcs">WCS</label>
              <select id="sm-wcs" name="wcs">${WCS_OPTIONS.map(w => `<option value="${w}">${w}</option>`).join('')}</select>
            </div>
            <div>
              <label for="sm-ox">Origin X (mm)</label>
              <input id="sm-ox" name="origin_x_mm" type="number" step="0.5" value="0" required>
            </div>
            <div>
              <label for="sm-oy">Origin Y (mm)</label>
              <input id="sm-oy" name="origin_y_mm" type="number" step="0.5" value="0" required>
            </div>
            <div>
              <label for="sm-wx">Width X (mm)</label>
              <input id="sm-wx" name="width_x_mm" type="number" min="1" max="400" step="1" value="80" required>
            </div>
            <div>
              <label for="sm-hy">Length Y (mm)</label>
              <input id="sm-hy" name="height_y_mm" type="number" min="1" max="400" step="1" value="60" required>
            </div>
            <div>
              <label for="sm-ref-mode">Reference Z</label>
              <select id="sm-ref-mode" name="reference_z_mode">
                <option value="origin">Origin corner</option>
                <option value="mean">Surface mean</option>
                <option value="zero">Absolute zero</option>
              </select>
            </div>
            <div>
              <label for="sm-nx">Columns (NX)</label>
              <input id="sm-nx" name="nx" type="number" min="2" max="25" step="1" value="5" required>
            </div>
            <div>
              <label for="sm-ny">Rows (NY)</label>
              <input id="sm-ny" name="ny" type="number" min="2" max="25" step="1" value="4" required>
            </div>
            <div>
              <label for="sm-clearance">Clearance Z (mm)</label>
              <input id="sm-clearance" name="clearance_z_mm" type="number" min="0.5" max="50" step="0.5" value="3" required>
            </div>
            <div>
              <label for="sm-depth">Search depth (mm)</label>
              <input id="sm-depth" name="search_depth_mm" type="number" min="0.5" max="25" step="0.5" value="5" required>
            </div>
            <div>
              <label for="sm-feed">Feed (mm/min)</label>
              <input id="sm-feed" name="feed_mm_min" type="number" min="10" max="300" step="5" value="60" required>
            </div>
          </div>
          <div class="actions">
            <button type="submit" ${idle ? '' : 'disabled'}>Review surface map</button>
          </div>
        </form>
        ${reviewBox}
      </div>

      <div>
        <div class="panel-head">
          <h3>2D Elevation Heatmap</h3>
          ${maps.length ? `<select id="metro-surface-select" aria-label="Select surface map">
            ${maps.map(m => `<option value="${esc(m.id)}" ${m.id === selectedId ? 'selected' : ''}>${esc(m.wcs)} · ${m.nx}×${m.ny} · Δ${fmt(m.range_z_mm, 3)} mm (${esc(date(m.created_at))})</option>`).join('')}
          </select>` : ''}
        </div>
        <div class="metro-heatmap-box">${surfaceHeatmapSVG(selectedMap, { idPrefix: 'metro' })}</div>
        ${mapStats}
      </div>
    </div>

    <form id="surface-warp-form" class="section-space">
      <h3>Warp G-code to probed surface</h3>
      <div class="form-grid">
        <div>
          <label for="warp-max-seg">Max XY segment length (mm)</label>
          <input id="warp-max-seg" name="max_segment_mm" type="number" min="0.25" max="20" step="0.25" value="2.0" required>
        </div>
        <div>
          <label>Selected surface map</label>
          <p class="mono">${selectedMap ? `${esc(selectedMap.id.slice(0, 12))} · ${esc(selectedMap.wcs)} (${selectedMap.nx}×${selectedMap.ny})` : 'Probe a surface map first'}</p>
        </div>
      </div>
      <div class="field">
        <label for="warp-program">G-code program to warp</label>
        <textarea id="warp-program" name="program" rows="5" spellcheck="false" placeholder="G21 G90 G54&#10;G0 X5 Y5 Z3&#10;G1 Z-0.1 F100&#10;G1 X75 Y55 F300&#10;G0 Z3&#10;M30">${esc(state.surfaceWarpDraft || '')}</textarea>
      </div>
      <div class="actions">
        <button type="submit" ${selectedMap ? '' : 'disabled'}>Warp G-code</button>
      </div>
    </form>
    ${warpOutput}
  </section>`;
}

export function metrologyView(state, helpers) {
  return `<div class="metrology-console">
    ${faiCard(state, helpers)}
    ${stockAngleCard(state, helpers)}
    ${surfaceMapCard(state, helpers)}
  </div>`;
}
