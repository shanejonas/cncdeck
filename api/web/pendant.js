import { isProbeTool, sentenceCase, toolName, toolProgress } from './machining.js';
import { isActiveJobState, resolveWaitingTool } from './jobs.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const STEPS = [0.01, 0.1, 1, 5];

export const GAMEPAD_TUNING = Object.freeze({
  deadzone: 0.18,
  continuousEnter: 0.62,
  continuousExit: 0.48,
  axisSnap: 0.18,
  minXYFeed: 120,
  maxXYFeed: 1800,
  minZFeed: 60,
  maxZFeed: 600,
  stepSettleMs: 110,
  stepRepeatMs: 360,
  continuousHeartbeatMs: 65,
});

function clamp01(v) {
  return v < 0 ? 0 : v > 1 ? 1 : v;
}

function formatContinuousLabel(vx, vy, vz, feed, clampedAxes) {
  const parts = [];
  if (Math.abs(vx) >= 1) parts.push(`X${vx > 0 ? '+' : '−'}`);
  if (Math.abs(vy) >= 1) parts.push(`Y${vy > 0 ? '+' : '−'}`);
  if (Math.abs(vz) >= 1) parts.push(`Z${vz > 0 ? '+' : '−'}`);
  const dir = parts.length ? parts.join(' ') : 'Hold';
  const base = `Continuous ${dir} · ${Math.round(feed)} mm/min`;
  if (clampedAxes?.length) return `${base} (soft limit ${clampedAxes.join('/')})`;
  return base;
}

function pendingApprovalsBanner(approvals, pendingAction = null) {
  const pending = (approvals || []).filter(p => p.state === 'pending');
  if (!pending.length) return '';
  const first = pending[0];
  const extra = pending.length > 1 ? ` (+${pending.length - 1} more)` : '';
  const actionMeta = [first.actor || 'agent', first.action || first.kind || ''].filter(Boolean).join(' · ');
  const expMs = first.expires_at ? Date.parse(first.expires_at) : NaN;
  const expired = Number.isFinite(expMs) && expMs <= Date.now();
  const approving = pendingAction?.action === 'approve-proposal' && String(pendingAction.id || '') === String(first.id);
  const rejecting = pendingAction?.action === 'reject-proposal' && String(pendingAction.id || '') === String(first.id);
  const actionBusy = approving || rejecting;
  return `<section class="panel pendant-approval-banner" role="region" aria-label="Pending agent approval">
    <div class="pendant-approval-head">
      <span class="badge ${expired ? 'bad' : 'warn'}">${expired ? 'Approval expired' : 'Agent approval needed'}${esc(extra)}</span>
      <span class="mono fine">${esc(actionMeta)}</span>
    </div>
    <h3>${esc(first.title || first.action || 'Proposed machine action')}</h3>
    ${first.summary ? `<p>${esc(first.summary)}</p>` : ''}
    <div class="pendant-approval-actions">
      <button type="button" data-action="approve-proposal" data-id="${esc(first.id)}" ${expired || actionBusy ? 'disabled' : ''}>${approving ? esc(pendingAction.label || 'Approving…') : 'Approve &amp; execute'}</button>
      <button type="button" class="danger" data-action="reject-proposal" data-id="${esc(first.id)}" ${actionBusy ? 'disabled' : ''}>${rejecting ? esc(pendingAction.label || 'Rejecting…') : 'Reject'}</button>
      <button type="button" class="secondary" data-action="open-approval-drawer">Inspect (${pending.length})</button>
    </div>
  </section>`;
}

function checkPill(label, value, yes = 'OK', no = 'Attention', goodValue = true) {
  if (value == null) return '';
  const cls = value === goodValue ? 'good' : 'warn';
  const txt = value ? yes : no;
  return `<span class="badge ${cls}">${esc(label)}: ${esc(txt)}</span>`;
}

