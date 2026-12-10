const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

export const WCS_OPTIONS = ['G54', 'G55', 'G56', 'G57', 'G58', 'G59'];
export const ROUTINES = [
  ['xy_corner', 'XYZ corner (Z + X + Y)'],
  ['z_surface', 'Z height only'],
  ['bore_center', 'Bore center (inside)'],
  ['boss_center', 'Boss center (outside)'],
  ['web_pocket', 'Web / Pocket center'],
];
export const CORNERS = [
  ['front_left', 'Front-left (−X, −Y)'],
  ['front_right', 'Front-right (+X, −Y)'],
  ['back_left', 'Back-left (−X, +Y)'],
  ['back_right', 'Back-right (+X, +Y)'],
];

export function defaultProbeForm() {
  return {
    routine: 'xy_corner',
    wcs: 'G54',
    set_origin: true,
    auto_stage: false,
    corner: 'front_left',
    axis: 'X',
    feature: 'pocket',
    expected_diameter_mm: 20,
    expected_width_mm: 30,
    expected_length_mm: 30,
    probe_depth_mm: 4,
    clearance_mm: 5,
    search_distance_mm: 15,
    feed_mm_min: 60,
    ball_diameter_mm: 2,
    plate_thickness_mm: 0,
  };
}

export function buildProbeSpec(form) {
  const data = new FormData(form);
  const num = key => {
    const raw = data.get(key);
    return raw === null || raw === '' ? 0 : Number(raw);
  };
  const routine = String(data.get('routine') || 'xy_corner');
  const rawWCS = String(data.get('wcs') || 'G54');
  const dontStore = rawWCS === 'none';
  const hasSetOriginCheckbox = form.querySelector('input[name="set_origin"]') != null;
  const setOrigin = hasSetOriginCheckbox ? (data.get('set_origin') === 'on') : !dontStore;
  const spec = {
    routine,
    wcs: dontStore ? 'G54' : rawWCS,
    set_origin: setOrigin,
    auto_stage: data.get('auto_stage') === 'on',
    probe_depth_mm: num('probe_depth_mm'),
    clearance_mm: num('clearance_mm'),
    search_distance_mm: num('search_distance_mm'),
    feed_mm_min: num('feed_mm_min'),
    ball_diameter_mm: num('ball_diameter_mm'),
  };
  if (routine === 'z_surface') {
    spec.plate_thickness_mm = num('plate_thickness_mm');
  } else if (routine === 'xy_corner') {
    spec.corner = String(data.get('corner') || 'front_left');
  } else if (routine === 'bore_center') {
    spec.expected_diameter_mm = num('expected_diameter_mm');
  } else if (routine === 'boss_center') {
    spec.expected_width_mm = num('expected_width_mm');
    spec.expected_length_mm = num('expected_length_mm');
  } else if (routine === 'web_pocket') {
    spec.axis = String(data.get('axis') || 'X');
    spec.feature = String(data.get('feature') || 'pocket');
    spec.expected_diameter_mm = num('expected_diameter_mm');
  }
  return spec;
}

export function updateOverrideLive(status) {
  const report = status?.report;
  const feedEl = document.getElementById('override-feed-live');
  const spindleEl = document.getElementById('override-spindle-live');
  const feedVal = report?.feed?.[2];
  const spindleVal = report?.spindle?.[2];
  if (feedEl) feedEl.textContent = Number.isFinite(feedVal) ? `${Math.round(feedVal)}%` : '—';
  if (spindleEl) spindleEl.textContent = Number.isFinite(spindleVal) ? `${Math.round(spindleVal)}%` : '—';
}

export async function fetchCameraDataURL(headersFn) {
  return fetchImageAsDataURL('/camera/snapshot', headersFn);
}

export async function fetchImageAsDataURL(url, headersFn) {
  const res = await fetch(url, {
    method: 'GET',
    credentials: 'omit',
    redirect: 'error',
    headers: headersFn(),
    signal: AbortSignal.timeout(15000),
  });
  if (!res.ok) {
    throw new Error(`Image fetch failed (${res.status})`);
  }
  const blob = await res.blob();
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result || ''));
    reader.onerror = () => reject(new Error('Failed to decode image'));
    reader.readAsDataURL(blob);
  });
}

