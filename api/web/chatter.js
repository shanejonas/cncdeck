import { sentenceCase } from './machining.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const DEFAULT_MAX_HZ = 4000;
const DEFAULT_CHATTER_THRESHOLD = 62;
const DEFAULT_IDLE_STATUS = 'Click Start Capture to monitor live daemon acoustic FFT (0–4000 Hz).';
const AUTO_START_STORAGE_KEY = 'cncdeck.chatter.autoStart';

function readAutoStartPref() {
  try {
    return window.localStorage?.getItem(AUTO_START_STORAGE_KEY) === '1';
  } catch {
    return false;
  }
}

function writeAutoStartPref(enabled) {
  try {
    window.localStorage?.setItem(AUTO_START_STORAGE_KEY, enabled ? '1' : '0');
  } catch {
    // Ignore storage quota or private-mode restrictions.
  }
}

function buildDeviceOptions(s) {
  const devices = Array.isArray(s?.devices) ? s.devices : [];
  const configured = s?.configuredInput || '';
  const active = s?.activeInput || '';
  const options = [];
  const seen = new Set();

  const addOption = (value, label) => {
    if (seen.has(value)) return;
    seen.add(value);
    options.push({ value, label });
  };

  if (configured && !devices.some(d => d && d.id === configured)) {
    addOption(configured, `Configured: ${configured}`);
  }
  if (!configured || devices.length > 0) {
    addOption('', 'Default input');
  }
  for (const d of devices) {
    if (!d || typeof d.id !== 'string') continue;
    const name = d.name || d.id;
    const suffix = d.backend ? ` (${d.backend})` : '';
    addOption(d.id, `${name}${suffix}`);
  }
  if (active && !seen.has(active)) {
    addOption(active, active);
  }
  if (!options.length) {
    addOption('', 'Default input');
  }

  const wanted = s?.userPickedInput
    ? (s.selectedInput ?? '')
    : (active || configured || s?.selectedInput || '');
  if (wanted && !seen.has(wanted)) {
    addOption(wanted, wanted);
  }
  const selected = seen.has(wanted) ? wanted : options[0].value;
  return { options, selected };
}

function deviceOptionsMarkup(monitorState) {
  const { options, selected } = buildDeviceOptions(monitorState);
  return options
    .map(o => `<option value="${esc(o.value)}"${o.value === selected ? ' selected' : ''}>${esc(o.label)}</option>`)
    .join('');
}

