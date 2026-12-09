import { toolName } from './machining.js';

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

function pendingApprovalsBanner(approvals) {
  const pending = (approvals || []).filter(p => p.state === 'pending');
  if (!pending.length) return '';
  const first = pending[0];
  const extra = pending.length > 1 ? ` (+${pending.length - 1} more)` : '';
  return `<section class="panel pendant-approval-banner" role="region" aria-label="Pending agent approval">
    <div class="pendant-approval-head">
      <span class="badge warn">Agent approval needed${esc(extra)}</span>
      <span class="mono fine">${esc(first.actor || 'agent')} · ${esc(first.action_class || '')}</span>
    </div>
    <h3>${esc(first.title || 'Proposed machine action')}</h3>
    ${first.summary ? `<p>${esc(first.summary)}</p>` : ''}
    <div class="pendant-approval-actions">
      <button type="button" data-action="approve-proposal" data-id="${esc(first.id)}">Approve &amp; execute</button>
      <button type="button" class="danger" data-action="reject-proposal" data-id="${esc(first.id)}">Reject</button>
      <a class="button secondary" href="#agent">View all (${pending.length})</a>
    </div>
  </section>`;
}

export function pendantView(state, { fmt }) {
  const s = state.status;
  const r = s?.report;
  const ready = state.readiness;
  const connected = !!s?.connected && !s?.stale;
  const isIdle = connected && r?.state === 'Idle' && (r?.spindle?.[0] ?? 0) === 0 && !state.manual;
  const isAlarm = connected && r?.state === 'Alarm' && !state.manual;
  const jogEnabled = isIdle && (s?.capability === 'simulator' || ready?.homed !== false);
  const extOn = state.vacuum?.ext_on ?? ready?.diagnostic?.ext_on ?? null;
  const activeJob = (state.jobs || []).find(j => ['running', 'paused', 'tool_change_wait'].includes(j.state));
  const feedNow = Number.isFinite(r?.feed?.[2]) ? Math.round(r.feed[2]) : null;
  const spindleNow = Number.isFinite(r?.spindle?.[2]) ? Math.round(r.spindle[2]) : null;
  const overrideAvail = connected && ['Idle', 'Run', 'Pause', 'Hold'].includes(r?.state);

  const droCards = ['X', 'Y', 'Z'].map((axis, idx) => `
    <div class="pendant-axis-card">
      <div class="pendant-axis-head">
        <span class="pendant-axis-badge">${axis}</span>
        <span class="pendant-axis-sub">WORK · mm</span>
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

  const holdButton = activeJob?.state === 'paused'
    ? `<button type="button" class="pendant-hold-btn" data-action="resume-job" data-id="${esc(activeJob.id)}">RESUME JOB</button>`
    : activeJob?.state === 'running'
      ? `<button type="button" class="pendant-hold-btn is-hold" data-action="pause-job" data-id="${esc(activeJob.id)}">HOLD / PAUSE</button>`
      : `<button type="button" class="pendant-hold-btn is-hold" data-action="pendant-hold" ${connected ? '' : 'disabled'}>HOLD (FEED 10%)</button>`;

  return `<div class="pendant-cockpit" id="pendant-cockpit">
    ${pendingApprovalsBanner(state.approvals)}

    <section class="pendant-emergency-strip" aria-label="Emergency controls">
      <button type="button" class="danger pendant-halt-btn" data-action="halt-machining" ${connected ? '' : 'disabled'}>
        <span>⯃</span> HALT
      </button>
      ${holdButton}
      <button type="button" class="secondary pendant-util-btn" data-action="manual-home" ${isIdle ? '' : 'disabled'}>Home XYZ</button>
      ${isAlarm ? '<button type="button" class="secondary pendant-util-btn" data-action="manual-clear-alarm">Clear Alarm</button>' : ''}
    </section>

    <section class="panel pendant-dro-panel" aria-label="Digital readout">
      <div class="pendant-dro-grid">${droCards}</div>
      <div class="pendant-telemetry-strip">
        <div><small>TOOL</small><strong id="active-tool" class="mono">${esc(toolName(r?.tool?.[0]))}</strong></div>
        <div><small>SPINDLE</small><strong class="mono"><span id="rpm">${fmt(r?.spindle?.[0], 0)}</span> RPM</strong></div>
        <div><small>FEED OVR</small><strong id="override-feed-live" class="mono">${feedNow != null ? feedNow + '%' : '—'}</strong></div>
        <div><small>SPINDLE OVR</small><strong id="override-spindle-live" class="mono">${spindleNow != null ? spindleNow + '%' : '—'}</strong></div>
      </div>
    </section>

    <div class="pendant-controls-grid">
      <section class="panel pendant-jog-panel" aria-label="Touch jog controls">
        <div class="panel-head">
          <h2>Jog Pad</h2>
          <span class="badge neutral">Step: <strong id="pendant-step-readout">${esc(state.jogStep)} mm</strong></span>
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
      </section>

      <div class="pendant-side-stack">
        <section class="panel pendant-ext-panel" aria-label="EXT Vacuum toggle">
          <div class="panel-head">
            <h2>EXT Vacuum (SSR)</h2>
            <span class="badge ${extOn === true ? '' : 'neutral'}">${extOn === true ? 'ON' : extOn === false ? 'OFF' : 'UNKNOWN'}</span>
          </div>
          <button type="button" class="pendant-vac-btn ${extOn === true ? 'is-on' : 'secondary'}" data-action="toggle-vacuum-ext" data-enabled="${extOn === true ? 'false' : 'true'}" ${connected ? '' : 'disabled'}>
            ${extOn === true ? '● VACUUM RUNNING — TAP TO STOP' : '○ TAP TO START EXT VACUUM'}
          </button>
        </section>

        <section class="panel pendant-ovr-panel" aria-label="Quick overrides">
          <h2>Quick Overrides</h2>
          <div class="pendant-ovr-group">
            <span class="pendant-ovr-label">Feed</span>
            <div class="pendant-ovr-btns">
              ${[50, 75, 100, 125].map(pct => `<button type="button" class="${feedNow === pct ? '' : 'secondary'}" data-action="set-feed-override" data-percent="${pct}" ${overrideAvail ? '' : 'disabled'}>${pct}%</button>`).join('')}
            </div>
          </div>
          <div class="pendant-ovr-group">
            <span class="pendant-ovr-label">Spindle</span>
            <div class="pendant-ovr-btns">
              ${[75, 100, 125].map(pct => `<button type="button" class="${spindleNow === pct ? '' : 'secondary'}" data-action="set-spindle-override" data-percent="${pct}" ${overrideAvail ? '' : 'disabled'}>${pct}%</button>`).join('')}
            </div>
          </div>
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
  </div>`;
}

// WebGamepad polling loop active only while on #pendant.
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

  function stopContinuous(reason, lastEl) {
    if (!contActive) return;
    contActive = false;
    contGroup = null;
    lastClamped = [];
    lastAppliedFeed = 0;
    onContinuousStop?.();
    if (lastEl && reason) lastEl.textContent = reason;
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
      if (lastEl) lastEl.textContent = 'HALT sent';
      onHalt?.();
    }
    prevB = bBtn;

    if (r1 && !prevR1) {
      const nextStep = onCycleStep?.();
      if (lastEl && nextStep != null) lastEl.textContent = `Step → ${nextStep} mm`;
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
      // Quick light flick-tap inside the step zone that returned to center before
      // stepSettleMs fires one crisp step on release.
      if (pendingStickStep && !stepFiredInHold && !requireCenterForStep) {
        const tap = pendingStickStep;
        lastStepAt = now;
        if (lastEl) lastEl.textContent = `Jog ${tap.axis}${tap.dir > 0 ? '+' : '−'}`;
        onJog?.(tap.axis, tap.dir);
      }
      pendingStickStep = null;
      stepZoneEnteredAt = 0;
      stepFiredInHold = false;
      requireCenterForStep = false;
    }

    // D-pad and Y/A face buttons always perform crisp discrete step jogs.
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
        if (lastEl) lastEl.textContent = `Jog ${btnAxis}${btnDir > 0 ? '+' : '−'}`;
        onJog?.(btnAxis, btnDir);
      }
      rafId = requestAnimationFrame(tick);
      return;
    }

    // Decide whether the active analog stick is in the continuous zone (with hysteresis).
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
      // Cancel any pending step-zone tap as soon as the stick sweeps into continuous.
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
      if (lastEl) lastEl.textContent = formatContinuousLabel(vx, vy, vz, shownFeed, lastClamped);
      rafId = requestAnimationFrame(tick);
      return;
    }

    // Exiting continuous zone when easing stick back toward center: stop cleanly
    // and suppress steps until the stick returns inside the deadzone.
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

    // Precision step zone: stick deflected between deadzone and continuous threshold.
    // Wait stepSettleMs before firing so a fast sweep from 0 -> full stick enters
    // continuous mode cleanly without firing a blocking step move first.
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
        if (lastEl) lastEl.textContent = `Jog ${axis}${dir > 0 ? '+' : '−'}`;
        onJog?.(axis, dir);
      }
      rafId = requestAnimationFrame(tick);
      return;
    }

    // Deadman engaged, sticks centered.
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
      if (lastEl && reason) lastEl.textContent = reason;
    },
  };
}
