const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

function sparklineSVG({
  id,
  values,
  secondaryValues = null,
  minVal = 0,
  maxVal = 100,
  stroke = '#ff8a36',
  secondaryStroke = '#edc46a',
  threshold = null,
  thresholdStroke = '#ff8480',
  unit = '',
}) {
  const W = 320, H = 84, padX = 4, padY = 8;
  const usableW = W - padX * 2;
  const usableH = H - padY * 2;
  const valid = values.filter(v => Number.isFinite(v));
  const validSec = secondaryValues ? secondaryValues.filter(v => Number.isFinite(v)) : [];
  let lo = minVal, hi = maxVal;
  for (const v of [...valid, ...validSec]) {
    if (v < lo) lo = v;
    if (v > hi) hi = v;
  }
  if (Number.isFinite(threshold) && threshold > hi) hi = threshold * 1.05;
  if (hi - lo < 1e-6) hi = lo + 1;

  const mapY = v => padY + usableH - ((v - lo) / (hi - lo)) * usableH;
  const toPoints = arr => {
    const pts = [];
    const n = arr.length;
    for (let i = 0; i < n; i++) {
      const v = arr[i];
      if (!Number.isFinite(v)) continue;
      const x = n > 1 ? padX + (i / (n - 1)) * usableW : W - padX;
      pts.push(`${x.toFixed(1)},${mapY(v).toFixed(1)}`);
    }
    return pts;
  };

  const mainPts = toPoints(values);
  const secPts = secondaryValues ? toPoints(secondaryValues) : [];
  const areaPath = mainPts.length >= 2
    ? `M ${mainPts[0]} L ${mainPts.slice(1).join(' L ')} L ${mainPts[mainPts.length - 1].split(',')[0]},${(H - padY).toFixed(1)} L ${mainPts[0].split(',')[0]},${(H - padY).toFixed(1)} Z`
    : '';
  const gradId = `tele-grad-${id}`;

  const gridLines = [0.25, 0.5, 0.75].map(frac => {
    const y = (padY + usableH * frac).toFixed(1);
    return `<line x1="${padX}" y1="${y}" x2="${W - padX}" y2="${y}" stroke="#28282c" stroke-width="1"/>`;
  }).join('');

  const thresholdLine = Number.isFinite(threshold) && threshold >= lo && threshold <= hi
    ? `<line x1="${padX}" y1="${mapY(threshold).toFixed(1)}" x2="${W - padX}" y2="${mapY(threshold).toFixed(1)}" stroke="${thresholdStroke}" stroke-width="1" stroke-dasharray="4 3" opacity="0.8"/>`
    : '';

  const secLine = secPts.length >= 2
    ? `<polyline fill="none" stroke="${secondaryStroke}" stroke-width="1.4" stroke-dasharray="4 3" points="${secPts.join(' ')}" opacity="0.85"/>`
    : '';

  const mainLine = mainPts.length >= 2
    ? `<path d="${areaPath}" fill="url(#${gradId})"/><polyline fill="none" stroke="${stroke}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" points="${mainPts.join(' ')}"/>`
    : mainPts.length === 1
      ? `<circle cx="${mainPts[0].split(',')[0]}" cy="${mainPts[0].split(',')[1]}" r="3" fill="${stroke}"/>`
      : `<text x="${W / 2}" y="${H / 2 + 4}" text-anchor="middle" fill="#77736e" font-size="11" font-family="monospace">Waiting for samples…</text>`;

  const lastPt = mainPts.length ? mainPts[mainPts.length - 1].split(',') : null;
  const endDot = lastPt ? `<circle cx="${lastPt[0]}" cy="${lastPt[1]}" r="3.2" fill="${stroke}"/>` : '';

  return `<svg class="tele-svg" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" role="img" aria-label="${esc(id)} telemetry chart">
    <defs>
      <linearGradient id="${gradId}" x1="0" y1="0" x2="0" y2="1">
        <stop offset="0%" stop-color="${stroke}" stop-opacity="0.28"/>
        <stop offset="100%" stop-color="${stroke}" stop-opacity="0.01"/>
      </linearGradient>
    </defs>
    ${gridLines}
    ${thresholdLine}
    ${secLine}
    ${mainLine}
    ${endDot}
    <text x="${W - 6}" y="14" text-anchor="end" fill="#8b8680" font-size="9" font-family="monospace">${esc(Math.round(hi))}${esc(unit)}</text>
    <text x="${W - 14}" y="${H - 12}" text-anchor="end" fill="#8b8680" font-size="9" font-family="monospace">${esc(Math.round(lo))}${esc(unit)}</text>
  </svg>`;
}