export function pendantView(state, { fmt, date }) {
  const s = state.status;
  const r = s?.report;
  const ready = state.readiness;
  const diag = ready?.diagnostic;
  const connected = !!s?.connected && !s?.stale;
  const isIdle = connected && r?.state === 'Idle' && (r?.spindle?.[0] ?? 0) === 0 && !state.manual;
  const isAlarm = connected && r?.state === 'Alarm';
  const isStationaryRun = connected && r?.state === 'Run' && (r?.feed?.[0] ?? 0) === 0 && !state.manual;
  const mdiEnabled = isIdle || (isAlarm && !state.manual) || isStationaryRun;
  const alarmCode = r?.fields?.H ? `H:${r.fields.H}` : '';
  const haltField = String(r?.fields?.H || '').trim();
  const homedLive = ready?.homed ?? r?.homed ?? null;
  const estopLive = (haltField === '1' || haltField === '21') ? true : (diag?.emergency_stop ?? null);
  const coverLive = (haltField === '15' || haltField === '35') ? false : (ready?.lid_closed ?? null);
  const isHeld = connected && ['Hold', 'Pause'].includes(r?.state);
  const jogEnabled = isIdle && (s?.capability === 'simulator' || homedLive !== false);
  const extOn = state.vacuum?.ext_on ?? diag?.ext_on ?? null;
  const activeJob = (state.jobs || []).find(j => isActiveJobState(j.state));
  const liveToolWait = r?.state === 'Tool';
  const cutterTarget = state.machining?.cutter?.result?.tool;
  const cutterDoneOnLive = r?.state === 'Idle' && cutterTarget != null && r?.tool?.[0] === cutterTarget;
  const cutterWait = liveToolWait || (state.machining?.cutter?.state === 'tool_change_wait' && !cutterDoneOnLive);
  const toolWaitActive = activeJob?.state === 'tool_change_wait' || cutterWait;
  const waitingTool = toolWaitActive ? resolveWaitingTool(activeJob, state.machining, s) : null;
  const waitingShort = waitingTool != null ? `T${waitingTool}` : 'TOOL';
  const activeToolNum = r?.tool?.[0];
  const validTool = isProbeTool(activeToolNum) || (activeToolNum >= 1 && activeToolNum <= 99);
  const feedNow = Number.isFinite(r?.feed?.[2]) ? Math.round(r.feed[2]) : null;
  const spindleNow = Number.isFinite(r?.spindle?.[2]) ? Math.round(r.spindle[2]) : null;
  const feedSlider = state.overrideSliders?.feed ?? (feedNow ?? 100);
  const spindleSlider = state.overrideSliders?.spindle ?? (spindleNow ?? 100);
  const overrideAvail = connected && ['Idle', 'Run', 'Pause', 'Hold'].includes(r?.state);
  const hasControls = ['machining', 'simulator'].includes(s?.capability);
  const wcs = state.machining?.active_wcs || r?.fields?.WCS || 'G54';

  const droCards = ['X', 'Y', 'Z'].map((axis, idx) => `
    <div class="pendant-axis-card">
      <div class="pendant-axis-head">
        <span class="pendant-axis-badge">${axis}</span>
        <span class="pendant-axis-sub">WORK · ${esc(wcs)}</span>
      </div>
      <div class="pendant-axis-work mono" data-axis="${idx}" data-coordinate="work">${fmt(r?.work_position?.[idx])}</div>
      <div class="pendant-axis-mach mono"><span>MCS</span><span data-axis="${idx}">${fmt(r?.machine_position?.[idx])}</span></div>
    </div>
  `).join('');

  const stepPills = STEPS.map(val => `
    <label class="pendant-step-pill">
      <input type="radio" name="jog-step" value="${val}" ${val === state.jogStep ? 'checked' : ''}>
      <span>${val} mm</span>
    </label>
  `).join('');

  const jogBtn = (axis, sign, arrow, cls) => `
    <button type="button" class="secondary pendant-jog-btn ${cls}" data-action="manual-jog" data-jog-axis="${axis}" data-direction="${sign}" ${jogEnabled ? '' : 'disabled'} aria-label="Jog ${axis} ${sign < 0 ? 'negative' : 'positive'}">
      <span class="pendant-jog-arrow" aria-hidden="true">${arrow}</span>
      <strong>${axis}${sign < 0 ? '−' : '+'}</strong>
    </button>
  `;

  const pa = state.pendingAction;
  const isPending = (action, id = '') => !!pa && pa.action === action && (!id || !pa.id || String(pa.id) === String(id));
  const confirmingCutter = !!state.confirmingCutter;
  const holdButton = toolWaitActive
    ? `<button type="button" class="pendant-hold-btn" data-action="finish-cutter" ${confirmingCutter ? 'disabled' : ''}>${confirmingCutter ? 'Confirming &amp; probing TLO…' : `CONFIRM ${esc(waitingShort)} INSTALLED`}</button>`
    : activeJob?.state === 'paused'
      ? `<button type="button" class="pendant-hold-btn" data-action="resume-job" data-id="${esc(activeJob.id)}" ${isPending('resume-job', activeJob.id) ? 'disabled' : ''}>${isPending('resume-job', activeJob.id) ? esc(pa.label || 'Resuming…') : 'RESUME JOB'}</button>`
      : activeJob?.state === 'running'
        ? `<button type="button" class="pendant-hold-btn is-hold" data-action="pause-job" data-id="${esc(activeJob.id)}" ${isPending('pause-job', activeJob.id) ? 'disabled' : ''}>${isPending('pause-job', activeJob.id) ? esc(pa.label || 'Pausing…') : 'HOLD / PAUSE'}</button>`
        : isHeld
          ? `<button type="button" class="pendant-hold-btn" data-action="pendant-resume" ${!connected || isPending('pendant-resume') ? 'disabled' : ''}>${isPending('pendant-resume') ? esc(pa.label || 'Resuming…') : 'RESUME MOTION'}</button>`
          : `<button type="button" class="pendant-hold-btn is-hold" data-action="pendant-hold" ${!connected || isPending('pendant-hold') ? 'disabled' : ''}>${isPending('pendant-hold') ? esc(pa.label || 'Holding…') : 'FEED HOLD'}</button>`;

  const waitingLabel = waitingTool != null ? toolName(waitingTool, state.toolLibrary) : 'the requested tool';
  const cutterProgress = !cutterDoneOnLive && !toolWaitActive
    ? toolProgress(state.machining?.cutter, true, state.toolLibrary, confirmingCutter)
    : (toolWaitActive && !activeJob
      ? `<p class="job-tool-wait" role="status">Install <strong>${esc(waitingLabel)}</strong> in the spindle, then tap <strong>CONFIRM ${esc(waitingShort)} INSTALLED</strong> above or press the button on the mill.</p>`
      : '');
  const mdiResult = state.mdiResult
    ? `<div class="result ${state.mdiResult.error ? 'failed' : ''}"><strong>${esc(state.mdiResult.command || 'MDI')}</strong> · ${esc(state.mdiResult.state || 'done')}${state.mdiResult.error ? ' — ' + esc(sentenceCase(state.mdiResult.error)) : ''}</div>`
    : '';
  const homingBusy = isPending('manual-home') || state.manual?.requested_action === 'home';
  const clearingAlarmBusy = isPending('manual-clear-alarm') || state.manual?.requested_action === 'clear-alarm';
  const preparingToolBusy = isPending('prepare-machine-tool');
  const calibratingToolBusy = isPending('calibrate-machine-tool');
  const togglingVacBusy = isPending('toggle-vacuum-ext');

  return `<div class="pendant-cockpit" id="pendant-cockpit">
    ${pendingApprovalsBanner(state.approvals, pa)}

    <section class="pendant-emergency-strip${isAlarm ? ' has-alarm' : ''}" aria-label="Emergency controls">
      <button type="button" class="danger pendant-halt-btn" data-action="halt-machining" ${connected ? '' : 'disabled'}>
        <svg class="halt-icon" viewBox="0 0 20 20" width="18" height="18" aria-hidden="true"><polygon points="6,1 14,1 19,6 19,14 14,19 6,19 1,14 1,6" fill="currentColor"/></svg> HALT
      </button>
      ${holdButton}
      <button type="button" class="secondary pendant-util-btn" data-action="manual-home" ${isIdle && !homingBusy ? '' : 'disabled'}>${homingBusy ? 'Homing…' : 'Home XYZ'}</button>
      ${isAlarm ? `<button type="button" class="secondary pendant-util-btn" data-action="manual-clear-alarm" ${state.manual || clearingAlarmBusy ? 'disabled' : ''}>${clearingAlarmBusy ? 'Clearing alarm…' : `Clear Alarm${alarmCode ? ` (${esc(alarmCode)})` : ''}`}</button>` : ''}
    </section>

    <section class="panel pendant-dro-panel" aria-label="Digital readout and machine status">
      <div class="pendant-dro-grid">${droCards}</div>
      <div class="pendant-telemetry-strip">
        <div>
          <small>ACTIVE TOOL</small>
          <strong id="active-tool" class="mono">${esc(toolName(activeToolNum, state.toolLibrary))}</strong>
          <span class="fine mono nowrap">TLO <span id="active-tlo">${fmt(r?.tool?.[1])}</span> mm</span>
        </div>
        <div><small>SPINDLE</small><strong class="mono"><span id="rpm">${fmt(r?.spindle?.[0], 0)}</span> RPM</strong></div>
        <div><small>FEED OVR</small><strong id="override-feed-live" class="mono">${feedNow != null ? feedNow + '%' : '—'}</strong></div>
        <div><small>SPINDLE OVR</small><strong id="override-spindle-live" class="mono">${spindleNow != null ? spindleNow + '%' : '—'}</strong></div>
      </div>
      <div class="pendant-status-bar">
        <div class="pendant-interlocks">
          ${checkPill('XYZ', homedLive, 'Homed', 'Needs homing')}
          ${checkPill('E-Stop', estopLive, 'Active', 'Clear', false)}
          ${checkPill('Probe', diag?.probe_triggered, 'Contact', 'Clear', false)}
          ${checkPill('Cover', coverLive, 'Closed', 'Open')}
        </div>
        ${hasControls ? `<div class="actions">
          ${toolWaitActive ? `<button type="button" data-action="finish-cutter" ${confirmingCutter ? 'disabled' : ''}>${confirmingCutter ? 'Confirming &amp; probing TLO…' : `Confirm ${esc(waitingShort)} installed`}</button>` : ''}
          <button type="button" class="secondary" data-action="select-machine-tool" ${isIdle && !preparingToolBusy ? '' : 'disabled'}>${preparingToolBusy ? 'Preparing tool…' : 'Change tool'}</button>
          ${validTool ? `<button type="button" class="quiet" data-action="calibrate-machine-tool" ${isIdle && !calibratingToolBusy ? '' : 'disabled'}>${calibratingToolBusy ? 'Measuring TLO…' : (isProbeTool(activeToolNum) ? 'Calibrate probe' : 'Measure TLO')}</button>` : ''}
        </div>` : ''}
      </div>
      ${cutterProgress ? `<div class="section-space">${cutterProgress}</div>` : ''}
    </section>

    <div class="pendant-controls-grid">
      <section class="panel pendant-jog-panel" aria-label="Touch jog controls">
        <div class="panel-head">
          <h2>Jog Pad</h2>
        </div>
        <fieldset class="pendant-step-bar">
          <legend class="sr-only">Jog step size</legend>
          ${stepPills}
        </fieldset>
        <div class="pendant-pads-wrap">
          <div class="pendant-xy-pad" role="group" aria-label="Jog X and Y">
            ${jogBtn('Y', 1, '↑', 'jog-y-plus')}
            ${jogBtn('X', -1, '←', 'jog-x-minus')}
            ${jogBtn('X', 1, '→', 'jog-x-plus')}
            ${jogBtn('Y', -1, '↓', 'jog-y-minus')}
          </div>
          <div class="pendant-z-pad" role="group" aria-label="Jog Z">
            ${jogBtn('Z', 1, '↑', 'pendant-z-up')}
            ${jogBtn('Z', -1, '↓', 'pendant-z-down')}
          </div>
        </div>
        ${state.manual ? `<p class="machine-action-status" role="status">Running ${esc(state.manual.requested_action || 'manual move')}…</p>` : ''}
      </section>

      <div class="pendant-side-stack">
        <section class="panel pendant-ext-panel" aria-label="EXT Vacuum toggle">
          <div class="panel-head">
            <h2>EXT Vacuum (SSR)</h2>
            ${extOn == null ? '' : `<span class="badge ${extOn === true ? '' : 'neutral'}">${extOn === true ? 'ON' : 'OFF'}</span>`}
          </div>
          <button type="button" class="pendant-vac-btn ${extOn === true ? 'is-on' : 'secondary'}" data-action="toggle-vacuum-ext" data-enabled="${extOn === true ? 'false' : 'true'}" ${connected && !togglingVacBusy ? '' : 'disabled'}>
            ${togglingVacBusy ? 'Switching EXT vacuum…' : (extOn === true ? '● VACUUM RUNNING — TAP TO STOP' : '○ TAP TO START EXT VACUUM')}
          </button>
        </section>

        <section class="panel pendant-ovr-panel" aria-label="Quick overrides">
          <h2>Quick Overrides</h2>
          <div class="pendant-ovr-group">
            <span class="pendant-ovr-label">Feed (M220)</span>
            <div class="pendant-ovr-btns pendant-ovr-btns-5">
              ${[50, 75, 100, 125, 150].map(pct => `<button type="button" class="${feedNow === pct ? '' : 'secondary'}" data-action="set-feed-override" data-percent="${pct}" ${overrideAvail ? '' : 'disabled'}>${pct}%</button>`).join('')}
            </div>
          </div>
          <div class="pendant-ovr-group">
            <span class="pendant-ovr-label">Spindle (M223)</span>
            <div class="pendant-ovr-btns pendant-ovr-btns-3">
              ${[75, 100, 125].map(pct => `<button type="button" class="${spindleNow === pct ? '' : 'secondary'}" data-action="set-spindle-override" data-percent="${pct}" ${overrideAvail ? '' : 'disabled'}>${pct}%</button>`).join('')}
            </div>
          </div>
          <details id="pendant-fine-sliders" class="pendant-ovr-details">
            <summary>Fine sliders</summary>
            <div class="pendant-ovr-sliders">
              <div class="override-slider-row">
                <input id="override-feed-slider" type="range" min="10" max="200" step="5" value="${esc(feedSlider)}" aria-label="Custom feed override percent" ${overrideAvail ? '' : 'disabled'}>
                <span id="override-feed-slider-val" class="mono override-slider-val">${esc(feedSlider)}%</span>
                <button type="button" class="secondary" data-action="apply-feed-slider" ${overrideAvail ? '' : 'disabled'}>Apply feed</button>
              </div>
              <div class="override-slider-row">
                <input id="override-spindle-slider" type="range" min="50" max="150" step="5" value="${esc(spindleSlider)}" aria-label="Custom spindle override percent" ${overrideAvail ? '' : 'disabled'}>
                <span id="override-spindle-slider-val" class="mono override-slider-val">${esc(spindleSlider)}%</span>
                <button type="button" class="secondary" data-action="apply-spindle-slider" ${overrideAvail ? '' : 'disabled'}>Apply spindle</button>
              </div>
            </div>
          </details>
        </section>

        <section class="panel pendant-gamepad-panel" aria-label="USB and Bluetooth Gamepad">
          <div class="panel-head">
            <h2>Gamepad Jogging</h2>
            <span id="pendant-gamepad-badge" class="badge neutral">Standby</span>
          </div>
          <p id="pendant-gamepad-status" class="fine">Connect a USB or Bluetooth controller and press any button. Hold <strong>L1 / LB</strong> (deadman) + Left Stick / D-pad for XY, Right Stick for Z, <strong>R1 / RB</strong> to cycle step, <strong>B</strong> for instant HALT.</p>
          <div class="pendant-gamepad-live">
            <span id="pendant-deadman-pill" class="badge neutral">Deadman (L1/LB): Released</span>
            <span id="pendant-gamepad-mode" class="badge neutral">Mode: Standby</span>
            <span id="pendant-gamepad-last" class="mono fine"></span>
          </div>
          <div class="pendant-gamepad-meter" aria-label="Continuous jog speed">
            <progress id="pendant-gamepad-speed-bar" class="pendant-speed-bar" max="100" value="0"></progress>
            <span id="pendant-gamepad-speed" class="mono fine">0 mm/min</span>
          </div>
        </section>
      </div>
    </div>

    ${hasControls ? `<section class="panel pendant-mdi-panel">
      <details id="pendant-mdi-details">
        <summary>Quick MDI &amp; machine info</summary>
        <div class="pendant-mdi-body section-space">
          <form id="mdi-form" class="mdi-form">
            <div class="mdi-input-row">
              <input id="mdi-command" name="command" type="text" aria-label="MDI G-code command" placeholder="${isAlarm ? 'e.g. M999 or $X to clear alarm' : 'e.g. G54, G0 Z10, M3 S10000'}" autocomplete="off" ${mdiEnabled ? '' : 'disabled'}>
              <button type="submit" class="secondary" ${mdiEnabled ? '' : 'disabled'}>Send MDI</button>
            </div>
            <label class="inline-check">
              <input id="mdi-allow-spindle" name="allow_spindle" type="checkbox">
              <span>Allow spindle commands (M3/M4/M5)</span>
            </label>
          </form>
          ${mdiResult}
          <dl class="kv section-space">
            <dt>Model</dt><dd>${esc(ready?.identity?.model || (s?.capability === 'simulator' ? 'Software Simulator' : '—'))}</dd>
            <dt>Firmware</dt><dd>${esc(ready?.identity?.version || '—')}</dd>
            <dt>Target</dt><dd>${esc(s?.target || '—')}</dd>
            <dt>Observed</dt><dd>${esc(date ? date(s?.last_observed_at) : (s?.last_observed_at || '—'))}</dd>
          </dl>
        </div>
      </details>
    </section>` : ''}
  </div>`;
}