function overridesPanel(state) {
  const s = state.status;
  const report = s?.report;
  const available = s?.connected && !s.stale && ['Idle', 'Run', 'Pause', 'Hold'].includes(report?.state);
  const feedNow = Number.isFinite(report?.feed?.[2]) ? Math.round(report.feed[2]) : null;
  const spindleNow = Number.isFinite(report?.spindle?.[2]) ? Math.round(report.spindle[2]) : null;
  const feedSlider = state.overrideSliders?.feed ?? (feedNow ?? 100);
  const spindleSlider = state.overrideSliders?.spindle ?? (spindleNow ?? 100);

  const feedPresets = [50, 75, 100, 125, 150].map(pct =>
    `<button type="button" class="${feedNow === pct ? '' : 'secondary'}" data-action="set-feed-override" data-percent="${pct}" ${available ? '' : 'disabled'}>${pct}%</button>`
  ).join('');
  const spindlePresets = [75, 100, 125].map(pct =>
    `<button type="button" class="${spindleNow === pct ? '' : 'secondary'}" data-action="set-spindle-override" data-percent="${pct}" ${available ? '' : 'disabled'}>${pct}%</button>`
  ).join('');

  return `<section class="panel machine-overrides">
    <div class="panel-head">
      <h2>Feed &amp; spindle overrides</h2>
      <div class="override-readouts">
        <span class="badge neutral">Feed <strong id="override-feed-live">${feedNow != null ? feedNow + '%' : '—'}</strong></span>
        <span class="badge neutral">Spindle <strong id="override-spindle-live">${spindleNow != null ? spindleNow + '%' : '—'}</strong></span>
      </div>
    </div>
    <div class="override-grid">
      <div class="override-block">
        <div class="override-label">Feed rate (M220 · 10–200%)</div>
        <div class="override-presets">${feedPresets}</div>
        <div class="override-slider-row">
          <input id="override-feed-slider" type="range" min="10" max="200" step="5" value="${esc(feedSlider)}" aria-label="Custom feed override percent" ${available ? '' : 'disabled'}>
          <span id="override-feed-slider-val" class="mono override-slider-val">${esc(feedSlider)}%</span>
          <button type="button" class="secondary" data-action="apply-feed-slider" ${available ? '' : 'disabled'}>Apply feed</button>
        </div>
      </div>
      <div class="override-block">
        <div class="override-label">Spindle speed (M223 · 50–150%)</div>
        <div class="override-presets">${spindlePresets}</div>
        <div class="override-slider-row">
          <input id="override-spindle-slider" type="range" min="50" max="150" step="5" value="${esc(spindleSlider)}" aria-label="Custom spindle override percent" ${available ? '' : 'disabled'}>
          <span id="override-spindle-slider-val" class="mono override-slider-val">${esc(spindleSlider)}%</span>
          <button type="button" class="secondary" data-action="apply-spindle-slider" ${available ? '' : 'disabled'}>Apply spindle</button>
        </div>
      </div>
    </div>
  </section>`;
}

function mdiPanel(state, date) {
  const s = state.status;
  const idle = s?.connected && !s.stale && s.report?.state === 'Idle';
  const last = state.mdiResult;
  const lastBlock = last ? `<div class="result ${last.error || last.state === 'failed' ? 'failed' : ''}">
    <div class="mdi-result-head">
      <strong>${esc(last.command || last.result?.command || 'MDI command')}</strong>
      <span class="badge ${last.state === 'completed' ? '' : last.state === 'failed' ? 'bad' : 'warn'}">${esc(last.state || 'recorded')}</span>
    </div>
    ${last.error ? `<p class="job-error">${esc(last.error)}</p>` : ''}
    <p class="fine">Record ${esc(last.id || '—')} · ${esc(date(last.updated_at || last.created_at))}</p>
  </div>` : '';

  return `<section class="panel machine-mdi">
    <h2>Controlled MDI console</h2>
    <p>Send a single-line G-code command while the mill is idle. Every command is validated against policy and logged.</p>
    <form id="mdi-form" class="mdi-form">
      <div class="mdi-input-row">
        <input id="mdi-command" name="command" type="text" class="mono" autocomplete="off" spellcheck="false" placeholder="e.g. G90 G0 X10 Y10" required ${idle ? '' : 'disabled'}>
        <button type="submit" ${idle ? '' : 'disabled'}>Run MDI</button>
      </div>
      <label class="inline-check">
        <input id="mdi-allow-spindle" name="allow_spindle" type="checkbox" ${idle ? '' : 'disabled'}>
        <span>Allow spindle commands (<code>M3</code>/<code>M4</code>/<code>S</code>)</span>
      </label>
    </form>
    ${lastBlock}
  </section>`;
}

