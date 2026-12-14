import { sentenceCase } from './machining.js';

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
  ['threadmill', 'Threadmill'],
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

function downloadText(filename, text) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }));
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function machineStockSize(setup) {
  const raw = setup?.stock?.size || [120, 80, 20];
  return [raw[0], raw[1], raw[2]];
}

// Default Op 2 deck-off / carrier-hat removal facing pass for two-sided preview.
function buildDefaultOp2FacingGCode(setup) {
  const [sx, sy, sz] = machineStockSize(setup);
  const origin = setup?.work_origin?.position || [93, 71, 63.2];
  const pose = setup?.stock?.pose?.position || [153, 111, 43.2];
  const minX = (pose[0] - sx / 2) - origin[0];
  const minY = (pose[1] - sy / 2) - origin[1];
  const maxX = minX + sx;
  const maxY = minY + sy;
  const topZ = (pose[2] + sz) - origin[2];
  const safeZ = (topZ + 6).toFixed(2);
  const f = v => v.toFixed(2);
  const lines = [
    '(CNCdeck Op 2 · Carrier Hat Facing Pass)',
    'G21 G90 G17 G54',
    'M3 S12000',
    `G0 Z${safeZ}`,
  ];
  const depths = [2.5, 5.0, Math.min(sz * 0.72, 14.5)];
  const stepOver = 4.2;
  for (const d of depths) {
    const zStr = (topZ - d).toFixed(2);
    lines.push(`(Op 2 facing pass at Z${zStr})`);
    lines.push(`G0 X${f(minX - 2)} Y${f(minY + 1)}`);
    lines.push(`G1 Z${zStr} F160`);
    let dir = 1;
    for (let y = minY + 1; y <= maxY - 1; y += stepOver) {
      lines.push(`G1 X${f(dir > 0 ? maxX + 2 : minX - 2)} Y${f(y)} F520`);
      dir = -dir;
    }
    lines.push(`G0 Z${safeZ}`);
  }
  lines.push('M5');
  lines.push('M30');
  return lines.join('\n');
}

function plateFromLocal(pose, lx, ly, lz) {
  const yaw = (pose?.yaw_degrees || 0) * Math.PI / 180;
  const c = Math.cos(yaw), s = Math.sin(yaw);
  const p = pose?.position || [0, 0, 0];
  return [p[0] + c * lx - s * ly, p[1] + s * lx + c * ly, p[2] + lz];
}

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