// WebGamepad polling loop active while on #pendant (or #setup quick-jog).
export function createGamepadController({ onJog, onContinuousJog, onContinuousStop, onHalt, onCycleStep }) {
  let rafId = null;
  let running = false;
  let lastStepAt = 0;
  let lastContAt = 0;
  let stepZoneEnteredAt = 0;
  let pendingStickStep = null;
  let stepFiredInHold = false;
  let contActive = false;
  let contGroup = null;
  let requireCenterForStep = false;
  let prevR1 = false;
  let prevB = false;
  let lastClamped = [];
  let lastAppliedFeed = 0;

  function setModeUI(modeEl, barEl, speedEl, label, cls, pct, feedMmMin) {
    if (modeEl) {
      modeEl.textContent = label;
      modeEl.className = cls;
    }
    if (barEl) barEl.value = Math.max(0, Math.min(100, Math.round(pct)));
    if (speedEl) speedEl.textContent = `${Math.round(feedMmMin)} mm/min`;
  }

  let lastActionText = '';

  function setLastAction(lastEl, msg) {
    if (!msg) return;
    lastActionText = msg;
    if (lastEl) lastEl.textContent = msg;
  }

  function stopContinuous(reason, lastEl) {
    if (!contActive) return;
    contActive = false;
    contGroup = null;
    lastClamped = [];
    lastAppliedFeed = 0;
    onContinuousStop?.();
    setLastAction(lastEl, reason);
  }

  function tick() {
    if (!running) return;
    const badge = document.getElementById('pendant-gamepad-badge');
    const statusEl = document.getElementById('pendant-gamepad-status');
    const deadmanEl = document.getElementById('pendant-deadman-pill');
    const modeEl = document.getElementById('pendant-gamepad-mode');
    const lastEl = document.getElementById('pendant-gamepad-last');
    const barEl = document.getElementById('pendant-gamepad-speed-bar');
    const speedEl = document.getElementById('pendant-gamepad-speed');
    if (lastEl && lastActionText && lastEl.textContent !== lastActionText) {
      lastEl.textContent = lastActionText;
    }

    const pads = typeof navigator.getGamepads === 'function' ? Array.from(navigator.getGamepads()).filter(Boolean) : [];
    const pad = pads[0] || null;
    if (!pad) {
      stopContinuous('Controller disconnected', lastEl);
      requireCenterForStep = false;
      if (badge) { badge.textContent = 'Standby'; badge.className = 'badge neutral'; }
      if (deadmanEl) { deadmanEl.textContent = 'Deadman (L1/LB): Released'; deadmanEl.className = 'badge neutral'; }
      setModeUI(modeEl, barEl, speedEl, 'Mode: Standby', 'badge neutral', 0, 0);
      rafId = requestAnimationFrame(tick);
      return;
    }

    if (badge) { badge.textContent = 'Connected'; badge.className = 'badge'; }
    if (statusEl) statusEl.textContent = `${pad.id} — Hold L1/LB + stick or D-pad to jog; R1/RB cycles step; B halts.`;

    const btn = idx => !!pad.buttons?.[idx]?.pressed;
    const deadman = btn(4); // L1 / LB
    const r1 = btn(5);      // R1 / RB
    const bBtn = btn(1);    // B / Circle -> instant halt

    if (deadmanEl) {
      deadmanEl.textContent = deadman ? 'Deadman (L1/LB): ENGAGED' : 'Deadman (L1/LB): Released';
      deadmanEl.className = deadman ? 'badge warn' : 'badge neutral';
    }

    if (bBtn && !prevB) {
      if (contActive) {
        contActive = false;
        contGroup = null;
        lastClamped = [];
        lastAppliedFeed = 0;
        requireCenterForStep = true;
      }
      setModeUI(modeEl, barEl, speedEl, 'Mode: Halted', 'badge bad', 0, 0);
      setLastAction(lastEl, 'HALT sent');
      onHalt?.();
    }
    prevB = bBtn;

    if (r1 && !prevR1) {
      const nextStep = onCycleStep?.();
      if (nextStep != null) setLastAction(lastEl, `Step → ${nextStep} mm`);
    }
    prevR1 = r1;

    const now = performance.now();
    if (!deadman) {
      stopContinuous('Continuous stop (deadman released)', lastEl);
      requireCenterForStep = false;
      lastStepAt = 0;
      stepZoneEnteredAt = 0;
      pendingStickStep = null;
      stepFiredInHold = false;
      setModeUI(modeEl, barEl, speedEl, 'Mode: Standby', 'badge neutral', 0, 0);
      rafId = requestAnimationFrame(tick);
      return;
    }

    const lx = pad.axes?.[0] ?? 0;
    const ly = pad.axes?.[1] ?? 0;
    const ry = pad.axes?.[3] ?? 0;
    const xyMag = Math.hypot(lx, ly);
    const zMag = Math.abs(ry);

    if (xyMag < GAMEPAD_TUNING.deadzone && zMag < GAMEPAD_TUNING.deadzone) {
      if (pendingStickStep && !stepFiredInHold && !requireCenterForStep) {
        const tap = pendingStickStep;
        lastStepAt = now;
        setLastAction(lastEl, `Jog ${tap.axis}${tap.dir > 0 ? '+' : '−'}`);
        onJog?.(tap.axis, tap.dir);
      }
      pendingStickStep = null;
      stepZoneEnteredAt = 0;
      stepFiredInHold = false;
      requireCenterForStep = false;
    }

    let btnAxis = null;
    let btnDir = 0;
    if (btn(12)) { btnAxis = 'Y'; btnDir = 1; }
    else if (btn(13)) { btnAxis = 'Y'; btnDir = -1; }
    else if (btn(14)) { btnAxis = 'X'; btnDir = -1; }
    else if (btn(15)) { btnAxis = 'X'; btnDir = 1; }
    else if (btn(3)) { btnAxis = 'Z'; btnDir = 1; }
    else if (btn(0)) { btnAxis = 'Z'; btnDir = -1; }

    if (btnAxis && btnDir) {
      pendingStickStep = null;
      stepZoneEnteredAt = 0;
      stepFiredInHold = false;
      if (contActive) {
        requireCenterForStep = true;
        stopContinuous('', lastEl);
      }
      setModeUI(modeEl, barEl, speedEl, 'Mode: Step', 'badge warn', 0, 0);
      if (now - lastStepAt >= GAMEPAD_TUNING.stepRepeatMs) {
        lastStepAt = now;
        setLastAction(lastEl, `Jog ${btnAxis}${btnDir > 0 ? '+' : '−'}`);
        onJog?.(btnAxis, btnDir);
      }
      rafId = requestAnimationFrame(tick);
      return;
    }

    let nextGroup = null;
    if (contActive && contGroup === 'xy') {
      if (xyMag >= GAMEPAD_TUNING.continuousExit) nextGroup = 'xy';
    } else if (contActive && contGroup === 'z') {
      if (zMag >= GAMEPAD_TUNING.continuousExit) nextGroup = 'z';
    } else if (!requireCenterForStep) {
      if (xyMag >= GAMEPAD_TUNING.continuousEnter && xyMag >= zMag) nextGroup = 'xy';
      else if (zMag >= GAMEPAD_TUNING.continuousEnter && zMag > xyMag) nextGroup = 'z';
    }

    if (nextGroup) {
      pendingStickStep = null;
      stepZoneEnteredAt = 0;
      stepFiredInHold = false;
      let vx = 0, vy = 0, vz = 0, feed = 0, pct = 0;
      if (nextGroup === 'xy') {
        let sx = Math.abs(lx) < GAMEPAD_TUNING.axisSnap ? 0 : lx;
        let sy = Math.abs(ly) < GAMEPAD_TUNING.axisSnap ? 0 : -ly;
        if (sx === 0 && sy === 0) {
          if (Math.abs(lx) >= Math.abs(ly)) sx = lx;
          else sy = -ly;
        }
        const norm = Math.hypot(sx, sy) || 1;
        const u = clamp01((xyMag - GAMEPAD_TUNING.continuousExit) / (0.98 - GAMEPAD_TUNING.continuousExit));
        const curve = u * u;
        feed = GAMEPAD_TUNING.minXYFeed + (GAMEPAD_TUNING.maxXYFeed - GAMEPAD_TUNING.minXYFeed) * curve;
        vx = (sx / norm) * feed;
        vy = (sy / norm) * feed;
        pct = (feed / GAMEPAD_TUNING.maxXYFeed) * 100;
      } else {
        const dir = ry < 0 ? 1 : -1;
        const u = clamp01((zMag - GAMEPAD_TUNING.continuousExit) / (0.98 - GAMEPAD_TUNING.continuousExit));
        const curve = u * u;
        feed = GAMEPAD_TUNING.minZFeed + (GAMEPAD_TUNING.maxZFeed - GAMEPAD_TUNING.minZFeed) * curve;
        vz = dir * feed;
        pct = (feed / GAMEPAD_TUNING.maxZFeed) * 100;
      }

      const starting = !contActive || contGroup !== nextGroup;
      contGroup = nextGroup;
      if (starting || now - lastContAt >= GAMEPAD_TUNING.continuousHeartbeatMs) {
        contActive = true;
        lastContAt = now;
        onContinuousJog?.({ vx, vy, vz, feed, group: nextGroup });
      }
      const shownFeed = lastAppliedFeed > 0 ? lastAppliedFeed : feed;
      setModeUI(
        modeEl, barEl, speedEl,
        `Mode: Continuous ${nextGroup.toUpperCase()}`,
        'badge',
        pct,
        shownFeed,
      );
      setLastAction(lastEl, formatContinuousLabel(vx, vy, vz, shownFeed, lastClamped));
      rafId = requestAnimationFrame(tick);
      return;
    }

    if (contActive) {
      pendingStickStep = null;
      stepZoneEnteredAt = 0;
      stepFiredInHold = false;
      requireCenterForStep = true;
      stopContinuous('Continuous stop', lastEl);
      setModeUI(modeEl, barEl, speedEl, 'Mode: Stopping', 'badge neutral', 0, 0);
      rafId = requestAnimationFrame(tick);
      return;
    }

    if (!requireCenterForStep && (xyMag >= GAMEPAD_TUNING.deadzone || zMag >= GAMEPAD_TUNING.deadzone)) {
      let axis = null;
      let dir = 0;
      if (xyMag >= zMag) {
        if (Math.abs(lx) >= Math.abs(ly)) {
          axis = 'X';
          dir = lx > 0 ? 1 : -1;
        } else {
          axis = 'Y';
          dir = ly < 0 ? 1 : -1;
        }
      } else {
        axis = 'Z';
        dir = ry < 0 ? 1 : -1;
      }
      if (!stepZoneEnteredAt) {
        stepZoneEnteredAt = now;
        pendingStickStep = { axis, dir };
        stepFiredInHold = false;
      } else {
        pendingStickStep = { axis, dir };
      }
      setModeUI(modeEl, barEl, speedEl, 'Mode: Step', 'badge warn', 0, 0);
      const settled = now - stepZoneEnteredAt >= GAMEPAD_TUNING.stepSettleMs;
      if (settled && (!stepFiredInHold || now - lastStepAt >= GAMEPAD_TUNING.stepRepeatMs)) {
        stepFiredInHold = true;
        lastStepAt = now;
        setLastAction(lastEl, `Jog ${axis}${dir > 0 ? '+' : '−'}`);
        onJog?.(axis, dir);
      }
      rafId = requestAnimationFrame(tick);
      return;
    }

    lastStepAt = 0;
    setModeUI(modeEl, barEl, speedEl, 'Mode: Ready', 'badge warn', 0, 0);
    rafId = requestAnimationFrame(tick);
  }

  return {
    start() {
      if (running) return;
      running = true;
      rafId = requestAnimationFrame(tick);
    },
    stop() {
      running = false;
      if (rafId != null) {
        cancelAnimationFrame(rafId);
        rafId = null;
      }
      stopContinuous('', null);
      requireCenterForStep = false;
    },
    reportStatus(status) {
      if (!status) return;
      lastClamped = Array.isArray(status.clamped_axes) ? status.clamped_axes : [];
      if (Number.isFinite(status.feed_mm_min) && status.feed_mm_min > 0) {
        lastAppliedFeed = status.feed_mm_min;
      }
    },
    abortContinuous(reason) {
      contActive = false;
      contGroup = null;
      lastClamped = [];
      lastAppliedFeed = 0;
      requireCenterForStep = true;
      const lastEl = document.getElementById('pendant-gamepad-last');
      setLastAction(lastEl, reason);
    },
  };
}
