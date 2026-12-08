const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const MATERIALS = [
  ['aluminum_6061', 'Aluminum 6061-T6'],
  ['aluminum_7075', 'Aluminum 7075-T6'],
  ['brass', 'Brass 360'],
  ['delrin', 'Delrin / Acetal'],
  ['acrylic', 'Cast Acrylic'],
  ['fr4', 'FR4 / Fiberglass'],
  ['hardwood', 'Hardwood'],
];

const RESOLUTIONS = [
  ['0.5', '0.50 mm (balanced)'],
  ['0.35', '0.35 mm (high detail)'],
  ['1.0', '1.00 mm (fast)'],
];

const TOOL_KINDS = [
  ['endmill', 'Flat Endmill'],
  ['ballnose', 'Ballnose'],
  ['chamfer', 'Chamfer Mill'],
  ['vbit', 'V-Bit'],
  ['drill', 'Twist Drill'],
  ['facemill', 'Face Mill'],
];

const FALLBACK_PRESETS = [
  { id: 'smw_toe_clamp', name: 'SMW M6 Low-Profile Toe Clamp', kind: 'toe_clamp', size: [38, 25, 12], requires_m6_hole: true, description: 'Low-profile M6 toe clamp for securing plate stock directly to the SMW fixture plate.' },
  { id: 'step_clamp', name: 'M6 Step Clamp Assembly', kind: 'step_clamp', size: [65, 24, 28], requires_m6_hole: true, description: 'Stepped strap clamp, stud, and nut assembly for tall or irregular workpieces.' },
  { id: 'locating_pin', name: 'SMW M6 Dowel / Work Stop Pin', kind: 'locating_pin', size: [12, 12, 18], requires_m6_hole: true, description: 'M6 locating dowel or repeatable work-stop pin threaded into the SMW fixture plate.' },
  { id: 'spoilboard', name: 'MDF / HDPE Sacrificial Spoilboard', kind: 'spoilboard', size: [300, 200, 12], requires_m6_hole: false, description: 'Sacrificial MDF or HDPE spoilboard mounted atop the fixture plate for through-cuts.' },
  { id: 'tape_bed', name: 'Tape & CA Glue Fixture Plate', kind: 'tape_bed', size: [200, 150, 0.5], requires_m6_hole: false, description: 'Painter\'s tape and cyanoacrylate adhesive holding layer for thin sheet stock.' },
  { id: 'soft_jaw_pair', name: 'Machinable Aluminum Soft Jaw Block', kind: 'soft_jaw', size: [100, 25, 30], requires_m6_hole: false, description: 'Machinable 6061 aluminum soft jaw block for custom pocketed workholding.' },
];

function formatDuration(sec) {
  if (!Number.isFinite(sec) || sec <= 0) return '0s';
  const total = Math.round(sec);
  if (total < 60) return `${total}s`;
  const m = Math.floor(total / 60);
  const s = total % 60;
  if (m < 60) return `${m}m ${String(s).padStart(2, '0')}s`;
  const h = Math.floor(m / 60);
  return `${h}h ${String(m % 60).padStart(2, '0')}m`;
}