export function probeRoutineDiagramSVG(routine = 'z_surface', opts = {}) {
  const r = ROUTINES.some(([id]) => id === routine) ? routine : 'z_surface';
  const corner = CORNERS.some(([id]) => id === opts?.corner) ? opts.corner : 'front_left';
  const axis = String(opts?.axis || 'X').toUpperCase() === 'Y' ? 'Y' : 'X';
  const feature = opts?.feature === 'web' ? 'web' : 'pocket';
  const markerId = `probe-arr-${r}-${corner}-${axis}-${feature}`;

  const defs = `<defs>
    <marker id="${markerId}" viewBox="0 0 8 8" refX="6.5" refY="4" markerWidth="5.5" markerHeight="5.5" orient="auto-start-reverse">
      <path d="M1 1.2 L7 4 L1 6.8 Z" fill="#64e3a4"/>
    </marker>
  </defs>`;
  const frame = `<rect x="0.5" y="0.5" width="259" height="111" rx="6" fill="#101013" stroke="#363639" stroke-width="1"/>`;
  const compass = `<g stroke="#706d68" stroke-width="1">
    <line x1="12" y1="100" x2="25" y2="100"/>
    <line x1="12" y1="100" x2="12" y2="87"/>
  </g>
  <text x="28" y="102.5" fill="#9a9690" font-size="7" font-family="monospace">+X</text>
  <text x="9.5" y="83.5" fill="#9a9690" font-size="7" font-family="monospace">+Y</text>`;

  let headerLeft = 'TOP VIEW';
  let headerRight = '';
  let body = '';
  let ariaLabel = 'Probing routine diagram';

  if (r === 'z_surface') {
    headerLeft = 'SIDE VIEW · Z';
    headerRight = 'Start 5–10 mm above top';
    ariaLabel = 'Z surface probing diagram: stylus hovering 5 to 10 mm above stock top with downward probe arrow';
    body = `
      <rect x="52" y="74" width="156" height="28" rx="2" fill="#29231b" stroke="#8a7452" stroke-width="1.2"/>
      <line x1="52" y1="74" x2="208" y2="74" stroke="#ff8a36" stroke-width="2.4"/>
      <text x="130" y="92" text-anchor="middle" fill="#b4a080" font-size="8.5" font-family="monospace">STOCK TOP</text>
      <rect x="118" y="19" width="24" height="13" rx="2" fill="#2b2e35" stroke="#767c87" stroke-width="1.1"/>
      <line x1="130" y1="32" x2="130" y2="46" stroke="#cbd5e1" stroke-width="2"/>
      <circle cx="130" cy="49" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
      <line x1="130" y1="55" x2="130" y2="70" stroke="#64e3a4" stroke-width="1.7" marker-end="url(#${markerId})"/>
      <circle cx="130" cy="74" r="2.6" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.9"/>
      <line x1="142" y1="49" x2="156" y2="49" stroke="#706d68" stroke-width="0.9" stroke-dasharray="2 2"/>
      <line x1="142" y1="74" x2="156" y2="74" stroke="#706d68" stroke-width="0.9" stroke-dasharray="2 2"/>
      <line x1="152" y1="50" x2="152" y2="73" stroke="#9a9690" stroke-width="0.9"/>
      <text x="158" y="64" fill="#b4b0aa" font-size="8" font-family="monospace">5–10 mm</text>
      <text x="108" y="69" text-anchor="end" fill="#ff8a36" font-size="8" font-weight="700" font-family="monospace">Z0</text>
    `;
  } else if (r === 'xy_corner') {
    const isLeft = corner === 'front_left' || corner === 'back_left';
    const isFront = corner === 'front_left' || corner === 'front_right';
    const cornerLabel = CORNERS.find(([id]) => id === corner)?.[1] || corner;
    headerLeft = 'TOP VIEW · XY';
    headerRight = cornerLabel;
    ariaLabel = `XY corner probing diagram for ${cornerLabel}`;

    const sx = 84;
    const sy = 32;
    const sw = 92;
    const sh = 48;
    const cx = isLeft ? sx : sx + sw;
    const cy = isFront ? sy + sh : sy;
    const px = isLeft ? cx - 22 : cx + 22;
    const py = isFront ? cy + 15 : cy - 15;
    const xEdgeEnd = isLeft ? cx + 34 : cx - 34;
    const yEdgeEnd = isFront ? cy - 26 : cy + 26;
    const xTouchY = isFront ? cy - 16 : cy + 16;
    const xTouchStart = px;
    const xTouchEnd = isLeft ? cx - 4 : cx + 4;
    const yTouchX = isLeft ? cx + 20 : cx - 20;
    const yTouchStart = py;
    const yTouchEnd = isFront ? cy + 4 : cy - 4;

    body = `
      <rect x="${sx}" y="${sy}" width="${sw}" height="${sh}" rx="2" fill="#29231b" stroke="#8a7452" stroke-width="1.2"/>
      <text x="${sx + sw / 2}" y="${sy + sh / 2 + 3}" text-anchor="middle" fill="#b4a080" font-size="8.5" font-family="monospace">STOCK</text>
      <line x1="${cx}" y1="${cy}" x2="${xEdgeEnd}" y2="${cy}" stroke="#ff8a36" stroke-width="2.6"/>
      <line x1="${cx}" y1="${cy}" x2="${cx}" y2="${yEdgeEnd}" stroke="#ff8a36" stroke-width="2.6"/>
      <circle cx="${cx}" cy="${cy}" r="4.2" fill="none" stroke="#ff8a36" stroke-width="1.4"/>
      <circle cx="${cx}" cy="${cy}" r="1.8" fill="#ff8a36"/>
      <line x1="${px}" y1="${py}" x2="${xTouchStart}" y2="${xTouchY}" stroke="#706d68" stroke-width="0.9" stroke-dasharray="2.5 2"/>
      <line x1="${px}" y1="${py}" x2="${yTouchX}" y2="${yTouchStart}" stroke="#706d68" stroke-width="0.9" stroke-dasharray="2.5 2"/>
      <line x1="${xTouchStart}" y1="${xTouchY}" x2="${xTouchEnd}" y2="${xTouchY}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="${yTouchX}" y1="${yTouchStart}" x2="${yTouchX}" y2="${yTouchEnd}" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <circle cx="${cx}" cy="${xTouchY}" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="${yTouchX}" cy="${cy}" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="${px}" cy="${py}" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
      <text x="${isLeft ? px - 9 : px + 9}" y="${xTouchY + 3}" text-anchor="middle" fill="#64e3a4" font-size="7.5" font-weight="700" font-family="monospace">X</text>
      <text x="${yTouchX + (isLeft ? 10 : -10)}" y="${isFront ? py + 3 : py + 2}" text-anchor="middle" fill="#64e3a4" font-size="7.5" font-weight="700" font-family="monospace">Y</text>
      ${compass}
    `;
  } else if (r === 'bore_center') {
    headerLeft = 'TOP VIEW · BORE';
    headerRight = 'Start centered inside bore';
    ariaLabel = 'Bore center probing diagram: stylus centered inside circular bore with 4-way X and Y touch arrows';
    body = `
      <rect x="64" y="23" width="132" height="76" rx="2" fill="#29231b" stroke="#8a7452" stroke-width="1.2"/>
      <circle cx="130" cy="61" r="28" fill="#0d0d10" stroke="#ff8a36" stroke-width="2"/>
      <line x1="136" y1="61" x2="154" y2="61" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="124" y1="61" x2="106" y2="61" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="130" y1="55" x2="130" y2="37" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="130" y1="67" x2="130" y2="85" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <circle cx="158" cy="61" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="102" cy="61" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="130" cy="33" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="130" cy="89" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="130" cy="61" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
      <text x="167" y="63.5" fill="#b4b0aa" font-size="7.5" font-family="monospace">+X</text>
      <text x="93" y="63.5" text-anchor="end" fill="#b4b0aa" font-size="7.5" font-family="monospace">−X</text>
      <text x="142" y="34" fill="#b4b0aa" font-size="7.5" font-family="monospace">+Y</text>
      <text x="142" y="93" fill="#b4b0aa" font-size="7.5" font-family="monospace">−Y</text>
      ${compass}
    `;
  } else if (r === 'boss_center') {
    headerLeft = 'TOP VIEW · BOSS';
    headerRight = 'Start centered above boss';
    ariaLabel = 'Boss center probing diagram: stylus centered above rectangular boss with 4-way outside drop and touch arrows';
    body = `
      <rect x="56" y="22" width="148" height="78" rx="3" fill="#16161a" stroke="#46464a" stroke-width="1" stroke-dasharray="3 2"/>
      <rect x="98" y="43" width="64" height="36" rx="2" fill="#2e261d" stroke="#ff8a36" stroke-width="2"/>
      <circle cx="130" cy="61" r="6.8" fill="none" stroke="#f8fafc" stroke-opacity="0.45" stroke-width="1" stroke-dasharray="2 2"/>
      <circle cx="130" cy="61" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
      <circle cx="74" cy="61" r="2.4" fill="#b4b0aa"/>
      <circle cx="186" cy="61" r="2.4" fill="#b4b0aa"/>
      <circle cx="130" cy="27" r="2.4" fill="#b4b0aa"/>
      <circle cx="130" cy="95" r="2.4" fill="#b4b0aa"/>
      <line x1="78" y1="61" x2="94" y2="61" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="182" y1="61" x2="166" y2="61" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="130" y1="30" x2="130" y2="39" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <line x1="130" y1="92" x2="130" y2="83" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
      <circle cx="98" cy="61" r="2.4" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="162" cy="61" r="2.4" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="130" cy="43" r="2.4" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      <circle cx="130" cy="79" r="2.4" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
      ${compass}
    `;
  } else {
    headerLeft = `TOP VIEW · ${feature === 'web' ? 'WEB' : 'POCKET'}`;
    headerRight = `${feature === 'web' ? 'Outside web' : 'Inside pocket'} · ${axis} axis`;
    ariaLabel = `${feature === 'web' ? 'Outside web' : 'Inside pocket'} probing diagram along ${axis} axis`;

    if (feature === 'pocket' && axis === 'X') {
      body = `
        <rect x="60" y="24" width="140" height="72" rx="2" fill="#29231b" stroke="#8a7452" stroke-width="1.2"/>
        <rect x="92" y="34" width="76" height="52" fill="#0d0d10" stroke="#5a5248" stroke-width="1"/>
        <line x1="92" y1="34" x2="92" y2="86" stroke="#ff8a36" stroke-width="2.4"/>
        <line x1="168" y1="34" x2="168" y2="86" stroke="#ff8a36" stroke-width="2.4"/>
        <line x1="123" y1="60" x2="96" y2="60" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <line x1="137" y1="60" x2="164" y2="60" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <circle cx="92" cy="60" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <circle cx="168" cy="60" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <circle cx="130" cy="60" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
        <text x="80" y="63" text-anchor="end" fill="#b4b0aa" font-size="7.5" font-family="monospace">−X</text>
        <text x="180" y="63" fill="#b4b0aa" font-size="7.5" font-family="monospace">+X</text>
        ${compass}
      `;
    } else if (feature === 'pocket' && axis === 'Y') {
      body = `
        <rect x="60" y="24" width="140" height="72" rx="2" fill="#29231b" stroke="#8a7452" stroke-width="1.2"/>
        <rect x="76" y="37" width="108" height="46" fill="#0d0d10" stroke="#5a5248" stroke-width="1"/>
        <line x1="76" y1="37" x2="184" y2="37" stroke="#ff8a36" stroke-width="2.4"/>
        <line x1="76" y1="83" x2="184" y2="83" stroke="#ff8a36" stroke-width="2.4"/>
        <line x1="130" y1="53" x2="130" y2="41" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <line x1="130" y1="67" x2="130" y2="79" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <circle cx="130" cy="37" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <circle cx="130" cy="83" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <circle cx="130" cy="60" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
        <text x="130" y="33" text-anchor="middle" fill="#b4b0aa" font-size="7.5" font-family="monospace">+Y</text>
        <text x="130" y="93" text-anchor="middle" fill="#b4b0aa" font-size="7.5" font-family="monospace">−Y</text>
        ${compass}
      `;
    } else if (feature === 'web' && axis === 'X') {
      body = `
        <rect x="56" y="24" width="148" height="72" rx="3" fill="#16161a" stroke="#46464a" stroke-width="1" stroke-dasharray="3 2"/>
        <rect x="110" y="30" width="40" height="60" rx="2" fill="#2e261d" stroke="#8a7452" stroke-width="1.1"/>
        <line x1="110" y1="30" x2="110" y2="90" stroke="#ff8a36" stroke-width="2.4"/>
        <line x1="150" y1="30" x2="150" y2="90" stroke="#ff8a36" stroke-width="2.4"/>
        <circle cx="130" cy="60" r="6.8" fill="none" stroke="#f8fafc" stroke-opacity="0.45" stroke-width="1" stroke-dasharray="2 2"/>
        <circle cx="130" cy="60" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
        <circle cx="80" cy="60" r="2.4" fill="#b4b0aa"/>
        <circle cx="180" cy="60" r="2.4" fill="#b4b0aa"/>
        <line x1="84" y1="60" x2="106" y2="60" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <line x1="176" y1="60" x2="154" y2="60" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <circle cx="110" cy="60" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <circle cx="150" cy="60" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <text x="78" y="51" text-anchor="middle" fill="#b4b0aa" font-size="7.5" font-family="monospace">+X</text>
        <text x="182" y="51" text-anchor="middle" fill="#b4b0aa" font-size="7.5" font-family="monospace">−X</text>
        ${compass}
      `;
    } else {
      body = `
        <rect x="56" y="24" width="148" height="72" rx="3" fill="#16161a" stroke="#46464a" stroke-width="1" stroke-dasharray="3 2"/>
        <rect x="76" y="46" width="108" height="28" rx="2" fill="#2e261d" stroke="#8a7452" stroke-width="1.1"/>
        <line x1="76" y1="46" x2="184" y2="46" stroke="#ff8a36" stroke-width="2.4"/>
        <line x1="76" y1="74" x2="184" y2="74" stroke="#ff8a36" stroke-width="2.4"/>
        <circle cx="130" cy="60" r="6.8" fill="none" stroke="#f8fafc" stroke-opacity="0.45" stroke-width="1" stroke-dasharray="2 2"/>
        <circle cx="130" cy="60" r="3.8" fill="#ef4444" stroke="#fecaca" stroke-width="0.9"/>
        <circle cx="130" cy="28" r="2.4" fill="#b4b0aa"/>
        <circle cx="130" cy="92" r="2.4" fill="#b4b0aa"/>
        <line x1="130" y1="31" x2="130" y2="42" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <line x1="130" y1="89" x2="130" y2="78" stroke="#64e3a4" stroke-width="1.6" marker-end="url(#${markerId})"/>
        <circle cx="130" cy="46" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <circle cx="130" cy="74" r="2.5" fill="#64e3a4" stroke="#0b0b0d" stroke-width="0.8"/>
        <text x="145" y="34" fill="#b4b0aa" font-size="7.5" font-family="monospace">−Y</text>
        <text x="145" y="92" fill="#b4b0aa" font-size="7.5" font-family="monospace">+Y</text>
        ${compass}
      `;
    }
  }

  return `<svg class="probe-diagram-svg" viewBox="0 0 260 112" role="img" aria-label="${esc(ariaLabel)}">
    ${defs}
    ${frame}
    <text x="10" y="13" fill="#9a9690" font-size="7.5" font-family="monospace">${esc(headerLeft)}</text>
    <text x="250" y="13" text-anchor="end" fill="#b4b0aa" font-size="7.5" font-family="monospace">${esc(headerRight)}</text>
    ${body}
  </svg>`;
}