export function chatterPanelMarkup(state, monitorState) {
  const cap = state.status?.capability;
  if (cap !== 'machining' && cap !== 'simulator') return '';
  const liveRPM = state.status?.report?.spindle?.[0];
  const activeRPM = Number.isFinite(liveRPM) && liveRPM > 500
    ? Math.round(liveRPM)
    : (monitorState?.rpm || 12000);
  const flutes = monitorState?.flutes || 2;
  const ftHz = monitorState?.running && Number.isFinite(monitorState?.toothFreqHz) && monitorState.toothFreqHz > 0
    ? monitorState.toothFreqHz
    : (activeRPM / 60) * flutes;
  const running = !!monitorState?.running;
  const indexVal = monitorState?.chatterIndex ?? 0;
  const peakHz = monitorState?.peakChatterHz ?? 0;
  const threshold = monitorState?.chatterThreshold || DEFAULT_CHATTER_THRESHOLD;
  const isOverload = !!monitorState?.acousticOverload;
  const isClipping = !!monitorState?.micClipping;
  const isChatter = !!monitorState?.chatterActive || indexVal >= threshold;
  const badgeClass = !running ? 'neutral' : (isOverload || isChatter) ? 'bad' : (isClipping || indexVal >= 35) ? 'warn' : '';
  const badgeText = !running
    ? 'Standby'
    : isOverload
      ? 'Acoustic overload'
      : isChatter
        ? (peakHz > 0 ? `Chatter ${Math.round(indexVal)} (${Math.round(peakHz)} Hz)` : `Chatter ${Math.round(indexVal)}`)
        : isClipping
          ? `Mic clipping · ${Math.round(indexVal)}`
          : indexVal >= 35
            ? `Elevated ${Math.round(indexVal)}`
            : `Stable ${Math.round(indexVal)}`;

  return `<details id="machine-chatter-panel" class="panel machine-chatter">
    <summary class="machine-probing-summary">
      <span>Acoustic Chatter FFT Monitor</span>
      <span id="chatter-index-badge" class="badge ${badgeClass} chatter-summary-badge">${esc(badgeText)}</span>
    </summary>
    <div class="chatter-body">
      <div class="chatter-toolbar">
        <div class="actions">
          <button type="button" id="chatter-btn-mic" class="${running ? '' : 'secondary'}">${running ? 'Stop Capture' : 'Start Capture'}</button>
          <select id="chatter-device" class="chatter-device-select" aria-label="Audio input device">${deviceOptionsMarkup(monitorState)}</select>
        </div>
        <div class="chatter-params">
          <label class="chatter-param-field">
            <span>RPM</span>
            <input id="chatter-rpm" type="number" min="1000" max="24000" step="500" value="${esc(activeRPM)}">
          </label>
          <label class="chatter-param-field">
            <span>Flutes</span>
            <input id="chatter-flutes" type="number" min="1" max="8" step="1" value="${esc(flutes)}">
          </label>
          <span class="badge neutral mono" id="chatter-ft-readout">f_t = ${ftHz.toFixed(0)} Hz</span>
        </div>
      </div>

      <div class="chatter-canvas-wrap">
        <canvas id="chatter-canvas" class="chatter-canvas" width="900" height="240" aria-label="Real-time acoustic FFT spectrum and waterfall"></canvas>
      </div>

      <div class="chatter-footer">
        <div class="chatter-footer-checks">
          <label class="inline-check">
            <input id="chatter-auto-nudge" type="checkbox" ${monitorState?.autoNudge ? 'checked' : ''}>
            <span>Auto-nudge Feed (−10% via M220 when chatter persists)</span>
          </label>
          <label class="inline-check">
            <input id="chatter-auto-start" type="checkbox" ${monitorState?.autoStart ? 'checked' : ''}>
            <span>Auto-start FFT monitor when job runs</span>
          </label>
        </div>
        <span id="chatter-status-text" class="fine mono">${esc(monitorState?.statusText || DEFAULT_IDLE_STATUS)}</span>
      </div>
    </div>
  </details>`;
}

function waterfallColor(norm) {
  const v = Math.max(0, Math.min(1, norm));
  if (v < 0.25) {
    const t = v / 0.25;
    return [Math.round(12 + 16 * t), Math.round(14 + 26 * t), Math.round(20 + 58 * t)];
  }
  if (v < 0.55) {
    const t = (v - 0.25) / 0.30;
    return [Math.round(28 + 185 * t), Math.round(40 + 100 * t), Math.round(78 - 38 * t)];
  }
  if (v < 0.82) {
    const t = (v - 0.55) / 0.27;
    return [Math.round(213 + 42 * t), Math.round(140 + 48 * t), Math.round(40 - 15 * t)];
  }
  const t = (v - 0.82) / 0.18;
  return [255, Math.round(188 - 110 * t), Math.round(25 + 65 * t)];
}

function sampleBin(bins, frac) {
  const n = bins.length;
  if (n === 0) return 0;
  if (n === 1) return Number(bins[0]) || 0;
  const pos = Math.max(0, Math.min(n - 1, frac * (n - 1)));
  const i0 = Math.floor(pos);
  const i1 = Math.min(n - 1, i0 + 1);
  const t = pos - i0;
  return (Number(bins[i0]) || 0) * (1 - t) + (Number(bins[i1]) || 0) * t;
}

