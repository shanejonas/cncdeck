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

// Map normalized height t in [0, 1] to an industrial elevation color:
// deep cobalt (#2563eb) -> cyan (#06b6d4) -> emerald (#22c55e) -> amber (#f59e0b) -> crimson (#ef4444)
function elevationColor(t) {
  const clamped = Math.max(0, Math.min(1, t));
  const stops = [
    [0.00, [37, 99, 235]],
    [0.25, [6, 182, 212]],
    [0.50, [34, 197, 94]],
    [0.75, [245, 158, 11]],
    [1.00, [239, 68, 68]],
  ];
  for (let i = 0; i < stops.length - 1; i++) {
    const [t0, c0] = stops[i];
    const [t1, c1] = stops[i + 1];
    if (clamped >= t0 && clamped <= t1) {
      const f = (clamped - t0) / (t1 - t0);
      const r = Math.round(c0[0] + (c1[0] - c0[0]) * f);
      const g = Math.round(c0[1] + (c1[1] - c0[1]) * f);
      const b = Math.round(c0[2] + (c1[2] - c0[2]) * f);
      return `rgb(${r},${g},${b})`;
    }
  }
  return 'rgb(239,68,68)';
}

function surfaceHeatmapSVG(grid) {
  if (!grid || !Array.isArray(grid.z_mm) || !grid.z_mm.length) {
    return '<div class="empty"><strong>No surface map selected</strong>Probe a grid to inspect Z elevation contours.</div>';
  }
  const ny = grid.ny || grid.z_mm.length;
  const nx = grid.nx || (grid.z_mm[0]?.length || 0);
  if (!nx || !ny) return '';

  const minZ = Number.isFinite(grid.min_z_mm) ? grid.min_z_mm : 0;
  const maxZ = Number.isFinite(grid.max_z_mm) ? grid.max_z_mm : 0;
  const span = Math.max(maxZ - minZ, 1e-6);

  const W = 440, H = 260;
  const padL = 44, padR = 72, padT = 18, padB = 34;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;
  const cellW = plotW / nx;
  const cellH = plotH / ny;

  const rects = [];
  const labels = [];
  const showCellValues = nx <= 8 && ny <= 8;
  for (let row = 0; row < ny; row++) {
    const zRow = grid.z_mm[row] || [];
    // Flip Y so row 0 (OriginY) sits at the bottom and row ny-1 sits at the top.
    const y = padT + (ny - 1 - row) * cellH;
    for (let col = 0; col < nx; col++) {
      const z = Number(zRow[col]);
      const t = Number.isFinite(z) ? (z - minZ) / span : 0.5;
      const x = padL + col * cellW;
      rects.push(`<rect x="${x.toFixed(1)}" y="${y.toFixed(1)}" width="${(cellW + 0.4).toFixed(1)}" height="${(cellH + 0.4).toFixed(1)}" fill="${elevationColor(t)}" stroke="#0b0b0d" stroke-width="0.8"/>`);
      if (showCellValues && Number.isFinite(z)) {
        labels.push(`<text x="${(x + cellW / 2).toFixed(1)}" y="${(y + cellH / 2 + 3).toFixed(1)}" text-anchor="middle" fill="#0b0b0d" font-size="9" font-weight="700" font-family="monospace">${z.toFixed(3)}</text>`);
      }
    }
  }

  const barX = W - padR + 14;
  const barW = 14;
  const gradId = `surf-grad-${esc(grid.id || 'active').replace(/[^a-zA-Z0-9_-]/g, '')}`;
  const xStart = Number.isFinite(grid.origin_x_mm) ? grid.origin_x_mm : 0;
  const yStart = Number.isFinite(grid.origin_y_mm) ? grid.origin_y_mm : 0;
  const xEnd = xStart + (Number.isFinite(grid.width_x_mm) ? grid.width_x_mm : 0);
  const yEnd = yStart + (Number.isFinite(grid.height_y_mm) ? grid.height_y_mm : 0);

  return `<svg class="metro-heatmap-svg" viewBox="0 0 ${W} ${H}" role="img" aria-label="2D Z elevation heatmap">
    <defs>
      <linearGradient id="${gradId}" x1="0" y1="1" x2="0" y2="0">
        <stop offset="0%" stop-color="#2563eb"/>
        <stop offset="25%" stop-color="#06b6d4"/>
        <stop offset="50%" stop-color="#22c55e"/>
        <stop offset="75%" stop-color="#f59e0b"/>
        <stop offset="100%" stop-color="#ef4444"/>
      </linearGradient>
    </defs>
    ${rects.join('')}
    ${labels.join('')}
    <rect x="${padL}" y="${padT}" width="${plotW}" height="${plotH}" fill="none" stroke="#46464a" stroke-width="1"/>
    <text x="${padL}" y="${H - 12}" fill="#b4b0aa" font-size="10" font-family="monospace">X ${xStart.toFixed(1)}</text>
    <text x="${padL + plotW}" y="${H - 12}" text-anchor="end" fill="#b4b0aa" font-size="10" font-family="monospace">X ${xEnd.toFixed(1)} mm</text>
    <text x="${padL - 6}" y="${padT + plotH}" text-anchor="end" fill="#b4b0aa" font-size="10" font-family="monospace">${yStart.toFixed(0)}</text>
    <text x="${padL - 6}" y="${padT + 9}" text-anchor="end" fill="#b4b0aa" font-size="10" font-family="monospace">${yEnd.toFixed(0)}</text>
    <rect x="${barX}" y="${padT}" width="${barW}" height="${plotH}" rx="2" fill="url(#${gradId})" stroke="#46464a" stroke-width="0.8"/>
    <text x="${barX + barW + 6}" y="${padT + 9}" fill="#f3f0eb" font-size="9.5" font-family="monospace">${maxZ.toFixed(3)}</text>
    <text x="${barX + barW + 6}" y="${padT + plotH / 2 + 3}" fill="#b4b0aa" font-size="9.5" font-family="monospace">${((minZ + maxZ) / 2).toFixed(3)}</text>
    <text x="${barX + barW + 6}" y="${padT + plotH}" fill="#f3f0eb" font-size="9.5" font-family="monospace">${minZ.toFixed(3)}</text>
  </svg>`;
}