// Generate a multi-feature aluminum pocket + circular boss + chamfer G-code program
// sized inside the current stock footprint so 3D material removal looks crisp immediately.
export function buildShowcaseGCode(setup) {
  const [sx, sy, sz] = setup?.stock?.size || [120, 80, 20];
  const origin = setup?.work_origin?.position || [93, 71, 63.2];
  const pose = setup?.stock?.pose?.position || [153, 111, 43.2];
  // Express stock bounds relative to G54 work origin (assuming parallel axes).
  const minX = (pose[0] - sx / 2) - origin[0];
  const minY = (pose[1] - sy / 2) - origin[1];
  const cx = minX + sx / 2;
  const cy = minY + sy / 2;
  const topZ = (pose[2] + sz) - origin[2];

  const padX = Math.max(10, sx * 0.14);
  const padY = Math.max(10, sy * 0.16);
  const x0 = minX + padX, x1 = minX + sx - padX;
  const y0 = minY + padY, y1 = minY + sy - padY;
  const bossR = Math.max(6, Math.min(sx, sy) * 0.14);
  const ringR = bossR + 5.5;
  const safeZ = (topZ + 6).toFixed(2);
  const z1 = (topZ - 2.0).toFixed(2);
  const z2 = (topZ - 4.0).toFixed(2);
  const z3 = (topZ - 6.0).toFixed(2);
  const zBoss = (topZ - 1.2).toFixed(2);
  const f = v => v.toFixed(2);

  const lines = [
    '(CNCdeck Showcase · 6061 Pocket, Circular Boss & Step Terrace)',
    'G21 G90 G17 G54',
    'M3 S12000',
    `G0 Z${safeZ}`,
  ];

  // Outer stepped pocket (2 depth passes with raster clearing + perimeter finish).
  const stepOver = 3.2;
  for (const [passIdx, zStr] of [[0, z1], [1, z2]]) {
    const inset = passIdx * 4.0;
    const px0 = x0 + inset, px1 = x1 - inset;
    const py0 = y0 + inset, py1 = y1 - inset;
    lines.push(`(Pocket pass ${passIdx + 1} at Z${zStr})`);
    lines.push(`G0 X${f(px0)} Y${f(py0)}`);
    lines.push(`G1 Z${zStr} F140`);
    let dir = 1;
    for (let y = py0; y <= py1 + 0.01; y += stepOver) {
      const yy = Math.min(y, py1);
      // Skirt around central boss zone.
      const dy = Math.abs(yy - cy);
      if (dy < ringR && px0 < cx - ringR && px1 > cx + ringR) {
        const dx = Math.sqrt(Math.max(0, ringR * ringR - dy * dy));
        const lx = cx - dx, rx = cx + dx;
        if (dir > 0) {
          lines.push(`G1 X${f(lx)} Y${f(yy)} F480`);
          lines.push(`G0 Z${safeZ}`);
          lines.push(`G0 X${f(rx)} Y${f(yy)}`);
          lines.push(`G1 Z${zStr} F140`);
          lines.push(`G1 X${f(px1)} Y${f(yy)} F480`);
        } else {
          lines.push(`G1 X${f(rx)} Y${f(yy)} F480`);
          lines.push(`G0 Z${safeZ}`);
          lines.push(`G0 X${f(lx)} Y${f(yy)}`);
          lines.push(`G1 Z${zStr} F140`);
          lines.push(`G1 X${f(px0)} Y${f(yy)} F480`);
        }
      } else {
        lines.push(`G1 X${f(dir > 0 ? px1 : px0)} Y${f(yy)} F480`);
      }
      dir = -dir;
    }
    // Perimeter finish contour.
    lines.push(`G1 X${f(px0)} Y${f(py0)} F380`);
    lines.push(`G1 X${f(px1)} Y${f(py0)} F380`);
    lines.push(`G1 X${f(px1)} Y${f(py1)} F380`);
    lines.push(`G1 X${f(px0)} Y${f(py1)} F380`);
    lines.push(`G1 X${f(px0)} Y${f(py0)} F380`);
    lines.push(`G0 Z${safeZ}`);
  }

  // Circular moat around the central boss using full G2 arcs.
  lines.push('(Circular boss profile with G2 arcs)');
  lines.push(`G0 X${f(cx - ringR)} Y${f(cy)}`);
  lines.push(`G1 Z${z3} F130`);
  lines.push(`G2 X${f(cx + ringR)} Y${f(cy)} I${f(ringR)} J0 F360`);
  lines.push(`G2 X${f(cx - ringR)} Y${f(cy)} I${f(-ringR)} J0 F360`);
  lines.push(`G0 Z${safeZ}`);

  // Light skim across boss crown + corner counterbores.
  lines.push('(Boss crown face & corner counterbores)');
  lines.push(`G0 X${f(cx - bossR * 0.45)} Y${f(cy)}`);
  lines.push(`G1 Z${zBoss} F130`);
  lines.push(`G3 X${f(cx + bossR * 0.45)} Y${f(cy)} I${f(bossR * 0.45)} J0 F320`);
  lines.push(`G3 X${f(cx - bossR * 0.45)} Y${f(cy)} I${f(-bossR * 0.45)} J0 F320`);
  lines.push(`G0 Z${safeZ}`);

  const corners = [
    [minX + padX * 0.55, minY + padY * 0.55],
    [minX + sx - padX * 0.55, minY + padY * 0.55],
    [minX + sx - padX * 0.55, minY + sy - padY * 0.55],
    [minX + padX * 0.55, minY + sy - padY * 0.55],
  ];
  for (const [bx, by] of corners) {
    lines.push(`G0 X${f(bx)} Y${f(by)}`);
    lines.push(`G1 Z${z3} F120`);
    lines.push(`G0 Z${safeZ}`);
  }
  lines.push('M5');
  lines.push('M30');
  return lines.join('\n');
}