export function createChatterMonitor({ api, headers, getStatus, onFeedNudge, onUnauthorized }) {
  const state = {
    running: false,
    configuredInput: '',
    activeInput: '',
    selectedInput: '',
    userPickedInput: false,
    backend: '',
    sampleRateHz: 48000,
    maxHz: DEFAULT_MAX_HZ,
    rpm: 12000,
    flutes: 2,
    toothFreqHz: 400,
    autoNudge: false,
    autoStart: readAutoStartPref(),
    chatterThreshold: DEFAULT_CHATTER_THRESHOLD,
    chatterIndex: 0,
    peakChatterHz: 0,
    chatterActive: false,
    micClipping: false,
    acousticOverload: false,
    nudgeCount: 0,
    lastNudgeAt: '',
    lastError: '',
    statusText: DEFAULT_IDLE_STATUS,
    devices: [],
    loaded: false,
  };

  let attached = false;
  let streamAbort = null;
  let statusPromise = null;
  let pendingAction = false;
  let configTimer = null;
  let lastConfigKey = '';
  let lastDevicesKey = '';
  let lastFrame = null;
  let waterfallCanvas = null;
  let waterfallCtx = null;
  let autoStartTriggeredForJobId = '';
  let currentRunningJobId = '';

  function effectiveRPM() {
    const live = getStatus?.()?.report?.spindle?.[0];
    if (Number.isFinite(live) && live > 500) return Math.round(live);
    return state.rpm;
  }

  function toothFreqHz() {
    if (state.running && Number.isFinite(state.toothFreqHz) && state.toothFreqHz > 0) {
      return state.toothFreqHz;
    }
    return (effectiveRPM() / 60) * Math.max(1, state.flutes);
  }

  function displayMaxHz() {
    return Number.isFinite(state.maxHz) && state.maxHz > 0 ? state.maxHz : DEFAULT_MAX_HZ;
  }

  function abortStream() {
    if (streamAbort) {
      streamAbort.abort();
      streamAbort = null;
    }
  }

  function disconnect() {
    attached = false;
    if (configTimer) {
      clearTimeout(configTimer);
      configTimer = null;
    }
    abortStream();
    state.loaded = false;
  }

  function updateIndexBadge() {
    const badgeEl = document.getElementById('chatter-index-badge');
    if (!badgeEl) return;
    if (!state.running) {
      badgeEl.className = 'badge neutral chatter-summary-badge';
      badgeEl.textContent = 'Standby';
      return;
    }
    const isChatter = state.chatterActive || state.chatterIndex >= state.chatterThreshold;
    if (state.acousticOverload) {
      badgeEl.className = 'badge bad chatter-summary-badge';
      badgeEl.textContent = 'Acoustic overload';
    } else if (isChatter) {
      badgeEl.className = 'badge bad chatter-summary-badge';
      badgeEl.textContent = state.peakChatterHz > 0
        ? `Chatter ${Math.round(state.chatterIndex)} (${Math.round(state.peakChatterHz)} Hz)`
        : `Chatter ${Math.round(state.chatterIndex)}`;
    } else if (state.micClipping) {
      badgeEl.className = 'badge warn chatter-summary-badge';
      badgeEl.textContent = `Mic clipping · ${Math.round(state.chatterIndex)}`;
    } else if (state.chatterIndex >= 35) {
      badgeEl.className = 'badge warn chatter-summary-badge';
      badgeEl.textContent = `Elevated ${Math.round(state.chatterIndex)}`;
    } else {
      badgeEl.className = 'badge chatter-summary-badge';
      badgeEl.textContent = `Stable ${Math.round(state.chatterIndex)}`;
    }
  }

  function syncDeviceSelect() {
    const selectEl = document.getElementById('chatter-device');
    if (!selectEl) return;
    const { options, selected } = buildDeviceOptions(state);
    const key = JSON.stringify([options, selected]);
    if (key !== lastDevicesKey || selectEl.options.length !== options.length) {
      lastDevicesKey = key;
      selectEl.innerHTML = options
        .map(o => `<option value="${esc(o.value)}"${o.value === selected ? ' selected' : ''}>${esc(o.label)}</option>`)
        .join('');
    }
    if (selectEl.value !== selected) {
      selectEl.value = selected;
    }
  }

  function syncControls() {
    const micBtn = document.getElementById('chatter-btn-mic');
    if (micBtn) {
      micBtn.textContent = state.running ? 'Stop Capture' : 'Start Capture';
      micBtn.className = state.running ? '' : 'secondary';
      micBtn.disabled = pendingAction;
    }
    syncDeviceSelect();
    const rpmEl = document.getElementById('chatter-rpm');
    if (rpmEl && document.activeElement !== rpmEl) {
      const targetVal = String(state.rpm);
      if (rpmEl.value !== targetVal) rpmEl.value = targetVal;
    }
    const flutesEl = document.getElementById('chatter-flutes');
    if (flutesEl && document.activeElement !== flutesEl) {
      const targetVal = String(state.flutes);
      if (flutesEl.value !== targetVal) flutesEl.value = targetVal;
    }
    const nudgeEl = document.getElementById('chatter-auto-nudge');
    if (nudgeEl && nudgeEl.checked !== state.autoNudge) {
      nudgeEl.checked = state.autoNudge;
    }
    const autoStartEl = document.getElementById('chatter-auto-start');
    if (autoStartEl && autoStartEl.checked !== state.autoStart) {
      autoStartEl.checked = state.autoStart;
    }
    const ftEl = document.getElementById('chatter-ft-readout');
    if (ftEl) ftEl.textContent = `f_t = ${toothFreqHz().toFixed(0)} Hz`;
    const statusEl = document.getElementById('chatter-status-text');
    if (statusEl) statusEl.textContent = state.statusText;
    updateIndexBadge();
  }

  function drawGridAndHarmonics(ctx, W, specH, H, maxHz) {
    ctx.strokeStyle = 'rgba(255,255,255,0.07)';
    ctx.lineWidth = 1;
    ctx.fillStyle = '#8d8983';
    ctx.font = '10px monospace';
    ctx.textAlign = 'left';
    let lastGridRight = -Infinity;
    for (let hz = 500; hz <= maxHz; hz += 500) {
      const x = (hz / maxHz) * W;
      ctx.beginPath();
      ctx.moveTo(x, 0);
      ctx.lineTo(x, H);
      ctx.stroke();
      const label = `${hz}Hz`;
      const textW = ctx.measureText(label).width;
      const lx = Math.min(x + 3, W - textW - 4);
      if (lx > lastGridRight + 6) {
        ctx.fillText(label, lx, 11);
        lastGridRight = lx + textW;
      }
    }

    const ft = toothFreqHz();
    const harmonics = [];
    for (let k = 1; k <= 3; k++) {
      const f = ft * k;
      if (f > maxHz) break;
      harmonics.push({ k, f, x: (f / maxHz) * W });
    }

    // Pass 1: draw all vertical dashed harmonic lines first so they never paint over label pills.
    ctx.save();
    ctx.setLineDash([5, 4]);
    ctx.strokeStyle = '#34d399';
    ctx.lineWidth = 1.3;
    for (const h of harmonics) {
      ctx.beginPath();
      ctx.moveTo(h.x, 0);
      ctx.lineTo(h.x, specH);
      ctx.stroke();
    }
    ctx.restore();

    // Pass 2: draw dark-backed harmonic label pills on staggered vertical lanes strictly on top.
    ctx.save();
    ctx.font = '10px monospace';
    ctx.textAlign = 'left';
    const laneY = [27, 42, 57];
    const laneRight = [-Infinity, -Infinity, -Infinity];
    for (const h of harmonics) {
      const label = `${h.k}×f_t (${Math.round(h.f)})`;
      const textW = ctx.measureText(label).width;
      const padX = 4;
      const boxW = textW + padX * 2;
      const lx = Math.max(4, Math.min(h.x + 4, W - boxW - 4));
      let laneIdx = laneRight.findIndex(right => lx > right + 6);
      if (laneIdx === -1) {
        laneIdx = laneRight.indexOf(Math.min(...laneRight));
      }
      const baselineY = laneY[laneIdx];
      ctx.fillStyle = 'rgba(12, 13, 16, 0.94)';
      ctx.fillRect(lx - 1, baselineY - 10, boxW + 2, 13);
      ctx.fillStyle = '#5eead4';
      ctx.fillText(label, lx + padX, baselineY);
      laneRight[laneIdx] = lx + boxW;
    }
    ctx.restore();

    ctx.strokeStyle = 'rgba(255,138,54,0.35)';
    ctx.beginPath();
    ctx.moveTo(0, specH);
    ctx.lineTo(W, specH);
    ctx.stroke();
  }

  function drawIdleCanvas() {
    const canvas = document.getElementById('chatter-canvas');
    if (!canvas) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;
    const W = canvas.width, H = canvas.height;
    const maxHz = displayMaxHz();
    ctx.fillStyle = '#0c0d10';
    ctx.fillRect(0, 0, W, H);
    drawGridAndHarmonics(ctx, W, Math.floor(H * 0.58), H, maxHz);
    ctx.fillStyle = '#8b8780';
    ctx.font = '13px monospace';
    ctx.textAlign = 'center';
    ctx.fillText(`Click "Start Capture" to stream live daemon acoustic FFT (0–${Math.round(maxHz)} Hz)`, W / 2, H * 0.38);
  }

  function drawFrame(frame, advanceWaterfall = true) {
    const canvas = document.getElementById('chatter-canvas');
    if (!canvas) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;
    const bins = Array.isArray(frame?.bins) ? frame.bins : [];
    if (!bins.length) return;

    const W = canvas.width, H = canvas.height;
    const specH = Math.floor(H * 0.58);
    const wfH = H - specH;
    const maxHz = Number.isFinite(frame?.max_hz) && frame.max_hz > 0 ? frame.max_hz : displayMaxHz();
    const isChatter = state.chatterActive || state.chatterIndex >= state.chatterThreshold;
    const peakHz = state.peakChatterHz;

    if (!waterfallCanvas || waterfallCanvas.width !== W || waterfallCanvas.height !== wfH) {
      waterfallCanvas = document.createElement('canvas');
      waterfallCanvas.width = W;
      waterfallCanvas.height = wfH;
      waterfallCtx = waterfallCanvas.getContext('2d');
      waterfallCtx.fillStyle = '#090a0d';
      waterfallCtx.fillRect(0, 0, W, wfH);
    }

    if (advanceWaterfall) {
      waterfallCtx.drawImage(waterfallCanvas, 0, 0, W, wfH - 1, 0, 1, W, wfH - 1);
      const rowImg = waterfallCtx.createImageData(W, 1);
      for (let x = 0; x < W; x++) {
        const val = sampleBin(bins, x / Math.max(1, W - 1));
        const [r, g, bl] = waterfallColor(val / 255);
        const off = x * 4;
        rowImg.data[off] = r;
        rowImg.data[off + 1] = g;
        rowImg.data[off + 2] = bl;
        rowImg.data[off + 3] = 255;
      }
      waterfallCtx.putImageData(rowImg, 0, 0);
    }

    ctx.fillStyle = '#0c0d10';
    ctx.fillRect(0, 0, W, specH);
    const grad = ctx.createLinearGradient(0, 0, 0, specH);
    grad.addColorStop(0, isChatter ? 'rgba(239,68,68,0.62)' : 'rgba(255,138,54,0.58)');
    grad.addColorStop(1, 'rgba(255,138,54,0.03)');

    ctx.beginPath();
    ctx.moveTo(0, specH);
    for (let x = 0; x < W; x += 2) {
      const norm = sampleBin(bins, x / Math.max(1, W - 1)) / 255;
      const y = specH - norm * (specH - 22);
      ctx.lineTo(x, y);
    }
    ctx.lineTo(W, specH);
    ctx.closePath();
    ctx.fillStyle = grad;
    ctx.fill();

    ctx.beginPath();
    for (let x = 0; x < W; x += 2) {
      const norm = sampleBin(bins, x / Math.max(1, W - 1)) / 255;
      const y = specH - norm * (specH - 22);
      if (x === 0) ctx.moveTo(x, y);
      else ctx.lineTo(x, y);
    }
    ctx.strokeStyle = isChatter ? '#ff6b66' : '#ff8a36';
    ctx.lineWidth = 1.8;
    ctx.stroke();

    if (isChatter && peakHz > 0 && peakHz <= maxHz) {
      const cx = (peakHz / maxHz) * W;
      ctx.strokeStyle = '#ff6b66';
      ctx.lineWidth = 1.5;
      ctx.beginPath();
      ctx.moveTo(cx, 16);
      ctx.lineTo(cx, specH);
      ctx.stroke();
      ctx.font = 'bold 10px monospace';
      ctx.textAlign = 'left';
      const chLabel = `CHATTER ${Math.round(peakHz)}Hz`;
      const chW = ctx.measureText(chLabel).width + 8;
      const chX = Math.max(4, Math.min(cx + 4, W - chW - 4));
      ctx.fillStyle = 'rgba(28, 12, 14, 0.9)';
      ctx.fillRect(chX - 1, 58, chW + 2, 13);
      ctx.fillStyle = '#ff9a96';
      ctx.fillText(chLabel, chX + 4, 68);
    }

    ctx.drawImage(waterfallCanvas, 0, specH);
    drawGridAndHarmonics(ctx, W, specH, H, maxHz);
  }

  function applyStatus(s) {
    if (!s || typeof s !== 'object') return;
    const prevNudgeCount = state.nudgeCount;
    const wasRunning = state.running;
    state.loaded = true;
    state.running = !!s.running;
    if (typeof s.configured_input === 'string') state.configuredInput = s.configured_input;
    if (typeof s.active_input === 'string') state.activeInput = s.active_input;
    if (typeof s.backend === 'string') state.backend = s.backend;
    if (Number.isFinite(s.sample_rate_hz) && s.sample_rate_hz > 0) state.sampleRateHz = s.sample_rate_hz;
    if (Number.isFinite(s.max_hz) && s.max_hz > 0) state.maxHz = s.max_hz;
    if (Number.isFinite(s.rpm) && s.rpm > 0) state.rpm = Math.round(s.rpm);
    if (Number.isFinite(s.flutes) && s.flutes >= 1) state.flutes = Math.round(s.flutes);
    if (Number.isFinite(s.tooth_freq_hz) && s.tooth_freq_hz > 0) state.toothFreqHz = s.tooth_freq_hz;
    if (typeof s.auto_nudge === 'boolean') state.autoNudge = s.auto_nudge;
    if (Number.isFinite(s.chatter_threshold) && s.chatter_threshold > 0) state.chatterThreshold = s.chatter_threshold;
    if (Number.isFinite(s.chatter_index)) state.chatterIndex = s.chatter_index;
    if (Number.isFinite(s.peak_chatter_hz)) state.peakChatterHz = s.peak_chatter_hz;
    if (typeof s.chatter_active === 'boolean') state.chatterActive = s.chatter_active;
    if (typeof s.mic_clipping === 'boolean') state.micClipping = s.mic_clipping;
    if (typeof s.acoustic_overload === 'boolean') state.acousticOverload = s.acoustic_overload;
    if (Number.isFinite(s.nudge_count)) state.nudgeCount = s.nudge_count;
    if (typeof s.last_nudge_at === 'string') state.lastNudgeAt = s.last_nudge_at;
    if (typeof s.last_error === 'string') state.lastError = s.last_error;
    if (Array.isArray(s.devices)) state.devices = s.devices;
    if (!state.userPickedInput) {
      state.selectedInput = state.activeInput || state.configuredInput || '';
    }
    if (typeof s.status_text === 'string' && s.status_text) {
      state.statusText = s.status_text;
    } else if (state.lastError) {
      state.statusText = state.lastError;
    } else if (state.running) {
      state.statusText = `Daemon capture active (${state.activeInput || state.configuredInput || 'default'}) · live FFT 0–${Math.round(displayMaxHz())} Hz.`;
    } else {
      state.statusText = DEFAULT_IDLE_STATUS;
    }
    lastConfigKey = JSON.stringify({ rpm: state.rpm, flutes: state.flutes, auto_nudge: state.autoNudge });

    if (state.nudgeCount > prevNudgeCount) {
      onFeedNudge?.();
    }

    syncControls();
    if (state.running) {
      if (attached) connectStream();
    } else {
      abortStream();
      lastFrame = null;
      waterfallCanvas = null;
      waterfallCtx = null;
      drawIdleCanvas();
    }
  }

  function handleFrame(frame) {
    if (!frame || typeof frame !== 'object') return;
    const prevNudgeCount = state.nudgeCount;
    state.running = true;
    if (Number.isFinite(frame.max_hz) && frame.max_hz > 0) state.maxHz = frame.max_hz;
    if (Number.isFinite(frame.rpm) && frame.rpm > 0) state.rpm = Math.round(frame.rpm);
    if (Number.isFinite(frame.flutes) && frame.flutes >= 1) state.flutes = Math.round(frame.flutes);
    if (Number.isFinite(frame.tooth_freq_hz) && frame.tooth_freq_hz > 0) state.toothFreqHz = frame.tooth_freq_hz;
    if (Number.isFinite(frame.chatter_index)) state.chatterIndex = frame.chatter_index;
    if (Number.isFinite(frame.peak_chatter_hz)) state.peakChatterHz = frame.peak_chatter_hz;
    if (typeof frame.chatter_active === 'boolean') state.chatterActive = frame.chatter_active;
    if (typeof frame.mic_clipping === 'boolean') state.micClipping = frame.mic_clipping;
    if (typeof frame.acoustic_overload === 'boolean') state.acousticOverload = frame.acoustic_overload;
    if (Number.isFinite(frame.nudge_count)) state.nudgeCount = frame.nudge_count;
    if (typeof frame.status_text === 'string' && frame.status_text) state.statusText = frame.status_text;

    if (state.nudgeCount > prevNudgeCount) {
      onFeedNudge?.();
    }

    lastFrame = frame;
    updateIndexBadge();
    const ftEl = document.getElementById('chatter-ft-readout');
    if (ftEl) ftEl.textContent = `f_t = ${toothFreqHz().toFixed(0)} Hz`;
    const statusEl = document.getElementById('chatter-status-text');
    if (statusEl && state.statusText) statusEl.textContent = state.statusText;
    const micBtn = document.getElementById('chatter-btn-mic');
    if (micBtn && !pendingAction && micBtn.textContent !== 'Stop Capture') {
      micBtn.textContent = 'Stop Capture';
      micBtn.className = '';
    }
    drawFrame(frame, true);
  }

  function parseAndDispatchSSE(block) {
    let eventName = '';
    const dataLines = [];
    for (const line of block.split('\n')) {
      if (!line || line.startsWith(':')) continue;
      if (line.startsWith('event:')) {
        eventName = line.slice(6).trim();
      } else if (line.startsWith('data:')) {
        dataLines.push(line.startsWith('data: ') ? line.slice(6) : line.slice(5));
      }
    }
    if (!dataLines.length) return;
    let payload;
    try {
      payload = JSON.parse(dataLines.join('\n'));
    } catch {
      return;
    }
    if (eventName === 'audio_fft' || (!eventName && Array.isArray(payload?.bins))) {
      handleFrame(payload);
    } else if (eventName === 'audio_status' || !eventName) {
      applyStatus(payload);
    }
  }

  function connectStream() {
    if (!attached || !state.running || streamAbort) return;
    const ctrl = new AbortController();
    streamAbort = ctrl;
    followAudioStream(ctrl);
  }

  async function followAudioStream(ctrl) {
    const { signal } = ctrl;
    try {
      while (!signal.aborted && attached && state.running) {
        try {
          const reqHeaders = headers ? headers() : {};
          const res = await fetch('/machining/audio/stream', {
            headers: { ...reqHeaders },
            credentials: 'omit',
            redirect: 'error',
            signal,
          });
          if (res.status === 401) {
            onUnauthorized?.();
            return;
          }
          if (!res.ok || !res.body) {
            throw new Error(`Audio stream unavailable (${res.status})`);
          }
          const reader = res.body.getReader();
          const decoder = new TextDecoder();
          let buffer = '';
          while (!signal.aborted && attached) {
            const { done, value } = await reader.read();
            if (done) break;
            buffer += decoder.decode(value, { stream: true }).replaceAll('\r\n', '\n');
            let boundary;
            while ((boundary = buffer.indexOf('\n\n')) >= 0) {
              const block = buffer.slice(0, boundary);
              buffer = buffer.slice(boundary + 2);
              parseAndDispatchSSE(block);
            }
          }
        } catch {
          if (signal.aborted || !attached || !state.running) return;
        }
        if (signal.aborted || !attached || !state.running) return;
        await new Promise(resolve => setTimeout(resolve, 1500));
        if (signal.aborted || !attached) return;
        await refreshStatus();
        if (!state.running) return;
      }
    } finally {
      if (streamAbort === ctrl) streamAbort = null;
    }
  }

  async function refreshStatus() {
    if (statusPromise) return statusPromise;
    statusPromise = (async () => {
      try {
        const res = await api('/machining/audio/status');
        applyStatus(res);
      } catch {
        // Keep current monitor state if audio status is temporarily unavailable.
      } finally {
        statusPromise = null;
      }
    })();
    return statusPromise;
  }

  async function startCapture() {
    if (pendingAction) return;
    pendingAction = true;
    syncControls();
    try {
      const input = state.userPickedInput
        ? state.selectedInput
        : (state.selectedInput || state.configuredInput || '');
      const res = await api('/machining/audio/start', 'POST', {
        input,
        rpm: effectiveRPM(),
        flutes: state.flutes,
        auto_nudge: state.autoNudge,
      });
      pendingAction = false;
      applyStatus(res);
      if (state.running && attached) connectStream();
    } catch (e) {
      pendingAction = false;
      state.running = false;
      state.lastError = sentenceCase(e.message || String(e));
      state.statusText = `Audio capture unavailable: ${state.lastError}`;
      syncControls();
      drawIdleCanvas();
    }
  }

  async function stopCapture() {
    if (pendingAction) return;
    if (currentRunningJobId) {
      // Respect operator manual stop for the rest of this active job.
      autoStartTriggeredForJobId = currentRunningJobId;
    }
    pendingAction = true;
    abortStream();
    syncControls();
    try {
      const res = await api('/machining/audio/stop', 'POST');
      pendingAction = false;
      lastFrame = null;
      waterfallCanvas = null;
      waterfallCtx = null;
      applyStatus(res);
    } catch (e) {
      pendingAction = false;
      state.lastError = sentenceCase(e.message || String(e));
      state.statusText = `Stop capture failed: ${state.lastError}`;
      syncControls();
    }
  }

  function scheduleConfigSync(delayMs = 0) {
    if (configTimer) {
      clearTimeout(configTimer);
      configTimer = null;
    }
    const run = async () => {
      configTimer = null;
      const payload = {
        rpm: state.rpm,
        flutes: state.flutes,
        auto_nudge: state.autoNudge,
      };
      const key = JSON.stringify(payload);
      if (key === lastConfigKey) return;
      lastConfigKey = key;
      try {
        const res = await api('/machining/audio/config', 'PUT', payload);
        applyStatus(res);
      } catch (e) {
        lastConfigKey = '';
        state.statusText = `Audio config update failed: ${sentenceCase(e.message || e)}`;
        syncControls();
      }
    };
    if (delayMs > 0) configTimer = setTimeout(run, delayMs);
    else run();
  }

  function attach() {
    const panel = document.getElementById('machine-chatter-panel');
    if (!panel) return;
    attached = true;
    lastDevicesKey = '';
    syncControls();
    if (state.running) {
      if (lastFrame) drawFrame(lastFrame, false);
      else drawIdleCanvas();
      connectStream();
    } else {
      drawIdleCanvas();
    }
    if (!state.loaded) {
      refreshStatus();
    }
  }

  function handleClick(target) {
    if (target.id === 'chatter-btn-mic') {
      if (state.running) stopCapture();
      else startCapture();
      return true;
    }
    return false;
  }

  function handleInputOrChange(target, eventType = 'change') {
    if (target.id === 'chatter-device') {
      state.userPickedInput = true;
      state.selectedInput = target.value;
      if (state.running && eventType === 'change') {
        startCapture();
      }
      return true;
    }
    if (target.id === 'chatter-rpm') {
      const val = Number(target.value);
      if (Number.isFinite(val) && val >= 500) {
        state.rpm = Math.round(val);
        state.toothFreqHz = (state.rpm / 60) * Math.max(1, state.flutes);
        syncControls();
        if (!state.running) drawIdleCanvas();
        scheduleConfigSync(eventType === 'change' ? 0 : 250);
      }
      return true;
    }
    if (target.id === 'chatter-flutes') {
      const val = Number(target.value);
      if (Number.isFinite(val) && val >= 1) {
        state.flutes = Math.round(val);
        state.toothFreqHz = (state.rpm / 60) * Math.max(1, state.flutes);
        syncControls();
        if (!state.running) drawIdleCanvas();
        scheduleConfigSync(eventType === 'change' ? 0 : 250);
      }
      return true;
    }
    if (target.id === 'chatter-auto-nudge') {
      const checked = !!target.checked;
      if (state.autoNudge !== checked) {
        state.autoNudge = checked;
        scheduleConfigSync(0);
      }
      return true;
    }
    if (target.id === 'chatter-auto-start') {
      const checked = !!target.checked;
      state.autoStart = checked;
      writeAutoStartPref(checked);
      return true;
    }
    return false;
  }

  function maybeAutoStartForJob(activeJob) {
    if (!activeJob || activeJob.state !== 'running') {
      if (!activeJob) {
        autoStartTriggeredForJobId = '';
        currentRunningJobId = '';
      }
      return;
    }
    const key = activeJob.id || 'active';
    currentRunningJobId = key;
    if (state.running) {
      autoStartTriggeredForJobId = key;
      return;
    }
    if (!state.autoStart || pendingAction) return;
    if (autoStartTriggeredForJobId === key) return;
    autoStartTriggeredForJobId = key;
    startCapture();
  }

  function syncToolFlutes(flutes) {
    const n = Math.round(Number(flutes));
    if (!Number.isFinite(n) || n < 1 || state.running) return;
    const fluteInp = document.getElementById('chatter-flutes');
    if (fluteInp?.dataset.userEdited) return;
    if (state.flutes !== n) {
      state.flutes = n;
      state.toothFreqHz = (effectiveRPM() / 60) * n;
      syncControls();
      if (attached && !lastFrame) drawIdleCanvas();
    }
  }

  return {
    state,
    attach,
    disconnect,
    stop: disconnect,
    refreshStatus,
    handleClick,
    handleInputOrChange,
    maybeAutoStartForJob,
    syncToolFlutes,
    syncFromStatus() {
      const ftEl = document.getElementById('chatter-ft-readout');
      if (ftEl) ftEl.textContent = `f_t = ${toothFreqHz().toFixed(0)} Hz`;
    },
  };
}