function probeCalibrationCard(state, { fmt, date }) {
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
      <h2 id="metro-cal-title">3D Probe Calibration</h2>
      <span class="badge ${cal ? '' : 'neutral'}">${cal ? 'Calibrated' : 'Uncalibrated'}</span>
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

function faiCard(state, { fmt, date }) {
  const idle = state.status?.connected && !state.status?.stale && state.status?.report?.state === 'Idle';
  const reports = Array.isArray(state.faiReports) ? state.faiReports : [];

  const reportsMarkup = reports.length ? reports.slice(0, 6).map(rep => `
    <div class="metro-fai-report">
      <div class="panel-head">
        <div>
          <strong>${esc(rep.name)}</strong>
          ${rep.part_number ? `<span class="badge neutral">${esc(rep.part_number)}</span>` : ''}
        </div>
        <div class="actions">
          <span class="badge ${rep.passed ? '' : 'bad'}">${rep.passed ? 'PASS' : 'FAIL'} · ${rep.pass_count}/${rep.pass_count + rep.fail_count}</span>
          <small class="fine">${esc(date(rep.completed_at || rep.created_at))}</small>
        </div>
      </div>
      <div class="table-wrap"><table>
        <thead><tr><th>Feature</th><th>Kind</th><th>Nominal</th><th>Measured</th><th>Deviation</th><th>Tol (−/+)</th><th>Radial Comp</th><th>Result</th></tr></thead>
        <tbody>${(rep.features || []).map(f => `<tr>
          <td><strong>${esc(f.name)}</strong>${f.error ? `<span class="job-error">${esc(f.error)}</span>` : ''}</td>
          <td class="mono">${esc(f.kind)}</td>
          <td class="mono">${fmt(f.nominal_mm, 3)}</td>
          <td class="mono">${fmt(f.measured_mm, 3)}</td>
          <td class="mono ${f.pass ? 'good' : 'bad'}">${f.deviation_mm >= 0 ? '+' : ''}${fmt(f.deviation_mm, 4)}</td>
          <td class="mono">−${fmt(f.tolerance_minus_mm, 3)} / +${fmt(f.tolerance_plus_mm, 3)}</td>
          <td class="mono">${f.suggested_radial_comp_mm >= 0 ? '+' : ''}${fmt(f.suggested_radial_comp_mm, 4)} mm</td>
          <td><span class="badge ${f.pass ? '' : 'bad'}">${f.pass ? 'Pass' : 'Fail'}</span></td>
        </tr>`).join('')}</tbody>
      </table></div>
    </div>
  `).join('') : '<div class="empty"><strong>No FAI reports yet</strong>Run a first-article inspection plan below to verify machined bores, bosses, webs, and pockets.</div>';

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
        <div class="field">
          <label for="fai-features-json">Features JSON array</label>
          <textarea id="fai-features-json" name="features_json" rows="8" spellcheck="false" required>${esc(state.faiFeaturesDraft || SAMPLE_FAI_FEATURES_JSON)}</textarea>
        </div>
        <div class="actions">
          <button type="submit" ${idle ? '' : 'disabled'}>Run FAI inspection</button>
          <button type="button" class="secondary" data-action="load-sample-fai">Reset sample features</button>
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
      <span>Probe is installed, area is clear, and I am ready to run the Z auto-leveling grid.</span>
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
              <label for="sm-hy">Height Y (mm)</label>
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
        <div class="metro-heatmap-box">${surfaceHeatmapSVG(selectedMap)}</div>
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
    <div class="grid equal">
      ${probeCalibrationCard(state, helpers)}
      ${stockAngleCard(state, helpers)}
    </div>
    ${faiCard(state, helpers)}
    ${surfaceMapCard(state, helpers)}
  </div>`;
}