export function probeRoutineFields(pf, opts = {}) {
  const r = pf.routine || 'xy_corner';
  if (r === 'z_surface') {
    if (opts.plateThicknessInAdvanced) return '';
    return `<div>
      <label for="probe-plate-thickness">Touchplate thickness (mm)</label>
      <input id="probe-plate-thickness" name="plate_thickness_mm" type="number" min="0" max="50" step="0.01" value="${esc(pf.plate_thickness_mm ?? 0)}">
    </div>`;
  }
  if (r === 'xy_corner') {
    return `<div>
      <label for="probe-corner">Corner</label>
      <select id="probe-corner" name="corner">
        ${CORNERS.map(([id, label]) => `<option value="${id}" ${pf.corner === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}
      </select>
    </div>`;
  }
  if (r === 'bore_center') {
    return `<div>
      <label for="probe-expected-dia">Expected bore diameter (mm)</label>
      <input id="probe-expected-dia" name="expected_diameter_mm" type="number" min="1" max="200" step="0.1" value="${esc(pf.expected_diameter_mm ?? 20)}" required>
    </div>`;
  }
  if (r === 'boss_center') {
    return `<div>
      <label for="probe-expected-width">Expected width X (mm)</label>
      <input id="probe-expected-width" name="expected_width_mm" type="number" min="1" max="200" step="0.1" value="${esc(pf.expected_width_mm ?? 30)}" required>
    </div>
    <div>
      <label for="probe-expected-length">Expected length Y (mm)</label>
      <input id="probe-expected-length" name="expected_length_mm" type="number" min="1" max="200" step="0.1" value="${esc(pf.expected_length_mm ?? 30)}" required>
    </div>`;
  }
  if (r === 'web_pocket') {
    return `<div>
      <label for="probe-axis">Axis</label>
      <select id="probe-axis" name="axis">
        <option value="X" ${pf.axis === 'X' ? 'selected' : ''}>X axis</option>
        <option value="Y" ${pf.axis === 'Y' ? 'selected' : ''}>Y axis</option>
      </select>
    </div>
    <div>
      <label for="probe-feature">Feature type</label>
      <select id="probe-feature" name="feature">
        <option value="pocket" ${pf.feature === 'pocket' ? 'selected' : ''}>Pocket (inside)</option>
        <option value="web" ${pf.feature === 'web' ? 'selected' : ''}>Web (outside)</option>
      </select>
    </div>
    <div>
      <label for="probe-expected-dia">Expected width / span (mm)</label>
      <input id="probe-expected-dia" name="expected_diameter_mm" type="number" min="1" max="200" step="0.1" value="${esc(pf.expected_diameter_mm ?? 20)}" required>
    </div>`;
  }
  return '';
}

function formatVec3(vec, fmt) {
  if (!Array.isArray(vec) || vec.length < 3) return '—';
  return vec.slice(0, 3).map(v => fmt(v, 3)).join(', ') + ' mm';
}

export function probeReviewSection(review, fmt, date) {
  if (!review) return '';
  const waypoints = (review.waypoints || []).map((wp, idx) => `<tr>
    <td class="mono">${idx + 1}</td>
    <td>${esc(wp.label)}</td>
    <td><span class="badge ${wp.kind === 'probe' ? 'warn' : 'neutral'}">${esc(wp.kind)}</span></td>
    <td class="mono">${esc(formatVec3(wp.position_machine_mm, fmt))}</td>
  </tr>`).join('');

  const warnings = review.warnings?.length
    ? `<div class="result failed"><strong>Warnings</strong><ul class="bullet-list">${review.warnings.map(w => `<li>${esc(w)}</li>`).join('')}</ul></div>`
    : '';

  return `<div class="probe-review-box section-space">
    <div class="panel-head">
      <h3>Reviewed probe plan · ${esc(review.spec?.routine || '')}</h3>
      <span class="badge warn">Expires ${esc(date(review.expires_at))}</span>
    </div>
    <dl class="kv">
      <dt>Start (machine)</dt><dd class="mono">${esc(formatVec3(review.start_machine_mm, fmt))}</dd>
      ${review.auto_staged && review.stage_position_machine_mm ? `<dt>Auto-stage target</dt><dd class="mono">${esc(formatVec3(review.stage_position_machine_mm, fmt))}</dd>` : ''}
      <dt>WCS target</dt><dd class="mono">${esc(review.spec?.wcs || 'G54')}${review.spec?.set_origin ? ' (will write origin)' : ' (measure only)'}</dd>
    </dl>
    ${review.stage_note ? `<p class="fine">${esc(review.stage_note)}</p>` : ''}
    ${warnings}
    ${waypoints ? `<div class="table-wrap section-space"><table>
      <thead><tr><th>#</th><th>Step</th><th>Type</th><th>Machine XYZ</th></tr></thead>
      <tbody>${waypoints}</tbody>
    </table></div>` : ''}
    <label class="inline-check section-space">
      <input id="probe-run-confirm" type="checkbox">
      <span>The probe is seated, the planned waypoints are clear, and the machine is safe for motion.</span>
    </label>
    <div class="actions">
      <button type="button" id="probe-run-submit" data-action="run-probe-routine" disabled>Run probe</button>
      <button type="button" class="secondary" data-action="clear-probe-review">Discard review</button>
    </div>
  </div>`;
}

export function probeResultSection(record, fmt) {
  if (!record) return '';
  const r = record.result || {};
  const pairs = [];
  if (r.surface_z_machine_mm != null) pairs.push(['Surface Z', `${fmt(r.surface_z_machine_mm, 3)} mm`]);
  if (Array.isArray(r.corner_xy_machine_mm)) pairs.push(['Corner XY', `${fmt(r.corner_xy_machine_mm[0], 3)}, ${fmt(r.corner_xy_machine_mm[1], 3)} mm`]);
  if (Array.isArray(r.center_xy_machine_mm)) pairs.push(['Center XY', `${fmt(r.center_xy_machine_mm[0], 3)}, ${fmt(r.center_xy_machine_mm[1], 3)} mm`]);
  if (r.center_axis_machine_mm != null) pairs.push(['Axis center', `${fmt(r.center_axis_machine_mm, 3)} mm`]);
  if (r.diameter_mm != null) pairs.push(['Measured diameter', `${fmt(r.diameter_mm, 3)} mm`]);
  if (r.width_mm != null) pairs.push(['Measured width', `${fmt(r.width_mm, 3)} mm`]);
  if (r.length_mm != null) pairs.push(['Measured length', `${fmt(r.length_mm, 3)} mm`]);
  if (r.span_mm != null) pairs.push(['Measured span', `${fmt(r.span_mm, 3)} mm`]);
  if (Array.isArray(r.applied_origin_machine_mm)) pairs.push([`Applied ${r.wcs || 'WCS'}`, formatVec3(r.applied_origin_machine_mm, fmt)]);

  return `<div class="result ${record.state === 'completed' ? '' : 'failed'} section-space">
    <strong>Probe run · ${esc(record.state || 'unknown')}</strong>
    ${record.error ? `<p class="job-error">${esc(record.error)}</p>` : ''}
    ${pairs.length ? `<dl class="kv section-space">${pairs.map(([k, v]) => `<dt>${esc(k)}</dt><dd class="mono">${esc(v)}</dd>`).join('')}</dl>` : ''}
  </div>`;
}

function probingPanel(state, fmt, date) {
  const s = state.status;
  const idle = s?.connected && !s.stale && s.report?.state === 'Idle';
  const pf = state.probeForm || defaultProbeForm();

  return `<details id="machine-probing-panel" class="panel machine-probing">
    <summary class="machine-probing-summary">General probing routines</summary>
    <div class="machine-probing-body">
      <p>Plan and execute Z surface, XY corner, bore center, boss center, or web/pocket probing into G54–G59.</p>
      <form id="probe-routine-form">
        <div class="form-grid three">
          <div>
            <label for="probe-routine">Routine</label>
            <select id="probe-routine" name="routine">
              ${ROUTINES.map(([id, label]) => `<option value="${id}" ${pf.routine === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}
            </select>
          </div>
          <div>
            <label for="probe-wcs">WCS</label>
            <select id="probe-wcs" name="wcs">
              ${WCS_OPTIONS.map(w => `<option value="${w}" ${pf.wcs === w ? 'selected' : ''}>${w}</option>`).join('')}
            </select>
          </div>
          <div class="probe-origin-toggle">
            <label class="inline-check">
              <input id="probe-set-origin" name="set_origin" type="checkbox" ${pf.set_origin ? 'checked' : ''}>
              <span>Write measured origin to WCS</span>
            </label>
          </div>
        </div>
        <div class="probe-diagram-wrap">${probeRoutineDiagramSVG(pf.routine, pf)}</div>
        <div class="form-grid three">${probeRoutineFields(pf)}</div>
        <div class="form-grid three">
          <div>
            <label for="probe-search-dist">Search distance (mm)</label>
            <input id="probe-search-dist" name="search_distance_mm" type="number" min="1" max="50" step="0.5" value="${esc(pf.search_distance_mm)}" required>
          </div>
          <div>
            <label for="probe-clearance">Clearance (mm)</label>
            <input id="probe-clearance" name="clearance_mm" type="number" min="1" max="50" step="0.5" value="${esc(pf.clearance_mm)}" required>
          </div>
          <div>
            <label for="probe-depth">Probe depth (mm)</label>
            <input id="probe-depth" name="probe_depth_mm" type="number" min="1" max="30" step="0.5" value="${esc(pf.probe_depth_mm)}" required>
          </div>
          <div>
            <label for="probe-feed">Feed (mm/min)</label>
            <input id="probe-feed" name="feed_mm_min" type="number" min="10" max="300" step="5" value="${esc(pf.feed_mm_min)}" required>
          </div>
          <div>
            <label for="probe-ball-dia">Ball diameter (mm)</label>
            <input id="probe-ball-dia" name="ball_diameter_mm" type="number" min="0.5" max="10" step="0.1" value="${esc(pf.ball_diameter_mm)}" required>
          </div>
        </div>
        <div class="actions">
          <button type="submit" ${idle ? '' : 'disabled'}>Review probe</button>
        </div>
      </form>
      ${probeReviewSection(state.probeReview, fmt, date)}
      ${probeResultSection(state.probeResult, fmt)}
    </div>
  </details>`;
}

function cameraPanel(state, time) {
  if (!state.cameraStatus?.configured) return '';
  const hasImage = !!state.cameraDataURL;
  return `<section class="panel machine-camera" id="machine-camera-panel">
    <div class="panel-head">
      <h2>Shop camera</h2>
      <div class="actions">
        <label class="inline-check camera-auto-toggle">
          <input id="camera-auto-refresh" type="checkbox" ${state.cameraAutoRefresh ? 'checked' : ''}>
          <span>Auto-refresh (3s)</span>
        </label>
        <button type="button" class="secondary" data-action="refresh-camera">Refresh snapshot</button>
      </div>
    </div>
    <div class="camera-frame">
      <img id="camera-snapshot-img" class="camera-snapshot-img" alt="Live shop camera snapshot" ${hasImage ? `src="${esc(state.cameraDataURL)}"` : 'hidden'}>
      <div id="camera-placeholder" class="empty" ${hasImage ? 'hidden' : ''}>${state.cameraError ? esc(state.cameraError) : 'Loading camera snapshot…'}</div>
    </div>
    <p id="camera-captured-at" class="fine">${state.cameraCapturedAt ? 'Captured ' + esc(time(state.cameraCapturedAt)) : ''}</p>
  </section>`;
}

const VISION_STAGES = [
  ['manual', 'Manual'],
  ['pre_probe', 'Pre-probe'],
  ['post_tool_change', 'Post-tool change'],
  ['pre_start', 'Pre-start'],
  ['mid_cut', 'Mid-cut'],
  ['completed', 'Completed'],
];

function visionCheckpointsPanel(state, date) {
  const list = Array.isArray(state.visionCheckpoints) ? state.visionCheckpoints : [];
  const imgMap = state.checkpointImages || {};
  const configured = !!state.cameraStatus?.configured;

  const cards = list.length
    ? `<div class="vision-filmstrip" id="vision-filmstrip">${list.map(cp => {
        const dataUrl = imgMap[cp.id];
        const stageLabel = VISION_STAGES.find(([id]) => id === cp.stage)?.[1] || cp.stage || 'manual';
        const meta = [
          cp.machine_state || '',
          cp.active_tool != null ? `T${cp.active_tool}` : '',
        ].filter(Boolean).join(' · ');
        return `<article class="vision-card">
          <div class="vision-thumb-wrap">
            ${dataUrl
              ? `<img class="vision-thumb" data-checkpoint-img="${esc(cp.id)}" src="${esc(dataUrl)}" alt="Checkpoint ${esc(stageLabel)}">`
              : `<div class="vision-thumb-placeholder" data-checkpoint-img="${esc(cp.id)}">Loading…</div>`}
            <span class="badge vision-stage-badge">${esc(stageLabel)}</span>
          </div>
          <div class="vision-card-body">
            <time class="mono">${esc(date(cp.captured_at))}</time>
            ${meta ? `<small class="mono">${esc(meta)}</small>` : ''}
            ${cp.notes ? `<p>${esc(cp.notes)}</p>` : ''}
          </div>
        </article>`;
      }).join('')}</div>`
    : `<div class="empty"><strong>No visual checkpoints yet</strong>${configured ? 'Capture a checkpoint before probing, tool changes, or job starts to build an audit filmstrip.' : 'Configure a camera snapshot URL on the daemon to capture live visual checkpoints.'}</div>`;

  return `<section class="panel machine-vision" id="machine-vision-panel" aria-labelledby="vision-checkpoints-title">
    <div class="panel-head">
      <div>
        <h2 id="vision-checkpoints-title">Visual Checkpoints</h2>
        <p class="tele-sub">Timestamped camera audit trail across pre-probe, tool change, start, and completion milestones.</p>
      </div>
      <span class="badge ${configured ? '' : 'neutral'}">${list.length} saved${configured ? '' : ' · Camera not configured'}</span>
    </div>
    <form id="vision-capture-form" class="vision-capture-bar">
      <select id="vision-stage" name="stage" aria-label="Checkpoint stage">
        ${VISION_STAGES.map(([id, label]) => `<option value="${id}">${esc(label)}</option>`).join('')}
      </select>
      <input id="vision-notes" name="notes" type="text" maxlength="200" placeholder="Optional checkpoint note (e.g. Stock seated on fixed jaw)">
      <button type="submit" class="secondary" id="vision-capture-btn" ${configured ? '' : 'disabled'}>Capture Checkpoint</button>
    </form>
    ${state.visionError ? `<p class="job-error" role="alert">${esc(state.visionError)}</p>` : ''}
    ${cards}
  </section>`;
}

export function machineExtrasView(state, {fmt, date, time}) {
  const cap = state.status?.capability;
  if (cap !== 'machining' && cap !== 'simulator') return '';
  return `${overridesPanel(state)}${mdiPanel(state, date)}${probingPanel(state, fmt, date)}${cameraPanel(state, time)}${visionCheckpointsPanel(state, date)}`;
}
