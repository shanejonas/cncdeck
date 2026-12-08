const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const MAX_DISPLAY_HZ = 4000;
const CHATTER_MIN_HZ = 400;
const CHATTER_MAX_HZ = 3500;
const HARMONIC_WINDOW_HZ = 55;
const CHATTER_THRESHOLD = 62;
const SUSTAIN_MS = 1500;
const NUDGE_COOLDOWN_MS = 8000;

export function chatterPanelMarkup(state, monitorState) {
  const cap = state.status?.capability;
  if (cap !== 'machining' && cap !== 'simulator') return '';
  const liveRPM = state.status?.report?.spindle?.[0];
  const activeRPM = Number.isFinite(liveRPM) && liveRPM > 500 ? Math.round(liveRPM) : (monitorState?.rpm || 12000);
  const flutes = monitorState?.flutes || 2;
  const ftHz = (activeRPM / 60) * flutes;
  const mode = monitorState?.mode || 'off';
  const indexVal = monitorState?.chatterIndex ?? 0;
  const peakHz = monitorState?.peakChatterHz ?? 0;
  const badgeClass = mode === 'off' ? 'neutral' : indexVal >= CHATTER_THRESHOLD ? 'bad' : indexVal >= 35 ? 'warn' : '';
  const badgeText = mode === 'off'
    ? 'Standby'
    : indexVal >= CHATTER_THRESHOLD
      ? `Chatter ${Math.round(indexVal)} (${Math.round(peakHz)} Hz)`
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
          <button type="button" id="chatter-btn-mic" class="${mode === 'mic' ? '' : 'secondary'}">${mode === 'mic' ? 'Stop Microphone' : 'Start Microphone'}</button>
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
        <label class="inline-check">
          <input id="chatter-auto-nudge" type="checkbox" ${monitorState?.autoNudge ? 'checked' : ''}>
          <span>Auto-nudge Feed (−10% via M220 when chatter persists)</span>
        </label>
        <span id="chatter-status-text" class="fine mono">${esc(monitorState?.statusText || 'Click Start Microphone to monitor live spindle harmonics and chatter (0–4000 Hz).')}</span>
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

export function createChatterMonitor({ api, getStatus, onFeedNudge }) {
  const state = {
    mode: 'off', // 'off' | 'mic'
    rpm: 12000,
    flutes: 2,
    autoNudge: false,
    chatterIndex: 0,
    peakChatterHz: 0,
    statusText: 'Click Start Microphone to monitor live spindle harmonics and chatter (0–4000 Hz).',
  };

  let audioCtx = null;
  let analyser = null;
  let mediaStream = null;
  let rafId = null;
  let freqBuf = null;
  let waterfallCanvas = null;
  let waterfallCtx = null;
  let highSinceMs = 0;
  let lastNudgeMs = 0;
  let nudging = false;

  function effectiveRPM() {
    const live = getStatus?.()?.report?.spindle?.[0];
    if (Number.isFinite(live) && live > 500) return Math.round(live);
    return state.rpm;
  }

  function toothFreqHz() {
    return (effectiveRPM() / 60) * Math.max(1, state.flutes);
  }

  function stopAudio() {
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = null;
    }
    if (mediaStream) {
      for (const track of mediaStream.getTracks()) track.stop();
      mediaStream = null;
    }
    if (audioCtx) {
      audioCtx.close().catch(() => {});
      audioCtx = null;
    }
    analyser = null;
    freqBuf = null;
    highSinceMs = 0;
    state.mode = 'off';
    state.chatterIndex = 0;
    state.peakChatterHz = 0;
    state.statusText = 'Monitor stopped.';
    syncControls();
    drawIdleCanvas();
  }

  function ensureAudioContext() {
    const AudioCtor = window.AudioContext || window.webkitAudioContext;
    if (!AudioCtor) throw new Error('WebAudio API is unavailable in this browser.');
    audioCtx = new AudioCtor();
    analyser = audioCtx.createAnalyser();
    analyser.fftSize = 2048;
    analyser.smoothingTimeConstant = 0.72;
    analyser.minDecibels = -95;
    analyser.maxDecibels = -15;
    freqBuf = new Uint8Array(analyser.frequencyBinCount);
  }

  async function startMic() {
    stopAudio();
    if (!navigator.mediaDevices?.getUserMedia) {
      state.statusText = 'Microphone capture is unavailable in this browser context.';
      syncControls();
      return;
    }
    try {
      mediaStream = await navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: false, noiseSuppression: false, autoGainControl: false },
      });
      ensureAudioContext();
      if (audioCtx.state === 'suspended') await audioCtx.resume();
      const src = audioCtx.createMediaStreamSource(mediaStream);
      src.connect(analyser);
      state.mode = 'mic';
      state.statusText = 'Live microphone active · monitoring 0–4000 Hz.';
      syncControls();
      startLoop();
    } catch (e) {
      stopAudio();
      state.statusText = `Microphone unavailable: ${e.message || e}.`;
      syncControls();
    }
  }

  function syncControls() {
    const micBtn = document.getElementById('chatter-btn-mic');
    if (micBtn) {
      micBtn.textContent = state.mode === 'mic' ? 'Stop Microphone' : 'Start Microphone';
      micBtn.className = state.mode === 'mic' ? '' : 'secondary';
    }
    const ftEl = document.getElementById('chatter-ft-readout');
    if (ftEl) ftEl.textContent = `f_t = ${toothFreqHz().toFixed(0)} Hz`;
    const statusEl = document.getElementById('chatter-status-text');
    if (statusEl) statusEl.textContent = state.statusText;
    updateIndexBadge();
  }

  function updateIndexBadge() {
    const badgeEl = document.getElementById('chatter-index-badge');
    if (!badgeEl) return;
    if (state.mode === 'off') {
      badgeEl.className = 'badge neutral chatter-summary-badge';
      badgeEl.textContent = 'Standby';
      return;
    }
    if (state.chatterIndex >= CHATTER_THRESHOLD) {
      badgeEl.className = 'badge bad chatter-summary-badge';
      badgeEl.textContent = `Chatter ${Math.round(state.chatterIndex)} (${Math.round(state.peakChatterHz)} Hz)`;
    } else if (state.chatterIndex >= 35) {
      badgeEl.className = 'badge warn chatter-summary-badge';
      badgeEl.textContent = `Elevated ${Math.round(state.chatterIndex)}`;
    } else {
      badgeEl.className = 'badge chatter-summary-badge';
      badgeEl.textContent = `Stable ${Math.round(state.chatterIndex)}`;
    }
  }

  async function maybeAutoNudge(nowMs) {
    if (!state.autoNudge || nudging) return;
    if (state.chatterIndex >= CHATTER_THRESHOLD) {
      if (!highSinceMs) highSinceMs = nowMs;
      if (nowMs - highSinceMs >= SUSTAIN_MS && nowMs - lastNudgeMs >= NUDGE_COOLDOWN_MS) {
        lastNudgeMs = nowMs;
        highSinceMs = 0;
        const curFeed = Number(getStatus?.()?.report?.feed?.[2]);
        const basePct = Number.isFinite(curFeed) && curFeed > 0 ? curFeed : 100;
        const targetPct = Math.max(40, Math.round(basePct - 10));
        nudging = true;
        try {
          const res = await api('/machining/overrides/feed', 'POST', { percent: targetPct });
          const applied = res?.reported_percent ?? targetPct;
          state.statusText = `Auto-nudge sent: feed override stepped down to ${applied}% (M220).`;
          syncControls();
          onFeedNudge?.(applied);
        } catch (e) {
          state.statusText = `Auto-nudge skipped: ${e.message || e}`;
          syncControls();
        } finally {
          nudging = false;
        }
      }
    } else {
      highSinceMs = 0;
    }
  }

  function drawIdleCanvas() {
    const canvas = document.getElementById('chatter-canvas');
    if (!canvas) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;
    const W = canvas.width, H = canvas.height;
    ctx.fillStyle = '#0c0d10';
    ctx.fillRect(0, 0, W, H);
    drawGridAndHarmonics(ctx, W, Math.floor(H * 0.60), H);
    ctx.fillStyle = '#8b8780';
    ctx.font = '13px monospace';
    ctx.textAlign = 'center';
    ctx.fillText('Click "Live Microphone" or "Synthetic Demo Signal" to start real-time FFT', W / 2, H * 0.34);
  }

  function drawGridAndHarmonics(ctx, W, specH, H) {
    // Frequency grid lines (500..4000 Hz)
    ctx.strokeStyle = 'rgba(255,255,255,0.07)';
    ctx.lineWidth = 1;
    ctx.fillStyle = '#8d8983';
    ctx.font = '10px monospace';
    ctx.textAlign = 'left';
    for (let hz = 500; hz <= MAX_DISPLAY_HZ; hz += 500) {
      const x = (hz / MAX_DISPLAY_HZ) * W;
      ctx.beginPath();
      ctx.moveTo(x, 0);
      ctx.lineTo(x, H);
      ctx.stroke();
      ctx.fillText(`${hz}Hz`, x + 3, 12);
    }

    // Tooth-passing harmonic markers (1x, 2x, 3x f_t)
    const ft = toothFreqHz();
    ctx.save();
    ctx.setLineDash([5, 4]);
    ctx.strokeStyle = '#34d399';
    ctx.fillStyle = '#5eead4';
    ctx.lineWidth = 1.3;
    for (let k = 1; k <= 3; k++) {
      const f = ft * k;
      if (f > MAX_DISPLAY_HZ) break;
      const x = (f / MAX_DISPLAY_HZ) * W;
      ctx.beginPath();
      ctx.moveTo(x, 0);
      ctx.lineTo(x, specH);
      ctx.stroke();
      ctx.fillText(`${k}×f_t (${Math.round(f)})`, Math.min(x + 4, W - 78), 26);
    }
    ctx.restore();

    // Divider line between spectrum and waterfall
    ctx.strokeStyle = 'rgba(255,138,54,0.35)';
    ctx.beginPath();
    ctx.moveTo(0, specH);
    ctx.lineTo(W, specH);
    ctx.stroke();
  }

  function startLoop() {
    const tick = now => {
      if (state.mode === 'off' || !analyser || !freqBuf) return;
      analyser.getByteFrequencyData(freqBuf);

      const sampleRate = audioCtx?.sampleRate || 48000;
      const binHz = sampleRate / analyser.fftSize;
      const ft = toothFreqHz();
      const harmonics = [ft, ft * 2, ft * 3, ft * 4];

      let harmonicPeak = 1;
      let nonHarmonicEnergy = 0;
      let nonHarmonicCount = 0;
      let maxNonHarmonic = 0;
      let peakHz = 0;

      const minBin = Math.max(1, Math.floor(CHATTER_MIN_HZ / binHz));
      const maxBin = Math.min(freqBuf.length - 1, Math.ceil(CHATTER_MAX_HZ / binHz));
      for (let i = minBin; i <= maxBin; i++) {
        const hz = i * binHz;
        const mag = freqBuf[i];
        const nearHarmonic = harmonics.some(h => Math.abs(hz - h) <= HARMONIC_WINDOW_HZ);
        if (nearHarmonic) {
          if (mag > harmonicPeak) harmonicPeak = mag;
        } else {
          nonHarmonicEnergy += mag;
          nonHarmonicCount++;
          if (mag > maxNonHarmonic) {
            maxNonHarmonic = mag;
            peakHz = hz;
          }
        }
      }

      const avgFloor = nonHarmonicCount > 0 ? nonHarmonicEnergy / nonHarmonicCount : 1;
      const prominence = Math.max(0, maxNonHarmonic - avgFloor * 1.35);
      const ratio = prominence / Math.max(harmonicPeak * 0.85, 45);
      state.chatterIndex = Math.max(0, Math.min(100, ratio * 85));
      state.peakChatterHz = peakHz;
      updateIndexBadge();
      maybeAutoNudge(now);

      const canvas = document.getElementById('chatter-canvas');
      if (canvas) {
        const ctx = canvas.getContext('2d');
        const W = canvas.width, H = canvas.height;
        const specH = Math.floor(H * 0.58);
        const wfH = H - specH;

        if (!waterfallCanvas || waterfallCanvas.width !== W || waterfallCanvas.height !== wfH) {
          waterfallCanvas = document.createElement('canvas');
          waterfallCanvas.width = W;
          waterfallCanvas.height = wfH;
          waterfallCtx = waterfallCanvas.getContext('2d');
          waterfallCtx.fillStyle = '#090a0d';
          waterfallCtx.fillRect(0, 0, W, wfH);
        }

        // Scroll waterfall down 1px and paint newest frequency row at top
        waterfallCtx.drawImage(waterfallCanvas, 0, 0, W, wfH - 1, 0, 1, W, wfH - 1);
        const rowImg = waterfallCtx.createImageData(W, 1);
        const maxDisplayBin = Math.min(freqBuf.length - 1, Math.ceil(MAX_DISPLAY_HZ / binHz));
        for (let x = 0; x < W; x++) {
          const b = Math.min(maxDisplayBin, Math.floor((x / W) * maxDisplayBin));
          const [r, g, bl] = waterfallColor(freqBuf[b] / 255);
          const off = x * 4;
          rowImg.data[off] = r;
          rowImg.data[off + 1] = g;
          rowImg.data[off + 2] = bl;
          rowImg.data[off + 3] = 255;
        }
        waterfallCtx.putImageData(rowImg, 0, 0);

        // Draw spectrum background + filled curve
        ctx.fillStyle = '#0c0d10';
        ctx.fillRect(0, 0, W, specH);
        const grad = ctx.createLinearGradient(0, 0, 0, specH);
        grad.addColorStop(0, state.chatterIndex >= CHATTER_THRESHOLD ? 'rgba(239,68,68,0.62)' : 'rgba(255,138,54,0.58)');
        grad.addColorStop(1, 'rgba(255,138,54,0.03)');

        ctx.beginPath();
        ctx.moveTo(0, specH);
        for (let x = 0; x < W; x += 2) {
          const b = Math.min(maxDisplayBin, Math.floor((x / W) * maxDisplayBin));
          const norm = freqBuf[b] / 255;
          const y = specH - norm * (specH - 22);
          ctx.lineTo(x, y);
        }
        ctx.lineTo(W, specH);
        ctx.closePath();
        ctx.fillStyle = grad;
        ctx.fill();

        ctx.beginPath();
        for (let x = 0; x < W; x += 2) {
          const b = Math.min(maxDisplayBin, Math.floor((x / W) * maxDisplayBin));
          const norm = freqBuf[b] / 255;
          const y = specH - norm * (specH - 22);
          if (x === 0) ctx.moveTo(x, y);
          else ctx.lineTo(x, y);
        }
        ctx.strokeStyle = state.chatterIndex >= CHATTER_THRESHOLD ? '#ff6b66' : '#ff8a36';
        ctx.lineWidth = 1.8;
        ctx.stroke();

        // Highlight dominant chatter spike if above threshold
        if (state.chatterIndex >= CHATTER_THRESHOLD && peakHz > 0 && peakHz <= MAX_DISPLAY_HZ) {
          const cx = (peakHz / MAX_DISPLAY_HZ) * W;
          ctx.strokeStyle = '#ff6b66';
          ctx.lineWidth = 1.5;
          ctx.beginPath();
          ctx.moveTo(cx, 16);
          ctx.lineTo(cx, specH);
          ctx.stroke();
          ctx.fillStyle = '#ff9a96';
          ctx.font = 'bold 10px monospace';
          ctx.textAlign = 'left';
          ctx.fillText(`CHATTER ${Math.round(peakHz)}Hz`, Math.min(cx + 4, W - 110), 42);
        }

        // Draw scrolling waterfall below spectrum
        ctx.drawImage(waterfallCanvas, 0, specH);
        drawGridAndHarmonics(ctx, W, specH, H);
      }

      rafId = requestAnimationFrame(tick);
    };
    rafId = requestAnimationFrame(tick);
  }

  function attach() {
    const panel = document.getElementById('machine-chatter-panel');
    if (!panel) return;
    if (state.mode === 'off') drawIdleCanvas();
    else syncControls();
  }

  function handleClick(target) {
    if (target.id === 'chatter-btn-mic') {
      if (state.mode === 'mic') stopAudio();
      else startMic();
      return true;
    }
    return false;
  }

  function handleInputOrChange(target) {
    if (target.id === 'chatter-rpm') {
      const val = Number(target.value);
      if (Number.isFinite(val) && val >= 500) {
        state.rpm = val;
        syncControls();
        if (state.mode === 'off') drawIdleCanvas();
      }
      return true;
    }
    if (target.id === 'chatter-flutes') {
      const val = Number(target.value);
      if (Number.isFinite(val) && val >= 1) {
        state.flutes = val;
        syncControls();
        if (state.mode === 'off') drawIdleCanvas();
      }
      return true;
    }
    if (target.id === 'chatter-auto-nudge') {
      state.autoNudge = target.checked;
      return true;
    }
    return false;
  }

  return {
    state,
    attach,
    stop: stopAudio,
    handleClick,
    handleInputOrChange,
    syncFromStatus() {
      const ftEl = document.getElementById('chatter-ft-readout');
      if (ftEl) ftEl.textContent = `f_t = ${toothFreqHz().toFixed(0)} Hz`;
    },
  };
}
