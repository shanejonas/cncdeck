import { sentenceCase, toolName } from './machining.js';
import {
  buildProbeSpec,
  defaultProbeForm,
  probeResultSection,
  probeRoutineDiagramSVG,
  probeRoutineFields,
  ROUTINES,
  WCS_OPTIONS,
} from './probing.js';
import {
  attachHeatmapInteractions,
  stockEdgeDiagramSVG,
  surfaceHeatmapSVG,
} from './metrology.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));
const fmt = (v, digits = 3) => (typeof v === 'number' && Number.isFinite(v) ? v.toFixed(digits) : '—');
const fmtDate = v => (v ? new Date(v).toLocaleString() : '—');

const EDGES = [
  ['front_y', 'Front edge (−Y, probe +Y along X)'],
  ['back_y', 'Back edge (+Y, probe −Y along X)'],
  ['left_x', 'Left edge (−X, probe +X along Y)'],
  ['right_x', 'Right edge (+X, probe −X along Y)'],
];

const RELIEF_SCALES = [
  [0, 'Off'],
  [1, '1×'],
  [5, '5×'],
  [10, '10×'],
];

const ROUTINE_ACTION_LABELS = {
  xy_corner: 'Probe XYZ corner',
  z_surface: 'Probe Z height',
  bore_center: 'Probe bore center',
  boss_center: 'Probe boss center',
  web_pocket: 'Probe web / pocket',
};

