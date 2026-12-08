import { toolName } from './machining.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const STEPS = [0.01, 0.1, 1, 5];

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
            <span id="pendant-gamepad-last" class="mono fine"></span>
          </div>
        </section>
      </div>
    </div>
  </div>`;
}

// WebGamepad polling loop active only while on #pendant.
export function createGamepadController({ onJog, onHalt, onCycleStep }) {
  let rafId = null;
  let running = false;
  let lastJogAt = 0;
  let prevR1 = false;
  let prevB = false;

  function tick() {
    if (!running) return;
    const badge = document.getElementById('pendant-gamepad-badge');
    const statusEl = document.getElementById('pendant-gamepad-status');
    const deadmanEl = document.getElementById('pendant-deadman-pill');
    const lastEl = document.getElementById('pendant-gamepad-last');

    const pads = typeof navigator.getGamepads === 'function' ? Array.from(navigator.getGamepads()).filter(Boolean) : [];
    const pad = pads[0] || null;
    if (!pad) {
      if (badge) { badge.textContent = 'Standby'; badge.className = 'badge neutral'; }
      if (deadmanEl) { deadmanEl.textContent = 'Deadman (L1/LB): Released'; deadmanEl.className = 'badge neutral'; }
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
    if (deadman && now - lastJogAt > 380) {
      const lx = pad.axes?.[0] ?? 0;
      const ly = pad.axes?.[1] ?? 0;
      const ry = pad.axes?.[3] ?? 0;
      let axis = null, dir = 0;

      if (btn(12) || ly < -0.55) { axis = 'Y'; dir = 1; }
      else if (btn(13) || ly > 0.55) { axis = 'Y'; dir = -1; }
      else if (btn(14) || lx < -0.55) { axis = 'X'; dir = -1; }
      else if (btn(15) || lx > 0.55) { axis = 'X'; dir = 1; }
      else if (btn(3) || ry < -0.55) { axis = 'Z'; dir = 1; }
      else if (btn(0) || ry > 0.55) { axis = 'Z'; dir = -1; }

      if (axis && dir) {
        lastJogAt = now;
        if (lastEl) lastEl.textContent = `Jog ${axis}${dir > 0 ? '+' : '−'}`;
        onJog?.(axis, dir);
      }
    }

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
    },
  };
}