export function telemetryChartsMarkup(state) {
  const samples = Array.isArray(state.telemetry?.samples) ? state.telemetry.samples : [];
  const watchdog = state.telemetry?.watchdog || {};
  const latest = samples[samples.length - 1] || null;
  const report = state.status?.report;

  const rpmSeries = samples.map(s => Number.isFinite(s.spindle_rpm) ? s.spindle_rpm : NaN);
  const targetSeries = samples.map(s => Number.isFinite(s.target_rpm) ? s.target_rpm : NaN);
  const tempSeries = samples.map(s => s.spindle_temp_c != null && Number.isFinite(s.spindle_temp_c) ? s.spindle_temp_c : NaN);
  const feedOvrSeries = samples.map(s => Number.isFinite(s.feed_override_pct) ? s.feed_override_pct : NaN);

  const curRPM = latest?.spindle_rpm ?? report?.spindle?.[0];
  const curTarget = latest?.target_rpm ?? report?.spindle?.[1];
  const curTemp = latest?.spindle_temp_c;
  const curFeedOvr = latest?.feed_override_pct ?? report?.feed?.[2];
  const curFeedRate = latest?.feed_mm_min ?? report?.feed?.[0];

  const hasTemp = tempSeries.some(Number.isFinite);
  const maxTempThresh = Number.isFinite(watchdog.max_spindle_temp_c) ? watchdog.max_spindle_temp_c : 65;
  const spindleStoppedIdle = report?.state === 'Idle' && (!Number.isFinite(curRPM) || Math.round(curRPM) === 0);
  const targetBadgeLabel = spindleStoppedIdle ? 'Target —' : `Target ${Number.isFinite(curTarget) ? Math.round(curTarget) : '—'}`;

  return `<div class="tele-charts-grid">
    <div class="tele-chart-card">
      <div class="tele-chart-head">
        <div>
          <span class="tele-chart-label">Spindle RPM vs Target</span>
          <strong class="tele-chart-val">${Number.isFinite(curRPM) ? Math.round(curRPM) : '—'} <small>RPM</small></strong>
        </div>
        <span class="badge neutral">${targetBadgeLabel}</span>
      </div>
      ${sparklineSVG({
        id: 'rpm',
        values: rpmSeries,
        secondaryValues: targetSeries,
        minVal: 0,
        maxVal: Math.max(15000, ...rpmSeries.filter(Number.isFinite), ...targetSeries.filter(Number.isFinite)),
        stroke: '#ff8a36',
        secondaryStroke: '#edc46a',
      })}
    </div>

    <div class="tele-chart-card">
      <div class="tele-chart-head">
        <div>
          <span class="tele-chart-label">Spindle Temp</span>
          <strong class="tele-chart-val">${hasTemp && Number.isFinite(curTemp) ? curTemp.toFixed(1) + ' °C' : 'N/A'}</strong>
        </div>
        <span class="badge ${hasTemp && curTemp >= maxTempThresh ? 'bad' : 'neutral'}">Limit ${Math.round(maxTempThresh)}°C</span>
      </div>
      ${sparklineSVG({
        id: 'temp',
        values: tempSeries,
        minVal: 15,
        maxVal: Math.max(75, maxTempThresh + 10),
        stroke: '#f97316',
        threshold: maxTempThresh,
        thresholdStroke: '#ff8480',
        unit: '°',
      })}
    </div>

    <div class="tele-chart-card">
      <div class="tele-chart-head">
        <div>
          <span class="tele-chart-label">Feed Override</span>
          <strong class="tele-chart-val">${Number.isFinite(curFeedOvr) ? Math.round(curFeedOvr) + '%' : '—'}</strong>
        </div>
        <span class="badge neutral">${Number.isFinite(curFeedRate) ? Math.round(curFeedRate) + ' mm/min' : 'Idle'}</span>
      </div>
      ${sparklineSVG({
        id: 'feed',
        values: feedOvrSeries,
        minVal: 0,
        maxVal: 200,
        stroke: '#34d399',
        threshold: 100,
        thresholdStroke: '#64748b',
        unit: '%',
      })}
    </div>
  </div>`;
}