// Build a triangle mesh representing the nominal target part in stock-local coordinates
// so the CAD-vs-Cut heatmap can be demonstrated in 1 click without importing an external STL.
function buildDemoTargetMesh(stockSize) {
  const [sx, sy, sz] = stockSize || [120, 80, 20];
  const positions = [];
  const indices = [];
  const addQuad = (x0, y0, x1, y1, z) => {
    const base = positions.length / 3;
    positions.push(
      x0, y0, z,
      x1, y0, z,
      x1, y1, z,
      x0, y1, z,
    );
    indices.push(base, base + 1, base + 2, base, base + 2, base + 3);
  };
  const halfX = sx / 2, halfY = sy / 2;
  const padX = Math.max(10, sx * 0.14);
  const padY = Math.max(10, sy * 0.16);
  const ix0 = -halfX + padX, ix1 = halfX - padX;
  const iy0 = -halfY + padY, iy1 = halfY - padY;

  // Rim border at full stock height.
  addQuad(-halfX, -halfY, halfX, iy0, sz);
  addQuad(-halfX, iy1, halfX, halfY, sz);
  addQuad(-halfX, iy0, ix0, iy1, sz);
  addQuad(ix1, iy0, halfX, iy1, sz);

  // Outer pocket terrace at sz - 2.0 and inner floor at sz - 4.0.
  const inset = 4.0;
  addQuad(ix0, iy0, ix1, iy0 + inset, sz - 2.0);
  addQuad(ix0, iy1 - inset, ix1, iy1, sz - 2.0);
  addQuad(ix0, iy0 + inset, ix0 + inset, iy1 - inset, sz - 2.0);
  addQuad(ix1 - inset, iy0 + inset, ix1, iy1 - inset, sz - 2.0);
  addQuad(ix0 + inset, iy0 + inset, ix1 - inset, iy1 - inset, sz - 4.0);

  // Central circular boss target at sz - 1.2 (leaves crisp in-tolerance + undercut ring contrast).
  const bossR = Math.max(6, Math.min(sx, sy) * 0.14);
  const segs = 28;
  const centerIdx = positions.length / 3;
  positions.push(0, 0, sz - 1.2);
  for (let i = 0; i <= segs; i++) {
    const a = (i / segs) * Math.PI * 2;
    positions.push(Math.cos(a) * bossR, Math.sin(a) * bossR, sz - 1.2);
  }
  for (let i = 0; i < segs; i++) {
    indices.push(centerIdx, centerIdx + 1 + i, centerIdx + 2 + i);
  }
  return { positions, indices };
}

function plateFromLocal(pose, lx, ly, lz) {
  const yaw = (pose?.yaw_degrees || 0) * Math.PI / 180;
  const c = Math.cos(yaw), s = Math.sin(yaw);
  const p = pose?.position || [0, 0, 0];
  return [p[0] + c * lx - s * ly, p[1] + s * lx + c * ly, p[2] + lz];
}

// Estimate active tool plate position for a snapshot frame by locating the centroid
// of cells removed since the previous frame (or using snap.tool_plate_mm when provided).
function snapshotToolPlatePosition(grid, snap, prevHeights) {
  if (Array.isArray(snap?.tool_plate_mm) && snap.tool_plate_mm.length >= 3) {
    return snap.tool_plate_mm;
  }
  const h = snap?.heights_mm || snap?.heights;
  const nx = grid?.nx | 0, ny = grid?.ny | 0;
  const stockSize = grid?.stock_size_mm || grid?.stock_size;
  const stockPose = grid?.stock_pose;
  if (!h || !nx || !ny || !stockSize || !stockPose) return null;
  const [sx, sy, sz] = stockSize;
  const dx = grid.dx_mm || grid.dx || (sx / nx);
  const dy = grid.dy_mm || grid.dy || (sy / ny);
  let sumX = 0, sumY = 0, minZ = sz, count = 0;
  for (let iy = 0; iy < ny; iy++) {
    const rowOff = iy * nx;
    for (let ix = 0; ix < nx; ix++) {
      const idx = rowOff + ix;
      const prev = prevHeights ? prevHeights[idx] : sz;
      const cur = h[idx];
      if (prev - cur > 0.05) {
        sumX += -sx * 0.5 + (ix + 0.5) * dx;
        sumY += -sy * 0.5 + (iy + 0.5) * dy;
        if (cur < minZ) minZ = cur;
        count++;
      }
    }
  }
  if (!count) return null;
  return plateFromLocal(stockPose, sumX / count, sumY / count, minZ);
}

