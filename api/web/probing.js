const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const WCS_OPTIONS = ['G54', 'G55', 'G56', 'G57', 'G58', 'G59'];
const ROUTINES = [
  ['z_surface', 'Z surface'],
  ['xy_corner', 'XY corner'],
  ['bore_center', 'Bore center (inside)'],
  ['boss_center', 'Boss center (outside)'],
  ['web_pocket', 'Web / Pocket center'],
];
const CORNERS = [
  ['front_left', 'Front-left (−X, −Y)'],
  ['front_right', 'Front-right (+X, −Y)'],
  ['back_left', 'Back-left (−X, +Y)'],
  ['back_right', 'Back-right (+X, +Y)'],
];

export function defaultProbeForm() {
  return {
    routine: 'z_surface',
    wcs: 'G54',
    set_origin: true,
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
  const routine = String(data.get('routine') || 'z_surface');
  const spec = {
    routine,
    wcs: String(data.get('wcs') || 'G54'),
    set_origin: data.get('set_origin') === 'on',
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

function probeRoutineFields(pf) {
  const r = pf.routine || 'z_surface';
  if (r === 'z_surface') {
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

function probeReviewSection(review, fmt, date) {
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
      <dt>WCS target</dt><dd class="mono">${esc(review.spec?.wcs || 'G54')}${review.spec?.set_origin ? ' (will write origin)' : ' (measure only)'}</dd>
    </dl>
    ${warnings}
    ${waypoints ? `<div class="table-wrap section-space"><table>
      <thead><tr><th>#</th><th>Step</th><th>Type</th><th>Machine XYZ</th></tr></thead>
      <tbody>${waypoints}</tbody>
    </table></div>` : ''}
    <label class="inline-check section-space">
      <input id="probe-run-confirm" type="checkbox">
      <span>Probe is seated, the planned waypoints are clear, and I am ready to stop motion.</span>
    </label>
    <div class="actions">
      <button type="button" id="probe-run-submit" data-action="run-probe-routine" disabled>Run probe</button>
      <button type="button" class="secondary" data-action="clear-probe-review">Discard review</button>
    </div>
  </div>`;
}

function probeResultSection(record, fmt) {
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
      <button type="submit" class="secondary" id="vision-capture-btn">Capture Checkpoint</button>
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
