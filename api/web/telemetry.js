const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

function capitalizeSentence(value) {
  const s = String(value ?? '').trim();
  return s ? s[0].toUpperCase() + s.slice(1) : '';
}

const ALERT_CODE_LABELS = {
  rpm_droop: 'RPM droop',
  spindle_overtemp: 'Spindle overtemp',
};

const WATCHDOG_ACTION_LABELS = {
  alert: 'Alert only',
  feed_drop_50: 'Drop feed to 50%',
  hold: 'Feed hold',
};

function formatAlertCode(code) {
  if (!code) return 'Alert';
  return ALERT_CODE_LABELS[code] || capitalizeSentence(String(code).replaceAll('_', ' '));
}

function formatWatchdogAction(action) {
  if (!action) return '';
  return WATCHDOG_ACTION_LABELS[action] || capitalizeSentence(String(action).replaceAll('_', ' '));
}

function safeTimestamp(value) {
  const ms = Date.parse(value || '');
  return Number.isFinite(ms) ? ms : 0;
}

function sparklineSVG({
  id,
  idPrefix = 'live',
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
  const gradId = `tele-grad-${idPrefix}-${id}`;

  const gridLines = [0.25, 0.5, 0.75].map(frac => {
    const y = (padY + usableH * frac).toFixed(1);
    return `<line x1="${padX}" y1="${y}" x2="${W - padX}" y2="${y}" stroke="#28282c" stroke-width="1" vector-effect="non-scaling-stroke"/>`;
  }).join('');

  const thresholdLine = Number.isFinite(threshold) && threshold >= lo && threshold <= hi
    ? `<line x1="${padX}" y1="${mapY(threshold).toFixed(1)}" x2="${W - padX}" y2="${mapY(threshold).toFixed(1)}" stroke="${thresholdStroke}" stroke-width="1" stroke-dasharray="4 3" opacity="0.8" vector-effect="non-scaling-stroke"/>`
    : '';

  const secLine = secPts.length >= 2
    ? `<polyline fill="none" stroke="${secondaryStroke}" stroke-width="1.4" stroke-dasharray="4 3" points="${secPts.join(' ')}" opacity="0.85" vector-effect="non-scaling-stroke"/>`
    : '';

  const mainLine = mainPts.length >= 2
    ? `<path d="${areaPath}" fill="url(#${gradId})"/><polyline fill="none" stroke="${stroke}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" points="${mainPts.join(' ')}" vector-effect="non-scaling-stroke"/>`
    : '';

  const emptyLabel = idPrefix === 'replay'
    ? (id === 'temp' ? 'No temperature samples' : id === 'load' ? 'No PWM load samples' : 'No recorded samples')
    : 'Waiting for samples…';
  const emptyOverlay = mainPts.length === 0
    ? `<span class="tele-svg-empty mono">${esc(emptyLabel)}</span>`
    : '';

  return `<div class="tele-svg-wrap">
    <svg class="tele-svg" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" role="img" aria-label="${esc(id)} telemetry chart">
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
    </svg>
    <span class="tele-svg-axis tele-svg-axis-hi mono">${esc(Math.round(hi))}${esc(unit)}</span>
    <span class="tele-svg-axis tele-svg-axis-lo mono">${esc(Math.round(lo))}${esc(unit)}</span>
    ${emptyOverlay}
  </div>`;
}

function sampleLoadPct(s) {
  if (s?.spindle_load_pct != null && Number.isFinite(s.spindle_load_pct)) {
    return Math.max(0, Math.min(100, s.spindle_load_pct));
  }
  if (s?.delta_pwm != null && Number.isFinite(s.delta_pwm) && s?.baseline_pwm != null && Number.isFinite(s.baseline_pwm)) {
    const headroom = Math.max(0.05, 1.0 - s.baseline_pwm);
    return Math.max(0, Math.min(100, (s.delta_pwm / headroom) * 100));
  }
  return NaN;
}

export function telemetryChartsMarkup(state, idPrefix = 'live') {
  const samples = Array.isArray(state.telemetry?.samples) ? state.telemetry.samples : [];
  const watchdog = state.telemetry?.watchdog || {};
  const latest = samples[samples.length - 1] || null;
  const report = state.status?.report;

  const rpmSeries = samples.map(s => Number.isFinite(s.spindle_rpm) ? s.spindle_rpm : NaN);
  const targetSeries = samples.map(s => Number.isFinite(s.target_rpm) ? s.target_rpm : NaN);
  const loadSeries = samples.map(sampleLoadPct);
  const tempSeries = samples.map(s => s.spindle_temp_c != null && Number.isFinite(s.spindle_temp_c) ? s.spindle_temp_c : NaN);
  const feedOvrSeries = samples.map(s => Number.isFinite(s.feed_override_pct) ? s.feed_override_pct : NaN);

  const curRPM = latest?.spindle_rpm ?? report?.spindle?.[0];
  const curTarget = latest?.target_rpm ?? report?.spindle?.[1];
  const curLoad = latest ? sampleLoadPct(latest) : NaN;
  const curDeltaPWM = latest?.delta_pwm;
  const curTemp = latest?.spindle_temp_c;
  const curFeedOvr = latest?.feed_override_pct ?? report?.feed?.[2];
  const curFeedRate = latest?.feed_mm_min ?? report?.feed?.[0];

  const hasLoad = loadSeries.some(Number.isFinite);
  const hasTemp = tempSeries.some(Number.isFinite);
  const maxTempThresh = Number.isFinite(watchdog.max_spindle_temp_c) ? watchdog.max_spindle_temp_c : 65;
  const spindleStoppedIdle = report?.state === 'Idle' && (!Number.isFinite(curRPM) || Math.round(curRPM) === 0);
  const targetBadgeLabel = spindleStoppedIdle ? 'Target —' : `Target ${Number.isFinite(curTarget) ? Math.round(curTarget) : '—'}`;
  const loadValid = !spindleStoppedIdle && hasLoad && Number.isFinite(curLoad);
  const loadVal = loadValid ? Math.round(curLoad) : null;
  const headroomVal = loadVal != null ? Math.max(0, 100 - loadVal) : null;
  const loadBadgeCls = loadVal == null ? 'neutral' : loadVal >= 80 ? 'bad' : loadVal >= 65 ? 'warn' : 'good';
  const loadStroke = loadVal != null && loadVal >= 80 ? '#ff6b66' : loadVal != null && loadVal >= 65 ? '#fbbf24' : '#38bdf8';
  const pwmBadge = !spindleStoppedIdle && Number.isFinite(curDeltaPWM)
    ? `<span class="badge neutral mono">ΔPWM +${(curDeltaPWM * 100).toFixed(0)}%</span>`
    : '';
  const headroomBadge = headroomVal != null
    ? `<span class="badge ${loadBadgeCls} mono">${headroomVal}% headroom</span>`
    : '<span class="badge neutral">Limit 80%</span>';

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
        idPrefix,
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
          <span class="tele-chart-label">Spindle Load (PWM Headroom)</span>
          <strong class="tele-chart-val">${loadVal != null ? loadVal + '%' : 'N/A'}</strong>
        </div>
        <div class="tele-chart-badges">${pwmBadge}${headroomBadge}</div>
      </div>
      ${sparklineSVG({
        id: 'load',
        idPrefix,
        values: loadSeries,
        minVal: 0,
        maxVal: 100,
        stroke: loadStroke,
        threshold: 80,
        thresholdStroke: '#ff8480',
        unit: '%',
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
        idPrefix,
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
        idPrefix,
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

export function telemetryAlertsMarkup(state, timeFn, ariaLabel = 'Watchdog alerts') {
  const alerts = Array.isArray(state.telemetry?.alerts) ? state.telemetry.alerts : [];
  if (!alerts.length) {
    return '<p class="fine">No spindle droop or overtemperature watchdog alerts recorded.</p>';
  }
  const fmtTime = timeFn || (v => (v ? new Date(v).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' }) : ''));
  // Reverse-chronological (newest first) inside a fixed-height scrollable area.
  const ordered = [...alerts].sort((a, b) => safeTimestamp(b.at) - safeTimestamp(a.at));
  return `<div class="tele-alerts-scroll" role="region" aria-label="${esc(ariaLabel)}"><ul class="tele-alerts-list">${ordered.map(a => `
    <li>
      <span class="badge ${a.severity === 'critical' || a.severity === 'error' ? 'bad' : 'warn'}">${esc(formatAlertCode(a.code))}</span>
      <time class="mono nowrap">${esc(fmtTime(a.at))}</time>
      <span>${esc(capitalizeSentence(a.message))}</span>
      ${a.action_taken ? `<small class="mono nowrap">Response: ${esc(formatWatchdogAction(a.action_taken))}</small>` : ''}
    </li>
  `).join('')}</ul></div>`;
}

function watchdogHeaderSummary(tele) {
  const wd = tele?.watchdog || { enabled: true, action: 'alert' };
  const alerts = Array.isArray(tele?.alerts) ? tele.alerts : [];
  const hasCritical = alerts.some(a => a.severity === 'critical' || a.severity === 'error');
  const cls = alerts.length ? (hasCritical ? 'bad' : 'warn') : 'neutral';
  const text = wd.enabled
    ? (alerts.length ? `Watchdog: ${alerts.length} alert${alerts.length === 1 ? '' : 's'} (${formatWatchdogAction(wd.action || 'alert')})` : 'Watchdog: Armed')
    : 'Watchdog: Off';
  return { cls, text };
}

export function updateTelemetryCharts(state, timeFn) {
  const host = document.getElementById('tele-charts-live');
  if (host) host.innerHTML = telemetryChartsMarkup(state, 'live');
  const badge = document.getElementById('tele-sample-count');
  if (badge) {
    const count = state.telemetry?.samples?.length || 0;
    badge.textContent = `${count} samples`;
  }
  const wdBadge = document.getElementById('tele-watchdog-badge');
  if (wdBadge) {
    const info = watchdogHeaderSummary(state.telemetry);
    wdBadge.className = `badge ${info.cls}`;
    wdBadge.textContent = info.text;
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
    ? ''
    : `<span class="badge ${fwAuto ? 'warn' : 'neutral'}">Firmware auto_ext_out: ${fwAuto ? 'On' : 'Off'}${vac?.firmware_ext_pin ? ' · ' + esc(vac.firmware_ext_pin) : ''}</span>`;

  const vacStateBadge = vac?.cooldown_active
    ? `<span class="badge warn">Cooldown active${vac.cooldown_ends_at ? ' until ' + esc(time(vac.cooldown_ends_at)) : ''}</span>`
    : extOn === true
      ? '<span class="badge vac-on-badge">EXT VACUUM ON</span>'
      : extOn === false
        ? '<span class="badge neutral">EXT VACUUM OFF</span>'
        : '';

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

function bottleneckBadge(kind) {
  const map = {
    headroom_abundant: ['Headroom abundant', 'good'],
    balanced: ['Balanced', 'good'],
    chatter_limited: ['Chatter limited', 'warn'],
    spindle_load_limited: ['Spindle load limited', 'bad'],
    engagement_spike: ['Corner engagement', 'warn'],
    insufficient_telemetry: ['Insufficient telemetry', 'neutral'],
  };
  const [label, cls] = map[kind] || [String(kind || 'Observed').replaceAll('_', ' '), 'neutral'];
  return `<span class="badge ${cls} no-wrap">${esc(label)}</span>`;
}

function postRunScorecardMarkup(report) {
  if (!report) return '';
  const sum = report.summary || {};
  const ops = Array.isArray(report.operations) ? report.operations : [];
  const props = Array.isArray(report.proposed_calibrations) ? report.proposed_calibrations : [];
  const kpis = [
    ['P95 / Peak load', `${Math.round(sum.p95_load_pct || 0)}% / ${Math.round(sum.peak_load_pct || 0)}%`],
    ['Max RPM droop', `${Number(sum.max_rpm_droop_pct || 0).toFixed(1)}%`],
    ['Matched cut samples', `${sum.matched_cut_samples || 0}`],
  ];
  if (Number(sum.temp_rise_c) > 0) {
    kpis.push(['Spindle temp rise', `+${Number(sum.temp_rise_c).toFixed(1)} °C`]);
  }
  if (Number(sum.peak_chatter_index) > 0) {
    kpis.push(['Peak chatter', `${Math.round(sum.peak_chatter_index)}${sum.dominant_chatter_hz ? ` @ ${Math.round(sum.dominant_chatter_hz)} Hz` : ''}`]);
  }
  const opRows = ops.map(op => `<tr>
    <td class="no-wrap"><strong>${esc(op.name || 'Operation')}</strong></td>
    <td class="mono no-wrap">${op.tool ? `T${esc(op.tool)}` : '—'}<div class="fine mono">${esc(op.tool_signature || '')}</div></td>
    <td class="mono no-wrap">${op.predicted_peak_power_w ? `${Math.round(op.predicted_peak_power_w)} W` : '—'}</td>
    <td class="mono no-wrap">${op.matched_samples ? `${Math.round(op.measured_p95_load_pct || 0)}%` : '—'}</td>
    <td class="mono no-wrap">${op.measured_peak_chatter_index ? Math.round(op.measured_peak_chatter_index) : '—'}</td>
    <td>${bottleneckBadge(op.bottleneck)}</td>
    <td>${esc(op.recommendation || '')}</td>
  </tr>`).join('');
  const propSummary = props.length
    ? `<p class="fine section-space"><strong>Calibration proposals (${props.length}):</strong> ${props.map(p => `${esc(p.tool_signature)} → Kc11 ${Number(p.proposed?.kc11_scale || 1).toFixed(2)}× (${esc(p.bottleneck.replaceAll('_', ' '))})`).join(' · ')}</p>`
    : '';
  return `<div class="postrun-scorecard section-space" id="postrun-scorecard">
    <div class="postrun-head">
      <div>
        <h4>Post-Run Physics Scorecard</h4>
        <span class="fine">Material: <strong class="mono">${esc(report.material || 'aluminum_6061')}</strong>${report.simulation_available ? ' · Line-aligned against CutSim' : ' · Telemetry-only (program unavailable)'}</span>
      </div>
    </div>
    <div class="postrun-kpi-strip">
      ${kpis.map(([k, v]) => `<div class="postrun-kpi"><span class="fine">${esc(k)}</span><strong class="mono">${esc(v)}</strong></div>`).join('')}
    </div>
    ${ops.length ? `<div class="table-wrap section-space"><table class="compact-table postrun-table"><thead><tr><th>Operation</th><th>Tool / Signature</th><th>Pred. Power</th><th>Meas. P95</th><th>Chatter</th><th>Bottleneck</th><th>Guidance</th></tr></thead><tbody>${opRows}</tbody></table></div>` : '<p class="fine section-space">No cut operations were matched in this flight recording.</p>'}
    ${propSummary}
    <p class="fine">Ask your agent to review this run and update learned cutting calibrations or re-optimize feeds.</p>
  </div>`;
}

export function flightReplayMarkup(selectedRec, wd, { date, time, postRunReport = null }) {
  if (!selectedRec) return '';
  const recSamples = Array.isArray(selectedRec.samples) ? selectedRec.samples : [];
  const recAlerts = Array.isArray(selectedRec.alerts) ? selectedRec.alerts : [];
  const replayState = { telemetry: { samples: recSamples, alerts: recAlerts, watchdog: wd || {} }, status: null };
  const loadSummary = Number.isFinite(selectedRec.peak_load_pct) && selectedRec.peak_load_pct > 0
    ? ` · Peak load ${Math.round(selectedRec.peak_load_pct)}%${Number.isFinite(selectedRec.peak_delta_pwm) && selectedRec.peak_delta_pwm > 0 ? ` (ΔPWM +${(selectedRec.peak_delta_pwm * 100).toFixed(0)}%)` : ''}`
    : (Number.isFinite(selectedRec.peak_delta_pwm) && selectedRec.peak_delta_pwm > 0
      ? ` · Peak ΔPWM +${(selectedRec.peak_delta_pwm * 100).toFixed(0)}%`
      : '');
  const activeReport = postRunReport && postRunReport.job_id === selectedRec.job_id ? postRunReport : null;
  return `<div class="tele-replay-box section-space" id="tele-replay-panel">
    <div class="panel-head">
      <div>
        <h3>Flight Replay · ${esc(selectedRec.job_name || selectedRec.job_id)}</h3>
        <span class="fine">${recSamples.length} recorded samples · ${esc(date(selectedRec.started_at))} → ${esc(date(selectedRec.ended_at))}${esc(loadSummary)}</span>
      </div>
      <div class="actions">
        <button type="button" class="secondary" data-action="analyze-flight-recording" data-job-id="${esc(selectedRec.job_id)}">${activeReport ? 'Refresh analysis' : 'Analyze run'}</button>
        <button type="button" class="quiet" data-action="close-flight-recording">Close replay</button>
      </div>
    </div>
    ${recSamples.length ? telemetryChartsMarkup(replayState, 'replay') : '<p class="fine">No per-sample telemetry points saved in this recording.</p>'}
    ${activeReport ? postRunScorecardMarkup(activeReport) : ''}
    ${recAlerts.length ? `<div class="section-space">${telemetryAlertsMarkup(replayState, time, 'Recorded flight watchdog alerts')}</div>` : ''}
  </div>`;
}

export function telemetryPanelView(state, { time }) {
  const cap = state.status?.capability;
  if (cap !== 'machining' && cap !== 'simulator') return '';

  const tele = state.telemetry || {};
  const wd = tele.watchdog || { enabled: true, rpm_droop_percent: 25, min_target_rpm: 3000, consecutive_samples: 3, max_spindle_temp_c: 65, action: 'alert' };
  const wdInfo = watchdogHeaderSummary(tele);
  const alertsMarkup = telemetryAlertsMarkup(state, time);

  return `<section class="panel machine-telemetry" id="machine-telemetry-panel" aria-labelledby="telemetry-title">
    <div class="panel-head">
      <div>
        <h2 id="telemetry-title">Live Telemetry &amp; Spindle Watchdog</h2>
        <p class="tele-sub">Real-time spindle RPM, load, thermal trend, feed override, and stall protection.</p>
      </div>
      <div class="actions">
        <span id="tele-watchdog-badge" class="badge ${wdInfo.cls}">${esc(wdInfo.text)}</span>
        <span id="tele-sample-count" class="badge neutral">${(tele.samples || []).length} samples</span>
      </div>
    </div>

    <div id="tele-charts-live">${telemetryChartsMarkup(state, 'live')}</div>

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

    <div class="section-space">
      <h3>Watchdog alerts</h3>
      <div id="tele-alerts-live">${alertsMarkup}</div>
    </div>
  </section>`;
}

export function vacuumAndTelemetryView(state, helpers) {
  return `${telemetryPanelView(state, helpers)}${vacuumPolicyView(state, helpers)}`;
}