export function mountCutSimAndWorkholding(root, ctx) {
  let simResult = null;
  let viewMode = 'material'; // 'material' | 'heatmap' | 'uncut'
  let playing = false;
  let playTimer = null;
  let frameIndex = 0;
  let presets = FALLBACK_PRESETS;
  let selectedPresetId = FALLBACK_PRESETS[0].id;
  let disposed = false;

  root.innerHTML = `
    <section class="ws-card ws-cutsim-card" id="ws-cutsim-panel" aria-labelledby="ws-cutsim-title">
      <div class="ws-cutsim-head">
        <div>
          <h2 id="ws-cutsim-title">3D Cut Simulation &amp; CAD Diff</h2>
          <p>Carve the 3D stock billet step-by-step, check Carvera Air cutting limits, and inspect CAD-vs-Cut deviation heatmaps.</p>
        </div>
        <div class="actions">
          <button type="button" class="secondary" id="ws-cutsim-showcase">Load showcase pocket G-code</button>
          <button type="button" id="ws-cutsim-run">Simulate 3D Cut</button>
        </div>
      </div>

      <div class="ws-cutsim-controls">
        <div>
          <label for="ws-cutsim-material">Material</label>
          <select id="ws-cutsim-material">
            ${MATERIALS.map(([id, label]) => `<option value="${id}">${esc(label)}</option>`).join('')}
          </select>
        </div>
        <div>
          <label for="ws-cutsim-res">Grid resolution</label>
          <select id="ws-cutsim-res">
            ${RESOLUTIONS.map(([v, label]) => `<option value="${v}">${esc(label)}</option>`).join('')}
          </select>
        </div>
        <div>
          <label for="ws-cutsim-tool-kind">Default cutter</label>
          <select id="ws-cutsim-tool-kind">
            ${TOOL_KINDS.map(([id, label]) => `<option value="${id}">${esc(label)}</option>`).join('')}
          </select>
        </div>
        <div>
          <label for="ws-cutsim-tool-dia">Diameter (mm)</label>
          <input id="ws-cutsim-tool-dia" type="number" min="0.5" max="50" step="0.125" value="6">
        </div>
        <div>
          <label for="ws-cutsim-target">CAD target diff</label>
          <select id="ws-cutsim-target">
            <option value="demo">Demo showcase CAD target</option>
            <option value="none">None (stock cut only)</option>
          </select>
        </div>
        <div>
          <label for="ws-cutsim-tol">Tolerance (± mm)</label>
          <input id="ws-cutsim-tol" type="number" min="0.01" max="5" step="0.01" value="0.05">
        </div>
      </div>

      <details class="ws-cutsim-code-details" id="ws-cutsim-code-details">
        <summary>Simulation G-code program</summary>
        <label for="ws-cutsim-program" class="sr-only">Simulation G-code</label>
        <textarea id="ws-cutsim-program" rows="6" spellcheck="false" placeholder="Paste G-code or click Load showcase pocket G-code…"></textarea>
      </details>

      <div id="ws-cutsim-error" class="ws-problem" role="alert" hidden></div>

      <div id="ws-cutsim-results" hidden>
        <div class="ws-cutsim-kpis" id="ws-cutsim-kpis"></div>

        <div class="ws-cutsim-toolbar">
          <div class="ws-cutsim-modes" role="group" aria-label="3D stock display mode">
            <button type="button" class="secondary" data-cutsim-mode="material" aria-pressed="true">Machined Stock</button>
            <button type="button" class="secondary" data-cutsim-mode="heatmap" aria-pressed="false" disabled>CAD-vs-Cut Heatmap</button>
            <button type="button" class="secondary" data-cutsim-mode="uncut" aria-pressed="false">Uncut Stock</button>
          </div>
          <div class="ws-heatmap-legend" id="ws-heatmap-legend" hidden>
            <span><i class="ws-hm-swatch ws-hm-ok"></i>In tolerance</span>
            <span><i class="ws-hm-swatch ws-hm-gouge"></i>Gouge</span>
            <span><i class="ws-hm-swatch ws-hm-uncut"></i>Uncut</span>
          </div>
        </div>

        <div class="ws-cutsim-cad-summary" id="ws-cutsim-cad-summary" hidden></div>

        <div class="ws-playback-bar" id="ws-playback-bar">
          <button type="button" id="ws-cutsim-play" aria-label="Play cut animation">▶ Play</button>
          <input type="range" id="ws-cutsim-scrubber" min="0" max="0" step="1" value="0" aria-label="Cut timeline scrubber">
          <span class="ws-playback-status mono" id="ws-cutsim-frame-label">Final cut</span>
        </div>

        <div id="ws-cutsim-warnings"></div>
      </div>
    </section>

    <section class="ws-card ws-workholding-card" id="ws-workholding-panel" aria-labelledby="ws-workholding-title">
      <div class="ws-cutsim-head">
        <div>
          <h2 id="ws-workholding-title">Workholding fixtures</h2>
          <p>Place SMW toe clamps, step clamps, locating pins, spoilboards, tape beds, or soft jaws directly onto the 3D fixture plate.</p>
        </div>
      </div>
      <div class="ws-wh-add-grid">
        <div>
          <label for="ws-wh-preset">Fixture preset</label>
          <select id="ws-wh-preset"></select>
        </div>
        <div>
          <label for="ws-wh-hole">SMW M6 hole (optional)</label>
          <select id="ws-wh-hole"><option value="">Custom plate XY</option></select>
        </div>
        <div>
          <label for="ws-wh-x">Plate X (mm)</label>
          <input id="ws-wh-x" type="number" step="1" value="70">
        </div>
        <div>
          <label for="ws-wh-y">Plate Y (mm)</label>
          <input id="ws-wh-y" type="number" step="1" value="110">
        </div>
        <div>
          <label for="ws-wh-yaw">Yaw (°)</label>
          <input id="ws-wh-yaw" type="number" step="15" min="-360" max="360" value="0">
        </div>
        <div class="ws-wh-add-btn">
          <button type="button" class="secondary" id="ws-wh-add">Add fixture</button>
        </div>
      </div>
      <p class="fine" id="ws-wh-preset-desc"></p>
      <div id="ws-wh-list"></div>
    </section>
  `;

  const $ = sel => root.querySelector(sel);

  function stopPlayback() {
    playing = false;
    if (playTimer) {
      clearInterval(playTimer);
      playTimer = null;
    }
    const playBtn = $('#ws-cutsim-play');
    if (playBtn) playBtn.textContent = '▶ Play';
  }

  function updateModeButtons() {
    for (const btn of root.querySelectorAll('[data-cutsim-mode]')) {
      btn.setAttribute('aria-pressed', String(btn.dataset.cutsimMode === viewMode));
      if (btn.dataset.cutsimMode === 'heatmap') {
        btn.disabled = !simResult?.cad_diff;
      }
    }
    const legend = $('#ws-heatmap-legend');
    if (legend) legend.hidden = viewMode !== 'heatmap' || !simResult?.cad_diff;
  }

  function renderFrame(idx) {
    if (!simResult?.grid) return;
    const snaps = simResult.snapshots || [];
    const totalFrames = snaps.length;
    frameIndex = Math.max(0, Math.min(totalFrames, idx));

    const scrubber = $('#ws-cutsim-scrubber');
    if (scrubber) scrubber.value = String(frameIndex);

    const label = $('#ws-cutsim-frame-label');
    if (viewMode === 'uncut') {
      ctx.scene.clearDexelStock?.();
      ctx.syncSpindle?.();
      if (label) label.textContent = 'Uncut stock';
      return;
    }

    const isFinal = frameIndex >= totalFrames || totalFrames === 0;
    const grid = simResult.grid;
    const activeHeights = isFinal
      ? (grid.heights_mm || grid.heights)
      : (snaps[frameIndex]?.heights_mm || snaps[frameIndex]?.heights || grid.heights_mm || grid.heights);

    ctx.scene.renderDexelStock?.(grid, {
      mode: viewMode === 'heatmap' && simResult.cad_diff ? 'heatmap' : 'material',
      heights: activeHeights,
      cadDiff: simResult.cad_diff || null,
    });

    if (isFinal) {
      ctx.syncSpindle?.();
      const pct = Number.isFinite(simResult.removed_percent) ? simResult.removed_percent.toFixed(1) : '0.0';
      if (label) label.textContent = `Final · ${formatDuration(simResult.estimated_seconds)} · ${pct}% removed`;
    } else {
      const snap = snaps[frameIndex];
      const prevHeights = frameIndex > 0 ? (snaps[frameIndex - 1]?.heights_mm || snaps[frameIndex - 1]?.heights) : null;
      const toolPos = snapshotToolPlatePosition(grid, snap, prevHeights);
      if (toolPos) {
        ctx.scene.setSpindlePosition?.(toolPos, 'Run');
      }
      const pct = totalFrames > 0 ? Math.round(((frameIndex + 1) / totalFrames) * 100) : 100;
      const lineStr = snap.line ? `Line ${snap.line}` : `Step ${frameIndex + 1}/${totalFrames}`;
      const timeStr = Number.isFinite(snap.elapsed_seconds) ? ` · ${formatDuration(snap.elapsed_seconds)}` : '';
      if (label) label.textContent = `${lineStr}${timeStr} · ${pct}%`;
    }
  }

  function renderSimSummary() {
    if (!simResult) {
      $('#ws-cutsim-results').hidden = true;
      return;
    }
    $('#ws-cutsim-results').hidden = false;
    const warns = simResult.warnings || [];
    const blockers = warns.filter(w => w.severity === 'error' || w.severity === 'blocker').length;
    const removedCm3 = ((simResult.removed_volume_mm3 || 0) / 1000).toFixed(2);
    const kpis = [
      ['Removed', `${(simResult.removed_percent || 0).toFixed(1)}%`, `${removedCm3} cm³`],
      ['Peak MRR', `${(simResult.peak_mrr_mm3_per_sec || 0).toFixed(1)}`, 'mm³/s'],
      ['Peak Depth', `${(simResult.peak_depth_mm || 0).toFixed(2)}`, 'mm'],
      ['Peak Chip', `${(simResult.peak_chip_load_mm || 0).toFixed(3)}`, 'mm/tooth'],
      ['Est. Time', formatDuration(simResult.estimated_seconds), `${(simResult.move_stats || []).length} cut moves`],
      ['Warnings', String(warns.length), blockers ? `${blockers} critical` : 'Limits checked', blockers ? 'bad' : warns.length ? 'warn' : 'good'],
    ];
    $('#ws-cutsim-kpis').innerHTML = kpis.map(([k, val, sub, tone]) => `
      <div class="ws-cutsim-kpi${tone ? ' tone-' + tone : ''}">
        <span class="ws-cutsim-kpi-label">${esc(k)}</span>
        <strong class="ws-cutsim-kpi-val">${esc(val)}</strong>
        <small>${esc(sub)}</small>
      </div>
    `).join('');

    const cadBox = $('#ws-cutsim-cad-summary');
    if (simResult.cad_diff) {
      const cd = simResult.cad_diff;
      cadBox.hidden = false;
      cadBox.innerHTML = `
        <span class="badge">In tolerance: <strong>${(cd.in_tolerance_percent || 0).toFixed(1)}%</strong> (±${(cd.tolerance_mm || 0.05).toFixed(2)} mm)</span>
        <span class="badge ${cd.gouge_cells > 0 ? 'bad' : 'neutral'}">Gouges: <strong>${cd.gouge_cells || 0}</strong>${cd.max_gouge_mm > 0 ? ` (max ${cd.max_gouge_mm.toFixed(2)} mm)` : ''}</span>
        <span class="badge ${cd.uncut_cells > 0 ? 'warn' : 'neutral'}">Uncut: <strong>${cd.uncut_cells || 0}</strong>${cd.max_uncut_mm > 0 ? ` (max ${cd.max_uncut_mm.toFixed(2)} mm)` : ''}</span>
      `;
    } else {
      cadBox.hidden = true;
      cadBox.innerHTML = '';
    }

    const snaps = simResult.snapshots || [];
    const scrubber = $('#ws-cutsim-scrubber');
    scrubber.max = String(snaps.length);
    scrubber.disabled = snaps.length === 0;
    $('#ws-cutsim-play').disabled = snaps.length === 0;

    const warnRoot = $('#ws-cutsim-warnings');
    if (warns.length) {
      warnRoot.innerHTML = `<details class="ws-cutsim-warn-details" ${blockers > 0 ? 'open' : ''}>
        <summary>Cutting physics warnings (${warns.length})</summary>
        <ul class="ws-cutsim-warn-list">
          ${warns.slice(0, 25).map(w => `
            <li class="${w.severity === 'error' || w.severity === 'blocker' ? 'is-error' : 'is-warn'}">
              <span class="badge ${w.severity === 'error' || w.severity === 'blocker' ? 'bad' : 'warn'}">${esc(w.code || w.severity)}</span>
              <strong>Line ${esc(w.line)}</strong> — ${esc(w.message)}
            </li>
          `).join('')}
        </ul>
      </details>`;
    } else {
      warnRoot.innerHTML = '<div class="ws-note good">No Carvera Air cutting limit or rapid-into-stock warnings detected.</div>';
    }

    updateModeButtons();
    renderFrame(snaps.length);
  }

  async function runSimulation() {
    stopPlayback();
    const errEl = $('#ws-cutsim-error');
    errEl.hidden = true;
    const setup = ctx.getSetup();
    let program = $('#ws-cutsim-program').value.trim();
    if (!program) {
      const preflightProg = document.getElementById('ws-program')?.value?.trim();
      if (preflightProg) {
        program = preflightProg;
        $('#ws-cutsim-program').value = program;
      } else {
        program = buildShowcaseGCode(setup);
        $('#ws-cutsim-program').value = program;
      }
    }

    const material = $('#ws-cutsim-material').value;
    const resolution_mm = Number($('#ws-cutsim-res').value) || 0.5;
    const diameter_mm = Number($('#ws-cutsim-tool-dia').value) || 6;
    const kind = $('#ws-cutsim-tool-kind').value || 'endmill';
    const targetChoice = $('#ws-cutsim-target').value;
    const tolerance_mm = Number($('#ws-cutsim-tol').value) || 0.05;

    const payload = {
      program,
      material,
      resolution_mm,
      use_tool_library: true,
      default_tool: {
        number: 1,
        kind,
        diameter_mm,
        flute_length_mm: 16,
        stickout_mm: 24,
        flutes: 2,
      },
      max_snapshots: 40,
      tolerance_mm,
    };

    if (targetChoice === 'demo') {
      payload.target_mesh = buildDemoTargetMesh(setup?.stock?.size);
      payload.target_pose = setup?.stock?.pose || { position: [153, 111, 43.2], yaw_degrees: 0 };
    } else if (targetChoice && targetChoice !== 'none') {
      payload.target_model_id = targetChoice;
      payload.target_pose = setup?.stock?.pose || { position: [153, 111, 43.2], yaw_degrees: 0 };
    }

    const btn = $('#ws-cutsim-run');
    btn.disabled = true;
    btn.textContent = 'Simulating…';
    try {
      simResult = await ctx.api('/workspace/simulate-cut', 'POST', payload);
      viewMode = 'material';
      renderSimSummary();
      const stage = document.querySelector('.ws-stage');
      if (stage) stage.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    } catch (e) {
      errEl.textContent = e.message || String(e);
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
      btn.textContent = 'Simulate 3D Cut';
    }
  }

  function populatePresets() {
    const sel = $('#ws-wh-preset');
    sel.innerHTML = presets.map(p => `<option value="${esc(p.id)}" ${p.id === selectedPresetId ? 'selected' : ''}>${esc(p.name)} (${p.size.join('×')} mm)</option>`).join('');
    const current = presets.find(p => p.id === selectedPresetId) || presets[0];
    if (current) $('#ws-wh-preset-desc').textContent = current.description || '';
  }

  function populateHoles() {
    const holeSel = $('#ws-wh-hole');
    const holes = ctx.fixtureCatalog?.holes || [];
    const options = ['<option value="">Custom plate XY</option>'];
    // Offer a clean subset of well-spaced SMW M6 holes plus perimeter holes so the select stays fast.
    for (let i = 0; i < holes.length; i += 2) {
      const h = holes[i];
      options.push(`<option value="${esc(h.id)}">${esc(h.id)} (${h.position[0]}, ${h.position[1]} mm)</option>`);
    }
    holeSel.innerHTML = options.join('');
  }

  function renderFixtureList() {
    const setup = ctx.getSetup();
    const list = setup?.fixtures || [];
    const hostEl = $('#ws-wh-list');
    if (!list.length) {
      hostEl.innerHTML = '<p class="fine">No auxiliary workholding fixtures placed yet. Add a toe clamp, locating pin, or spoilboard above, then click Save setup.</p>';
      return;
    }
    hostEl.innerHTML = `<div class="ws-wh-items">${list.map((f, idx) => `
      <div class="ws-wh-item">
        <div>
          <strong>${esc(f.name)}</strong>
          <span class="badge neutral">${esc(f.kind.replaceAll('_', ' '))}</span>
          <small class="mono">${f.size.map(v => Number(v).toFixed(1)).join(' × ')} mm · (${f.pose.position.map(v => Number(v).toFixed(1)).join(', ')}) mm · ${Number(f.pose.yaw_degrees || 0).toFixed(0)}°${f.bolt_hole_id ? ' · ' + esc(f.bolt_hole_id) : ''}</small>
        </div>
        <button type="button" class="quiet" data-wh-remove="${idx}">Remove</button>
      </div>
    `).join('')}</div>`;
  }

  function syncModels(models) {
    const sel = $('#ws-cutsim-target');
    const currentVal = sel.value;
    const cached = (models || []).filter(m => m.mesh_available);
    sel.innerHTML = `
      <option value="demo">Demo showcase CAD target</option>
      <option value="none">None (stock cut only)</option>
      ${cached.map(m => `<option value="${esc(m.id)}">CAD: ${esc(m.name)}</option>`).join('')}
    `;
    if (Array.from(sel.options).some(o => o.value === currentVal)) sel.value = currentVal;
  }

  // Wire events inside root.
  root.addEventListener('click', event => {
    const btn = event.target.closest('button');
    if (!btn) return;
    if (btn.id === 'ws-cutsim-showcase') {
      const code = buildShowcaseGCode(ctx.getSetup());
      $('#ws-cutsim-program').value = code;
      const preflightProg = document.getElementById('ws-program');
      if (preflightProg && !preflightProg.value.trim()) preflightProg.value = code;
      $('#ws-cutsim-code-details').open = true;
      return;
    }
    if (btn.id === 'ws-cutsim-run') {
      runSimulation();
      return;
    }
    if (btn.dataset.cutsimMode) {
      stopPlayback();
      viewMode = btn.dataset.cutsimMode;
      updateModeButtons();
      renderFrame(frameIndex);
      return;
    }
    if (btn.id === 'ws-cutsim-play') {
      const snaps = simResult?.snapshots || [];
      if (!snaps.length) return;
      if (playing) {
        stopPlayback();
        return;
      }
      if (viewMode === 'uncut') {
        viewMode = 'material';
        updateModeButtons();
      }
      playing = true;
      btn.textContent = '⏸ Pause';
      if (frameIndex >= snaps.length) frameIndex = 0;
      renderFrame(frameIndex);
      playTimer = setInterval(() => {
        if (disposed || !playing) {
          stopPlayback();
          return;
        }
        frameIndex++;
        if (frameIndex > snaps.length) {
          stopPlayback();
          renderFrame(snaps.length);
          return;
        }
        renderFrame(frameIndex);
      }, 130);
      return;
    }
    if (btn.id === 'ws-wh-add') {
      const setup = ctx.getSetup();
      const preset = presets.find(p => p.id === $('#ws-wh-preset').value) || presets[0];
      if (!preset) return;
      const plateZ = setup?.plate?.size?.[2] ?? 17.8;
      const holeId = $('#ws-wh-hole').value;
      let x = Number($('#ws-wh-x').value);
      let y = Number($('#ws-wh-y').value);
      if (holeId) {
        const found = (ctx.fixtureCatalog?.holes || []).find(h => h.id === holeId);
        if (found) {
          x = found.position[0];
          y = found.position[1];
        }
      }
      const yaw = Number($('#ws-wh-yaw').value) || 0;
      const existing = Array.isArray(setup.fixtures) ? setup.fixtures : [];
      if (existing.length >= 32) {
        ctx.showError?.(new Error('At most 32 workholding fixtures are supported.'));
        return;
      }
      const item = {
        id: `${preset.kind}-${Date.now().toString(36).slice(-4)}-${existing.length + 1}`,
        name: preset.name,
        kind: preset.kind,
        pose: { position: [x, y, plateZ], yaw_degrees: yaw },
        size: [...preset.size],
        ...(holeId ? { bolt_hole_id: holeId } : {}),
        notes: preset.notes || '',
      };
      setup.fixtures = [...existing, item];
      renderFixtureList();
      ctx.onSetupMutated?.();
      return;
    }
    if (btn.dataset.whRemove !== undefined) {
      const setup = ctx.getSetup();
      const idx = Number(btn.dataset.whRemove);
      if (Array.isArray(setup.fixtures) && idx >= 0 && idx < setup.fixtures.length) {
        setup.fixtures.splice(idx, 1);
        renderFixtureList();
        ctx.onSetupMutated?.();
      }
    }
  });

  root.addEventListener('input', event => {
    if (event.target.id === 'ws-cutsim-scrubber') {
      stopPlayback();
      renderFrame(Number(event.target.value));
    }
  });

  root.addEventListener('change', event => {
    if (event.target.id === 'ws-wh-preset') {
      selectedPresetId = event.target.value;
      const current = presets.find(p => p.id === selectedPresetId);
      if (current) $('#ws-wh-preset-desc').textContent = current.description || '';
    }
    if (event.target.id === 'ws-wh-hole' && event.target.value) {
      const found = (ctx.fixtureCatalog?.holes || []).find(h => h.id === event.target.value);
      if (found) {
        $('#ws-wh-x').value = String(found.position[0]);
        $('#ws-wh-y').value = String(found.position[1]);
      }
    }
  });

  populatePresets();
  populateHoles();
  renderFixtureList();

  // Load live presets from daemon when available.
  ctx.api('/workspace/workholding/presets').then(list => {
    if (!disposed && Array.isArray(list) && list.length) {
      presets = list;
      selectedPresetId = list[0].id;
      populatePresets();
    }
  }).catch(() => {
    // Keep built-in presets if endpoint is unavailable.
  });

  return {
    syncModels,
    syncSetup() {
      renderFixtureList();
    },
    clearSimulation() {
      stopPlayback();
      simResult = null;
      ctx.scene.clearDexelStock?.();
      const res = $('#ws-cutsim-results');
      if (res) res.hidden = true;
    },
    dispose() {
      disposed = true;
      stopPlayback();
    },
  };
}