export function mountSetupProbeInspector(host, ctx) {
  const hasExplicitInitialWcs = WCS_OPTIONS.includes(ctx.initialWcs);
  const initWcs = hasExplicitInitialWcs ? ctx.initialWcs : 'G54';
  let wcsUserTouched = hasExplicitInitialWcs;
  let probeForm = { ...defaultProbeForm(), wcs: initWcs };
  let probeAutoStageTouched = false;
  let bossDimsTouched = false;
  let angleAutoStage = null;
  let angleForm = {
    wcs: initWcs,
    edge: 'front_y',
    span_mm: 40,
    search_mm: 12,
    apply_rotation: false,
  };
  let probeResult = null;
  let probeCal = null;
  let stockAngle = null;
  let machiningSetup = null;
  let surfaceMaps = [];
  let selectedMapId = '';
  let reliefScale = 5;
  let jogOpen = false;
  let jogStep = 1;
  let advOpen = false;
  let gridAdvOpen = false;
  let status = ctx.getStatus?.() || null;
  let busy = false;
  let busyAction = '';
  let busyLabel = '';
  const cardError = { probe: '', angle: '', surface: '' };
  let surfaceApplyNotice = '';
  let mapBoundsDirty = false;
  let mapDraft = null;
  let panelActive = false;
  let disposed = false;

  function isEditingForm() {
    const ae = document.activeElement;
    return !!(ae && host.contains(ae) && ['INPUT', 'SELECT', 'TEXTAREA'].includes(ae.tagName));
  }

  function stockFootprintXY() {
    const stock = ctx.getSetup?.()?.stock;
    const sz = stock?.size || [80, 60, 20];
    return [Number(sz[0]) || 80, Number(sz[1]) || 60];
  }

  function stockDefaults(wcsOverride) {
    const [sx, sy] = stockFootprintXY();
    const insetX = sx > 24 ? 5 : Math.max(1, sx * 0.1);
    const insetY = sy > 24 ? 5 : Math.max(1, sy * 0.1);
    const wcs = WCS_OPTIONS.includes(wcsOverride)
      ? wcsOverride
      : (WCS_OPTIONS.includes(mapDraft?.wcs) ? mapDraft.wcs : initWcs);
    const widthX = Number(Math.max(6, sx - insetX * 2).toFixed(1));
    const heightY = Number(Math.max(6, sy - insetY * 2).toFixed(1));
    const stockPos = ctx.getSetup?.()?.stock?.pose?.position;
    const activeWcs = machiningSetup?.active_wcs || 'G54';
    const wo = wcs === activeWcs ? machiningSetup?.resolved_work_origin?.position : null;
    let ox, oy;
    if (Array.isArray(wo) && wo.length >= 2 && Array.isArray(stockPos) && stockPos.length >= 2) {
      ox = Number(((stockPos[0] - sx / 2 + insetX) - wo[0]).toFixed(1));
      oy = Number(((stockPos[1] - sy / 2 + insetY) - wo[1]).toFixed(1));
    } else {
      const po = machiningSetup?.probed_origins?.[wcs];
      const centered = probeResult?.routine === 'boss_center'
        || probeForm.routine === 'boss_center'
        || (Array.isArray(po?.routines) && po.routines.includes('boss_center'));
      ox = centered ? Number((-widthX / 2).toFixed(1)) : Number(insetX.toFixed(1));
      oy = centered ? Number((-heightY / 2).toFixed(1)) : Number(insetY.toFixed(1));
    }
    return {
      wcs,
      origin_x_mm: ox,
      origin_y_mm: oy,
      width_x_mm: widthX,
      height_y_mm: heightY,
      nx: 3,
      ny: 3,
      clearance_z_mm: 5,
      search_depth_mm: 10,
      feed_mm_min: 40,
      reference_z_mode: 'origin',
    };
  }

  function ensureMapDraft() {
    if (!mapDraft) mapDraft = stockDefaults(initWcs);
    return mapDraft;
  }

  function isWcsProbed(wcs) {
    const key = wcs || 'G54';
    const po = machiningSetup?.probed_origins?.[key];
    if (po?.current_session === true) {
      const axes = Array.isArray(po.probed_axes) ? po.probed_axes : null;
      if (!axes || (axes[0] && axes[1])) return true;
    }
    const setupRev = ctx.getSetup?.()?.revision;
    const orig = machiningSetup?.origin;
    if (key === 'G54' && Number.isFinite(setupRev) && orig?.state === 'completed' && orig?.result?.revision === setupRev) return true;
    return false;
  }

  function selectedMap() {
    if (!surfaceMaps.length) return null;
    return surfaceMaps.find(m => m.id === selectedMapId) || surfaceMaps[0];
  }

  function sync3DOverlays() {
    if (!panelActive || disposed) return;
    const map = selectedMap();
    if (!map || reliefScale <= 0) {
      ctx.scene?.clearSurfaceMapOverlay?.();
    } else {
      ctx.scene?.renderSurfaceMapOverlay?.(map, { exaggeration: reliefScale, visible: true });
    }
    const d = ensureMapDraft();
    ctx.scene?.renderSurfaceGridPreview?.(d, true, { wcsProbed: isWcsProbed(d.wcs) });
  }

  function programXYBounds() {
    const bounds = ctx.getProgramBounds?.();
    if (!bounds?.X || !bounds?.Y) return null;
    return {
      minX: bounds.X.min,
      maxX: bounds.X.max,
      minY: bounds.Y.min,
      maxY: bounds.Y.max,
    };
  }

  function modeledStockStatus() {
    const setup = ctx.getSetup?.();
    if (!setup || setup.stock?.removed_for_setup) {
      return { available: false, reason: 'stock removed' };
    }
    if (ctx.getDirty?.()) {
      return { available: false, reason: 'unsaved setup edits' };
    }
    const mounted = Array.isArray(setup.vises) && setup.vises.some(v => v?.jaws?.fixed?.mounted);
    if (!mounted) {
      return { available: false, reason: 'mount & indicate fixed jaw first' };
    }
    return { available: true, reason: '' };
  }

  function hasModeledStock() {
    return modeledStockStatus().available;
  }

  function routineSupportsAutoStage(routine) {
    return ['z_surface', 'xy_corner', 'boss_center'].includes(routine);
  }

  function renderCardError(key) {
    const raw = String(cardError[key] || '').trim();
    if (!raw) return '';
    const msg = sentenceCase(raw);
    const needsHome = /\bhom(?:e|ed|ing)\b/i.test(msg);
    const isIdle = !!status?.connected && !status?.stale && status?.report?.state === 'Idle';
    const homeBtn = needsHome
      ? `<div class="actions sp-error-actions"><button type="button" class="secondary" data-action="manual-home" ${isIdle && !busy ? '' : 'disabled'}>Home XYZ</button></div>`
      : '';
    return `<div class="ws-problem sp-card-error" role="alert"><p>${esc(msg)}</p>${homeBtn}</div>`;
  }

  function renderLiveHeader() {
    const s = status;
    const r = s?.report;
    const connected = !!s?.connected && !s?.stale;
    const isIdle = connected && r?.state === 'Idle' && (r?.spindle?.[0] ?? 0) === 0;
    const tool = r?.tool?.[0];
    const tlo = r?.tool?.[1];
    const probeLoaded = tool === 999990;
    const toolWaiting = r?.state === 'Tool' || (machiningSetup?.cutter?.state === 'tool_change_wait' && !(r?.state === 'Idle' && probeLoaded));
    const toolLibrary = ctx.getToolLibrary?.() || [];
    const calDia = probeCal?.calibrated_ball_diameter_mm;
    const calBadge = Number.isFinite(calDia)
      ? `<span class="badge">Ball Ø ${calDia.toFixed(3)} mm</span>`
      : '<span class="badge neutral">Ball Ø 2.00 mm</span>';

    const jogDrawer = jogOpen ? `<div class="sp-jog-drawer">
      <div class="sp-jog-steps" role="group" aria-label="Quick jog step">
        ${[0.01, 0.1, 1, 5].map(v => `<button type="button" class="${jogStep === v ? '' : 'secondary'}" data-sp-step="${v}">${v} mm</button>`).join('')}
      </div>
      <div class="sp-jog-grid">
        <div class="sp-xy-pad">
          <button type="button" class="secondary sp-yp" data-sp-jog="Y:1" ${isIdle && !busy ? '' : 'disabled'}>↑ Y+</button>
          <button type="button" class="secondary sp-xm" data-sp-jog="X:-1" ${isIdle && !busy ? '' : 'disabled'}>← X−</button>
          <button type="button" class="secondary sp-xp" data-sp-jog="X:1" ${isIdle && !busy ? '' : 'disabled'}>X+ →</button>
          <button type="button" class="secondary sp-ym" data-sp-jog="Y:-1" ${isIdle && !busy ? '' : 'disabled'}>↓ Y−</button>
        </div>
        <div class="sp-z-pad">
          <button type="button" class="secondary" data-sp-jog="Z:1" ${isIdle && !busy ? '' : 'disabled'}>↑ Z+</button>
          <button type="button" class="secondary" data-sp-jog="Z:-1" ${isIdle && !busy ? '' : 'disabled'}>↓ Z−</button>
        </div>
      </div>
      <div class="actions">
        <button type="button" class="secondary" data-action="manual-home" ${isIdle && !busy ? '' : 'disabled'}>Home XYZ</button>
        <button type="button" class="danger" data-sp-action="halt" ${connected ? '' : 'disabled'}>Halt</button>
        <a class="button quiet" href="#pendant">Full Pendant →</a>
      </div>
    </div>` : '';

    return `<section class="sp-live-strip" aria-label="Live probe status and quick jog">
      <div class="sp-dro-row">
        <div class="sp-dro-cell"><span>WORK X</span><strong class="mono" data-sp-axis="work:0">${fmt(r?.work_position?.[0])}</strong><small class="mono">M <span data-sp-axis="mach:0">${fmt(r?.machine_position?.[0])}</span></small></div>
        <div class="sp-dro-cell"><span>WORK Y</span><strong class="mono" data-sp-axis="work:1">${fmt(r?.work_position?.[1])}</strong><small class="mono">M <span data-sp-axis="mach:1">${fmt(r?.machine_position?.[1])}</span></small></div>
        <div class="sp-dro-cell"><span>WORK Z</span><strong class="mono" data-sp-axis="work:2">${fmt(r?.work_position?.[2])}</strong><small class="mono">M <span data-sp-axis="mach:2">${fmt(r?.machine_position?.[2])}</span></small></div>
      </div>
      <div class="sp-tool-row">
        <div class="sp-tool-meta">
          <span class="mono"><strong>${esc(toolName(tool, toolLibrary))}</strong></span>
          ${Number.isFinite(tlo) ? `<span class="mono fine sp-nowrap">TLO ${fmt(tlo)} mm</span>` : ''}
          ${calBadge}
        </div>
        <div class="actions">
          ${toolWaiting ? `<button type="button" data-sp-action="confirm-probe" ${busy ? 'disabled' : ''}>${busy ? 'Confirming &amp; probing TLO…' : 'Confirm 3D Probe installed'}</button>` : !probeLoaded ? `<button type="button" class="secondary" data-sp-action="load-probe" ${isIdle && !busy ? '' : 'disabled'}>${busy ? 'Loading 3D Probe…' : 'Load 3D Probe'}</button>` : '<span class="sp-status-pill"><i class="sp-status-dot" aria-hidden="true"></i>3D Probe ready</span>'}
          ${busy ? `<button type="button" class="danger" data-sp-action="halt">Halt</button>` : ''}
          <button type="button" class="secondary" data-sp-action="toggle-jog">${jogOpen ? 'Hide Quick Jog' : 'Quick Jog'}</button>
        </div>
      </div>
      ${busyLabel ? `<p class="fine mono">${esc(busyLabel)}</p>` : ''}
      ${jogDrawer}
    </section>`;
  }

  function renderGeneralProbing() {
    const s = status;
    const isIdle = !!s?.connected && !s?.stale && s?.report?.state === 'Idle';
    const pf = probeForm;
    const stockState = modeledStockStatus();
    const canAuto = stockState.available && routineSupportsAutoStage(pf.routine);
    if (!probeAutoStageTouched) pf.auto_stage = canAuto;
    const autoChecked = canAuto && !!pf.auto_stage;
    const diagram = probeRoutineDiagramSVG(pf.routine, pf);
    const wcsSelection = pf.set_origin === false ? 'none' : (pf.wcs || 'G54');
    const actionLabel = ROUTINE_ACTION_LABELS[pf.routine] || 'Run 3D probe';
    const routineFields = probeRoutineFields(pf, { plateThicknessInAdvanced: true });
    const routineGridClass = pf.routine === 'xy_corner' || pf.routine === 'bore_center' ? 'one' : 'two';

    return `<section class="sp-card" aria-labelledby="sp-probe-title">
      <div class="panel-head">
        <h3 id="sp-probe-title">1. Locate Stock &amp; 3D Probe</h3>
        <span class="badge neutral">${esc(wcsSelection === 'none' ? 'Measure only' : wcsSelection)}</span>
      </div>
      <p class="fine">${autoChecked ? 'Auto-stages from modeled stock (retract Z → XY transit → protected descent), then probes Z first and sets your WCS origin.' : 'Position the 3D Touch Probe at the start point shown below and start probing.'}</p>
      <div class="sp-diagram-slot">${diagram}</div>
      <form id="sp-probe-form">
        <div class="ws-fields two">
          <div class="sp-field-full">
            <label for="sp-probe-routine">Routine</label>
            <select id="sp-probe-routine" name="routine">
              ${ROUTINES.map(([id, label]) => `<option value="${id}" ${pf.routine === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}
            </select>
          </div>
          <div class="sp-field-full">
            <label for="sp-probe-wcs">Target WCS</label>
            <select id="sp-probe-wcs" name="wcs">
              ${WCS_OPTIONS.map(w => `<option value="${w}" ${wcsSelection === w ? 'selected' : ''}>${w}</option>`).join('')}
              <option value="none" ${wcsSelection === 'none' ? 'selected' : ''}>Don't store (measure only)</option>
            </select>
          </div>
        </div>
        <label class="inline-check sp-check-row">
          <input id="sp-probe-autostage" name="auto_stage" type="checkbox" ${autoChecked ? 'checked' : ''} ${canAuto ? '' : 'disabled'}>
          <span>Auto-stage from modeled stock${canAuto ? '' : (routineSupportsAutoStage(pf.routine) ? ` (${stockState.reason})` : ' (manual start required for internal bores/pockets)')}</span>
        </label>
        ${routineFields ? `<div class="ws-fields ${routineGridClass}">${routineFields}</div>` : ''}
        <details id="sp-probe-adv-details" class="sp-adv-details"${advOpen ? ' open' : ''}>
          <summary>Advanced options</summary>
          <div class="ws-fields two">
            <div><label for="sp-search">Search (mm)</label><input id="sp-search" name="search_distance_mm" type="number" min="1" max="50" step="any" value="${esc(pf.search_distance_mm)}" required></div>
            <div><label for="sp-clearance">Clearance (mm)</label><input id="sp-clearance" name="clearance_mm" type="number" min="1" max="50" step="any" value="${esc(pf.clearance_mm)}" required></div>
            <div><label for="sp-depth">Depth (mm)</label><input id="sp-depth" name="probe_depth_mm" type="number" min="1" max="30" step="any" value="${esc(pf.probe_depth_mm)}" required></div>
            <div><label for="sp-feed">Feed (mm/min)</label><input id="sp-feed" name="feed_mm_min" type="number" min="10" max="300" step="any" value="${esc(pf.feed_mm_min)}" required></div>
            <div><label for="sp-ball">Ball Ø (mm)</label><input id="sp-ball" name="ball_diameter_mm" type="number" min="0.5" max="10" step="any" value="${esc(pf.ball_diameter_mm)}" required></div>
            ${pf.routine === 'z_surface' ? `<div><label for="probe-plate-thickness">Touchplate thickness (mm)</label><input id="probe-plate-thickness" name="plate_thickness_mm" type="number" min="0" max="50" step="any" value="${esc(pf.plate_thickness_mm ?? 0)}"></div>` : ''}
          </div>
        </details>
        ${renderCardError('probe')}
        <div class="actions">
          <button type="submit" id="sp-probe-submit" ${isIdle && !busy ? '' : 'disabled'}>${busy && busyAction === 'probe' ? esc(actionLabel.replace(/^Probe\b/, 'Probing').replace(/^Run\b/, 'Running') + '…') : esc(actionLabel)}</button>
        </div>
      </form>
      ${probeResultSection(probeResult, fmt)}
    </section>`;
  }

  function renderSkewSection() {
    const s = status;
    const isIdle = !!s?.connected && !s?.stale && s?.report?.state === 'Idle';
    const stockState = modeledStockStatus();
    const res = stockAngle;
    const angleSummary = res && Number.isFinite(res.angle_degrees)
      ? `<div class="result section-space">
          <div class="panel-head">
            <strong>Measured skew: <span class="mono">${res.angle_degrees >= 0 ? '+' : ''}${fmt(res.angle_degrees, 4)}°</span></strong>
            <span class="badge ${res.applied ? '' : 'warn'}">${res.applied ? 'Applied to ' + esc(res.wcs) : 'Measured only'}</span>
          </div>
          <p class="fine">${esc(res.edge)} · ${esc(res.wcs)} · ${esc(fmtDate(res.measured_at))}</p>
          <div class="actions">
            <button type="button" class="secondary" data-sp-action="carry-skew">Carry ${res.angle_degrees >= 0 ? '+' : ''}${res.angle_degrees.toFixed(3)}° to Prepare →</button>
          </div>
        </div>`
      : '';

    return `<section class="sp-card" aria-labelledby="sp-skew-title">
      <div class="panel-head">
        <h3 id="sp-skew-title">2. Stock Skew Angle (Optional)</h3>
        <span class="badge neutral">2-point edge</span>
      </div>
      <div class="sp-diagram-slot">${stockEdgeDiagramSVG(angleForm.edge)}</div>
      <form id="sp-angle-form">
        <div class="ws-fields two">
          <div class="sp-field-full">
            <label for="sp-angle-edge">Edge</label>
            <select id="sp-angle-edge" name="edge">${EDGES.map(([id, label]) => `<option value="${id}" ${angleForm.edge === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}</select>
          </div>
          <div class="sp-field-full">
            <label for="sp-angle-wcs">WCS</label>
            <select id="sp-angle-wcs" name="wcs">${WCS_OPTIONS.map(w => `<option value="${w}" ${angleForm.wcs === w ? 'selected' : ''}>${w}</option>`).join('')}</select>
          </div>
          <div>
            <label for="sp-angle-span">Span (mm)</label>
            <input id="sp-angle-span" name="span_mm" type="number" min="5" max="250" step="any" value="${esc(angleForm.span_mm)}" required>
          </div>
          <div>
            <label for="sp-angle-search">Search (mm)</label>
            <input id="sp-angle-search" name="search_mm" type="number" min="1" max="50" step="any" value="${esc(angleForm.search_mm)}" required>
          </div>
        </div>
        <label class="inline-check sp-check-row">
          <input id="sp-angle-autostage" name="auto_stage" type="checkbox" ${(angleAutoStage === null ? stockState.available : angleAutoStage) && stockState.available ? 'checked' : ''} ${stockState.available ? '' : 'disabled'}>
          <span>Auto-stage from modeled stock${stockState.available ? '' : ` (${stockState.reason})`}</span>
        </label>
        <label class="inline-check sp-check-row">
          <input id="sp-angle-apply" name="apply_rotation" type="checkbox" ${angleForm.apply_rotation ? 'checked' : ''}>
          <span>Apply rotation to WCS</span>
        </label>
        ${renderCardError('angle')}
        <div class="actions">
          <button type="submit" class="secondary" ${isIdle && !busy ? '' : 'disabled'}>${busy && busyAction === 'angle' ? 'Probing stock angle…' : 'Probe stock angle'}</button>
        </div>
      </form>
      ${angleSummary}
    </section>`;
  }

  function renderSurfaceMapSection() {
    const s = status;
    const isIdle = !!s?.connected && !s?.stale && s?.report?.state === 'Idle';
    const d = ensureMapDraft();
    const cur = selectedMap();
    const wcsProbed = isWcsProbed(d.wcs);

    const mapPicker = surfaceMaps.length
      ? `<div class="sp-map-toolbar">
          <select id="sp-map-select" aria-label="Select Z surface map">
            ${surfaceMaps.map(m => {
              const span = Number.isFinite(m.max_z_mm) && Number.isFinite(m.min_z_mm) ? (m.max_z_mm - m.min_z_mm).toFixed(3) : '0.000';
              return `<option value="${esc(m.id)}" ${cur?.id === m.id ? 'selected' : ''}>${esc(m.wcs || 'G54')} · ${m.nx}×${m.ny} (${fmt(m.width_x_mm, 0)}×${fmt(m.height_y_mm, 0)} mm · Δ${span} mm)</option>`;
            }).join('')}
          </select>
          <div class="sp-relief-pills" role="group" aria-label="Vertical Z exaggeration on 3D stock" title="Vertical Z exaggeration of the 3D surface heatmap overlay on the stock">
            <span class="fine">3D Z scale:</span>
            ${RELIEF_SCALES.map(([scale, label]) => `<button type="button" class="${reliefScale === scale ? '' : 'secondary'}" data-sp-relief="${scale}" title="${scale === 0 ? 'Hide 3D surface overlay' : `Exaggerate measured Z variation ${scale}× vertically on the 3D stock`}">${label}</button>`).join('')}
          </div>
        </div>`
      : '';

    const maxZLabel = cur && Number.isFinite(cur.max_z_mm)
      ? `${cur.max_z_mm >= 0 ? '+' : ''}${cur.max_z_mm.toFixed(3)} mm`
      : '';
    const mapWcs = cur?.wcs || d.wcs || 'G54';
    const heatmapHtml = cur
      ? `<div class="section-space">
          ${surfaceHeatmapSVG(cur, { idPrefix: 'setup-hm', programBounds: programXYBounds() })}
          <div class="actions section-space">
            <button type="button" class="secondary" data-sp-action="apply-surface-max-z" ${!isIdle || busy ? 'disabled' : ''} title="Set ${esc(mapWcs)} Z=0 to the highest probed point (${esc(maxZLabel)}) so facing passes do not exceed planned depth of cut">${busy && busyAction === 'apply-max-z' ? 'Updating Z=0…' : `Use Max Z as ${esc(mapWcs)} Z=0`}</button>
            <button type="button" class="secondary" data-sp-action="carry-surface-map">Use for Z-Warp in Prepare →</button>
          </div>
          ${surfaceApplyNotice ? `<p class="ws-note good" role="status">${esc(surfaceApplyNotice)}</p>` : ''}
        </div>`
      : '<p class="fine">Planned grid points are previewed on the 3D stock (red points fall outside modeled stock).</p>';

    const staleWcsWarning = !wcsProbed
      ? `<div class="sp-wcs-warn" role="status">
          <p><strong>${esc(d.wcs)} X/Y has not been probed this session</strong> — probe XYZ corner first so grid points land on the stock.</p>
          <button type="button" class="quiet sp-jump-btn" data-sp-action="jump-xyz-corner">Jump to XYZ corner ↑</button>
        </div>`
      : '';

    return `<section class="sp-card" aria-labelledby="sp-map-title">
      <div class="panel-head">
        <h3 id="sp-map-title">3. Z Surface Map &amp; Height Heatmap</h3>
      </div>
      <form id="sp-surface-form" class="section-space">
        <div class="actions">
          <button type="submit" id="sp-surface-submit" ${isIdle && !busy ? '' : 'disabled'}>${busy && busyAction === 'surface' ? 'Probing Z surface map…' : 'Probe Z surface map'}</button>
          <button type="button" class="secondary" data-sp-action="fill-stock-bounds">Fill from stock</button>
        </div>
        ${staleWcsWarning}
        ${renderCardError('surface')}
        <div class="ws-fields two section-space">
          <div><label for="sp-surf-ox">Origin X (mm)</label><input id="sp-surf-ox" name="origin_x_mm" type="number" step="any" value="${esc(d.origin_x_mm)}" required></div>
          <div><label for="sp-surf-oy">Origin Y (mm)</label><input id="sp-surf-oy" name="origin_y_mm" type="number" step="any" value="${esc(d.origin_y_mm)}" required></div>
          <div><label for="sp-surf-w">Width X (mm)</label><input id="sp-surf-w" name="width_x_mm" type="number" min="2" max="280" step="any" value="${esc(d.width_x_mm)}" required></div>
          <div><label for="sp-surf-h">Length Y (mm)</label><input id="sp-surf-h" name="height_y_mm" type="number" min="2" max="200" step="any" value="${esc(d.height_y_mm)}" required></div>
          <div><label for="sp-surf-nx">Points X</label><input id="sp-surf-nx" name="nx" type="number" min="2" max="25" step="1" value="${esc(d.nx)}" required></div>
          <div><label for="sp-surf-ny">Points Y</label><input id="sp-surf-ny" name="ny" type="number" min="2" max="25" step="1" value="${esc(d.ny)}" required></div>
        </div>
        <details id="sp-grid-adv-details" class="sp-adv-details"${gridAdvOpen ? ' open' : ''}>
          <summary>Grid options</summary>
          <div class="ws-fields two">
            <div><label for="sp-surf-wcs">WCS</label><select id="sp-surf-wcs" name="wcs">${WCS_OPTIONS.map(w => `<option value="${w}" ${d.wcs === w ? 'selected' : ''}>${w}</option>`).join('')}</select></div>
            <div><label for="sp-surf-ref">Reference Z</label><select id="sp-surf-ref" name="reference_z_mode"><option value="origin" ${d.reference_z_mode === 'origin' ? 'selected' : ''}>Origin (0,0)</option><option value="max" ${d.reference_z_mode === 'max' ? 'selected' : ''}>Grid max (highest point)</option><option value="mean" ${d.reference_z_mode === 'mean' ? 'selected' : ''}>Grid mean</option></select></div>
            <div><label for="sp-surf-clear">Clearance Z (mm)</label><input id="sp-surf-clear" name="clearance_z_mm" type="number" min="1" max="50" step="any" value="${esc(d.clearance_z_mm)}" required></div>
            <div><label for="sp-surf-depth">Search depth (mm)</label><input id="sp-surf-depth" name="search_depth_mm" type="number" min="1" max="30" step="any" value="${esc(d.search_depth_mm)}" required></div>
            <div><label for="sp-surf-feed">Feed (mm/min)</label><input id="sp-surf-feed" name="feed_mm_min" type="number" min="10" max="200" step="any" value="${esc(d.feed_mm_min)}" required></div>
          </div>
        </details>
      </form>
      ${mapPicker}
      ${heatmapHtml}
    </section>`;
  }

  function render() {
    if (disposed || !host) return;
    const prevAdv = host.querySelector('#sp-probe-adv-details');
    if (prevAdv) advOpen = !!prevAdv.open;
    const prevGridAdv = host.querySelector('#sp-grid-adv-details');
    if (prevGridAdv) gridAdvOpen = !!prevGridAdv.open;
    host.innerHTML = `<div class="sp-root">
      ${renderLiveHeader()}
      ${renderGeneralProbing()}
      ${renderSkewSection()}
      ${renderSurfaceMapSection()}
    </div>`;
    attachHeatmapInteractions(host);
    sync3DOverlays();
  }

  async function refreshData() {
    const [cal, angle, maps, mSetup] = await Promise.all([
      ctx.api('/metrology/probe-calibration').catch(() => null),
      ctx.api('/metrology/stock-angle').catch(() => null),
      ctx.api('/metrology/surface-maps').catch(() => []),
      ctx.api('/machining/setup').catch(() => null),
    ]);
    if (disposed) return;
    probeCal = (cal && cal.calibrated !== false && Number.isFinite(cal.calibrated_ball_diameter_mm)) ? cal : null;
    if (Number.isFinite(probeCal?.calibrated_ball_diameter_mm) && probeCal.calibrated_ball_diameter_mm > 0) {
      probeForm.ball_diameter_mm = Number(probeCal.calibrated_ball_diameter_mm.toFixed(4));
    }
    if (angle && Number.isFinite(angle.angle_degrees)) {
      stockAngle = angle;
    }
    if (mSetup) {
      machiningSetup = mSetup;
      ctx.onMachiningSetupChanged?.(mSetup);
      const activeWcs = WCS_OPTIONS.includes(mSetup.active_wcs) ? mSetup.active_wcs : '';
      if (!wcsUserTouched && activeWcs) {
        probeForm.wcs = activeWcs;
        angleForm.wcs = activeWcs;
        if (!mapBoundsDirty) {
          mapDraft = stockDefaults(activeWcs);
        } else if (mapDraft) {
          mapDraft.wcs = activeWcs;
        }
      } else if (!mapBoundsDirty) {
        mapDraft = stockDefaults(mapDraft?.wcs);
      }
    }
    surfaceMaps = Array.isArray(maps) ? maps : [];
    if (!selectedMapId && surfaceMaps.length) selectedMapId = surfaceMaps[0].id;
    if (!isEditingForm()) render();
    else sync3DOverlays();
  }

  async function runBusy(label, fn, cardKey = '', actionKey = cardKey) {
    if (busy) return;
    busy = true;
    busyAction = actionKey || '';
    busyLabel = label || '';
    if (cardKey) cardError[cardKey] = '';
    render();
    try {
      await fn();
    } catch (e) {
      if (cardKey) cardError[cardKey] = e.message || String(e);
      else ctx.showError?.(e);
    } finally {
      busy = false;
      busyAction = '';
      busyLabel = '';
      if (!disposed) render();
    }
  }

  async function ensureProbeLoaded(cardKey, allowToolZero = false) {
    const r = status?.report;
    const tool = r?.tool?.[0];
    if (tool === 999990 || (allowToolZero && tool === 0)) return true;
    if (r?.state === 'Tool' || machiningSetup?.cutter?.state === 'tool_change_wait') {
      cardError[cardKey] = '3D Touch Probe (T999990) load is waiting — install the probe and click Confirm 3D Probe installed, then retry.';
      return false;
    }
    await ctx.api('/machining/cutter', 'POST', { tool: 999990, confirmed: true });
    for (let i = 0; i < 4; i++) {
      await new Promise(resolve => setTimeout(resolve, 150));
      const [st, ms] = await Promise.all([
        ctx.api('/status').catch(() => status),
        ctx.api('/machining/setup').catch(() => machiningSetup),
      ]);
      status = st;
      if (ms) machiningSetup = ms;
      if (status?.report?.tool?.[0] === 999990 && status?.report?.state === 'Idle') {
        return true;
      }
      if (status?.report?.state === 'Tool' || machiningSetup?.cutter?.state === 'tool_change_wait') {
        break;
      }
    }
    cardError[cardKey] = '3D Touch Probe (T999990) load started — install the probe and click Confirm 3D Probe installed, then retry.';
    return false;
  }

  function readSurfaceDraftFromForm(form) {
    const fd = new FormData(form);
    return {
      wcs: String(fd.get('wcs') || mapDraft?.wcs || initWcs),
      origin_x_mm: Number(fd.get('origin_x_mm')),
      origin_y_mm: Number(fd.get('origin_y_mm')),
      width_x_mm: Number(fd.get('width_x_mm')),
      height_y_mm: Number(fd.get('height_y_mm')),
      nx: Number(fd.get('nx')),
      ny: Number(fd.get('ny')),
      clearance_z_mm: Number(fd.get('clearance_z_mm') || mapDraft?.clearance_z_mm || 5),
      search_depth_mm: Number(fd.get('search_depth_mm') || mapDraft?.search_depth_mm || 10),
      feed_mm_min: Number(fd.get('feed_mm_min') || mapDraft?.feed_mm_min || 40),
      reference_z_mode: String(fd.get('reference_z_mode') || mapDraft?.reference_z_mode || 'origin'),
    };
  }

  function readAngleFormFromDOM(form) {
    const fd = new FormData(form);
    const spanVal = fd.get('span_mm');
    const searchVal = fd.get('search_mm');
    return {
      wcs: String(fd.get('wcs') || angleForm.wcs || initWcs),
      edge: String(fd.get('edge') || angleForm.edge || 'front_y'),
      span_mm: spanVal !== null && spanVal !== '' ? Number(spanVal) : angleForm.span_mm,
      search_mm: searchVal !== null && searchVal !== '' ? Number(searchVal) : angleForm.search_mm,
      apply_rotation: fd.get('apply_rotation') === 'on',
    };
  }

  host.addEventListener('toggle', event => {
    const det = event.target;
    if (det.id === 'sp-probe-adv-details') advOpen = det.open;
    if (det.id === 'sp-grid-adv-details') gridAdvOpen = det.open;
  }, true);

  host.addEventListener('input', event => {
    const t = event.target;
    if (t.closest('#sp-probe-form')) {
      if (t.name === 'expected_width_mm' || t.name === 'expected_length_mm') bossDimsTouched = true;
      const form = host.querySelector('#sp-probe-form');
      if (form) probeForm = { ...probeForm, ...buildProbeSpec(form) };
      return;
    }
    if (t.closest('#sp-angle-form')) {
      const form = host.querySelector('#sp-angle-form');
      if (form) angleForm = readAngleFormFromDOM(form);
      return;
    }
    if (t.closest('#sp-surface-form')) {
      mapBoundsDirty = true;
      mapDraft = readSurfaceDraftFromForm(host.querySelector('#sp-surface-form'));
      sync3DOverlays();
    }
  });

  host.addEventListener('change', event => {
    const t = event.target;
    if (t.id === 'sp-probe-routine') {
      const form = host.querySelector('#sp-probe-form');
      if (form) probeForm = { ...probeForm, ...buildProbeSpec(form), routine: t.value };
      else probeForm.routine = t.value;
      if (t.value === 'boss_center' && !bossDimsTouched) {
        const [sx, sy] = stockFootprintXY();
        probeForm.expected_width_mm = Number(sx.toFixed(2));
        probeForm.expected_length_mm = Number(sy.toFixed(2));
      }
      if (!mapBoundsDirty) mapDraft = stockDefaults();
      cardError.probe = '';
      render();
      return;
    }
    if (t.id === 'sp-probe-autostage') {
      probeAutoStageTouched = true;
      probeForm.auto_stage = !!t.checked;
      render();
      return;
    }
    if (t.id === 'sp-angle-autostage') {
      angleAutoStage = !!t.checked;
      return;
    }
    if (t.id === 'probe-corner' || t.id === 'probe-axis' || t.id === 'probe-feature' || t.id === 'sp-probe-wcs') {
      if (t.id === 'sp-probe-wcs') wcsUserTouched = true;
      const form = host.querySelector('#sp-probe-form');
      if (form) probeForm = { ...probeForm, ...buildProbeSpec(form) };
      render();
      return;
    }
    if (t.closest('#sp-angle-form')) {
      if (t.id === 'sp-angle-wcs') wcsUserTouched = true;
      const form = host.querySelector('#sp-angle-form');
      if (form) angleForm = readAngleFormFromDOM(form);
      if (t.id === 'sp-angle-edge') render();
      return;
    }
    if (t.id === 'sp-map-select') {
      selectedMapId = t.value;
      render();
      return;
    }
    if (t.closest('#sp-surface-form')) {
      if (t.id === 'sp-surf-wcs') wcsUserTouched = true;
      mapBoundsDirty = true;
      mapDraft = readSurfaceDraftFromForm(host.querySelector('#sp-surface-form'));
      if (t.id === 'sp-surf-wcs') render();
      else sync3DOverlays();
    }
  });

  host.addEventListener('submit', event => {
    const form = event.target;
    if (form.id === 'sp-probe-form') {
      event.preventDefault();
      const spec = buildProbeSpec(form);
      probeForm = { ...probeForm, ...spec };
      const label = `${ROUTINE_ACTION_LABELS[spec.routine] || 'Probing'}…`;
      runBusy(label, async () => {
        const allowZero = spec.routine === 'z_surface';
        if (!await ensureProbeLoaded('probe', allowZero)) return;
        probeResult = null;
        const rev = await ctx.api('/machining/probe-routines/review', 'POST', spec);
        const rec = await ctx.api('/machining/probe-routines/run', 'POST', { review_id: rev.id, confirmed: true });
        probeResult = rec;
        status = await ctx.api('/status');
        ctx.onProbeCompleted?.(rec);
        await refreshData();
      }, 'probe');
      return;
    }
    if (form.id === 'sp-angle-form') {
      event.preventDefault();
      angleForm = readAngleFormFromDOM(form);
      const fd = new FormData(form);
      const spec = {
        wcs: angleForm.wcs,
        edge: angleForm.edge,
        span_mm: angleForm.span_mm,
        search_mm: angleForm.search_mm,
        feed_mm_min: 40,
        apply_rotation: angleForm.apply_rotation,
        auto_stage: fd.get('auto_stage') === 'on',
      };
      runBusy('Probing stock angle…', async () => {
        if (!await ensureProbeLoaded('angle', false)) return;
        stockAngle = await ctx.api('/metrology/stock-angle', 'POST', { spec, confirmed: true });
        status = await ctx.api('/status');
      }, 'angle');
      return;
    }
    if (form.id === 'sp-surface-form') {
      event.preventDefault();
      const spec = readSurfaceDraftFromForm(form);
      mapDraft = spec;
      runBusy(`Probing ${spec.nx}×${spec.ny} Z surface map…`, async () => {
        if (!await ensureProbeLoaded('surface', true)) return;
        const rev = await ctx.api('/metrology/surface-maps/review', 'POST', spec);
        const res = await ctx.api('/metrology/surface-maps/run', 'POST', { review_id: rev.id, confirmed: true });
        status = await ctx.api('/status');
        if (res?.state && res.state !== 'completed') {
          await refreshData();
          throw new Error(res.error || `Surface map ${res.state}`);
        }
        if (res?.id) selectedMapId = res.id;
        await refreshData();
      }, 'surface');
    }
  });

  host.addEventListener('click', event => {
    const btn = event.target.closest('button');
    if (!btn) return;
    if (btn.dataset.spStep) {
      jogStep = Number(btn.dataset.spStep);
      render();
      return;
    }
    if (btn.dataset.spRelief !== undefined) {
      reliefScale = Number(btn.dataset.spRelief);
      render();
      return;
    }
    if (btn.dataset.spJog) {
      const [axis, dirStr] = btn.dataset.spJog.split(':');
      const distance_mm = jogStep * Number(dirStr);
      runBusy(`Jogging ${axis} ${distance_mm > 0 ? '+' : ''}${distance_mm} mm…`, async () => {
        await ctx.api('/machining/manual/jog', 'POST', { confirmed: true, axis, distance_mm });
        status = await ctx.api('/status');
      });
      return;
    }
    const act = btn.dataset.spAction || btn.dataset.action;
    if (act === 'manual-home') {
      setTimeout(() => {
        let cleared = false;
        for (const k of ['probe', 'angle', 'surface']) {
          if (/\bhom(?:e|ed|ing)\b/i.test(String(cardError[k] || ''))) {
            cardError[k] = '';
            cleared = true;
          }
        }
        if (cleared) render();
      }, 0);
      return;
    }
    if (act === 'toggle-jog') { jogOpen = !jogOpen; render(); return; }
    if (act === 'fill-stock-bounds') { mapBoundsDirty = false; mapDraft = stockDefaults(); render(); return; }
    if (act === 'jump-xyz-corner') {
      const d = ensureMapDraft();
      probeForm.routine = 'xy_corner';
      probeForm.wcs = d.wcs || 'G54';
      probeForm.set_origin = true;
      render();
      const title = host.querySelector('#sp-probe-title');
      title?.scrollIntoView({ behavior: 'smooth', block: 'start' });
      host.querySelector('#sp-probe-submit')?.focus({ preventScroll: true });
      return;
    }
    if (act === 'carry-skew' && stockAngle && Number.isFinite(stockAngle.angle_degrees)) {
      ctx.carrySkewToPrepare?.(stockAngle.angle_degrees);
      return;
    }
    if (act === 'apply-surface-max-z') {
      const cur = selectedMap();
      if (!cur?.id) return;
      const targetWcs = cur.wcs || ensureMapDraft().wcs || 'G54';
      cardError.surface = '';
      surfaceApplyNotice = '';
      runBusy(`Setting ${targetWcs} Z=0 to map max Z…`, async () => {
        const res = await ctx.api(`/metrology/surface-maps/${encodeURIComponent(cur.id)}/apply-max-z`, 'POST', { wcs: targetWcs });
        const [st, ms] = await Promise.all([
          ctx.api('/status').catch(() => status),
          ctx.api('/machining/setup').catch(() => machiningSetup),
        ]);
        status = st;
        if (ms) {
          machiningSetup = ms;
          ctx.onMachiningSetupChanged?.(ms);
        }
        const deltaStr = Number.isFinite(res?.delta_z_mm) ? `${res.delta_z_mm >= 0 ? '+' : ''}${res.delta_z_mm.toFixed(3)} mm` : '';
        const newZStr = Number.isFinite(res?.new_origin_z_mm) ? `${res.new_origin_z_mm.toFixed(3)} mm` : '';
        surfaceApplyNotice = `${res?.wcs || targetWcs} Z=0 updated to highest probed point (Δ${deltaStr}, machine Z ${newZStr}).`;
      }, 'surface', 'apply-max-z');
      return;
    }
    if (act === 'carry-surface-map') {
      const cur = selectedMap();
      if (cur?.id) ctx.carrySurfaceMapToPrepare?.(cur.id);
      return;
    }
    if (act === 'load-probe') {
      runBusy('Loading 3D Touch Probe (T999990)…', async () => {
        await ctx.api('/machining/cutter', 'POST', { tool: 999990, confirmed: true });
        const [st, ms] = await Promise.all([
          ctx.api('/status').catch(() => status),
          ctx.api('/machining/setup').catch(() => machiningSetup),
        ]);
        status = st;
        if (ms) {
          machiningSetup = ms;
          ctx.onMachiningSetupChanged?.(ms);
        }
      });
      return;
    }
    if (act === 'confirm-probe') {
      runBusy('Measuring 3D Touch Probe TLO…', async () => {
        await ctx.api('/machining/cutter/continue', 'POST', { confirmed: true });
        const [st, ms] = await Promise.all([
          ctx.api('/status').catch(() => status),
          ctx.api('/machining/setup').catch(() => machiningSetup),
        ]);
        status = st;
        if (ms) {
          machiningSetup = ms;
          ctx.onMachiningSetupChanged?.(ms);
        }
        cardError.probe = '';
        cardError.angle = '';
        cardError.surface = '';
      });
      return;
    }
    if (act === 'halt') {
      ctx.api('/control/halt', 'POST').then(async () => {
        status = await ctx.api('/status');
        render();
      }).catch(e => ctx.showError?.(e));
    }
  });

  render();
  refreshData();

  return {
    setWcs(wcs) {
      if (!WCS_OPTIONS.includes(wcs)) return;
      wcsUserTouched = true;
      probeForm.wcs = wcs;
      probeForm.set_origin = true;
      angleForm.wcs = wcs;
      ensureMapDraft().wcs = wcs;
      if (!isEditingForm()) render();
      else sync3DOverlays();
    },
    observeStatus(next) {
      const prevState = status?.report?.state;
      const prevTool = status?.report?.tool?.[0];
      status = next;
      const r = next?.report;
      let clearedHomeErr = false;
      if (r?.homed === true) {
        for (const k of ['probe', 'angle', 'surface']) {
          if (/\bhom(?:e|ed|ing)\b/i.test(String(cardError[k] || ''))) {
            cardError[k] = '';
            clearedHomeErr = true;
          }
        }
      }
      const stateChanged = prevState !== r?.state || prevTool !== r?.tool?.[0] || clearedHomeErr;
      const cutterActive = r?.state === 'Tool' || ['running', 'tool_change_wait'].includes(machiningSetup?.cutter?.state);
      if (stateChanged || cutterActive) {
        ctx.api('/machining/setup').then(ms => {
          if (disposed || !ms) return;
          const prevCutter = machiningSetup?.cutter?.state;
          machiningSetup = ms;
          if ((stateChanged || prevCutter !== ms?.cutter?.state) && !isEditingForm()) render();
        }).catch(() => {});
      }
      if (stateChanged && !isEditingForm()) {
        render();
        return;
      }
      for (const el of host.querySelectorAll('[data-sp-axis]')) {
        const [kind, idxStr] = el.dataset.spAxis.split(':');
        const arr = kind === 'work' ? r?.work_position : r?.machine_position;
        el.textContent = fmt(arr?.[Number(idxStr)]);
      }
    },
    onStockChanged() {
      if (!mapBoundsDirty) {
        mapDraft = stockDefaults();
        if (!isEditingForm()) render();
        else sync3DOverlays();
      } else {
        if (!isEditingForm()) render();
        else sync3DOverlays();
      }
    },
    onPanelShown() {
      panelActive = true;
      sync3DOverlays();
      refreshData();
    },
    onPanelHidden() {
      panelActive = false;
      ctx.scene?.clearSurfaceMapOverlay?.();
      ctx.scene?.clearSurfaceGridPreview?.();
    },
    dispose() {
      disposed = true;
      panelActive = false;
      ctx.scene?.clearSurfaceMapOverlay?.();
      ctx.scene?.clearSurfaceGridPreview?.();
    },
  };
}