export function mountWorkholdingInspector(root, ctx) {
  let presets = FALLBACK_PRESETS;
  let selectedPresetId = FALLBACK_PRESETS[0].id;
  let disposed = false;

  root.innerHTML = `
    <div class="ws-wh-inspector" id="ws-workholding-panel" aria-labelledby="ws-workholding-title">
      <h2 id="ws-workholding-title">Workholding fixtures</h2>
      <p>Place SMW toe clamps, step clamps, locating pins, spoilboards, tape beds, or soft jaws onto the 3D fixture plate. Click Save setup to persist.</p>
      <div class="ws-wh-sidebar-grid">
        <div class="ws-wh-span-2">
          <label for="ws-wh-preset">Fixture preset</label>
          <select id="ws-wh-preset"></select>
        </div>
        <div class="ws-wh-span-2">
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
          <button type="button" id="ws-wh-add">Add fixture</button>
        </div>
      </div>
      <p class="fine" id="ws-wh-preset-desc"></p>
      <h3>Mounted fixtures</h3>
      <div id="ws-wh-list"></div>
    </div>
  `;

  const $ = sel => root.querySelector(sel);

  function populatePresets() {
    const sel = $('#ws-wh-preset');
    if (!sel) return;
    sel.innerHTML = presets.map(p => `<option value="${esc(p.id)}" ${p.id === selectedPresetId ? 'selected' : ''}>${esc(p.name)} (${p.size.join('×')} mm)</option>`).join('');
    const current = presets.find(p => p.id === selectedPresetId) || presets[0];
    if (current) $('#ws-wh-preset-desc').textContent = current.description || '';
  }

  function populateHoles() {
    const holeSel = $('#ws-wh-hole');
    if (!holeSel) return;
    const holes = ctx.fixtureCatalog?.holes || [];
    const options = ['<option value="">Custom plate XY</option>'];
    for (let i = 0; i < holes.length; i++) {
      const h = holes[i];
      options.push(`<option value="${esc(h.id)}">${esc(h.id)} (${h.position[0]}, ${h.position[1]} mm)</option>`);
    }
    holeSel.innerHTML = options.join('');
  }

  function renderFixtureList() {
    const setup = ctx.getSetup();
    const list = setup?.fixtures || [];
    const hostEl = $('#ws-wh-list');
    if (!hostEl) return;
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

  root.addEventListener('click', event => {
    const btn = event.target.closest('button');
    if (!btn) return;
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

  ctx.api('/workspace/workholding/presets').then(list => {
    if (!disposed && Array.isArray(list) && list.length) {
      presets = list;
      selectedPresetId = list[0].id;
      populatePresets();
    }
  }).catch(() => {});

  return {
    syncSetup: renderFixtureList,
    dispose() {
      disposed = true;
    },
  };
}

export function mountCutSimInspector(root, ctx) {
  let simResult = null;
  let optiResult = null;
  let optiPhase = 'after'; // 'before' | 'after'
  let gauntletResult = null;
  let paretoResult = null;
  let appliedParetoId = '';
  let op2Result = null;
  let op2Stage = 'op2'; // 'op2' | 'flipped' | 'op1'
  let activeTab = 'cut'; // 'cut' | 'transform' | 'optipath' | 'op2'
  let activeProgramText = '';
  let originalProgramText = '';
  let preOptiProgramText = '';
  let activeProgramName = '';
  let appliedTransforms = [];
  let showAllWarnings = false;
  let surfaceMaps = [];
  let queuedJobs = [];
  let viewMode = 'material'; // 'material' | 'heatmap' | 'force' | 'uncut'
  let playing = false;
  let playTimer = null;
  let frameIndex = 0;
  let selectedMoveIndex = -1;
  let userManualScrub = false;
  let liveSyncActive = false;
  let liveSyncPercent = 0;
  let disposed = false;

  let pendingJobId = ctx.initialJobId ? String(ctx.initialJobId) : '';
  let toolInputsTouched = false;
  const cadMeshCache = new Map();
  let cadMeshLoadSeq = 0;

  root.innerHTML = `
    <section class="ws-sim-panel" id="ws-cutsim-panel" aria-labelledby="ws-cutsim-title">
      <div class="ws-prog-bar" id="ws-cutsim-prog-bar" aria-label="Active G-code program">
        <div class="ws-prog-bar-row">
          <label class="button secondary ws-prog-file-btn" for="ws-cutsim-file" title="Select an .nc program, a .step/.stl CAD target, or both together">Load .nc / CAD<input id="ws-cutsim-file" type="file" accept=".nc,.gcode,.tap,.cnc,.txt,.step,.stp,.stl" multiple hidden></label>
          <select id="ws-cutsim-queued-job" aria-label="Load program from mill">
            <option value="">Pick program on mill…</option>
          </select>
        </div>
        <div class="ws-prog-meta" id="ws-cutsim-prog-meta">
          <span class="fine">No program loaded yet — select .nc (and optional .step/.stl target), pick a program on the mill, or paste below.</span>
        </div>
        <div class="ws-prog-tools" id="ws-cutsim-tools-resolved"></div>
        <div class="actions ws-prog-handoff">
          <button type="button" class="secondary" id="ws-cutsim-queue-job" disabled>Send to Mill →</button>
          <button type="button" class="secondary" id="ws-cutsim-download-nc" disabled>Download .nc</button>
        </div>
        <div id="ws-cutsim-queue-status" class="ws-note good" role="status" hidden></div>
      </div>

      <div class="ws-sim-tabs" role="tablist" aria-label="Simulation workflow tabs">
        <button type="button" class="quiet" role="tab" data-sim-tab="cut" aria-selected="true">Cut Sim</button>
        <button type="button" class="quiet" role="tab" data-sim-tab="transform" aria-selected="false">Transform</button>
        <button type="button" class="quiet" role="tab" data-sim-tab="optipath" aria-selected="false">OptiPath</button>
        <button type="button" class="quiet" role="tab" data-sim-tab="op2" aria-selected="false">Op 2 Flip</button>
      </div>

      <div id="ws-cutsim-error" class="ws-problem" role="alert" hidden></div>

      <div class="ws-sim-pane" data-sim-pane="cut">
        <div class="ws-sim-pane-head">
          <h2 id="ws-cutsim-title">3D Cut Simulation</h2>
          <p>Simulate material removal, cutting forces, and CAD tolerances directly inside your mounted stock and fixtures.</p>
        </div>

        <div class="actions ws-sim-primary-actions">
          <button type="button" id="ws-cutsim-run">Simulate 3D Cut</button>
        </div>

        <div class="ws-cutsim-controls ws-cutsim-controls-sidebar">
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
          <div id="ws-cutsim-fallback-tool" class="ws-wh-span-2 ws-fallback-tool-grid">
            <div>
              <label for="ws-cutsim-tool-kind">Fallback cutter</label>
              <select id="ws-cutsim-tool-kind">
                ${TOOL_KINDS.map(([id, label]) => `<option value="${id}">${esc(label)}</option>`).join('')}
              </select>
            </div>
            <div>
              <label for="ws-cutsim-tool-dia">Diameter (mm)</label>
              <input id="ws-cutsim-tool-dia" type="number" min="0.5" max="50" step="any" value="6">
            </div>
          </div>
          <div class="ws-wh-span-2">
            <label for="ws-cutsim-target">CAD target diff</label>
            <select id="ws-cutsim-target">
              <option value="none" selected>None (stock cut only)</option>
            </select>
          </div>
          <div class="ws-wh-span-2">
            <label for="ws-cutsim-tol">Tolerance (± mm)</label>
            <input id="ws-cutsim-tol" type="number" min="0.01" max="5" step="0.01" value="0.05">
          </div>
          <div id="ws-cutsim-cad-align" class="ws-wh-span-2 ws-fallback-tool-grid" hidden>
            <div>
              <label for="ws-cutsim-cad-z">CAD Z offset (mm)</label>
              <input id="ws-cutsim-cad-z" type="number" step="0.05" value="0">
            </div>
            <div>
              <label for="ws-cutsim-cad-yaw">CAD Yaw (°)</label>
              <input id="ws-cutsim-cad-yaw" type="number" step="90" min="-360" max="360" value="0">
            </div>
          </div>
        </div>
        <div class="ws-inline-cad-row">
          <label class="button quiet ws-inline-cad-btn" for="ws-cutsim-cad-file">Import STEP/STL target…<input id="ws-cutsim-cad-file" type="file" accept=".step,.stp,.stl" hidden></label>
          <span id="ws-cutsim-cad-status" class="fine"></span>
        </div>

        <details class="ws-cutsim-code-details" id="ws-cutsim-code-details">
          <summary>G-code program</summary>
          <label for="ws-cutsim-program" class="sr-only">Simulation G-code</label>
          <textarea id="ws-cutsim-program" rows="6" spellcheck="false" placeholder="Load an .nc file, pick a program on the mill, or paste G-code…"></textarea>
        </details>

        <div id="ws-cutsim-results" hidden>
          <div class="ws-cutsim-kpis ws-cutsim-kpis-sidebar" id="ws-cutsim-kpis"></div>

          <div class="ws-cutsim-cad-summary" id="ws-cutsim-cad-summary" hidden></div>

          <div class="ws-heatmap-legend" id="ws-heatmap-legend" hidden>
            <span><i class="ws-hm-swatch ws-hm-ok"></i>In tolerance</span>
            <span><i class="ws-hm-swatch ws-hm-gouge"></i>Gouge</span>
            <span><i class="ws-hm-swatch ws-hm-uncut"></i>Uncut</span>
            <span><i class="ws-hm-swatch ws-hm-cad"></i>CAD target edges</span>
          </div>

          <div class="ws-force-legend" id="ws-force-legend" hidden>
            <span><i class="ws-hm-swatch ws-hm-force-lo"></i>Low force</span>
            <span><i class="ws-hm-swatch ws-hm-force-mid"></i>Medium</span>
            <span><i class="ws-hm-swatch ws-hm-force-hi"></i>Corner load (click 3D segment)</span>
          </div>

          <div id="ws-cutsim-warnings"></div>
        </div>

        <div class="ws-twin-card" id="ws-gauntlet-section">
          <div class="ws-twin-card-head">
            <div>
              <h3>Pre-Flight Dress Rehearsal</h3>
              <p class="fine">Stress-test against tool wear, stock/TLO shift, and mid-cut restart scenarios.</p>
            </div>
            <button type="button" class="secondary" id="ws-gauntlet-run">Dress Rehearsal (Gauntlet)</button>
          </div>
          <div id="ws-gauntlet-results" hidden></div>
        </div>
      </div>

      <div class="ws-sim-pane" data-sim-pane="transform" hidden>
        <div class="ws-sim-pane-head">
          <h2>Non-Destructive Transform Chain</h2>
          <p>Stack XY stock rotation and Z surface auto-level warping on your active program, then immediately re-simulate or send to the mill.</p>
        </div>

        <div class="ws-xfm-step">
          <label class="inline-check">
            <input id="ws-xfm-rotate-on" type="checkbox">
            <strong>1. Rotate XY (Stock Skew)</strong>
          </label>
          <div class="ws-cutsim-controls ws-cutsim-controls-sidebar">
            <div>
              <label for="ws-xfm-rotate-angle">Angle (° CCW)</label>
              <input id="ws-xfm-rotate-angle" type="number" step="0.001" min="-180" max="180" value="0">
            </div>
            <div>
              <label for="ws-xfm-rotate-ox">Origin X (mm)</label>
              <input id="ws-xfm-rotate-ox" type="number" step="0.1" value="0">
            </div>
            <div>
              <label for="ws-xfm-rotate-oy">Origin Y (mm)</label>
              <input id="ws-xfm-rotate-oy" type="number" step="0.1" value="0">
            </div>
          </div>
        </div>

        <div class="ws-xfm-step">
          <label class="inline-check">
            <input id="ws-xfm-warp-on" type="checkbox">
            <strong>2. Z Surface Auto-Level Warp</strong>
          </label>
          <div class="ws-cutsim-controls ws-cutsim-controls-sidebar">
            <div>
              <label for="ws-xfm-warp-map">Z Surface Map</label>
              <select id="ws-xfm-warp-map">
                <option value="">No Z surface maps probed yet</option>
              </select>
            </div>
            <div>
              <label for="ws-xfm-warp-seg">Max segment (mm)</label>
              <input id="ws-xfm-warp-seg" type="number" min="0.2" max="20" step="0.2" value="2.0">
            </div>
          </div>
        </div>

        <div class="actions">
          <button type="button" id="ws-xfm-apply">Apply Transforms &amp; Simulate</button>
          <button type="button" class="secondary" id="ws-xfm-revert" disabled>Revert to Original</button>
        </div>

        <div id="ws-xfm-summary"></div>
      </div>

      <div class="ws-sim-pane" data-sim-pane="optipath" hidden>
        <div class="ws-sim-pane-head">
          <h2>OptiPath Feed Optimizer</h2>
          <p>Automatically slow high-engagement corners and accelerate light passes using Kienzle cutting force and cantilever deflection limits.</p>
        </div>

        <div class="ws-cutsim-controls ws-cutsim-controls-sidebar">
          <div>
            <label for="ws-opti-max-force">Max force (N)</label>
            <input id="ws-opti-max-force" type="number" min="5" max="200" step="1" value="22">
          </div>
          <div>
            <label for="ws-opti-max-defl">Max deflection (<span class="ws-unit-literal">µm</span>)</label>
            <input id="ws-opti-max-defl" type="number" min="5" max="200" step="1" value="25">
          </div>
          <div>
            <label for="ws-opti-max-power">Max power (W)</label>
            <input id="ws-opti-max-power" type="number" min="40" max="200" step="5" value="160">
          </div>
        </div>

        <label class="inline-check ws-opti-cal-row">
          <input id="ws-opti-use-cal" type="checkbox" checked>
          <span>Use learned cutting calibrations <span id="ws-opti-cal-count" class="badge neutral">0 saved</span></span>
        </label>

        <div class="actions ws-sim-primary-actions">
          <button type="button" id="ws-cutsim-optimize">OptiPath Optimize Feeds</button>
          <button type="button" class="secondary" id="ws-pareto-run">Pareto &amp; Stability Lobes</button>
          <button type="button" class="secondary" id="ws-cutsim-export-stl">Machined STL</button>
        </div>

        <div id="ws-optipath-box" hidden></div>
        <div id="ws-pareto-box" hidden></div>
      </div>

      <div class="ws-sim-pane" data-sim-pane="op2" hidden>
        <div class="ws-sim-pane-head">
          <h2>Op 2 Flip Preview</h2>
          <p>Flip the machined Op 1 billet 180° around X or Y and simulate Op 2 facing to verify carrier-hat breakthrough and final part thickness.</p>
        </div>

        <div class="ws-cutsim-controls ws-cutsim-controls-sidebar">
          <div class="ws-wh-span-2">
            <label for="ws-op2-axis">Flip axis (180°)</label>
            <select id="ws-op2-axis">
              <option value="X">Flip around X (front ↔ back)</option>
              <option value="Y">Flip around Y (left ↔ right)</option>
            </select>
          </div>
          <div>
            <label for="ws-op2-z-offset">Op 2 Z offset (mm)</label>
            <input id="ws-op2-z-offset" type="number" step="0.1" value="0">
          </div>
          <div>
            <label for="ws-op2-cell">Grid cell (mm)</label>
            <input id="ws-op2-cell" type="number" min="0.35" max="2" step="0.05" value="1.0">
          </div>
        </div>

        <details class="ws-cutsim-code-details" id="ws-op2-code-details">
          <summary>Op 2 G-code (optional · auto carrier-hat facing if blank)</summary>
          <textarea id="ws-op2-program" aria-label="Op 2 G-code program" rows="4" spellcheck="false" placeholder="Optional Op 2 G-code…"></textarea>
        </details>

        <div class="actions ws-sim-primary-actions">
          <button type="button" id="ws-op2-run">Simulate Op 2 Flip</button>
          <button type="button" class="secondary" id="ws-op2-fill-facing">Fill facing pass</button>
        </div>

        <div id="ws-op2-results" hidden></div>
      </div>
    </section>
  `;

  const $ = sel => root.querySelector(sel);

  function setActiveTab(tab) {
    activeTab = tab;
    for (const btn of root.querySelectorAll('[data-sim-tab]')) {
      btn.setAttribute('aria-selected', String(btn.dataset.simTab === tab));
    }
    for (const pane of root.querySelectorAll('[data-sim-pane]')) {
      pane.hidden = pane.dataset.simPane !== tab;
    }
  }

  function preferredLibraryTool() {
    const lib = ctx.getToolLibrary?.() || [];
    if (!Array.isArray(lib) || !lib.length) return null;
    const isCutter = t => {
      const n = Number(t.number);
      const k = String(t.kind || '').toLowerCase();
      return n > 0 && n !== 999990 && !k.includes('probe');
    };
    const t1 = lib.find(t => Number(t.number) === 1 && isCutter(t));
    if (t1) return t1;
    return lib.find(t => isCutter(t) && String(t.kind || '').toLowerCase() === 'endmill')
      || lib.find(t => isCutter(t) && Number(t.diameter_mm) > 0)
      || null;
  }

  function hydrateDefaultToolInputs() {
    if (toolInputsTouched) return;
    const libTool = preferredLibraryTool();
    if (!libTool) return;
    const kindSel = $('#ws-cutsim-tool-kind');
    if (kindSel && libTool.kind && TOOL_KINDS.some(([id]) => id === libTool.kind)) {
      kindSel.value = libTool.kind;
    }
    const diaInput = $('#ws-cutsim-tool-dia');
    if (diaInput && Number(libTool.diameter_mm) > 0) {
      diaInput.value = String(Number(libTool.diameter_mm));
    }
  }

  function currentDefaultTool() {
    const libTool = preferredLibraryTool();
    const libKind = libTool?.kind && TOOL_KINDS.some(([id]) => id === libTool.kind) ? libTool.kind : 'endmill';
    const libDia = Number(libTool?.diameter_mm) > 0 ? Number(libTool.diameter_mm) : 6;
    const uiKind = $('#ws-cutsim-tool-kind')?.value;
    const uiDia = Number($('#ws-cutsim-tool-dia')?.value);
    return {
      number: Number(libTool?.number) || 1,
      kind: toolInputsTouched ? (uiKind || libKind) : (uiKind || libKind),
      diameter_mm: toolInputsTouched && uiDia > 0 ? uiDia : (uiDia > 0 ? uiDia : libDia),
      flute_length_mm: Number(libTool?.flute_length_mm) || 16,
      stickout_mm: Number(libTool?.stickout_mm) || 24,
      flutes: Number(libTool?.flutes) || 2,
    };
  }

  function ensureProgramText() {
    const program = (activeProgramText || $('#ws-cutsim-program')?.value || '').trim();
    activeProgramText = program;
    return program;
  }

  function simToolSpecForLine(lineNum, snap = null) {
    let toolNum = snap?.tool != null && Number(snap.tool) > 0 ? Number(snap.tool) : null;
    if (toolNum == null) {
      const moves = simResult?.move_stats || [];
      if (moves.length && Number.isFinite(Number(lineNum))) {
        for (let i = 0; i < moves.length; i++) {
          if (moves[i].line <= lineNum) {
            if (moves[i].tool != null && Number(moves[i].tool) > 0) toolNum = Number(moves[i].tool);
          } else {
            break;
          }
        }
      }
    }
    if (toolNum == null) {
      const nums = extractProgramTools(activeProgramText);
      if (nums.length) toolNum = nums[0];
    }
    if (toolNum != null) {
      const lib = ctx.getToolLibrary?.() || [];
      const def = Array.isArray(lib) ? lib.find(t => Number(t.number) === toolNum) : null;
      if (def) return def;
    }
    return currentDefaultTool();
  }

  function controlsSpindle() {
    return !!(simResult && viewMode !== 'uncut');
  }

  function stopPlayback() {
    playing = false;
    if (playTimer) {
      clearInterval(playTimer);
      playTimer = null;
    }
    const hudPlay = ctx.hudEl?.querySelector('#ws-hud-play');
    if (hudPlay) hudPlay.textContent = '▶ Play';
  }

  function closeMoveInspector() {
    selectedMoveIndex = -1;
    ctx.scene.highlightForceMove?.(-1);
    if (ctx.inspectorEl) {
      ctx.inspectorEl.hidden = true;
      ctx.inspectorEl.innerHTML = '';
    }
    if (!controlsSpindle()) ctx.syncSpindle?.(true);
  }

  function openMoveInspector(move, index) {
    if (!move || !ctx.inspectorEl) {
      closeMoveInspector();
      return;
    }
    selectedMoveIndex = index;
    ctx.scene.highlightForceMove?.(index);

    const start = move.start_plate_mm || move.start_plate || [0, 0, 0];
    const end = move.end_plate_mm || move.end_plate || [0, 0, 0];
    if (Array.isArray(end) && end.length >= 3) {
      ctx.scene.setSpindlePosition?.(end, 'Run', true, simToolSpecForLine(move.line));
    }
    const eng = Number(move.engagement_angle_deg) || 0;
    const force = Number(move.cutting_force_n) || 0;
    const deflUm = (Number(move.deflection_mm) || 0) * 1000;
    const power = Number(move.spindle_power_w) || 0;
    const mrr = Number(move.mrr_mm3_per_sec) || 0;
    const chip = Number(move.chip_load_mm) || 0;

    const engTone = eng >= 110 ? 'tone-bad' : eng >= 80 ? 'tone-warn' : 'tone-good';
    const forceTone = force >= 28 ? 'tone-bad' : force >= 18 ? 'tone-warn' : 'tone-good';
    const deflTone = deflUm >= 40 ? 'tone-bad' : deflUm >= 25 ? 'tone-warn' : 'tone-good';
    const powerTone = power >= 180 ? 'tone-bad' : power >= 120 ? 'tone-warn' : 'tone-good';

    ctx.inspectorEl.hidden = false;
    ctx.inspectorEl.innerHTML = `
      <div class="ws-move-inspector-head">
        <strong>Line ${esc(move.line)} · ${esc(move.motion || 'G1')}${move.tool ? ' · T' + esc(move.tool) : ''}</strong>
        <button type="button" class="quiet ws-move-inspector-close" id="ws-move-inspector-close">Close</button>
      </div>
      <p class="ws-move-coords">
        (${start.map(v => Number(v).toFixed(1)).join(', ')}) → (${end.map(v => Number(v).toFixed(1)).join(', ')}) mm<br>
        Feed ${move.feed_mm_min ? Math.round(move.feed_mm_min) + ' mm/min' : '—'} · Spindle ${move.spindle_rpm ? Math.round(move.spindle_rpm) + ' RPM' : '—'}
      </p>
      <div class="ws-move-grid">
        <div class="ws-move-stat ${engTone}"><small>Engagement</small><strong>${eng.toFixed(1)}°</strong></div>
        <div class="ws-move-stat ${forceTone}"><small>Cutting Force</small><strong>${force.toFixed(1)} N</strong></div>
        <div class="ws-move-stat ${deflTone}"><small>Deflection</small><strong>${deflUm.toFixed(1)} µm</strong></div>
        <div class="ws-move-stat ${powerTone}"><small>Spindle Power</small><strong>${power.toFixed(1)} W</strong></div>
        <div class="ws-move-stat"><small>MRR</small><strong>${mrr.toFixed(1)} mm³/s</strong></div>
        <div class="ws-move-stat"><small>Chip Load</small><strong>${chip.toFixed(3)} mm/t</strong></div>
      </div>
      <div class="ws-move-inspector-actions">
        <button type="button" id="ws-move-restart-btn" data-restart-line="${esc(move.line)}">Restart from Line ${esc(move.line)}</button>
      </div>
    `;
  }

  function renderCockpitHUD() {
    if (!ctx.hudEl) return;
    if (!simResult) {
      ctx.hudEl.hidden = true;
      ctx.hudEl.innerHTML = '';
      ctx.stageEl?.classList.remove('has-cockpit-hud');
      return;
    }
    ctx.stageEl?.classList.add('has-cockpit-hud');
    ctx.hudEl.hidden = false;

    const warns = simResult.warnings || [];
    const blockers = warns.filter(w => w.severity === 'error' || w.severity === 'blocker').length;
    const peakForce = Number(simResult.peak_force_n) || 0;
    const peakDeflUm = (Number(simResult.peak_deflection_mm) || 0) * 1000;
    const peakPower = Number(simResult.peak_power_w) || 0;
    const peakMRR = Number(simResult.peak_mrr_mm3_per_sec) || 0;
    const snaps = simResult.snapshots || [];

    const forceTone = peakForce >= 28 ? 'tone-bad' : peakForce >= 18 ? 'tone-warn' : 'tone-good';
    const deflTone = peakDeflUm >= 40 ? 'tone-bad' : peakDeflUm >= 25 ? 'tone-warn' : 'tone-good';
    const powerTone = peakPower >= 180 ? 'tone-bad' : peakPower >= 120 ? 'tone-warn' : 'tone-good';
    const warnTone = blockers > 0 ? 'tone-bad' : warns.length > 0 ? 'tone-warn' : 'tone-good';

    const liveBadge = liveSyncActive
      ? `<span class="ws-hud-live-badge" id="ws-hud-live-badge">LIVE SYNC · ${Math.round(liveSyncPercent)}%</span>`
      : (userManualScrub ? `<button type="button" class="quiet" id="ws-hud-resume-live">Resume live sync</button>` : '');

    ctx.hudEl.innerHTML = `
      <div class="ws-hud-row">
        <div class="ws-hud-modes" role="group" aria-label="Cockpit display mode">
          <button type="button" class="secondary" data-hud-mode="material" aria-pressed="${viewMode === 'material'}">Machined</button>
          <button type="button" class="secondary" data-hud-mode="heatmap" aria-pressed="${viewMode === 'heatmap'}" ${simResult.cad_diff ? '' : 'disabled'}>CAD Diff</button>
          <button type="button" class="secondary" data-hud-mode="force" aria-pressed="${viewMode === 'force'}">Force Trail</button>
          <button type="button" class="secondary" data-hud-mode="uncut" aria-pressed="${viewMode === 'uncut'}">Uncut</button>
        </div>
        <div class="ws-hud-pills">
          <span class="ws-hud-pill ${forceTone}"><small>Force</small><strong>${peakForce.toFixed(1)} N</strong></span>
          <span class="ws-hud-pill ${deflTone}"><small>Defl</small><strong>${peakDeflUm.toFixed(1)} µm</strong></span>
          <span class="ws-hud-pill ${powerTone}"><small>Power</small><strong>${peakPower.toFixed(0)} W</strong></span>
          <span class="ws-hud-pill"><small>MRR</small><strong>${peakMRR.toFixed(1)} mm³/s</strong></span>
          ${warns.length ? `<span class="ws-hud-pill ${warnTone}"><small>Warn</small><strong>${warns.length}</strong></span>` : ''}
        </div>
        <div class="ws-hud-actions">
          <button type="button" class="secondary" id="ws-hud-optimize">OptiPath Optimize</button>
          <button type="button" class="secondary" id="ws-hud-export-stl">Stock STL</button>
        </div>
      </div>
      <div class="ws-hud-scrubber-row">
        <button type="button" class="secondary" id="ws-hud-play" ${snaps.length ? '' : 'disabled'}>${playing ? '⏸ Pause' : '▶ Play'}</button>
        <input type="range" id="ws-hud-scrubber" min="0" max="${snaps.length}" step="1" value="${Math.min(frameIndex, snaps.length)}" aria-label="Cockpit cut playback scrubber" ${snaps.length ? '' : 'disabled'}>
        <span class="ws-hud-frame" id="ws-hud-frame-label">Final cut</span>
        ${liveBadge}
      </div>
    `;
  }

  function updateModeButtons() {
    if (ctx.hudEl) {
      for (const btn of ctx.hudEl.querySelectorAll('[data-hud-mode]')) {
        btn.setAttribute('aria-pressed', String(btn.dataset.hudMode === viewMode));
        if (btn.dataset.hudMode === 'heatmap') {
          btn.disabled = !simResult?.cad_diff;
        }
      }
    }
    const hmLegend = $('#ws-heatmap-legend');
    if (hmLegend) hmLegend.hidden = viewMode !== 'heatmap' || !simResult?.cad_diff;
    const forceLegend = $('#ws-force-legend');
    if (forceLegend) forceLegend.hidden = viewMode !== 'force';
  }

  function updateFrameLabels(text) {
    const hudLabel = ctx.hudEl?.querySelector('#ws-hud-frame-label');
    if (hudLabel) hudLabel.textContent = text;
  }

  function renderFrame(idx) {
    if (!simResult?.grid) return;
    const snaps = simResult.snapshots || [];
    const totalFrames = snaps.length;
    frameIndex = Math.max(0, Math.min(totalFrames, idx));

    const hudScrubber = ctx.hudEl?.querySelector('#ws-hud-scrubber');
    if (hudScrubber) hudScrubber.value = String(frameIndex);

    if (viewMode === 'uncut') {
      ctx.scene.clearDexelStock?.();
      ctx.scene.clearForceToolpath?.();
      syncCadTargetOverlay('uncut');
      ctx.syncSpindle?.(true);
      updateFrameLabels('Uncut stock');
      return;
    }

    const isFinal = frameIndex >= totalFrames || totalFrames === 0;
    const grid = simResult.grid;
    const activeHeights = isFinal
      ? (grid.heights_mm || grid.heights)
      : (snaps[frameIndex]?.heights_mm || snaps[frameIndex]?.heights || grid.heights_mm || grid.heights);

    const dexelMode = viewMode === 'heatmap' && simResult.cad_diff
      ? 'heatmap'
      : viewMode === 'force'
        ? 'force'
        : 'material';

    ctx.scene.renderDexelStock?.(grid, {
      mode: dexelMode,
      heights: activeHeights,
      cadDiff: simResult.cad_diff || null,
    });
    syncCadTargetOverlay(dexelMode);

    const moveStats = simResult.move_stats || [];
    if (moveStats.length && (viewMode === 'force' || viewMode === 'material')) {
      let upToIndex = moveStats.length - 1;
      if (!isFinal && snaps[frameIndex]?.line) {
        const snapLine = snaps[frameIndex].line;
        let lastIdx = -1;
        for (let i = 0; i < moveStats.length; i++) {
          if (moveStats[i].line <= snapLine) lastIdx = i;
        }
        upToIndex = lastIdx;
      }
      const refForce = optiResult
        ? Math.max(90, Number(optiResult.original_peak_force_n) || 140)
        : Math.max(90, Number(simResult.peak_force_n) || 140);
      ctx.scene.renderForceToolpath?.(moveStats, {
        upToIndex,
        visible: true,
        referenceForceN: refForce,
        opacity: viewMode === 'force' ? 0.96 : 0.42,
        highlightIndex: selectedMoveIndex >= 0 && selectedMoveIndex < moveStats.length ? selectedMoveIndex : -1,
      });
    } else {
      ctx.scene.clearForceToolpath?.();
    }

    if (isFinal) {
      const lastSnap = totalFrames > 0 ? snaps[totalFrames - 1] : null;
      const lastSpec = simToolSpecForLine(lastSnap?.line, lastSnap);
      const stockPos = grid?.stock_pose?.position || ctx.getSetup?.()?.stock?.pose?.position || [153, 111, 43.2];
      const stockSize = grid?.stock_size_mm || ctx.getSetup?.()?.stock?.size || [64, 76.5, 28];
      const clearZ = stockPos[2] + stockSize[2] + 15;
      const parkPos = Array.isArray(lastSnap?.tool_plate_mm) && lastSnap.tool_plate_mm.length >= 3
        ? [lastSnap.tool_plate_mm[0], lastSnap.tool_plate_mm[1], Math.max(clearZ, lastSnap.tool_plate_mm[2] + 10)]
        : [stockPos[0], stockPos[1], clearZ];
      if (selectedMoveIndex < 0) {
        ctx.scene.setSpindlePosition?.(parkPos, 'Idle', true, lastSpec);
      }
      const pct = Number.isFinite(simResult.removed_percent) ? simResult.removed_percent.toFixed(1) : '0.0';
      updateFrameLabels(`Final · ${formatDuration(simResult.estimated_seconds)} · ${pct}% removed`);
    } else {
      const snap = snaps[frameIndex];
      const prevHeights = frameIndex > 0 ? (snaps[frameIndex - 1]?.heights_mm || snaps[frameIndex - 1]?.heights) : null;
      const toolPos = snapshotToolPlatePosition(grid, snap, prevHeights);
      const toolSpec = simToolSpecForLine(snap.line, snap);
      if (toolPos) {
        ctx.scene.setSpindlePosition?.(toolPos, 'Run', true, toolSpec);
      }
      const pct = totalFrames > 0 ? Math.round(((frameIndex + 1) / totalFrames) * 100) : 100;
      const toolStr = toolSpec?.number ? `T${toolSpec.number} · ` : '';
      const lineStr = snap.line ? `Line ${snap.line}` : `Step ${frameIndex + 1}/${totalFrames}`;
      const timeStr = Number.isFinite(snap.elapsed_seconds) ? ` · ${formatDuration(snap.elapsed_seconds)}` : '';
      updateFrameLabels(`${toolStr}${lineStr}${timeStr} · ${pct}%`);
    }
  }

  function renderOptiPathCard() {
    const box = $('#ws-optipath-box');
    if (!box) return;
    if (!optiResult) {
      box.hidden = true;
      box.innerHTML = '';
      return;
    }
    const r = optiResult;
    const origF = Number(r.original_peak_force_n) || 0;
    const optF = Number(r.optimized_peak_force_n) || 0;
    const fDelta = origF > 0 ? ((optF - origF) / origF) * 100 : 0;

    const origD = (Number(r.original_peak_deflection_mm) || 0) * 1000;
    const optD = (Number(r.optimized_peak_deflection_mm) || 0) * 1000;
    const dDelta = origD > 0 ? ((optD - origD) / origD) * 100 : 0;

    const origP = Number(r.original_peak_power_w) || 0;
    const optP = Number(r.optimized_peak_power_w) || 0;

    const origT = Number(r.original_seconds ?? r.original_time_s) || 0;
    const optT = Number(r.optimized_seconds ?? r.optimized_time_s) || 0;
    const tDelta = Number.isFinite(r.time_delta_percent) ? r.time_delta_percent : (origT > 0 ? ((optT - origT) / origT) * 100 : 0);

    const modLines = r.modified_lines ?? r.moves_adjusted ?? 0;
    const slowed = r.slowed_lines ?? r.moves_slowed ?? 0;
    const accel = r.accelerated_lines ?? r.moves_accelerated ?? 0;

    const appliedCals = Array.isArray(r.applied_calibrations) ? r.applied_calibrations : [];
    const chatterAdvisories = Array.isArray(r.chatter_advisories) ? r.chatter_advisories : [];
    const calSummary = appliedCals.length
      ? `<div class="ws-opti-cal-note"><span class="badge good">Calibrated physics (${appliedCals.length})</span> <span class="fine mono">${appliedCals.map(c => `${esc(c.tool_signature)} (${Number(c.kc11_scale || 1).toFixed(2)}×)`).join(' · ')}</span></div>`
      : '';
    const chatterWarn = chatterAdvisories.length
      ? `<ul class="ws-cutsim-warn-list section-space">${chatterAdvisories.map(msg => `<li class="is-warn"><span class="badge warn">chatter_rpm</span> ${esc(msg)}</li>`).join('')}</ul>`
      : '';

    const stagedProgram = r.optimized_program || r.optimized_gcode || '';
    const optiApplied = !!(stagedProgram && appliedTransforms.includes('OptiPath') && activeProgramText.trim() === stagedProgram.trim());
    const stageBadge = optiApplied
      ? '<span class="badge good">Applied to active program</span>'
      : '<span class="badge warn">Preview only — click Apply Optimized to Program before sending to mill</span>';

    box.hidden = false;
    box.innerHTML = `
      <div class="ws-optipath-card">
        <div class="ws-optipath-head">
          <div>
            <h3>OptiPath Physics Feed Optimization</h3>
            <span class="fine mono">${esc(modLines)} lines adjusted · ${esc(slowed)} corner/load slowed · ${esc(accel)} light passes accelerated</span>
          </div>
          <div class="actions">
            <button type="button" class="secondary" data-opti-phase="before" aria-pressed="${optiPhase === 'before'}">Before</button>
            <button type="button" class="secondary" data-opti-phase="after" aria-pressed="${optiPhase === 'after'}">After (Optimized)</button>
            <button type="button" class="${optiApplied ? 'secondary' : ''}" id="ws-opti-apply">${optiApplied ? 'Applied to Program ✓' : 'Apply Optimized to Program'}</button>
            <button type="button" class="secondary" id="ws-opti-download">Download Optimized .nc</button>
          </div>
        </div>
        <div class="ws-opti-cal-note">${stageBadge}</div>
        ${calSummary}
        <div class="ws-optipath-compare">
          <div class="ws-optipath-metric">
            <small>Peak Cutting Force</small>
            <strong>${origF.toFixed(1)} → ${optF.toFixed(1)} N</strong>
            <span>${fDelta <= 0 ? '↓ ' : '↑ '}${Math.abs(fDelta).toFixed(1)}%</span>
          </div>
          <div class="ws-optipath-metric">
            <small>Peak Deflection</small>
            <strong>${origD.toFixed(1)} → ${optD.toFixed(1)} µm</strong>
            <span>${dDelta <= 0 ? '↓ ' : '↑ '}${Math.abs(dDelta).toFixed(1)}%</span>
          </div>
          <div class="ws-optipath-metric">
            <small>Peak Spindle Power</small>
            <strong>${origP.toFixed(0)} → ${optP.toFixed(0)} W</strong>
            <span>200 W Carvera Air limit</span>
          </div>
          <div class="ws-optipath-metric">
            <small>Cycle Time</small>
            <strong>${formatDuration(origT)} → ${formatDuration(optT)}</strong>
            <span>${tDelta >= 0 ? '+' : ''}${tDelta.toFixed(1)}%</span>
          </div>
        </div>
        ${chatterWarn}
      </div>
    `;
  }

  function renderGauntletCard() {
    const box = $('#ws-gauntlet-results');
    if (!box) return;
    if (!gauntletResult) {
      box.hidden = true;
      box.innerHTML = '';
      return;
    }
    const g = gauntletResult;
    const total = Number(g.total_scenarios) || 0;
    const passed = Number(g.passed_scenarios) || 0;
    const rate = Number.isFinite(Number(g.survival_rate_pct)) ? Number(g.survival_rate_pct) : (total > 0 ? (passed / total) * 100 : 0);
    const verdictRaw = String(g.verdict || '').toLowerCase();
    const verdictLabel = verdictRaw === 'ready'
      ? 'Ready'
      : verdictRaw === 'blocked'
        ? 'Blocked'
        : 'Review warnings';
    const verdictCls = verdictRaw === 'ready' ? 'good' : verdictRaw === 'blocked' ? 'bad' : 'warn';
    const restartOk = Number(g.restartable_count) || 0;
    const restartTested = Number(g.restart_tested_count) || 0;
    const worstForce = Number(g.worst_peak_force_n) || 0;
    const worstPower = Number(g.worst_peak_power_w) || 0;
    const worstDeflUm = (Number(g.worst_deflection_mm) || 0) * 1000;
    const durMs = Number(g.duration_ms) || 0;
    const topRisks = Array.isArray(g.top_risks) ? g.top_risks.filter(Boolean) : [];
    const scenarios = Array.isArray(g.scenarios) ? g.scenarios : [];

    const riskMarkup = topRisks.length
      ? `<ul class="ws-cutsim-warn-list ws-twin-risks">${topRisks.map(r => `<li class="${verdictRaw === 'blocked' ? 'is-error' : 'is-warn'}">${esc(r)}</li>`).join('')}</ul>`
      : '<div class="ws-note good">All dress-rehearsal stress scenarios stayed within Carvera Air limits.</div>';

    const scenarioCards = scenarios.map(sc => {
      const deflUm = (Number(sc.deflection_mm) || 0) * 1000;
      const crit = Array.isArray(sc.critical_warnings) ? sc.critical_warnings.length : (Number(sc.critical_warnings) || 0);
      return `<div class="ws-gauntlet-row">
        <div class="ws-gauntlet-row-head">
          <div>
            <strong>${esc(sc.name || 'Scenario')}</strong>
            ${sc.perturbation ? `<div class="fine mono">${esc(sc.perturbation)}</div>` : ''}
          </div>
          <div class="ws-pareto-badges">
            ${crit > 0 ? `<span class="badge bad no-wrap">${crit} crit</span>` : ''}
            <span class="badge ${sc.passed ? 'good' : 'bad'} no-wrap">${sc.passed ? 'Pass' : 'Fail'}</span>
          </div>
        </div>
        <div class="ws-pareto-metrics mono">
          <span><strong>${Number(sc.peak_power_w || 0).toFixed(0)} W</strong> power</span>
          <span><strong>${Number(sc.peak_force_n || 0).toFixed(1)} N</strong> force</span>
          <span><strong>${deflUm.toFixed(1)} µm</strong> defl</span>
        </div>
        ${sc.summary ? `<p class="fine ws-gauntlet-note">${esc(sc.summary)}</p>` : ''}
      </div>`;
    }).join('');

    box.hidden = false;
    box.innerHTML = `
      <div class="ws-gauntlet-scorecard">
        <div class="ws-twin-summary-row">
          <span class="badge ${verdictCls} no-wrap">${esc(verdictLabel)}</span>
          <span class="badge neutral mono no-wrap">Survived ${passed} / ${total} (${Math.round(rate)}%)</span>
          ${restartTested > 0 ? `<span class="badge ${restartOk === restartTested ? 'good' : 'warn'} mono no-wrap">Restartable ${restartOk} / ${restartTested}</span>` : ''}
          ${durMs > 0 ? `<span class="fine mono no-wrap">${Math.round(durMs)} ms</span>` : ''}
        </div>
        <div class="ws-cutsim-kpis ws-cutsim-kpis-sidebar">
          <div class="ws-cutsim-kpi${worstForce >= 28 ? ' tone-bad' : worstForce >= 18 ? ' tone-warn' : ' tone-good'}">
            <span class="ws-cutsim-kpi-label">Worst Force</span>
            <strong class="ws-cutsim-kpi-val">${worstForce.toFixed(1)} N</strong>
            <small>Across ${total} runs</small>
          </div>
          <div class="ws-cutsim-kpi${worstPower >= 180 ? ' tone-bad' : worstPower >= 120 ? ' tone-warn' : ' tone-good'}">
            <span class="ws-cutsim-kpi-label">Worst Power</span>
            <strong class="ws-cutsim-kpi-val">${worstPower.toFixed(0)} W</strong>
            <small>200 W Carvera Air</small>
          </div>
          <div class="ws-cutsim-kpi${worstDeflUm >= 40 ? ' tone-bad' : worstDeflUm >= 25 ? ' tone-warn' : ' tone-good'}">
            <span class="ws-cutsim-kpi-label">Worst Deflection</span>
            <strong class="ws-cutsim-kpi-val">${worstDeflUm.toFixed(1)} µm</strong>
            <small>Cantilever worst case</small>
          </div>
        </div>
        ${riskMarkup}
        ${scenarios.length ? `<details class="ws-twin-details"><summary>Scenario breakdown (${scenarios.length})</summary><div class="ws-gauntlet-list">${scenarioCards}</div></details>` : ''}
      </div>
    `;
  }

  function renderParetoCard() {
    const box = $('#ws-pareto-box');
    if (!box) return;
    if (!paretoResult) {
      box.hidden = true;
      box.innerHTML = '';
      return;
    }
    const candidates = Array.isArray(paretoResult.candidates) ? paretoResult.candidates : [];
    const recId = paretoResult.recommended_id || '';
    const advice = String(paretoResult.summary || paretoResult.stability_advice || '').trim();

    const cards = candidates.map(c => {
      const isRec = recId && c.id === recId;
      const isApplied = !!(appliedParetoId && appliedParetoId === c.id && appliedTransforms.includes('Pareto'));
      const savings = Number(c.time_savings_pct);
      const savingsLabel = !Number.isFinite(savings) || Math.abs(savings) < 0.05
        ? 'Baseline'
        : savings > 0
          ? `−${savings.toFixed(1)}% time`
          : `+${Math.abs(savings).toFixed(1)}% time`;
      const savingsCls = Number.isFinite(savings) && savings > 0.5 ? 'good' : 'neutral';
      const deflUm = (Number(c.peak_deflection_mm) || 0) * 1000;
      const warns = Number(c.warning_count) || 0;
      const crits = Number(c.critical_warning_count) || 0;
      const margin = Number(c.stability_margin);
      const desc = String(c.tradeoff_summary || c.description || c.summary || '').trim();
      const tunedEntries = c.tuned_rpms && typeof c.tuned_rpms === 'object'
        ? Object.entries(c.tuned_rpms).filter(([, rpm]) => Number(rpm) > 0)
        : [];
      const tunedText = tunedEntries.length
        ? tunedEntries.map(([t, rpm]) => `T${t} ${Math.round(Number(rpm))}`).join(', ')
        : (Number(c.recommended_rpm) > 0 ? String(Math.round(Number(c.recommended_rpm))) : '');

      return `<div class="ws-pareto-item${isRec ? ' is-recommended' : ''}">
        <div class="ws-pareto-item-head">
          <div>
            <strong>${esc(c.label || c.id)}</strong>
            ${desc ? `<p class="fine">${esc(desc)}</p>` : ''}
          </div>
          <div class="ws-pareto-badges">
            ${isRec ? '<span class="badge good no-wrap">Recommended</span>' : (c.pareto_optimal ? '<span class="badge neutral no-wrap">Pareto</span>' : '')}
            <span class="badge ${savingsCls} mono no-wrap">${esc(savingsLabel)}</span>
          </div>
        </div>
        <div class="ws-pareto-metrics mono">
          <span><strong>${esc(formatDuration(c.cycle_time_sec))}</strong> cycle</span>
          <span><strong>${Number(c.peak_force_n || 0).toFixed(1)} N</strong> force</span>
          <span><strong>${Number(c.peak_power_w || 0).toFixed(0)} W</strong> power</span>
          <span><strong>${deflUm.toFixed(1)} µm</strong> defl</span>
          ${tunedText ? `<span><strong>${esc(tunedText)}</strong> RPM</span>` : ''}
          ${Number.isFinite(margin) && margin > 0 ? `<span><strong>${margin.toFixed(2)}×</strong> margin</span>` : ''}
          ${warns > 0 ? `<span class="${crits > 0 ? 'bad' : 'warn'}">${warns} warn${crits > 0 ? ` (${crits} crit)` : ''}</span>` : '<span class="good">0 warnings</span>'}
        </div>
        <div class="actions ws-pareto-actions">
          <button type="button" class="${isApplied ? 'quiet' : 'secondary'}" data-pareto-apply="${esc(c.id)}" ${!c.optimized_program || isApplied ? 'disabled' : ''}>${isApplied ? 'Applied ✓' : 'Apply Candidate'}</button>
        </div>
      </div>`;
    }).join('');

    box.hidden = false;
    box.innerHTML = `
      <div class="ws-optipath-card ws-pareto-card">
        <div class="ws-optipath-head">
          <div>
            <h3>Pareto CAM Evolution &amp; Stability Lobes</h3>
            <span class="fine">Trade-off candidates ranked across cycle time, cutting force, deflection, and chatter margin.</span>
          </div>
        </div>
        ${advice ? `<div class="ws-note ws-pareto-advice">${esc(advice)}</div>` : ''}
        ${candidates.length ? `<div class="ws-pareto-grid">${cards}</div>` : '<p class="fine">No Pareto candidates were generated for this program.</p>'}
      </div>
    `;
  }

  function renderOp2Results() {
    const box = $('#ws-op2-results');
    if (!box) return;
    if (!op2Result?.op2) {
      box.hidden = true;
      box.innerHTML = '';
      return;
    }
    const o2 = op2Result.op2;
    const remCm3 = ((o2.remaining_part_volume_mm3 || 0) / 1000).toFixed(2);
    const cutCm3 = ((o2.removed_op2_volume_mm3 || 0) / 1000).toFixed(2);
    const axis = op2Result.flipped?.flipped_axis || $('#ws-op2-axis')?.value || 'X';

    box.hidden = false;
    box.innerHTML = `
      <div class="ws-op2-card">
        <div class="ws-op2-head">
          <div>
            <h3>Op 2 Flip Simulation (180° around ${esc(axis)})</h3>
            <span class="fine">Cyan-steel cells show freed two-sided part material; dark voids indicate breakthrough / carrier-hat removal.</span>
          </div>
          <div class="actions">
            <button type="button" class="secondary" data-op2-stage="op2" aria-pressed="${op2Stage === 'op2'}">Op 2 Final</button>
            <button type="button" class="secondary" data-op2-stage="flipped" aria-pressed="${op2Stage === 'flipped'}">Flipped Pre-Op 2</button>
            <button type="button" class="quiet" data-op2-stage="op1" aria-pressed="${op2Stage === 'op1'}">Op 1 Top</button>
          </div>
        </div>
        <div class="ws-op2-kpis">
          <div class="ws-optipath-metric"><small>Breakthrough Cells</small><strong>${esc(o2.through_cut_cells || 0)}</strong><span>${(o2.through_cut_cells || 0) > 0 ? 'Carrier hat cleared' : 'No breakthrough yet'}</span></div>
          <div class="ws-optipath-metric"><small>Remaining Part</small><strong>${esc(remCm3)} cm³</strong><span>${esc(o2.remaining_part_cells || 0)} live cells</span></div>
          <div class="ws-optipath-metric"><small>Part Thickness</small><strong>${(o2.min_part_thickness_mm || 0).toFixed(2)} – ${(o2.max_part_thickness_mm || 0).toFixed(2)} mm</strong><span>Min – Max Z span</span></div>
          <div class="ws-optipath-metric"><small>Op 2 Removed</small><strong>${esc(cutCm3)} cm³</strong><span>Op 2 stock cleared</span></div>
        </div>
      </div>
    `;
  }

  function showOp2Stage(stage) {
    if (!op2Result) return;
    op2Stage = stage;
    renderOp2Results();
    ctx.scene.clearForceToolpath?.();
    if (stage === 'op2' && op2Result.op2?.final_stock) {
      const st = op2Result.op2.final_stock;
      ctx.scene.renderDexelStock?.(st, { mode: 'material', heights: st.top_z, bottomHeights: st.bottom_z });
      updateFrameLabels(`Op 2 Final · ${op2Result.op2.through_cut_cells || 0} breakthrough cells`);
    } else if (stage === 'flipped' && op2Result.flipped) {
      const st = op2Result.flipped;
      ctx.scene.renderDexelStock?.(st, { mode: 'material', heights: st.top_z, bottomHeights: st.bottom_z });
      updateFrameLabels(`Flipped 180° around ${st.flipped_axis || 'X'} (Pre-Op 2)`);
    } else if (stage === 'op1' && op2Result.op1?.grid) {
      const st = op2Result.op1.grid;
      ctx.scene.renderDexelStock?.(st, { mode: 'material', heights: st.top_z, bottomHeights: st.bottom_z });
      updateFrameLabels('Op 1 Top (Pre-Flip)');
    }
  }

  function renderSimSummary() {
    if (!simResult) {
      $('#ws-cutsim-results').hidden = true;
      renderCockpitHUD();
      return;
    }
    $('#ws-cutsim-results').hidden = false;
    const warns = simResult.warnings || [];
    const blockers = warns.filter(w => w.severity === 'error' || w.severity === 'blocker').length;
    const removedCm3 = ((simResult.removed_volume_mm3 || 0) / 1000).toFixed(2);
    const peakForce = Number(simResult.peak_force_n) || 0;
    const peakDeflUm = (Number(simResult.peak_deflection_mm) || 0) * 1000;
    const kpis = [
      ['Removed', `${(simResult.removed_percent || 0).toFixed(1)}%`, `${removedCm3} cm³`],
      ['Peak Force', `${peakForce.toFixed(1)} N`, `${(simResult.peak_power_w || 0).toFixed(0)} W spindle`, peakForce >= 28 ? 'bad' : peakForce >= 18 ? 'warn' : 'good'],
      ['Deflection', `${peakDeflUm.toFixed(1)} µm`, `${(simResult.peak_engagement_deg || 0).toFixed(0)}° max wrap`, peakDeflUm >= 40 ? 'bad' : peakDeflUm >= 25 ? 'warn' : 'good'],
      ['Peak MRR', `${(simResult.peak_mrr_mm3_per_sec || 0).toFixed(1)}`, `mm³/s · ${(simResult.peak_chip_load_mm || 0).toFixed(3)} mm/t`],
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
    renderSimWarnings();

    renderProgramBar();
    renderCockpitHUD();
    renderOptiPathCard();
    updateModeButtons();
    renderFrame(snaps.length);
  }

  function isCriticalWarning(w) {
    return w?.severity === 'error' || w?.severity === 'blocker';
  }

  function cleanWarningMessage(w) {
    let msg = String(w?.message || '').trim();
    if (w?.line != null) {
      const re = new RegExp(`^line\\s+${String(w.line)}\\s*[:\\-—·]?\\s*`, 'i');
      msg = msg.replace(re, '');
    }
    return msg;
  }

  function renderSimWarnings() {
    const warnRoot = $('#ws-cutsim-warnings');
    if (!warnRoot) return;
    const warns = simResult?.warnings || [];
    if (!warns.length) {
      warnRoot.innerHTML = '<div class="ws-note good">No Carvera Air cutting limit or rapid-into-stock warnings detected.</div>';
      return;
    }
    const critical = warns.filter(isCriticalWarning);
    const nonCritical = warns.filter(w => !isCriticalWarning(w));
    const nonCritCap = 25;
    const shownNonCrit = showAllWarnings ? nonCritical : nonCritical.slice(0, nonCritCap);
    const hiddenCount = nonCritical.length - shownNonCrit.length;
    const displayed = [...critical, ...shownNonCrit];
    const toggleHtml = nonCritical.length > nonCritCap
      ? `<div class="actions ws-warn-toggle-row"><button type="button" class="quiet" id="ws-cutsim-warn-toggle">${showAllWarnings ? 'Show fewer warnings' : `Show all ${warns.length} warnings (${hiddenCount} more)`}</button></div>`
      : '';
    const critNote = critical.length ? ` · ${critical.length} critical` : '';
    warnRoot.innerHTML = `<details class="ws-cutsim-warn-details" ${critical.length > 0 || showAllWarnings ? 'open' : ''}>
      <summary>Cutting physics warnings (${warns.length}${critNote})</summary>
      <ul class="ws-cutsim-warn-list">
        ${displayed.map(w => {
          const crit = isCriticalWarning(w);
          const linePrefix = w.line != null ? `<strong>Line ${esc(w.line)}</strong> — ` : '';
          return `
            <li class="${crit ? 'is-error' : 'is-warn'}">
              <span class="badge ${crit ? 'bad' : 'warn'}">${esc(w.code || w.severity)}</span>
              ${linePrefix}${esc(cleanWarningMessage(w))}
            </li>
          `;
        }).join('')}
      </ul>
      ${toggleHtml}
    </details>`;
  }

  function computeTargetPose(setup) {
    const basePose = setup?.stock?.pose || { position: [153, 111, 43.2], yaw_degrees: 0 };
    const wo = setup?.work_origin_probed && Array.isArray(setup?.work_origin?.position) ? setup.work_origin.position : null;
    const stockDZ = Number(setup?.stock?.size?.[2]) || 0;
    const anchorX = wo ? wo[0] : basePose.position[0];
    const anchorY = wo ? wo[1] : basePose.position[1];
    const anchorZ = (wo && stockDZ > 0) ? (wo[2] - stockDZ) : basePose.position[2];
    const zOff = Number($('#ws-cutsim-cad-z')?.value) || 0;
    const yawRaw = $('#ws-cutsim-cad-yaw')?.value;
    const yawVal = yawRaw !== undefined && yawRaw !== '' ? Number(yawRaw) : NaN;
    return {
      position: [anchorX, anchorY, anchorZ + zOff],
      yaw_degrees: Number.isFinite(yawVal) ? yawVal : 0,
    };
  }

  function syncCadTargetOverlay(modeOverride) {
    const targetChoice = $('#ws-cutsim-target')?.value;
    if (!targetChoice || targetChoice === 'none') {
      cadMeshLoadSeq++;
      ctx.scene.clearCadTarget?.();
      return;
    }
    const mode = modeOverride || (!simResult || viewMode === 'uncut' ? 'uncut' : (viewMode === 'heatmap' ? 'heatmap' : 'material'));
    const pose = computeTargetPose(ctx.getSetup());
    if (cadMeshCache.has(targetChoice)) {
      ctx.scene.renderCadTarget?.(cadMeshCache.get(targetChoice), pose, { meshKey: targetChoice, mode });
      return;
    }
    const seq = ++cadMeshLoadSeq;
    ctx.api(`/workspace/models/${encodeURIComponent(targetChoice)}/mesh`).then(meshData => {
      if (disposed || seq !== cadMeshLoadSeq) return;
      cadMeshCache.set(targetChoice, meshData);
      const curTarget = $('#ws-cutsim-target')?.value;
      if (curTarget !== targetChoice) return;
      const curMode = modeOverride || (!simResult || viewMode === 'uncut' ? 'uncut' : (viewMode === 'heatmap' ? 'heatmap' : 'material'));
      ctx.scene.renderCadTarget?.(meshData, computeTargetPose(ctx.getSetup()), { meshKey: targetChoice, mode: curMode });
    }).catch(() => {});
  }

  async function runSimulation() {
    stopPlayback();
    closeMoveInspector();
    userManualScrub = false;
    showAllWarnings = false;
    optiResult = null;
    const errEl = $('#ws-cutsim-error');
    errEl.hidden = true;
    const setup = ctx.getSetup();
    const program = ensureProgramText();
    if (!program) {
      errEl.textContent = 'Load an .nc file, pick a queued job, or paste G-code before simulating.';
      errEl.hidden = false;
      return;
    }

    const material = $('#ws-cutsim-material').value;
    const resolution_mm = Number($('#ws-cutsim-res').value) || 0.5;
    const targetChoice = $('#ws-cutsim-target').value;
    const tolerance_mm = Number($('#ws-cutsim-tol').value) || 0.05;

    const payload = {
      program,
      material,
      resolution_mm,
      use_tool_library: true,
      use_learned_calibration: !!$('#ws-opti-use-cal')?.checked,
      default_tool: currentDefaultTool(),
      max_snapshots: 80,
      tolerance_mm,
    };

    if (targetChoice && targetChoice !== 'none') {
      payload.target_model_id = targetChoice;
      payload.target_pose = computeTargetPose(setup);
    }

    const btn = $('#ws-cutsim-run');
    btn.disabled = true;
    btn.textContent = 'Simulating…';
    try {
      simResult = await ctx.api('/workspace/simulate-cut', 'POST', payload);
      viewMode = simResult?.cad_diff ? 'heatmap' : 'material';
      renderSimSummary();
      const stage = ctx.stageEl || document.querySelector('.ws-stage');
      if (stage) stage.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    } catch (e) {
      errEl.textContent = sentenceCase(e.message || String(e));
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
      btn.textContent = 'Simulate 3D Cut';
    }
  }

  async function runOptimizeFeeds() {
    stopPlayback();
    showAllWarnings = false;
    const errEl = $('#ws-cutsim-error');
    errEl.hidden = true;
    const curText = ensureProgramText();
    if (!curText) {
      errEl.textContent = 'Load an .nc file, pick a queued job, or paste G-code before optimizing.';
      errEl.hidden = false;
      return;
    }
    if (!originalProgramText.trim()) originalProgramText = curText;
    if (!preOptiProgramText.trim() && !appliedTransforms.includes('OptiPath') && !appliedTransforms.includes('Pareto')) {
      preOptiProgramText = curText;
    }
    const gcode = (preOptiProgramText.trim() || originalProgramText.trim() || curText);
    const material = $('#ws-cutsim-material').value;
    const cell_mm = Number($('#ws-cutsim-res').value) || 0.5;

    const btnPanel = $('#ws-cutsim-optimize');
    const btnHud = ctx.hudEl?.querySelector('#ws-hud-optimize');
    if (btnPanel) { btnPanel.disabled = true; btnPanel.textContent = 'Optimizing…'; }
    if (btnHud) { btnHud.disabled = true; btnHud.textContent = 'Optimizing…'; }
    const maxForce = Number($('#ws-opti-max-force')?.value) || 22;
    const maxDeflUm = Number($('#ws-opti-max-defl')?.value) || 25;
    const maxPower = Number($('#ws-opti-max-power')?.value) || 160;
    try {
      const res = await ctx.api('/workspace/optimize-feed', 'POST', {
        gcode,
        material,
        cell_mm,
        max_cutting_force_n: maxForce,
        max_deflection_mm: maxDeflUm / 1000,
        max_spindle_power_w: maxPower,
        use_tool_library: true,
        use_learned_calibration: !!$('#ws-opti-use-cal')?.checked,
        default_tool: currentDefaultTool(),
      });
      optiResult = res;
      optiPhase = 'after';
      simResult = res.after_sim || simResult;
      viewMode = 'force';
      closeMoveInspector();
      setActiveTab('optipath');
      renderSimSummary();
    } catch (e) {
      errEl.textContent = sentenceCase(e.message || String(e));
      errEl.hidden = false;
    } finally {
      const pBtn = $('#ws-cutsim-optimize');
      const hBtn = ctx.hudEl?.querySelector('#ws-hud-optimize');
      if (pBtn) { pBtn.disabled = false; pBtn.textContent = 'OptiPath Optimize Feeds'; }
      if (hBtn) { hBtn.disabled = false; hBtn.textContent = 'OptiPath Optimize'; }
    }
  }

  async function runGauntlet() {
    const errEl = $('#ws-cutsim-error');
    errEl.hidden = true;
    const program = ensureProgramText();
    if (!program) {
      errEl.textContent = 'Load an .nc file, pick a queued job, or paste G-code before running the dress rehearsal.';
      errEl.hidden = false;
      return;
    }
    const material = $('#ws-cutsim-material')?.value || 'aluminum_6061';
    const resolution_mm = Number($('#ws-cutsim-res')?.value) || 0.5;
    const btn = $('#ws-gauntlet-run');
    if (btn) { btn.disabled = true; btn.textContent = 'Rehearsing…'; }
    try {
      const res = await ctx.api('/twin/gauntlet', 'POST', {
        program,
        material,
        resolution_mm,
        default_tool: currentDefaultTool(),
      });
      if (disposed) return;
      gauntletResult = res;
      renderGauntletCard();
    } catch (e) {
      if (!disposed) {
        errEl.textContent = sentenceCase(e.message || String(e));
        errEl.hidden = false;
      }
    } finally {
      if (btn && !disposed) {
        btn.disabled = false;
        btn.textContent = 'Dress Rehearsal (Gauntlet)';
      }
    }
  }

  async function runParetoOptimize() {
    const errEl = $('#ws-cutsim-error');
    errEl.hidden = true;
    const curText = ensureProgramText();
    if (!curText) {
      errEl.textContent = 'Load an .nc file, pick a queued job, or paste G-code before running Pareto optimization.';
      errEl.hidden = false;
      return;
    }
    if (!originalProgramText.trim()) originalProgramText = curText;
    if (!preOptiProgramText.trim() && !appliedTransforms.includes('OptiPath') && !appliedTransforms.includes('Pareto')) {
      preOptiProgramText = curText;
    }
    const program = (preOptiProgramText.trim() || curText);
    const material = $('#ws-cutsim-material')?.value || 'aluminum_6061';
    const resolution_mm = Number($('#ws-cutsim-res')?.value) || 0.5;
    const btn = $('#ws-pareto-run');
    if (btn) { btn.disabled = true; btn.textContent = 'Evolving candidates…'; }
    try {
      const res = await ctx.api('/twin/pareto-optimize', 'POST', {
        program,
        material,
        resolution_mm,
        default_tool: currentDefaultTool(),
      });
      if (disposed) return;
      paretoResult = res;
      appliedParetoId = '';
      setActiveTab('optipath');
      renderParetoCard();
    } catch (e) {
      if (!disposed) {
        errEl.textContent = sentenceCase(e.message || String(e));
        errEl.hidden = false;
      }
    } finally {
      if (btn && !disposed) {
        btn.disabled = false;
        btn.textContent = 'Pareto & Stability Lobes';
      }
    }
  }

  async function runOp2Flip() {
    stopPlayback();
    closeMoveInspector();
    const errEl = $('#ws-cutsim-error');
    errEl.hidden = true;
    const setup = ctx.getSetup();
    const op1_gcode = ensureProgramText();
    if (!op1_gcode) {
      errEl.textContent = 'Load an Op 1 .nc file, pick a queued job, or paste G-code before simulating Op 2.';
      errEl.hidden = false;
      return;
    }
    let op2_gcode = $('#ws-op2-program').value.trim();
    if (!op2_gcode) {
      op2_gcode = buildDefaultOp2FacingGCode(setup);
      $('#ws-op2-program').value = op2_gcode;
    }
    const flip_axis = $('#ws-op2-axis').value || 'X';
    const op2_z_offset_mm = Number($('#ws-op2-z-offset').value) || 0;
    const cell_mm = Number($('#ws-op2-cell').value) || 1.0;
    const material = $('#ws-cutsim-material').value;

    const btn = $('#ws-op2-run');
    btn.disabled = true;
    btn.textContent = 'Simulating Op 2…';
    try {
      const res = await ctx.api('/workspace/simulate-op2', 'POST', {
        op1_gcode,
        op2_gcode,
        flip_axis,
        op2_z_offset_mm,
        material,
        cell_mm,
        use_tool_library: true,
        default_tool: currentDefaultTool(),
      });
      op2Result = res;
      op2Stage = 'op2';
      if (!simResult && res.op1) {
        simResult = res.op1;
        renderSimSummary();
      }
      renderOp2Results();
      const stage = ctx.stageEl || document.querySelector('.ws-stage');
      if (stage) stage.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
      ctx.scene.animateStockFlip?.(flip_axis, () => {
        showOp2Stage('op2');
      });
    } catch (e) {
      errEl.textContent = sentenceCase(e.message || String(e));
      errEl.hidden = false;
    } finally {
      btn.disabled = false;
      btn.textContent = 'Simulate Op 2 Flip';
    }
  }

  async function exportMachinedSTL() {
    const errEl = $('#ws-cutsim-error');
    errEl.hidden = true;
    const gcode = activeProgramText || ensureProgramText();
    const material = $('#ws-cutsim-material').value;
    const cell_mm = Number($('#ws-cutsim-res').value) || 0.5;
    try {
      await ctx.downloadEndpoint?.('/workspace/dexel/export.stl', 'machined-stock.stl', 'POST', {
        gcode,
        material,
        cell_mm,
        use_tool_library: true,
        default_tool: currentDefaultTool(),
      });
    } catch (e) {
      errEl.textContent = sentenceCase(e.message || String(e));
      errEl.hidden = false;
    }
  }

  function togglePlay() {
    const snaps = simResult?.snapshots || [];
    if (!snaps.length) return;
    if (playing) {
      userManualScrub = true;
      stopPlayback();
      return;
    }
    userManualScrub = true;
    liveSyncActive = false;
    if (viewMode === 'uncut') {
      viewMode = 'material';
      updateModeButtons();
    }
    playing = true;
    const hudPlay = ctx.hudEl?.querySelector('#ws-hud-play');
    if (hudPlay) hudPlay.textContent = '⏸ Pause';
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
  }

  function setMode(nextMode) {
    if (nextMode === 'heatmap' && !simResult?.cad_diff) return;
    stopPlayback();
    viewMode = nextMode;
    updateModeButtons();
    renderFrame(frameIndex);
  }

  function observeStatus(status) {
    if (disposed || !simResult?.snapshots?.length) {
      if (liveSyncActive) {
        liveSyncActive = false;
        renderCockpitHUD();
      }
      return;
    }
    const report = status?.report;
    const isRunning = status?.connected && !status.stale && report?.state === 'Run';
    const progress = report?.progress;
    const percent = Array.isArray(progress) ? Number(progress[1]) : Number(progress?.percent);
    if (!isRunning || !Number.isFinite(percent)) {
      if (liveSyncActive) {
        liveSyncActive = false;
        renderCockpitHUD();
      }
      return;
    }
    liveSyncPercent = Math.max(0, Math.min(100, percent));
    if (userManualScrub) return;

    const wasLive = liveSyncActive;
    liveSyncActive = true;
    if (!wasLive) renderCockpitHUD();
    const badgeEl = ctx.hudEl?.querySelector('#ws-hud-live-badge');
    if (badgeEl) badgeEl.textContent = `LIVE SYNC · ${Math.round(liveSyncPercent)}%`;

    const snaps = simResult.snapshots;
    const targetFrame = Math.round((liveSyncPercent / 100) * snaps.length);
    if (targetFrame !== frameIndex) {
      renderFrame(targetFrame);
    }
  }

  let cachedModels = [];

  function autoSelectMatchingCadTarget(programName) {
    const sel = $('#ws-cutsim-target');
    if (!sel || sel.value !== 'none' || !programName || !cachedModels.length) return;
    const progTokens = String(programName).toLowerCase().replace(/\.[^.]+$/, '').split(/[^a-z0-9]+/).filter(w => w.length >= 3);
    if (!progTokens.length) return;
    let bestId = '', bestScore = 0;
    for (const m of cachedModels) {
      if (m.catalog_id) continue; // Skip vendor plate/vise fixture models
      const mName = String(m.name || '').toLowerCase();
      let score = 0;
      for (const tok of progTokens) {
        if (mName.includes(tok)) score++;
      }
      if (score > bestScore) {
        bestScore = score;
        bestId = m.id;
      }
    }
    if (bestId && Array.from(sel.options).some(o => o.value === bestId)) {
      sel.value = bestId;
    }
  }

  function syncCadAlignVisibility() {
    const sel = $('#ws-cutsim-target');
    const alignEl = $('#ws-cutsim-cad-align');
    if (!sel || !alignEl) return;
    const active = sel.value && sel.value !== 'none';
    alignEl.hidden = !active;
    if (active) {
      const yawEl = $('#ws-cutsim-cad-yaw');
      if (yawEl && !yawEl.dataset.touched) {
        yawEl.value = '0';
      }
    }
    syncCadTargetOverlay();
  }

  function syncModels(models) {
    const sel = $('#ws-cutsim-target');
    if (!sel) return;
    const currentVal = sel.value;
    cachedModels = (models || []).filter(m => m.mesh_available);
    sel.innerHTML = `
      <option value="none">None (stock cut only)</option>
      ${cachedModels.map(m => `<option value="${esc(m.id)}">CAD: ${esc(m.name)}</option>`).join('')}
    `;
    if (Array.from(sel.options).some(o => o.value === currentVal)) sel.value = currentVal;
    else sel.value = 'none';
    autoSelectMatchingCadTarget(activeProgramName);
    syncCadAlignVisibility();
  }

  // Register 3D click-on-toolpath move picking.
  ctx.scene.onMovePick?.((move, idx) => {
    openMoveInspector(move, idx);
  });

  // Wire overlay HUD & Inspector events.
  const onHudClick = event => {
    const btn = event.target.closest('button');
    if (!btn) return;
    if (btn.dataset.hudMode) { setMode(btn.dataset.hudMode); return; }
    if (btn.id === 'ws-hud-play') { togglePlay(); return; }
    if (btn.id === 'ws-hud-optimize') { runOptimizeFeeds(); return; }
    if (btn.id === 'ws-hud-export-stl') { exportMachinedSTL(); return; }
    if (btn.id === 'ws-hud-resume-live') { userManualScrub = false; renderCockpitHUD(); return; }
  };
  const onHudInput = event => {
    if (event.target.id === 'ws-hud-scrubber') {
      userManualScrub = true;
      liveSyncActive = false;
      stopPlayback();
      renderFrame(Number(event.target.value));
    }
  };
  const onInspectorClick = event => {
    const btn = event.target.closest('button');
    if (!btn) return;
    if (btn.id === 'ws-move-inspector-close') {
      closeMoveInspector();
      return;
    }
    if (btn.id === 'ws-move-restart-btn') {
      const line = Number(btn.dataset.restartLine) || 1;
      const program = activeProgramText || ensureProgramText();
      ctx.openRestart?.(program, line);
    }
  };
  ctx.hudEl?.addEventListener('click', onHudClick);
  ctx.hudEl?.addEventListener('input', onHudInput);
  ctx.inspectorEl?.addEventListener('click', onInspectorClick);

  function extractProgramTools(gcodeText) {
    const found = new Set();
    for (const line of String(gcodeText || '').split(/\r?\n/)) {
      const clean = line.replace(/\([^)]*\)/g, '').replace(/;.*$/, '');
      const matches = clean.matchAll(/\bT0*([0-9]+)\b/gi);
      for (const m of matches) {
        const n = Number(m[1]);
        if (Number.isInteger(n) && n >= 0) found.add(n);
      }
    }
    return Array.from(found).sort((a, b) => a - b);
  }

  function renderProgramBar() {
    const metaEl = $('#ws-cutsim-prog-meta');
    const toolsEl = $('#ws-cutsim-tools-resolved');
    const queueBtn = $('#ws-cutsim-queue-job');
    const dlBtn = $('#ws-cutsim-download-nc');
    const revBtn = $('#ws-xfm-revert');
    const text = activeProgramText || $('#ws-cutsim-program')?.value || '';
    const hasCode = !!text.trim();
    if (queueBtn) {
      queueBtn.disabled = !hasCode;
      queueBtn.classList.toggle('secondary', !simResult);
    }
    if (dlBtn) dlBtn.disabled = !hasCode;
    if (revBtn) revBtn.disabled = !appliedTransforms.length || !originalProgramText.trim();
    const fallbackToolEl = $('#ws-cutsim-fallback-tool');
    if (!hasCode) {
      if (metaEl) metaEl.innerHTML = '<span class="fine">No program loaded yet — select .nc (and optional .step/.stl target), pick a program on the mill, or paste below.</span>';
      if (toolsEl) toolsEl.innerHTML = '';
      if (fallbackToolEl) fallbackToolEl.hidden = false;
      return;
    }
    const lineCount = text.split(/\r?\n/).length;
    const xfmBadges = appliedTransforms.length
      ? appliedTransforms.map(x => `<span class="badge">${esc(x)}</span>`).join(' ')
      : '<span class="badge neutral">Original</span>';
    if (metaEl) {
      metaEl.innerHTML = `<div class="ws-prog-meta-row"><strong>${esc(activeProgramName || 'Active program.nc')}</strong><span class="mono fine">${lineCount} lines</span>${xfmBadges}</div>`;
    }
    const nums = extractProgramTools(text);
    const lib = ctx.getToolLibrary?.() || [];
    const allResolved = nums.length > 0 && nums.every(n => lib.some(t => Number(t.number) === n));
    if (fallbackToolEl) fallbackToolEl.hidden = allResolved;
    if (toolsEl) {
      if (!nums.length) {
        toolsEl.innerHTML = '<span class="fine">No T# tool calls detected — using fallback cutter settings below.</span>';
      } else {
        toolsEl.innerHTML = nums.map(n => {
          const def = lib.find(t => Number(t.number) === n);
          if (def) {
            const dNum = Number(def.diameter_mm || 0);
            const d3 = dNum.toFixed(3);
            const dStr = d3.endsWith('0') ? dNum.toFixed(2) : d3;
            return `<span class="badge">T${n} · ${esc(def.name)} (Ø${dStr})</span>`;
          }
          return `<a class="badge warn" href="#tools">T${n} · Not in Tool Library</a>`;
        }).join('');
      }
    }
  }

  function setProgramSource(text, name, { isOriginal = true, transforms = [] } = {}) {
    activeProgramText = String(text || '');
    if (isOriginal) {
      originalProgramText = activeProgramText;
      preOptiProgramText = activeProgramText;
      appliedTransforms = [];
      optiResult = null;
      paretoResult = null;
      appliedParetoId = '';
    } else {
      appliedTransforms = transforms;
      if (!transforms.includes('OptiPath') && !transforms.includes('Pareto')) {
        preOptiProgramText = activeProgramText;
      }
    }
    gauntletResult = null;
    if (name) activeProgramName = name;
    const ta = $('#ws-cutsim-program');
    if (ta) ta.value = activeProgramText;
    autoSelectMatchingCadTarget(activeProgramName);
    syncCadAlignVisibility();
    renderProgramBar();
    renderOptiPathCard();
    renderGauntletCard();
    renderParetoCard();
    ctx.onProgramChanged?.(activeProgramName, activeProgramText);
  }

  async function loadQueuedJobFile(jobIdOrPath, name, { intoOp2 = false, isJobId = false } = {}) {
    const metaEl = !intoOp2 ? $('#ws-cutsim-prog-meta') : null;
    if (metaEl) metaEl.innerHTML = `<span class="fine">Loading ${esc(name || 'program')}…</span>`;
    const url = isJobId
      ? `/jobs/${encodeURIComponent(jobIdOrPath)}/program`
      : `/files/content?path=${encodeURIComponent(jobIdOrPath)}`;
    const res = await fetch(url, {
      headers: ctx.headers(),
      credentials: 'omit',
      redirect: 'error',
      signal: AbortSignal.timeout(120000),
    });
    if (!res.ok) throw new Error(`Could not load program (${res.status})`);
    const txt = await res.text();
    if (disposed) return;
    if (intoOp2) {
      const op2Ta = $('#ws-op2-program');
      if (op2Ta) op2Ta.value = txt;
      return;
    }
    const targetSel = $('#ws-cutsim-target');
    if (targetSel && targetSel.value === 'demo') targetSel.value = 'none';
    setProgramSource(txt, name, { isOriginal: true });
    setActiveTab('cut');
  }

  async function selectQueuedJobById(jobId, opts = {}) {
    if (!jobId) return false;
    const match = queuedJobs.find(j => j.id === jobId || j.file === jobId || j.name === jobId);
    if (!match) return false;
    if (!opts.intoOp2) {
      const jobSel = $('#ws-cutsim-queued-job');
      if (jobSel) jobSel.value = match.id || match.file;
    }
    const name = match.name || match.file?.split('/').at(-1) || 'program.nc';
    try {
      await loadQueuedJobFile(match.id || match.file, name, { ...opts, isJobId: !!match.id });
      return true;
    } catch (e) {
      if (!disposed) {
        $('#ws-cutsim-error').textContent = sentenceCase(e.message || String(e));
        $('#ws-cutsim-error').hidden = false;
      }
      return false;
    }
  }

  async function loadPrepareDependencies() {
    const [jobs, maps, angle, cals] = await Promise.all([
      ctx.api('/jobs').catch(() => []),
      ctx.api('/metrology/surface-maps').catch(() => []),
      ctx.api('/metrology/stock-angle').catch(() => null),
      ctx.api('/calibrations').catch(() => []),
    ]);
    if (disposed) return;
    const calCountEl = $('#ws-opti-cal-count');
    if (calCountEl) {
      const n = Array.isArray(cals) ? cals.length : 0;
      calCountEl.textContent = n === 1 ? '1 saved' : `${n} saved`;
      calCountEl.className = `badge ${n > 0 ? 'good' : 'neutral'}`;
    }
    queuedJobs = Array.isArray(jobs) ? jobs.filter(j => (j.id || j.file) && ['ready', 'completed', 'halted', 'canceled'].includes(j.state)).toReversed() : [];
    const jobSel = $('#ws-cutsim-queued-job');
    if (jobSel) {
      jobSel.innerHTML = `<option value="">Pick program (${queuedJobs.length})…</option>` +
        queuedJobs.slice(0, 25).map(j => `<option value="${esc(j.id || j.file)}" data-job-id="${esc(j.id || '')}" data-name="${esc(j.name || j.file?.split('/').at(-1) || 'program.nc')}">${esc(j.name || j.file?.split('/').at(-1) || 'program.nc')} (${esc(j.state)})</option>`).join('');
    }
    if (pendingJobId) {
      const targetJob = pendingJobId;
      pendingJobId = '';
      await selectQueuedJobById(targetJob, { intoOp2: activeTab === 'op2' });
    }
    surfaceMaps = Array.isArray(maps) ? maps : [];
    const mapSel = $('#ws-xfm-warp-map');
    if (mapSel) {
      if (surfaceMaps.length) {
        mapSel.innerHTML = surfaceMaps.map(m => {
          const span = Number.isFinite(m.max_z_mm) && Number.isFinite(m.min_z_mm) ? (m.max_z_mm - m.min_z_mm).toFixed(3) : '0.000';
          return `<option value="${esc(m.id)}">${esc(m.wcs || 'G54')} · ${m.nx}×${m.ny} (${Number(m.width_x_mm || 0).toFixed(0)}×${Number(m.height_y_mm || 0).toFixed(0)} mm · Δ${span} mm)</option>`;
        }).join('');
      } else {
        mapSel.innerHTML = '<option value="">No Z surface maps probed yet</option>';
      }
    }
    const pending = ctx.consumePendingTransform?.() || null;
    if (pending?.rotateEnabled && Number.isFinite(pending.rotateAngle)) {
      const cb = $('#ws-xfm-rotate-on');
      const ang = $('#ws-xfm-rotate-angle');
      if (cb) cb.checked = true;
      if (ang) ang.value = String(pending.rotateAngle);
      setActiveTab('transform');
    } else if (angle && Number.isFinite(angle.angle_degrees)) {
      const ang = $('#ws-xfm-rotate-angle');
      if (ang && Number(ang.value) === 0) ang.value = String(Number(angle.angle_degrees.toFixed(4)));
    }
    if (pending?.warpEnabled && pending.surfaceMapId) {
      const cb = $('#ws-xfm-warp-on');
      if (cb) cb.checked = true;
      if (mapSel && surfaceMaps.some(m => m.id === pending.surfaceMapId)) mapSel.value = pending.surfaceMapId;
      setActiveTab('transform');
    }
  }

  async function applyTransformStack() {
    const errEl = $('#ws-cutsim-error');
    const sumEl = $('#ws-xfm-summary');
    errEl.hidden = true;
    const baseCode = originalProgramText.trim() ? originalProgramText : ($('#ws-cutsim-program')?.value || '');
    if (!baseCode.trim()) {
      errEl.textContent = 'Load or paste a G-code program first before applying transforms.';
      errEl.hidden = false;
      return;
    }
    if (!originalProgramText.trim()) originalProgramText = baseCode;
    const doRotate = !!$('#ws-xfm-rotate-on')?.checked;
    const doWarp = !!$('#ws-xfm-warp-on')?.checked;
    if (!doRotate && !doWarp) {
      errEl.textContent = 'Enable XY rotation and/or Z surface warp to run the transform stack.';
      errEl.hidden = false;
      return;
    }
    const applyBtn = $('#ws-xfm-apply');
    if (applyBtn) { applyBtn.disabled = true; applyBtn.textContent = 'Applying…'; }
    try {
      let current = baseCode;
      const tags = [];
      const lines = [];
      if (doRotate) {
        const angle_degrees = Number($('#ws-xfm-rotate-angle')?.value || 0);
        const origin_x = Number($('#ws-xfm-rotate-ox')?.value || 0);
        const origin_y = Number($('#ws-xfm-rotate-oy')?.value || 0);
        const rot = await ctx.api('/gcode/rotate', 'POST', { gcode: current, origin_x, origin_y, angle_degrees });
        if (!rot?.program) throw new Error('Rotation returned empty G-code.');
        current = rot.program;
        tags.push(`Rotated ${angle_degrees >= 0 ? '+' : ''}${angle_degrees.toFixed(3)}°`);
        lines.push(`Rotate XY: ${rot.report?.rotated_moves ?? 0} moves, ${rot.report?.rotated_arcs ?? 0} arcs rotated around (${origin_x}, ${origin_y}).`);
      }
      if (doWarp) {
        const mapId = $('#ws-xfm-warp-map')?.value;
        if (!mapId) throw new Error('Probe or select a Z surface map first.');
        const max_segment_mm = Number($('#ws-xfm-warp-seg')?.value || 2.0);
        const warp = await ctx.api(`/metrology/surface-maps/${encodeURIComponent(mapId)}/warp`, 'POST', { program: current, max_segment_mm });
        if (!warp?.program) throw new Error('Z-warp returned empty G-code.');
        current = warp.program;
        tags.push('Z-Warped');
        const rep = warp.report || {};
        const outsideNote = Number(rep.clamped_outside_grid) > 0 ? ` (${rep.clamped_outside_grid} clamped outside map)` : ' (100% inside map)';
        lines.push(`Z-Warp: ${rep.warped_moves ?? 0} moves warped, ${rep.subdivided_moves ?? 0} subdivided${outsideNote}.`);
      }
      if (disposed) return;
      paretoResult = null;
      appliedParetoId = '';
      setProgramSource(current, activeProgramName || 'transformed.nc', { isOriginal: false, transforms: tags });
      renderParetoCard();
      if (sumEl) {
        sumEl.innerHTML = `<div class="result section-space"><strong>Transform chain applied</strong><ul class="bullet-list">${lines.map(l => `<li>${esc(l)}</li>`).join('')}</ul></div>`;
      }
      await runSimulation();
    } catch (e) {
      if (!disposed) {
        errEl.textContent = sentenceCase(e.message || String(e));
        errEl.hidden = false;
      }
    } finally {
      if (applyBtn) { applyBtn.disabled = false; applyBtn.textContent = 'Apply Transforms & Simulate'; }
    }
  }

  async function queueActiveProgramOnMill() {
    const errEl = $('#ws-cutsim-error');
    const statusEl = $('#ws-cutsim-queue-status');
    errEl.hidden = true;
    if (statusEl) statusEl.hidden = true;
    const text = activeProgramText || $('#ws-cutsim-program')?.value || '';
    if (!text.trim()) {
      errEl.textContent = 'Load a G-code program first.';
      errEl.hidden = false;
      return;
    }
    const queueBtn = $('#ws-cutsim-queue-job');
    if (queueBtn) { queueBtn.disabled = true; queueBtn.textContent = 'Sending…'; }
    try {
      const base = (activeProgramName || 'prepared-program.nc').replace(/\.[^.]+$/, '');
      const suffix = appliedTransforms.length ? '-prep' : '';
      const rawName = `${base}${suffix}.nc`;
      const cleanName = rawName.replace(/[^a-zA-Z0-9_.-]/g, '_').slice(-62).replace(/^[^a-zA-Z0-9]/, 'p');
      await ctx.api('/jobs?name=' + encodeURIComponent(cleanName), 'POST', new TextEncoder().encode(text), true);
      if (statusEl) {
        statusEl.textContent = `Sent ${cleanName} to mill — opening Run & monitor…`;
        statusEl.hidden = false;
      }
      ctx.onJobQueued?.(cleanName);
      if (location.hash !== '#run') location.hash = '#run';
    } catch (e) {
      if (!disposed) {
        errEl.textContent = sentenceCase(e.message || String(e));
        errEl.hidden = false;
      }
    } finally {
      if (queueBtn) { queueBtn.disabled = !text.trim(); queueBtn.textContent = 'Send to Mill →'; }
    }
  }

  // Wire events inside root.
  root.addEventListener('change', async event => {
    const t = event.target;
    if (t.id === 'ws-cutsim-target') {
      syncCadAlignVisibility();
      return;
    }
    if (t.id === 'ws-cutsim-cad-yaw') {
      t.dataset.touched = '1';
      syncCadTargetOverlay();
      return;
    }
    if (t.id === 'ws-cutsim-cad-z') {
      syncCadTargetOverlay();
      return;
    }
    if (t.id === 'ws-cutsim-tool-kind' || t.id === 'ws-cutsim-tool-dia') {
      toolInputsTouched = true;
      return;
    }
    if (t.id === 'ws-cutsim-file' && t.files?.length) {
      const files = Array.from(t.files);
      const isCad = f => /\.(step|stp|stl)$/i.test(f.name || '');
      const ncFile = files.find(f => !isCad(f));
      const cadFile = files.find(f => isCad(f));
      if (ncFile) {
        if (ncFile.size > 33554432) {
          $('#ws-cutsim-error').textContent = 'Programs must be no larger than 32 MiB.';
          $('#ws-cutsim-error').hidden = false;
          t.value = '';
          return;
        }
        const txt = await ncFile.text();
        setProgramSource(txt, ncFile.name, { isOriginal: true });
      }
      if (cadFile) {
        const statusEl = $('#ws-cutsim-cad-status');
        if (statusEl) statusEl.textContent = `Importing & converting ${cadFile.name}…`;
        try {
          const importedId = await ctx.importCadModel?.(cadFile);
          if (importedId && !disposed) {
            const targetSel = $('#ws-cutsim-target');
            if (targetSel) targetSel.value = importedId;
            syncCadAlignVisibility();
            if (statusEl) statusEl.textContent = `Loaded CAD target: ${cadFile.name}`;
          }
        } catch (e) {
          if (statusEl) statusEl.textContent = '';
          $('#ws-cutsim-error').textContent = sentenceCase(e.message || String(e));
          $('#ws-cutsim-error').hidden = false;
        }
      }
      t.value = '';
      return;
    }
    if (t.id === 'ws-cutsim-queued-job' && t.value) {
      const opt = t.options[t.selectedIndex];
      const jobId = opt?.dataset?.jobId || '';
      const target = jobId || t.value;
      const name = opt?.dataset?.name || target.split('/').at(-1) || 'program.nc';
      try {
        await loadQueuedJobFile(target, name, { isJobId: !!jobId });
      } catch (e) {
        $('#ws-cutsim-error').textContent = sentenceCase(e.message || String(e));
        $('#ws-cutsim-error').hidden = false;
      }
      return;
    }
    if (t.id === 'ws-cutsim-cad-file' && t.files?.[0]) {
      const f = t.files[0];
      const statusEl = $('#ws-cutsim-cad-status');
      if (statusEl) statusEl.textContent = `Importing & converting ${f.name}…`;
      try {
        const importedId = await ctx.importCadModel?.(f);
        if (importedId && !disposed) {
          const targetSel = $('#ws-cutsim-target');
          if (targetSel) targetSel.value = importedId;
          syncCadAlignVisibility();
          if (statusEl) statusEl.textContent = `Loaded CAD target: ${f.name}`;
        }
      } catch (e) {
        if (statusEl) statusEl.textContent = '';
        $('#ws-cutsim-error').textContent = sentenceCase(e.message || String(e));
        $('#ws-cutsim-error').hidden = false;
      }
      t.value = '';
    }
  });

  root.addEventListener('input', event => {
    if (event.target.id === 'ws-cutsim-cad-z' || event.target.id === 'ws-cutsim-cad-yaw') {
      if (event.target.id === 'ws-cutsim-cad-yaw') event.target.dataset.touched = '1';
      syncCadTargetOverlay();
      return;
    }
    if (event.target.id === 'ws-cutsim-tool-dia') {
      toolInputsTouched = true;
      return;
    }
    if (event.target.id === 'ws-cutsim-program') {
      activeProgramText = event.target.value;
      const stagedOpti = optiResult?.optimized_program || optiResult?.optimized_gcode || '';
      if (appliedTransforms.includes('OptiPath') && activeProgramText !== stagedOpti) {
        appliedTransforms = appliedTransforms.filter(t => t !== 'OptiPath');
      }
      if (appliedTransforms.includes('Pareto')) {
        appliedTransforms = appliedTransforms.filter(t => t !== 'Pareto');
      }
      paretoResult = null;
      appliedParetoId = '';
      gauntletResult = null;
      if (!appliedTransforms.length) originalProgramText = activeProgramText;
      if (!appliedTransforms.includes('OptiPath') && !appliedTransforms.includes('Pareto')) preOptiProgramText = activeProgramText;
      renderProgramBar();
      renderOptiPathCard();
      renderGauntletCard();
      renderParetoCard();
      ctx.onProgramChanged?.(activeProgramName || 'Pasted program', activeProgramText);
    }
  });

  root.addEventListener('click', event => {
    const btn = event.target.closest('button');
    if (!btn) return;
    if (btn.dataset.simTab) {
      setActiveTab(btn.dataset.simTab);
      return;
    }
    if (btn.id === 'ws-cutsim-queue-job') { queueActiveProgramOnMill(); return; }
    if (btn.id === 'ws-cutsim-download-nc') {
      const text = activeProgramText || $('#ws-cutsim-program')?.value || '';
      if (text.trim()) downloadText(activeProgramName || 'prepared.nc', text);
      return;
    }
    if (btn.id === 'ws-xfm-apply') { applyTransformStack(); return; }
    if (btn.id === 'ws-xfm-revert') {
      if (originalProgramText.trim()) {
        setProgramSource(originalProgramText, activeProgramName, { isOriginal: true });
        const sumEl = $('#ws-xfm-summary');
        if (sumEl) sumEl.innerHTML = '';
      }
      return;
    }
    if (btn.id === 'ws-cutsim-run') { runSimulation(); return; }
    if (btn.id === 'ws-gauntlet-run') { runGauntlet(); return; }
    if (btn.id === 'ws-cutsim-optimize') { runOptimizeFeeds(); return; }
    if (btn.id === 'ws-pareto-run') { runParetoOptimize(); return; }
    if (btn.dataset.paretoApply && paretoResult) {
      const cand = (paretoResult.candidates || []).find(c => c.id === btn.dataset.paretoApply);
      if (cand?.optimized_program) {
        const nextTags = [...appliedTransforms.filter(x => x !== 'OptiPath' && x !== 'Pareto'), 'Pareto'];
        appliedParetoId = cand.id;
        setProgramSource(cand.optimized_program, activeProgramName || 'pareto-optimized.nc', { isOriginal: false, transforms: nextTags });
        renderParetoCard();
      }
      return;
    }
    if (btn.id === 'ws-cutsim-export-stl') { exportMachinedSTL(); return; }
    if (btn.dataset.optiPhase && optiResult) {
      optiPhase = btn.dataset.optiPhase;
      simResult = optiPhase === 'before' ? optiResult.before_sim : optiResult.after_sim;
      closeMoveInspector();
      renderSimSummary();
      return;
    }
    if (btn.id === 'ws-opti-download' && optiResult) {
      const text = optiResult.optimized_program || optiResult.optimized_gcode || '';
      if (text) downloadText('optipath-optimized.nc', text);
      return;
    }
    if (btn.id === 'ws-cutsim-warn-toggle') {
      showAllWarnings = !showAllWarnings;
      renderSimWarnings();
      return;
    }
    if (btn.id === 'ws-opti-apply' && optiResult) {
      const text = optiResult.optimized_program || optiResult.optimized_gcode || '';
      if (text) {
        const nextTags = [...appliedTransforms.filter(x => x !== 'OptiPath' && x !== 'Pareto'), 'OptiPath'];
        appliedParetoId = '';
        setProgramSource(text, activeProgramName || 'optipath-optimized.nc', { isOriginal: false, transforms: nextTags });
        renderOptiPathCard();
        renderParetoCard();
      }
      return;
    }
    if (btn.id === 'ws-op2-fill-facing') {
      $('#ws-op2-program').value = buildDefaultOp2FacingGCode(ctx.getSetup());
      const det = $('#ws-op2-code-details');
      if (det) det.open = true;
      return;
    }
    if (btn.id === 'ws-op2-run') { setActiveTab('op2'); runOp2Flip(); return; }
    if (btn.dataset.op2Stage) { showOp2Stage(btn.dataset.op2Stage); return; }
  });

  // Expose read-only state inspection and clean demo triggers.
  window.__cncdeckCockpit = {
    getState: () => ({
      loaded: !!simResult,
      activeTab,
      viewMode,
      frameIndex,
      selectedMoveIndex,
      moveCount: simResult?.move_stats?.length || 0,
      hasOptiPath: !!optiResult,
      hasGauntlet: !!gauntletResult,
      hasPareto: !!paretoResult,
      hasOp2: !!op2Result,
      liveSyncActive,
    }),
    selectMove(idx) {
      const moves = simResult?.move_stats || [];
      if (idx >= 0 && idx < moves.length) {
        openMoveInspector(moves[idx], idx);
        return true;
      }
      return false;
    },
    selectPeakForceMove() {
      const moves = simResult?.move_stats || [];
      let best = -1, bestF = -1;
      for (let i = 0; i < moves.length; i++) {
        const f = Number(moves[i]?.cutting_force_n) || 0;
        if (f > bestF) { bestF = f; best = i; }
      }
      if (best >= 0) {
        openMoveInspector(moves[best], best);
        return best;
      }
      return -1;
    },
    focusStock: opts => ctx.scene.focusStock?.(opts),
    startOrbit: (degPerSec, opts) => ctx.scene.startOrbit?.(degPerSec, opts),
    stopCamera: () => ctx.scene.stopCameraMotion?.(),
    setTab: setActiveTab,
    setMode,
    runSimulation,
    runGauntlet,
    runOptimize: runOptimizeFeeds,
    runPareto: runParetoOptimize,
  };

  hydrateDefaultToolInputs();
  if (ctx.initialSimTab && ['cut', 'transform', 'optipath', 'op2'].includes(ctx.initialSimTab)) {
    setActiveTab(ctx.initialSimTab);
  }
  if (ctx.initialProgram && String(ctx.initialProgram).trim()) {
    setProgramSource(String(ctx.initialProgram), ctx.initialProgramName || 'active-program.nc', { isOriginal: true });
    if (ctx.autoSimulate) {
      setTimeout(() => { if (!disposed) runSimulation(); }, 50);
    }
  } else {
    renderProgramBar();
  }
  loadPrepareDependencies();

  return {
    syncModels,
    observeStatus,
    controlsSpindle,
    syncSetup() {
      hydrateDefaultToolInputs();
      renderProgramBar();
      syncCadTargetOverlay();
    },
    setTab: setActiveTab,
    setInitialSimTab(tab, jobId) {
      if (tab && ['cut', 'transform', 'optipath', 'op2'].includes(tab)) {
        setActiveTab(tab);
      }
      if (jobId) {
        const intoOp2 = (tab || activeTab) === 'op2';
        if (queuedJobs.length) {
          selectQueuedJobById(String(jobId), { intoOp2 });
        } else {
          pendingJobId = String(jobId);
          loadPrepareDependencies();
        }
      }
    },
    clearSimulation() {
      stopPlayback();
      closeMoveInspector();
      simResult = null;
      optiResult = null;
      gauntletResult = null;
      paretoResult = null;
      appliedParetoId = '';
      op2Result = null;
      ctx.scene.clearDexelStock?.();
      ctx.scene.clearForceToolpath?.();
      syncCadTargetOverlay('uncut');
      const res = $('#ws-cutsim-results');
      if (res) res.hidden = true;
      renderProgramBar();
      renderGauntletCard();
      renderParetoCard();
      renderCockpitHUD();
    },
    dispose() {
      disposed = true;
      stopPlayback();
      closeMoveInspector();
      ctx.scene.clearCadTarget?.(false);
      ctx.hudEl?.removeEventListener('click', onHudClick);
      ctx.hudEl?.removeEventListener('input', onHudInput);
      ctx.inspectorEl?.removeEventListener('click', onInspectorClick);
      ctx.stageEl?.classList.remove('has-cockpit-hud');
      if (window.__cncdeckCockpit) delete window.__cncdeckCockpit;
    },
  };
}