export function telemetryAlertsMarkup(state, timeFn) {
  const alerts = Array.isArray(state.telemetry?.alerts) ? state.telemetry.alerts : [];
  if (!alerts.length) {
    return '<p class="fine">No spindle droop or overtemperature watchdog alerts recorded.</p>';
  }
  const fmtTime = timeFn || (v => (v ? new Date(v).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' }) : ''));
  return `<ul class="tele-alerts-list">${alerts.slice(0, 8).map(a => `
    <li>
      <span class="badge ${a.severity === 'critical' || a.severity === 'error' ? 'bad' : 'warn'}">${esc(a.code || 'alert')}</span>
      <time class="mono">${esc(fmtTime(a.at))}</time>
      <span>${esc(a.message)}</span>
      ${a.action_taken ? `<small class="mono">Action: ${esc(a.action_taken)}</small>` : ''}
    </li>
  `).join('')}</ul>`;
}

export function updateTelemetryCharts(state, timeFn) {
  const host = document.getElementById('tele-charts-live');
  if (host) host.innerHTML = telemetryChartsMarkup(state);
  const badge = document.getElementById('tele-sample-count');
  if (badge) {
    const count = state.telemetry?.samples?.length || 0;
    badge.textContent = `${count} samples`;
  }
  const alertsHost = document.getElementById('tele-alerts-live');
  if (alertsHost) alertsHost.innerHTML = telemetryAlertsMarkup(state, timeFn);
}

export function vacuumPolicyView(state, { time }) {
  const cap = state.status?.capability;
  if (cap !== 'machining' && cap !== 'simulator') return '';

  const vac = state.vacuum;
  const pol = vac?.policy || { auto_ext: false, cooldown_seconds: 10, pause_during_tool_change: true, power_percent: 100 };
  const extOn = vac?.ext_on ?? state.readiness?.diagnostic?.ext_on ?? null;
  const fwAuto = vac?.firmware_auto_ext;
  const fwBadge = fwAuto == null
    ? '<span class="badge neutral">Firmware auto_ext_out: Unknown</span>'
    : `<span class="badge ${fwAuto ? 'warn' : 'neutral'}">Firmware auto_ext_out: ${fwAuto ? 'On' : 'Off'}${vac?.firmware_ext_pin ? ' · ' + esc(vac.firmware_ext_pin) : ''}</span>`;

  const vacStateBadge = vac?.cooldown_active
    ? `<span class="badge warn">Cooldown active${vac.cooldown_ends_at ? ' until ' + esc(time(vac.cooldown_ends_at)) : ''}</span>`
    : extOn === true
      ? '<span class="badge vac-on-badge">EXT VACUUM ON</span>'
      : extOn === false
        ? '<span class="badge neutral">EXT VACUUM OFF</span>'
        : '<span class="badge neutral">EXT STATE UNKNOWN</span>';

  return `<section class="panel machine-vacuum" id="machine-vacuum-panel" aria-labelledby="vacuum-title">
    <div class="panel-head">
      <div>
        <h2 id="vacuum-title">EXT Vacuum Cooldown Policy</h2>
        <p class="tele-sub">Automatic job-start, tool-change pause, and post-job cooldown policy for the EXT SSR relay.</p>
      </div>
      <div class="actions">
        ${vacStateBadge}
        ${fwBadge}
      </div>
    </div>
    <div class="vac-layout">
      <div class="vac-live-box">
        <div class="vac-live-indicator ${extOn === true ? 'is-on' : ''}">
          <span class="vac-led" aria-hidden="true"></span>
          <div>
            <strong>${extOn === true ? 'Vacuum Running' : extOn === false ? 'Vacuum Off' : 'Status Pending'}</strong>
            <small>${vac?.note ? esc(vac.note) : 'Manual live SSR switching lives in Control & pendant'}</small>
          </div>
        </div>
        <div class="actions">
          <a class="button secondary" href="#pendant">Manual toggle in Control &amp; pendant →</a>
        </div>
      </div>
      <form id="vacuum-policy-form" class="vac-policy-form">
        <div class="vac-policy-checks">
          <label class="inline-check">
            <input id="vac-auto-ext" name="auto_ext" type="checkbox" ${pol.auto_ext ? 'checked' : ''}>
            <span>Auto-start EXT vacuum on job start</span>
          </label>
          <label class="inline-check">
            <input id="vac-pause-tc" name="pause_during_tool_change" type="checkbox" ${pol.pause_during_tool_change ? 'checked' : ''}>
            <span>Pause vacuum during tool change</span>
          </label>
        </div>
        <div class="vac-policy-nums">
          <div>
            <label for="vac-cooldown">Cooldown (sec)</label>
            <input id="vac-cooldown" name="cooldown_seconds" type="number" min="0" max="300" step="1" value="${esc(pol.cooldown_seconds ?? 10)}" required>
          </div>
          <div>
            <label for="vac-power">Power (%)</label>
            <input id="vac-power" name="power_percent" type="number" min="10" max="100" step="5" value="${esc(pol.power_percent ?? 100)}" required>
          </div>
          <div class="vac-policy-submit">
            <button type="submit" class="secondary">Save policy</button>
          </div>
        </div>
      </form>
    </div>
  </section>`;
}

export function telemetryPanelView(state, { time, date }) {
  const cap = state.status?.capability;
  if (cap !== 'machining' && cap !== 'simulator') return '';

  const tele = state.telemetry || {};
  const wd = tele.watchdog || { enabled: true, rpm_droop_percent: 25, min_target_rpm: 3000, consecutive_samples: 3, max_spindle_temp_c: 65, action: 'alert' };
  const recordings = Array.isArray(state.recordings) ? state.recordings : [];

  const alertsMarkup = telemetryAlertsMarkup(state, time);

  const selectedRec = state.selectedRecording || null;
  const replayMarkup = selectedRec ? (() => {
    const recSamples = Array.isArray(selectedRec.samples) ? selectedRec.samples : [];
    const replayState = { telemetry: { samples: recSamples, watchdog: wd }, status: null };
    const recAlerts = Array.isArray(selectedRec.alerts) ? selectedRec.alerts : [];
    return `<div class="tele-replay-box section-space" id="tele-replay-panel">
      <div class="panel-head">
        <div>
          <h3>Flight Replay · ${esc(selectedRec.job_name || selectedRec.job_id)}</h3>
          <span class="fine">${recSamples.length} recorded samples · ${esc(date(selectedRec.started_at))} → ${esc(date(selectedRec.ended_at))}</span>
        </div>
        <button type="button" class="quiet" data-action="close-flight-recording">Close replay</button>
      </div>
      ${recSamples.length ? telemetryChartsMarkup(replayState) : '<p class="fine">No per-sample telemetry points saved in this recording.</p>'}
      ${recAlerts.length ? `<ul class="tele-alerts-list section-space">${recAlerts.map(a => `<li><span class="badge warn">${esc(a.code || 'alert')}</span><time class="mono">${esc(time(a.at))}</time><span>${esc(a.message)}</span></li>`).join('')}</ul>` : ''}
    </div>`;
  })() : '';

  const recordingsMarkup = recordings.length
    ? `<div class="table-wrap"><table>
        <thead><tr><th>Job</th><th>Samples</th><th>Peak RPM</th><th>Min Load RPM</th><th>Peak Temp</th><th>Alerts</th><th>Ended</th><th></th></tr></thead>
        <tbody>${recordings.slice(0, 12).map(rec => `<tr>
          <td><strong>${esc(rec.job_name || rec.job_id)}</strong></td>
          <td class="mono">${esc(rec.sample_count ?? 0)}</td>
          <td class="mono">${Number.isFinite(rec.peak_rpm) ? Math.round(rec.peak_rpm) : '—'}</td>
          <td class="mono">${Number.isFinite(rec.min_rpm_under_load) && rec.min_rpm_under_load > 0 ? Math.round(rec.min_rpm_under_load) : '—'}</td>
          <td class="mono">${Number.isFinite(rec.peak_temp_c) && rec.peak_temp_c > 0 ? rec.peak_temp_c.toFixed(1) + ' °C' : '—'}</td>
          <td class="mono">${Array.isArray(rec.alerts) ? rec.alerts.length : (rec.alerts ?? 0)}</td>
          <td>${esc(date(rec.ended_at || rec.started_at))}</td>
          <td><button type="button" class="quiet" data-action="inspect-flight-recording" data-job-id="${esc(rec.job_id)}">Replay</button></td>
        </tr>`).join('')}</tbody>
      </table></div>${replayMarkup}`
    : '<p class="fine">Completed jobs automatically save flight telemetry summaries here.</p>';

  return `<section class="panel machine-telemetry" id="machine-telemetry-panel" aria-labelledby="telemetry-title">
    <div class="panel-head">
      <div>
        <h2 id="telemetry-title">Live Telemetry &amp; Spindle Watchdog</h2>
        <p class="tele-sub">Real-time spindle load, thermal trend, feed override, stall protection, and per-job flight recorder.</p>
      </div>
      <div class="actions">
        <span class="badge ${(tele.alerts || []).length ? 'warn' : 'neutral'}">Watchdog: ${wd.enabled ? ((tele.alerts || []).length ? esc(wd.action || 'alert') : 'Armed') : 'Off'}</span>
        <span id="tele-sample-count" class="badge neutral">${(tele.samples || []).length} samples</span>
      </div>
    </div>

    <div id="tele-charts-live">${telemetryChartsMarkup(state)}</div>

    <details class="section-space" id="watchdog-config-details">
      <summary>Spindle stall &amp; thermal watchdog settings</summary>
      <form id="watchdog-policy-form" class="section-space">
        <label class="inline-check">
          <input id="wd-enabled" name="enabled" type="checkbox" ${wd.enabled ? 'checked' : ''}>
          <span>Enable spindle droop and overtemperature watchdog</span>
        </label>
        <div class="form-grid three">
          <div>
            <label for="wd-droop">RPM droop trigger (%)</label>
            <input id="wd-droop" name="rpm_droop_percent" type="number" min="5" max="80" step="1" value="${esc(wd.rpm_droop_percent ?? 25)}" required>
          </div>
          <div>
            <label for="wd-min-rpm">Min target RPM</label>
            <input id="wd-min-rpm" name="min_target_rpm" type="number" min="500" max="24000" step="100" value="${esc(wd.min_target_rpm ?? 3000)}" required>
          </div>
          <div>
            <label for="wd-samples">Consecutive samples</label>
            <input id="wd-samples" name="consecutive_samples" type="number" min="1" max="20" step="1" value="${esc(wd.consecutive_samples ?? 3)}" required>
          </div>
          <div>
            <label for="wd-max-temp">Max spindle temp (°C)</label>
            <input id="wd-max-temp" name="max_spindle_temp_c" type="number" min="35" max="100" step="1" value="${esc(wd.max_spindle_temp_c ?? 65)}" required>
          </div>
          <div>
            <label for="wd-action">Watchdog response</label>
            <select id="wd-action" name="action">
              <option value="alert" ${wd.action === 'alert' ? 'selected' : ''}>Alert only</option>
              <option value="feed_drop_50" ${wd.action === 'feed_drop_50' ? 'selected' : ''}>Drop feed to 50%</option>
              <option value="hold" ${wd.action === 'hold' ? 'selected' : ''}>Feed hold</option>
            </select>
          </div>
        </div>
        <div class="actions">
          <button type="submit" class="secondary">Save watchdog</button>
        </div>
      </form>
    </details>

    <div class="tele-bottom-grid section-space">
      <div>
        <h3>Watchdog alerts</h3>
        <div id="tele-alerts-live">${alertsMarkup}</div>
      </div>
      <div>
        <h3>Flight recordings</h3>
        ${recordingsMarkup}
      </div>
    </div>
  </section>`;
}

export function vacuumAndTelemetryView(state, helpers) {
  return `${telemetryPanelView(state, helpers)}${vacuumPolicyView(state, helpers)}`;
}
