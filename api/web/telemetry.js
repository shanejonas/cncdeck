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
  acoustic_overload: 'Acoustic overload',
  mic_clipping: 'Mic clipping',
  stock_origin_mismatch: 'Stock origin mismatch',
  empty_operation: 'Empty operation',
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

function clamp01(v) {
  return Math.max(0, Math.min(1, Number.isFinite(v) ? v : 0));
}

function formatElapsedClock(sec) {
  const s = Math.max(0, Math.round(Number.isFinite(sec) ? sec : 0));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const rem = s % 60;
  if (h > 0) return `${h}:${String(m).padStart(2, '0')}:${String(rem).padStart(2, '0')}`;
  return `${m}:${String(rem).padStart(2, '0')}`;
}

function formatCompactDuration(sec) {
  const s = Math.max(0, Math.round(Number.isFinite(sec) ? sec : 0));
  if (s >= 3600) {
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    return m > 0 ? `${h}h ${m}m` : `${h}h`;
  }
  if (s >= 60) {
    const m = Math.floor(s / 60);
    const rem = s % 60;
    return rem > 0 ? `${m}m ${rem}s` : `${m}m`;
  }
  return `${s}s`;
}

export function buildReplayTimeline(selectedRec, selectedMediaSeg = 0) {
  const samples = Array.isArray(selectedRec?.samples) ? selectedRec.samples : [];
  const n = samples.length;
  const timesMs = samples.map(s => safeTimestamp(s?.at));
  const firstValid = timesMs.find(t => t > 0) || safeTimestamp(selectedRec?.started_at);
  let lastValid = 0;
  for (let i = n - 1; i >= 0; i--) {
    if (timesMs[i] > 0) { lastValid = timesMs[i]; break; }
  }
  if (!lastValid) lastValid = safeTimestamp(selectedRec?.ended_at);
  const tStart = firstValid || 0;
  const tEnd = lastValid > tStart ? lastValid : tStart;
  const tSpan = tEnd - tStart;
  const useTimestamps = n >= 2 && tSpan > 0;

  const media = selectedRec?.media || null;
  const rawSegs = Array.isArray(media?.segments) ? media.segments : [];
  const isSplit = !!(media?.split_by_operation && rawSegs.length > 1);
  const activeSegIdx = isSplit
    ? (rawSegs.some(s => s.index === selectedMediaSeg) ? selectedMediaSeg : rawSegs[0].index)
    : -1;

  // Step 1: resolve each recorded media segment's wall-clock [startMs, endMs].
  const totalSegDur = rawSegs.reduce((acc, s) => acc + Math.max(0.01, Number(s.duration_sec) || 0), 0);
  let runningDur = 0;
  const segDrafts = rawSegs.map((seg, i) => {
    const durSec = Math.max(0, Number(seg.duration_sec) || 0);
    let startMs = safeTimestamp(seg.started_at);
    let endMs = safeTimestamp(seg.ended_at);

    if (!(startMs > 0 && endMs > startMs) && useTimestamps) {
      const sLine = Number(seg.start_line) || 0;
      const eLine = Number(seg.end_line) || 0;
      if (sLine > 0 && eLine >= sLine) {
        let loMs = 0, hiMs = 0;
        for (let k = 0; k < n; k++) {
          const ln = Number(samples[k]?.line_number) || 0;
          if (ln >= sLine && ln <= eLine && timesMs[k] > 0) {
            if (!loMs) loMs = timesMs[k];
            hiMs = timesMs[k];
          }
        }
        if (loMs > 0 && hiMs > loMs) {
          startMs = loMs;
          endMs = hiMs;
        }
      }
    }
    if (!(startMs > 0 && endMs > startMs) && useTimestamps && totalSegDur > 0) {
      const f0 = clamp01(runningDur / totalSegDur);
      const f1 = clamp01((runningDur + Math.max(0.01, durSec)) / totalSegDur);
      startMs = tStart + f0 * tSpan;
      endMs = tStart + f1 * tSpan;
    }
    runningDur += Math.max(0.01, durSec);
    return {
      seg,
      index: seg.index,
      name: seg.operation_name || `Op ${seg.index + 1}`,
      startMs,
      endMs,
      offsetSec: Math.max(0, Number(seg.video_offset_sec) || 0),
      durationSec: durSec,
      orderIdx: i,
    };
  });

  // Step 2: detect inter-operation / tool-change / spindle-off dead-air gaps
  // so multi-hour breaks collapse into narrow fixed-width break columns.
  const rawGaps = [];
  if (useTimestamps) {
    const timedSegs = segDrafts
      .filter(d => d.startMs > 0 && d.endMs > d.startMs)
      .sort((a, b) => a.startMs - b.startMs);

    if (timedSegs.length >= 2) {
      for (let i = 0; i < timedSegs.length - 1; i++) {
        const prev = timedSegs[i];
        const next = timedSegs[i + 1];
        const gapMs = next.startMs - prev.endMs;
        if (gapMs >= 1500) {
          rawGaps.push({
            startMs: Math.max(tStart, prev.endMs),
            endMs: Math.min(tEnd, next.startMs),
            fromTool: Number(prev.seg.active_tool) || 0,
            toTool: Number(next.seg.active_tool) || 0,
            fromOp: prev.name,
            toOp: next.name,
          });
        }
      }
    } else if (n >= 4) {
      // Telemetry-only fallback: find sustained spindle-off pauses or large
      // sample timestamp jumps with active cutting both before and after.
      const minGapMs = tSpan > 120000 ? 10000 : 2500;
      const isActiveSample = s => (Number(s?.spindle_rpm) || 0) >= 300;
      let lastActiveIdx = -1;
      for (let i = 0; i < n; i++) {
        if (timesMs[i] <= 0) continue;
        if (isActiveSample(samples[i])) {
          if (lastActiveIdx >= 0 && timesMs[i] - timesMs[lastActiveIdx] >= minGapMs) {
            // Confirm either a large sample jump or inactive samples in between.
            let hasInactive = i - lastActiveIdx > 1;
            if (!hasInactive && timesMs[i] - timesMs[lastActiveIdx] >= 10000) hasInactive = true;
            if (hasInactive) {
              rawGaps.push({
                startMs: timesMs[lastActiveIdx],
                endMs: timesMs[i],
                fromTool: Number(samples[lastActiveIdx]?.active_tool) || 0,
                toTool: Number(samples[i]?.active_tool) || 0,
                fromOp: '',
                toOp: '',
              });
            }
          }
          lastActiveIdx = i;
        }
      }
    }
  }

  // Merge any overlapping/adjacent gaps and discard degenerate ones.
  rawGaps.sort((a, b) => a.startMs - b.startMs);
  const mergedGaps = [];
  for (const g of rawGaps) {
    if (g.endMs <= g.startMs + 500) continue;
    if (g.startMs <= tStart + 50 || g.endMs >= tEnd - 50) continue;
    const prev = mergedGaps[mergedGaps.length - 1];
    if (prev && g.startMs <= prev.endMs + 200) {
      prev.endMs = Math.max(prev.endMs, g.endMs);
      if (g.toTool) prev.toTool = g.toTool;
      if (g.toOp) prev.toOp = g.toOp;
    } else {
      mergedGaps.push({ ...g });
    }
  }

  // Step 3: build piecewise-linear compressed X-axis spans.
  const totalGapMs = mergedGaps.reduce((acc, g) => acc + (g.endMs - g.startMs), 0);
  const activeTotalMs = useTimestamps ? Math.max(1, tSpan - totalGapMs) : 0;
  const gapWidthFrac = mergedGaps.length > 0 ? Math.min(0.036, 0.22 / mergedGaps.length) : 0;
  const activeTotalFrac = 1 - gapWidthFrac * mergedGaps.length;

  const pieces = [];
  const gaps = [];
  if (useTimestamps) {
    let curMs = tStart;
    let curFrac = 0;
    let curActiveMs = 0;
    for (const g of mergedGaps) {
      const activeDur = Math.max(0, g.startMs - curMs);
      const activeFrac = (activeDur / activeTotalMs) * activeTotalFrac;
      if (activeDur > 0 || activeFrac > 0) {
        pieces.push({
          kind: 'active',
          startMs: curMs,
          endMs: g.startMs,
          startFrac: curFrac,
          endFrac: curFrac + activeFrac,
          activeStartMs: curActiveMs,
          activeEndMs: curActiveMs + activeDur,
        });
        curFrac += activeFrac;
        curActiveMs += activeDur;
      }
      const durSec = (g.endMs - g.startMs) / 1000;
      const toolLabel = (g.fromTool && g.toTool && g.fromTool !== g.toTool)
        ? `Tool change T${g.fromTool} → T${g.toTool}`
        : 'Spindle off / pause';
      const gapEntry = {
        kind: 'gap',
        startMs: g.startMs,
        endMs: g.endMs,
        startFrac: curFrac,
        endFrac: curFrac + gapWidthFrac,
        durationSec: durSec,
        fromTool: g.fromTool,
        toTool: g.toTool,
        label: toolLabel,
        activeStartMs: curActiveMs,
        activeEndMs: curActiveMs,
      };
      pieces.push(gapEntry);
      gaps.push(gapEntry);
      curFrac += gapWidthFrac;
      curMs = g.endMs;
    }
    const tailDur = Math.max(0, tEnd - curMs);
    pieces.push({
      kind: 'active',
      startMs: curMs,
      endMs: tEnd,
      startFrac: curFrac,
      endFrac: 1,
      activeStartMs: curActiveMs,
      activeEndMs: curActiveMs + tailDur,
    });
  }

  const timeMsToXFrac = ms => {
    if (!useTimestamps || !pieces.length) return 0;
    if (ms <= tStart) return 0;
    if (ms >= tEnd) return 1;
    for (const p of pieces) {
      if (ms >= p.startMs && ms <= p.endMs) {
        const span = Math.max(1e-6, p.endMs - p.startMs);
        return clamp01(p.startFrac + ((ms - p.startMs) / span) * (p.endFrac - p.startFrac));
      }
    }
    return clamp01((ms - tStart) / tSpan);
  };

  const xFracToActiveElapsedSec = frac => {
    if (!useTimestamps || !pieces.length) return 0;
    const f = clamp01(frac);
    for (const p of pieces) {
      if (f >= p.startFrac - 1e-6 && f <= p.endFrac + 1e-6) {
        if (p.kind === 'gap') return p.activeStartMs / 1000;
        const span = Math.max(1e-6, p.endFrac - p.startFrac);
        const local = clamp01((f - p.startFrac) / span);
        return (p.activeStartMs + local * (p.activeEndMs - p.activeStartMs)) / 1000;
      }
    }
    return (f * activeTotalMs) / 1000;
  };

  const gapAtXFrac = frac => {
    const f = clamp01(frac);
    for (const g of gaps) {
      if (f > g.startFrac + 0.001 && f < g.endFrac - 0.001) return g;
    }
    return null;
  };

  const sampleInGap = new Array(n).fill(false);
  const xFracs = new Array(n);
  for (let i = 0; i < n; i++) {
    if (useTimestamps && timesMs[i] > 0) {
      xFracs[i] = timeMsToXFrac(timesMs[i]);
      sampleInGap[i] = gaps.some(g => timesMs[i] > g.startMs + 50 && timesMs[i] < g.endMs - 50);
    } else {
      xFracs[i] = n > 1 ? i / (n - 1) : 0;
    }
  }

  let fallbackRun = 0;
  const segments = segDrafts.map((d, i) => {
    let startFrac = 0;
    let endFrac = 1;
    if (useTimestamps && d.startMs > 0 && d.endMs > d.startMs) {
      startFrac = timeMsToXFrac(d.startMs);
      endFrac = timeMsToXFrac(d.endMs);
    } else if (totalSegDur > 0) {
      startFrac = clamp01(fallbackRun / totalSegDur);
      endFrac = clamp01((fallbackRun + Math.max(0.01, d.durationSec)) / totalSegDur);
    } else if (segDrafts.length > 0) {
      startFrac = i / segDrafts.length;
      endFrac = (i + 1) / segDrafts.length;
    }
    fallbackRun += Math.max(0.01, d.durationSec);
    return {
      seg: d.seg,
      index: d.index,
      name: d.name,
      startMs: d.startMs,
      endMs: d.endMs,
      startFrac,
      endFrac,
      offsetSec: d.offsetSec,
      durationSec: d.durationSec,
    };
  });

  const activeSegEntry = isSplit
    ? (segments.find(e => e.index === activeSegIdx) || segments[0] || null)
    : null;

  return {
    samples,
    timesMs,
    xFracs,
    sampleInGap,
    gaps,
    totalGapSec: totalGapMs / 1000,
    activeTotalSec: activeTotalMs / 1000,
    useTimestamps,
    tStart,
    tEnd,
    tSpan,
    timeMsToXFrac,
    xFracToActiveElapsedSec,
    gapAtXFrac,
    media,
    isSplit,
    activeSegIdx,
    activeSegEntry,
    segments,
    hasMedia: !!(media && (media.video_bytes > 0 || media.audio_bytes > 0)),
  };
}

function sparklineSVG({
  id,
  idPrefix = 'live',
  label = id,
  values,
  secondaryValues = null,
  xFracs = null,
  sampleInGap = null,
  gaps = null,
  windowRange = null,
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
  const visibleValues = values.filter((v, i) => Number.isFinite(v) && !(sampleInGap && sampleInGap[i]));
  const visibleSec = secondaryValues ? secondaryValues.filter((v, i) => Number.isFinite(v) && !(sampleInGap && sampleInGap[i])) : [];
  let lo = minVal, hi = maxVal;
  for (const v of [...visibleValues, ...visibleSec]) {
    if (v < lo) lo = v;
    if (v > hi) hi = v;
  }
  if (Number.isFinite(threshold) && threshold > hi) hi = threshold * 1.05;
  if (hi - lo < 1e-6) hi = lo + 1;

  const mapX = (i, n) => {
    if (Array.isArray(xFracs) && xFracs.length === n && Number.isFinite(xFracs[i])) {
      return padX + clamp01(xFracs[i]) * usableW;
    }
    return n > 1 ? padX + (i / (n - 1)) * usableW : W - padX;
  };
  const mapY = v => padY + usableH - ((v - lo) / (hi - lo)) * usableH;

  const straddlesGap = (fPrev, fCur) => {
    if (!Array.isArray(gaps) || !gaps.length) return false;
    return gaps.some(g => fPrev <= g.startFrac + 1e-4 && fCur >= g.endFrac - 1e-4);
  };

  // Split series into contiguous chunks separated by collapsed dead-air gaps.
  const toChunks = arr => {
    const chunks = [];
    let cur = [];
    let prevFrac = -1;
    const n = arr.length;
    for (let i = 0; i < n; i++) {
      const v = arr[i];
      if (!Number.isFinite(v) || (sampleInGap && sampleInGap[i])) {
        if (cur.length) { chunks.push(cur); cur = []; }
        prevFrac = -1;
        continue;
      }
      const f = Array.isArray(xFracs) && xFracs.length === n ? clamp01(xFracs[i]) : (n > 1 ? i / (n - 1) : 1);
      if (cur.length && prevFrac >= 0 && straddlesGap(prevFrac, f)) {
        chunks.push(cur);
        cur = [];
      }
      cur.push(`${mapX(i, n).toFixed(1)},${mapY(v).toFixed(1)}`);
      prevFrac = f;
    }
    if (cur.length) chunks.push(cur);
    return chunks;
  };

  const mainChunks = toChunks(values);
  const secChunks = secondaryValues ? toChunks(secondaryValues) : [];
  const gradId = `tele-grad-${idPrefix}-${id}`;

  const gridLines = [0.25, 0.5, 0.75].map(frac => {
    const y = (padY + usableH * frac).toFixed(1);
    return `<line x1="${padX}" y1="${y}" x2="${W - padX}" y2="${y}" stroke="#28282c" stroke-width="1" vector-effect="non-scaling-stroke"/>`;
  }).join('');

  const segBand = windowRange && windowRange.endFrac > windowRange.startFrac
    ? `<rect class="tele-seg-band" x="${(padX + clamp01(windowRange.startFrac) * usableW).toFixed(1)}" y="${padY}" width="${Math.max(2, (clamp01(windowRange.endFrac) - clamp01(windowRange.startFrac)) * usableW).toFixed(1)}" height="${usableH}" rx="2"/>`
    : '';

  const thresholdLine = Number.isFinite(threshold) && threshold >= lo && threshold <= hi
    ? `<line x1="${padX}" y1="${mapY(threshold).toFixed(1)}" x2="${W - padX}" y2="${mapY(threshold).toFixed(1)}" stroke="${thresholdStroke}" stroke-width="1" stroke-dasharray="4 3" opacity="0.8" vector-effect="non-scaling-stroke"/>`
    : '';

  const secLine = secChunks
    .filter(pts => pts.length >= 2)
    .map(pts => `<polyline fill="none" stroke="${secondaryStroke}" stroke-width="1.4" stroke-dasharray="4 3" points="${pts.join(' ')}" opacity="0.85" vector-effect="non-scaling-stroke"/>`)
    .join('');

  const mainLine = mainChunks
    .filter(pts => pts.length >= 2)
    .map(pts => {
      const areaPath = `M ${pts[0]} L ${pts.slice(1).join(' L ')} L ${pts[pts.length - 1].split(',')[0]},${(H - padY).toFixed(1)} L ${pts[0].split(',')[0]},${(H - padY).toFixed(1)} Z`;
      return `<path d="${areaPath}" fill="url(#${gradId})"/><polyline fill="none" stroke="${stroke}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" points="${pts.join(' ')}" vector-effect="non-scaling-stroke"/>`;
    })
    .join('');

  const gapBreaks = Array.isArray(gaps) && gaps.length
    ? gaps.map(g => {
      const gx = padX + clamp01(g.startFrac) * usableW;
      const gx2 = padX + clamp01(g.endFrac) * usableW;
      const gw = Math.max(4, gx2 - gx);
      const midY = padY + usableH / 2;
      const sx1 = (gx + gw * 0.22).toFixed(1);
      const sx2 = (gx + gw * 0.78).toFixed(1);
      return `<g class="tele-gap-break"><rect class="tele-gap-bg" x="${gx.toFixed(1)}" y="${padY}" width="${gw.toFixed(1)}" height="${usableH}"/><line class="tele-gap-edge" x1="${gx.toFixed(1)}" y1="${padY}" x2="${gx.toFixed(1)}" y2="${H - padY}" stroke-dasharray="3 2" vector-effect="non-scaling-stroke"/><line class="tele-gap-edge" x1="${(gx + gw).toFixed(1)}" y1="${padY}" x2="${(gx + gw).toFixed(1)}" y2="${H - padY}" stroke-dasharray="3 2" vector-effect="non-scaling-stroke"/><line class="tele-gap-slash" x1="${sx1}" y1="${(midY - 3).toFixed(1)}" x2="${sx2}" y2="${(midY - 9).toFixed(1)}" vector-effect="non-scaling-stroke"/><line class="tele-gap-slash" x1="${sx1}" y1="${(midY + 9).toFixed(1)}" x2="${sx2}" y2="${(midY + 3).toFixed(1)}" vector-effect="non-scaling-stroke"/></g>`;
    }).join('')
    : '';

  const interactive = idPrefix === 'replay' && values.length > 0;
  const initFrac = windowRange ? clamp01(windowRange.startFrac) : 1;
  const initX = (padX + initFrac * usableW).toFixed(1);
  const scrubOverlay = interactive
    ? `<line class="tele-scrub-line" x1="${initX}" y1="${padY}" x2="${initX}" y2="${H - padY}" stroke-width="1.5" vector-effect="non-scaling-stroke"/><ellipse class="tele-scrub-dot" cx="${initX}" cy="${(H - padY).toFixed(1)}" rx="2.2" ry="3.6" fill="${stroke}" stroke="#0b0b0d" stroke-width="1.4" vector-effect="non-scaling-stroke" opacity="0"/>`
    : '';

  const hasAnyPoint = mainChunks.some(c => c.length > 0);
  const emptyLabel = idPrefix === 'replay'
    ? (id === 'temp' ? 'No temperature samples' : id === 'load' ? 'No PWM load samples' : 'No recorded samples')
    : 'Waiting for samples…';
  const emptyOverlay = !hasAnyPoint
    ? `<span class="tele-svg-empty mono">${esc(emptyLabel)}</span>`
    : '';

  const wrapAttrs = interactive
    ? ` class="tele-svg-wrap is-scrubbable" data-replay-chart="${esc(id)}" data-min="${esc(lo)}" data-max="${esc(hi)}" data-pad-x="${padX}" data-pad-y="${padY}" data-w="${W}" data-h="${H}" tabindex="0" role="slider" aria-label="Scrub ${esc(label)} timeline" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${Math.round(initFrac * 100)}"`
    : ' class="tele-svg-wrap"';

  return `<div${wrapAttrs}>
    <svg class="tele-svg" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" role="img" aria-label="${esc(label)} telemetry chart">
      <defs>
        <linearGradient id="${gradId}" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stop-color="${stroke}" stop-opacity="0.28"/>
          <stop offset="100%" stop-color="${stroke}" stop-opacity="0.01"/>
        </linearGradient>
      </defs>
      ${segBand}
      ${gridLines}
      ${thresholdLine}
      ${secLine}
      ${mainLine}
      ${gapBreaks}
      ${scrubOverlay}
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
    const headroom = Math.max(0.05, 0.90 - s.baseline_pwm);
    return Math.max(0, Math.min(100, (s.delta_pwm / headroom) * 100));
  }
  return NaN;
}

export function telemetryChartsMarkup(state, idPrefix = 'live', replayTimeline = null) {
  const samples = Array.isArray(state.telemetry?.samples) ? state.telemetry.samples : [];
  const watchdog = state.telemetry?.watchdog || {};
  const latest = samples[samples.length - 1] || null;
  const report = state.status?.report;
  const isReplay = idPrefix === 'replay';
  const xFracs = isReplay && replayTimeline ? replayTimeline.xFracs : null;
  const sampleInGap = isReplay && replayTimeline ? replayTimeline.sampleInGap : null;
  const gaps = isReplay && replayTimeline ? replayTimeline.gaps : null;
  const windowRange = isReplay && replayTimeline?.activeSegEntry
    ? { startFrac: replayTimeline.activeSegEntry.startFrac, endFrac: replayTimeline.activeSegEntry.endFrac }
    : null;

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
  const loadBadgeCls = loadVal == null ? 'neutral' : loadVal >= 80 ? 'bad' : loadVal >= 65 ? 'warn' : 'neutral';
  const loadStroke = loadVal != null && loadVal >= 80 ? '#ff6b66' : loadVal != null && loadVal >= 65 ? '#fbbf24' : '#38bdf8';
  const pwmBadge = !spindleStoppedIdle && Number.isFinite(curDeltaPWM)
    ? `<span class="badge ${loadBadgeCls} mono"${isReplay ? ' data-replay-badge="load-pwm"' : ''}>ΔPWM +${(curDeltaPWM * 100).toFixed(0)}%</span>`
    : (isReplay ? '<span class="badge neutral mono" data-replay-badge="load-pwm" hidden></span>' : '');

  return `<div class="tele-charts-grid">
    <div class="tele-chart-card">
      <div class="tele-chart-head">
        <div>
          <span class="tele-chart-label">Spindle RPM vs Target</span>
          <strong class="tele-chart-val"${isReplay ? ' data-replay-val="rpm"' : ''}>${Number.isFinite(curRPM) ? Math.round(curRPM) : '—'} <small>RPM</small></strong>
        </div>
        <span class="badge neutral"${isReplay ? ' data-replay-badge="rpm-target"' : ''}>${targetBadgeLabel}</span>
      </div>
      ${sparklineSVG({
        id: 'rpm',
        idPrefix,
        label: 'Spindle RPM',
        values: rpmSeries,
        secondaryValues: targetSeries,
        xFracs,
        sampleInGap,
        gaps,
        windowRange,
        minVal: 0,
        maxVal: Math.max(15000, ...rpmSeries.filter(Number.isFinite), ...targetSeries.filter(Number.isFinite)),
        stroke: '#ff8a36',
        secondaryStroke: '#edc46a',
      })}
    </div>

    <div class="tele-chart-card">
      <div class="tele-chart-head">
        <div>
          <span class="tele-chart-label">Spindle Load</span>
          <strong class="tele-chart-val"${isReplay ? ' data-replay-val="load"' : ''}>${loadVal != null ? loadVal + '%' : 'N/A'}</strong>
        </div>
        <div class="tele-chart-badges">${pwmBadge}</div>
      </div>
      ${sparklineSVG({
        id: 'load',
        idPrefix,
        label: 'Spindle Load',
        values: loadSeries,
        xFracs,
        sampleInGap,
        gaps,
        windowRange,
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
          <strong class="tele-chart-val"${isReplay ? ' data-replay-val="temp"' : ''}>${hasTemp && Number.isFinite(curTemp) ? curTemp.toFixed(1) + ' °C' : 'N/A'}</strong>
        </div>
        <span class="badge ${hasTemp && curTemp >= maxTempThresh ? 'bad' : 'neutral'}"${isReplay ? ` data-replay-badge="temp-limit" data-max-temp="${esc(maxTempThresh)}"` : ''}>Limit ${Math.round(maxTempThresh)}°C</span>
      </div>
      ${sparklineSVG({
        id: 'temp',
        idPrefix,
        label: 'Spindle Temp',
        values: tempSeries,
        xFracs,
        sampleInGap,
        gaps,
        windowRange,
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
          <strong class="tele-chart-val"${isReplay ? ' data-replay-val="feed"' : ''}>${Number.isFinite(curFeedOvr) ? Math.round(curFeedOvr) + '%' : '—'}</strong>
        </div>
        <span class="badge neutral"${isReplay ? ' data-replay-badge="feed-rate"' : ''}>${Number.isFinite(curFeedRate) ? Math.round(curFeedRate) + ' mm/min' : 'Idle'}</span>
      </div>
      ${sparklineSVG({
        id: 'feed',
        idPrefix,
        label: 'Feed Override',
        values: feedOvrSeries,
        xFracs,
        sampleInGap,
        gaps,
        windowRange,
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

function shadowTwinBadgeInfo(shadow) {
  if (!shadow || !shadow.active) {
    return { active: false, cls: 'badge no-wrap', text: '', title: '' };
  }
  const sigmaNum = Number(shadow.divergence_sigma);
  const sigma = Number.isFinite(sigmaNum) ? sigmaNum.toFixed(1) : '0.0';
  const reason = String(shadow.anomaly_reason || '').trim();
  const status = String(shadow.status || 'in_sync');
  const expLoad = Number.isFinite(Number(shadow.expected_load_pct)) ? Math.round(Number(shadow.expected_load_pct)) : null;
  const measLoad = Number.isFinite(Number(shadow.measured_load_pct)) ? Math.round(Number(shadow.measured_load_pct)) : null;
  const titleParts = [];
  if (shadow.line_number > 0) titleParts.push(`Line ${shadow.line_number}`);
  if (expLoad != null && measLoad != null) titleParts.push(`Expected ${expLoad}% vs measured ${measLoad}% load`);
  if (Number.isFinite(Number(shadow.expected_power_w)) && Number(shadow.expected_power_w) > 0) {
    titleParts.push(`Est. ${Math.round(Number(shadow.expected_power_w))} W`);
  }
  const title = titleParts.join(' · ');
  const reasonLabels = {
    acoustic_rpm_bogging: 'RPM bogging',
    unexpected_high_load_chip_pack_or_dull_tool: 'High load / dull tool',
    unexpected_air_cut_broken_or_short_tool: 'Air cut / broken tool',
  };
  const shortReason = reason ? (reasonLabels[reason] || reason.replaceAll('_', ' ')) : '';
  const fullTitle = [title, shortReason && shortReason !== reason ? shortReason : (reason || '')].filter(Boolean).join(' · ');
  if (status === 'idle') {
    return {
      active: true,
      cls: 'badge neutral no-wrap',
      text: 'Shadow: Armed',
      title: fullTitle || 'Waiting for active cutting telemetry',
    };
  }
  if (status === 'divergent') {
    return {
      active: true,
      cls: 'badge bad no-wrap',
      text: shortReason ? `Shadow: Divergence (${sigma}σ · ${shortReason})` : `Shadow: Divergence (${sigma}σ)`,
      title: fullTitle,
    };
  }
  if (status === 'elevated') {
    return {
      active: true,
      cls: 'badge warn no-wrap',
      text: `Shadow: Elevated (${sigma}σ)`,
      title: fullTitle,
    };
  }
  return {
    active: true,
    cls: 'badge no-wrap',
    text: `Shadow: In sync (${sigma}σ)`,
    title: fullTitle,
  };
}

function shadowTwinBadgeMarkup(shadow) {
  const info = shadowTwinBadgeInfo(shadow);
  const titleAttr = info.title ? ` title="${esc(info.title)}"` : '';
  return `<span id="tele-shadow-badge" class="${info.cls}"${titleAttr}${info.active ? '' : ' hidden'}>${esc(info.text)}</span>`;
}

export function updateTelemetryCharts(state, timeFn) {
  const host = document.getElementById('tele-charts-live');
  if (host) host.innerHTML = telemetryChartsMarkup(state, 'live');
  const badge = document.getElementById('tele-sample-count');
  if (badge) {
    const count = state.telemetry?.samples?.length || 0;
    badge.textContent = `${count} samples`;
  }
  const shadowBadge = document.getElementById('tele-shadow-badge');
  if (shadowBadge) {
    const info = shadowTwinBadgeInfo(state.shadowTwin);
    shadowBadge.hidden = !info.active;
    shadowBadge.className = info.cls;
    shadowBadge.textContent = info.text;
    if (info.title) shadowBadge.title = info.title;
    else shadowBadge.removeAttribute('title');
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

function postRunScorecardMarkup(report, { appliedCalibrations = null, savedCalCount = null, acousticSamples = [] } = {}) {
  if (!report) return '';
  const sum = report.summary || {};
  const ops = Array.isArray(report.operations) ? report.operations : [];
  const props = Array.isArray(report.proposed_calibrations) ? report.proposed_calibrations : [];
  const reportWarnings = Array.isArray(report.warnings) ? report.warnings : [];
  const hasOverload = Array.isArray(acousticSamples) && acousticSamples.some(a => a?.acoustic_overload);
  const hasClipping = Array.isArray(acousticSamples) && acousticSamples.some(a => a?.mic_clipping);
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
  const flagBadges = [];
  if (report.stock_origin_mismatch) {
    flagBadges.push('<span class="badge warn no-wrap">Stock origin mismatch</span>');
  }
  if (hasOverload) {
    flagBadges.push('<span class="badge bad no-wrap">Acoustic overload</span>');
  } else if (hasClipping) {
    flagBadges.push('<span class="badge warn no-wrap">Mic clipping</span>');
  }
  if (Number.isFinite(savedCalCount)) {
    flagBadges.push(`<span class="badge ${savedCalCount > 0 ? 'good' : 'neutral'} no-wrap">${savedCalCount} saved cal${savedCalCount === 1 ? '' : 's'}</span>`);
  }
  const warningsBox = reportWarnings.length
    ? `<div class="result failed section-space"><strong>Run analysis warnings</strong><ul class="bullet-list">${reportWarnings.map(w => `<li>${esc(capitalizeSentence(w))}</li>`).join('')}</ul></div>`
    : '';
  const opRows = ops.map(op => {
    const opWarns = Array.isArray(op.warnings) && op.warnings.length
      ? `<div class="postrun-op-warns">${op.warnings.map(w => `<span class="badge warn">${esc(capitalizeSentence(w))}</span>`).join('')}</div>`
      : '';
    return `<tr>
      <td class="no-wrap"><strong>${esc(op.name || 'Operation')}</strong></td>
      <td class="mono no-wrap">${op.tool ? `T${esc(op.tool)}` : '—'}<div class="fine mono">${esc(op.tool_signature || '')}</div></td>
      <td class="mono no-wrap">${op.predicted_peak_power_w ? `${Math.round(op.predicted_peak_power_w)} W` : '—'}</td>
      <td class="mono no-wrap">${op.matched_samples ? `${Math.round(op.measured_p95_load_pct || 0)}%` : '—'}</td>
      <td class="mono no-wrap">${op.measured_peak_chatter_index ? Math.round(op.measured_peak_chatter_index) : '—'}</td>
      <td>${bottleneckBadge(op.bottleneck)}</td>
      <td>${esc(op.recommendation || '')}${opWarns}</td>
    </tr>`;
  }).join('');
  const isApplied = p => !!(appliedCalibrations && appliedCalibrations[`${report.job_id}:${p.tool_signature}`]);
  const allApplied = props.length > 0 && props.every(isApplied);
  const propRows = props.map((p, idx) => {
    const applied = isApplied(p);
    const prevKc = Number(p.previous_kc11_scale || 1).toFixed(2);
    const nextKc = Number(p.proposed?.kc11_scale || 1).toFixed(2);
    return `<li class="postrun-cal-item">
      <div class="postrun-cal-meta">
        <strong class="mono">${esc(p.tool_signature)}</strong>
        <span class="mono">Kc11 ${prevKc}× → ${nextKc}×</span>
        ${bottleneckBadge(p.bottleneck)}
        ${p.rationale ? `<span class="fine">${esc(p.rationale)}</span>` : ''}
      </div>
      <div class="actions">
        <button type="button" class="${applied ? 'quiet' : 'secondary'}" data-action="apply-calibration" data-proposal-index="${idx}" ${applied ? 'disabled' : ''}>${applied ? 'Applied ✓' : 'Apply calibration'}</button>
      </div>
    </li>`;
  }).join('');
  const propSummary = props.length
    ? `<div class="postrun-cal-section section-space">
        <div class="postrun-cal-head">
          <strong>Calibration proposals (${props.length})</strong>
          ${props.length > 1 ? `<button type="button" class="${allApplied ? 'quiet' : ''}" data-action="apply-all-calibrations" ${allApplied ? 'disabled' : ''}>${allApplied ? 'All applied ✓' : 'Apply all'}</button>` : ''}
        </div>
        <ul class="postrun-cal-list">${propRows}</ul>
      </div>`
    : '';
  return `<div class="postrun-scorecard section-space" id="postrun-scorecard">
    <div class="postrun-head">
      <div>
        <h4>Post-Run Physics Scorecard</h4>
        <span class="fine">Material: <strong class="mono">${esc(report.material || 'aluminum_6061')}</strong>${report.simulation_available ? ' · Line-aligned against CutSim' : ' · Telemetry-only (program unavailable)'}</span>
      </div>
      ${flagBadges.length ? `<div class="actions">${flagBadges.join('')}</div>` : ''}
    </div>
    <div class="postrun-kpi-strip">
      ${kpis.map(([k, v]) => `<div class="postrun-kpi"><span class="fine">${esc(k)}</span><strong class="mono">${esc(v)}</strong></div>`).join('')}
    </div>
    ${warningsBox}
    ${ops.length ? `<div class="table-wrap section-space"><table class="compact-table postrun-table"><thead><tr><th>Operation</th><th>Tool / Signature</th><th>Pred. Power</th><th>Meas. P95</th><th>Chatter</th><th>Bottleneck</th><th>Guidance</th></tr></thead><tbody>${opRows}</tbody></table></div>` : '<p class="fine section-space">No cut operations were matched in this flight recording.</p>'}
    ${propSummary}
  </div>`;
}

function formatMediaBytes(bytes) {
  const n = Number(bytes) || 0;
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  if (n >= 1024) return `${Math.round(n / 1024)} KB`;
  return `${n} B`;
}

function formatMediaDur(sec) {
  const s = Math.max(0, Math.round(Number(sec) || 0));
  const m = Math.floor(s / 60);
  const rem = s % 60;
  return m > 0 ? `${m}m ${String(rem).padStart(2, '0')}s` : `${rem}s`;
}

function resolveReplayAcousticContext(selectedRec, activeSeg, toolLibrary) {
  const samples = Array.isArray(selectedRec?.samples) ? selectedRec.samples : [];
  const acoustics = Array.isArray(selectedRec?.acoustic_samples) ? selectedRec.acoustic_samples : [];
  const toolsSnap = Array.isArray(selectedRec?.tools_snapshot) && selectedRec.tools_snapshot.length
    ? selectedRec.tools_snapshot
    : (Array.isArray(toolLibrary) ? toolLibrary : []);

  const startLine = activeSeg?.start_line || 0;
  const endLine = activeSeg?.end_line || 0;
  const inSeg = line => !startLine || !endLine || (line >= startLine && line <= endLine);

  let toolNum = activeSeg?.active_tool || 0;
  let rpmSum = 0;
  let rpmCount = 0;
  for (const s of samples) {
    if (!inSeg(s.line_number || 0)) continue;
    if (!toolNum && s.active_tool > 0) toolNum = s.active_tool;
    const r = Number(s.spindle_rpm) || Number(s.target_rpm) || 0;
    if (r >= 500) {
      rpmSum += r;
      rpmCount++;
    }
  }
  const rpm = rpmCount > 0 ? Math.round(rpmSum / rpmCount) : (Math.round(Number(selectedRec?.peak_rpm) || 12000));
  const toolDef = toolsSnap.find(t => Number(t.number) === Number(toolNum));
  const flutes = Math.max(1, Number(toolDef?.flutes) || 2);
  const toothHz = (rpm * flutes) / 60;

  let peakChatterHz = 0;
  let peakChatterIndex = 0;
  for (const a of acoustics) {
    if (!inSeg(a.line_number || 0)) continue;
    if ((Number(a.chatter_index) || 0) > peakChatterIndex) {
      peakChatterIndex = Number(a.chatter_index) || 0;
      peakChatterHz = Number(a.peak_chatter_hz) || 0;
    }
  }
  if (!peakChatterHz && !activeSeg && Number(selectedRec?.dominant_chatter_hz) > 0) {
    peakChatterHz = Number(selectedRec.dominant_chatter_hz);
    peakChatterIndex = Number(selectedRec.peak_chatter_index) || 0;
  }
  return { rpm, flutes, toothHz, peakChatterHz, peakChatterIndex };
}

function recordedMediaMarkup(selectedRec, selectedSeg = 0, useAuthBlob = false, toolLibrary = [], audioFilter = 'raw', audioNoiseReductionDB = null, timelapseOpts = null) {
  const media = selectedRec?.media;
  const timelapses = Array.isArray(media?.timelapses) ? media.timelapses : [];
  if (!media || (!(media.video_bytes > 0) && !(media.audio_bytes > 0) && !timelapses.length)) return '';
  const jobId = encodeURIComponent(selectedRec.job_id);
  const segs = Array.isArray(media.segments) ? media.segments : [];
  const isSplit = !!media.split_by_operation && segs.length > 1;
  const activeSegIdx = isSplit
    ? (segs.some(s => s.index === selectedSeg) ? selectedSeg : segs[0].index)
    : -1;
  const activeSeg = isSplit ? segs.find(s => s.index === activeSegIdx) : null;
  const segQuery = isSplit ? `?seg=${encodeURIComponent(activeSegIdx)}` : '';
  const hasVid = isSplit ? !!(activeSeg?.video_bytes > 0) : !!(media.video_bytes > 0);
  const hasAud = isSplit ? !!(activeSeg?.audio_bytes > 0) : !!(media.audio_bytes > 0);
  const hasAnyVideo = !!(media.video_bytes > 0) || segs.some(s => (s.video_bytes > 0) || /\.mp4$/i.test(String(s.video_file || '')));
  const tlMode = timelapseOpts?.mode === 'passes' ? 'passes' : 'stepdowns';
  const tlGenerating = !!timelapseOpts?.generating;
  const tlGeneratingOther = !!timelapseOpts?.generatingOther;
  const tlVersion = Number(timelapseOpts?.version) || 0;
  const activeTlFile = timelapseOpts?.activeFile || '';
  const explicitTl = activeTlFile ? (timelapses.find(t => t.file === activeTlFile) || null) : null;
  const activeTl = explicitTl || ((!hasVid && !hasAud && timelapses.length) ? timelapses[0] : null);
  const isSpindle = audioFilter === 'spindle';
  const filterSuffix = segQuery ? '&filter=spindle' : '?filter=spindle';
  const rawVidUrl = `/telemetry/recordings/${jobId}/video${segQuery}`;
  const rawAudUrl = `/telemetry/recordings/${jobId}/audio${segQuery}`;
  const vidUrl = isSpindle ? `${rawVidUrl}${filterSuffix}` : rawVidUrl;
  const audUrl = isSpindle ? `${rawAudUrl}${filterSuffix}` : rawAudUrl;
  const tlBust = activeTl ? (activeTl.generated_at ? `?v=${encodeURIComponent(activeTl.generated_at)}` : (tlVersion ? `?v=${tlVersion}` : '')) : '';
  const tlUrl = activeTl ? `/flights/${jobId}/media/timelapse/${encodeURIComponent(activeTl.file)}${tlBust}` : '';
  const ac = resolveReplayAcousticContext(selectedRec, activeSeg, toolLibrary);

  const badges = [];
  if (media.video_bytes > 0) {
    badges.push(`<span class="badge neutral no-wrap">MP4${media.video_has_audio ? '+AAC' : ''} · ${esc(formatMediaBytes(media.video_bytes))}${media.video_fps ? ` · ${esc(media.video_fps)} fps` : ''}</span>`);
  }
  if (media.audio_bytes > 0) {
    badges.push(`<span class="badge neutral no-wrap">WAV · ${esc(formatMediaBytes(media.audio_bytes))} · 16 kHz</span>`);
  }

  const formatOpLabel = (s, idx) => {
    const rawName = String(s.operation_name || `Op ${s.index + 1}`).replaceAll('_', ' ');
    const meta = [];
    if (s.active_tool) meta.push(`T${s.active_tool}`);
    if (s.duration_sec) meta.push(formatMediaDur(s.duration_sec));
    const suffix = meta.length ? `  (${meta.join(' · ')})` : '';
    return `${idx + 1} / ${segs.length} — ${rawName}${suffix}`;
  };

  const opSelector = isSplit
    ? `<div class="flight-media-op-picker">
        <label for="flight-media-op-select" class="fine">Operation</label>
        <div class="flight-media-op-select-wrap">
          <select id="flight-media-op-select" aria-label="Select recorded operation">${segs.map((s, idx) => `<option value="${esc(s.index)}"${s.index === activeSegIdx ? ' selected' : ''}>${esc(formatOpLabel(s, idx))}</option>`).join('')}</select>
        </div>
      </div>`
    : '';

  const useBlobFetch = useAuthBlob || isSpindle;
  const mediaElement = activeTl
    ? `<video id="flight-media-player" class="flight-video-player" controls preload="metadata" data-timelapse-file="${esc(activeTl.file)}" ${useAuthBlob ? `data-auth-src="${esc(tlUrl)}"` : `src="${esc(tlUrl)}"`}></video>`
    : hasVid
      ? `<video id="flight-media-player" class="flight-video-player" controls preload="metadata" data-raw-src="${esc(rawVidUrl)}" ${useBlobFetch ? `data-auth-src="${esc(vidUrl)}"` : `src="${esc(vidUrl)}"`}></video>`
      : `<audio id="flight-media-player" class="flight-audio-player" controls preload="metadata" data-raw-src="${esc(rawAudUrl)}" ${useBlobFetch ? `data-auth-src="${esc(audUrl)}"` : `src="${esc(audUrl)}"`}></audio>`;

  const playerLabel = activeTl
    ? `Timelapse preview · ${esc(activeTl.name || (activeTl.mode === 'passes' ? 'Passes timelapse' : 'Stepdowns timelapse'))} · <span class="mono">${esc(activeTl.file)}</span>`
    : hasVid
      ? `Webcam + mic video${activeSeg?.video_file ? ` · <span class="mono">${esc(activeSeg.video_file)}</span>` : ''}`
      : `Microphone audio${activeSeg?.audio_file ? ` · <span class="mono">${esc(activeSeg.audio_file)}</span>` : ''}`;

  let nrCls = 'badge good mono no-wrap';
  let nrText = '';
  if (isSpindle) {
    if (audioNoiseReductionDB === 'error') {
      nrCls = 'badge warn no-wrap';
      nrText = 'Filter failed';
    } else if (audioNoiseReductionDB === 'raw-fallback') {
      nrCls = 'badge warn no-wrap';
      nrText = 'Raw video fallback · use Download WAV';
    } else if (Number.isFinite(Number(audioNoiseReductionDB)) && Number(audioNoiseReductionDB) > 0) {
      nrText = `Vacuum −${Number(audioNoiseReductionDB).toFixed(1)} dB`;
    } else {
      nrText = 'Filtered audio';
    }
  }
  const audioToggle = hasAud && !activeTl
    ? `<div class="flight-audio-filter-group">
        <div class="flight-audio-toggle" role="group" aria-label="Replay audio filter">
          <button type="button" class="quiet${!isSpindle ? ' is-active' : ''}" data-action="set-replay-audio-filter" data-filter="raw" aria-pressed="${!isSpindle ? 'true' : 'false'}">Audio (Raw)</button>
          <button type="button" class="quiet${isSpindle ? ' is-active' : ''}" data-action="set-replay-audio-filter" data-filter="spindle" aria-pressed="${isSpindle ? 'true' : 'false'}">Audio (Filtered)</button>
        </div>
        <span id="flight-media-nr-badge" class="${nrCls}"${nrText ? '' : ' hidden'}>${esc(nrText)}</span>
      </div>`
    : '';

  const downloadButtons = [
    hasVid ? `<button type="button" class="quiet" data-action="download-flight-mp4" data-job-id="${esc(selectedRec.job_id)}" data-seg-index="${esc(activeSegIdx)}">Download MP4</button>` : '',
    hasAud ? `<button type="button" class="quiet" data-action="download-flight-wav" data-job-id="${esc(selectedRec.job_id)}" data-seg-index="${esc(activeSegIdx)}">Download WAV</button>` : '',
  ].filter(Boolean).join('');

  const controlsRow = (opSelector || audioToggle || downloadButtons)
    ? `<div class="flight-media-controls">${opSelector}${audioToggle}${downloadButtons ? `<div class="actions">${downloadButtons}</div>` : ''}</div>`
    : '';

  const hasCutMedia = hasVid || hasAud;
  const backLabel = hasVid ? 'Back to cut video' : 'Back to cut audio';
  const timelapseItems = timelapses.length
    ? `<div class="flight-timelapse-list">${timelapses.map(tl => {
        const isViewing = !!(activeTl && activeTl.file === tl.file);
        const meta = [];
        if (Number.isFinite(tl.frame_count) && tl.frame_count > 0) meta.push(`${tl.frame_count}f`);
        if (Number.isFinite(tl.size_bytes) && tl.size_bytes > 0) meta.push(formatMediaBytes(tl.size_bytes));
        const label = `${tl.name || (tl.mode === 'passes' ? 'Passes' : 'Stepdowns')}${meta.length ? ` (${meta.join(' · ')})` : ''}`;
        const viewBtn = (isViewing && !hasCutMedia)
          ? ''
          : `<button type="button" class="quiet${isViewing ? ' is-active' : ''}" data-action="preview-flight-timelapse" data-job-id="${esc(selectedRec.job_id)}" data-file="${esc(tl.file)}" aria-pressed="${isViewing ? 'true' : 'false'}">${isViewing ? backLabel : 'View'}</button>`;
        return `<div class="flight-timelapse-item">
          <span class="badge neutral mono no-wrap">${esc(label)}</span>
          ${viewBtn}
          <button type="button" class="quiet" data-action="download-flight-timelapse" data-job-id="${esc(selectedRec.job_id)}" data-file="${esc(tl.file)}">Download</button>
        </div>`;
      }).join('')}</div>`
    : '';

  const tlBtnDisabled = tlGenerating || tlGeneratingOther;
  const tlBtnLabel = tlGenerating ? 'Generating timelapse…' : tlGeneratingOther ? 'Timelapse busy…' : 'Generate timelapse';
  const timelapseRow = (hasAnyVideo || timelapses.length)
    ? `<div id="flight-timelapse-bar" class="flight-timelapse-bar">
        ${hasAnyVideo ? `<div class="flight-timelapse-controls">
          <label for="flight-timelapse-mode" class="fine">Timelapse</label>
          <select id="flight-timelapse-mode" aria-label="Timelapse mode">
            <option value="stepdowns"${tlMode === 'stepdowns' ? ' selected' : ''}>Stepdowns</option>
            <option value="passes"${tlMode === 'passes' ? ' selected' : ''}>Passes</option>
          </select>
          <button type="button" class="secondary" data-action="generate-flight-timelapse" data-job-id="${esc(selectedRec.job_id)}" ${tlBtnDisabled ? 'disabled' : ''}>${tlBtnLabel}</button>
        </div>` : ''}
        ${timelapseItems}
      </div>`
    : '';

  return `<div class="flight-media-box section-space" id="flight-media-panel">
    <div class="flight-media-head">
      <div>
        <h4>Recorded Cut Playback &amp; Audio FFT</h4>
        <span class="fine">${activeSeg ? `${esc(activeSeg.operation_name || 'Operation')}${activeSeg.active_tool ? ` · T${esc(activeSeg.active_tool)}` : ''}${activeSeg.start_line ? ` · Lines ${esc(activeSeg.start_line)}–${esc(activeSeg.end_line || activeSeg.start_line)}` : ''}` : `Captured during active cutting${media.video_duration_sec ? ` · ${esc(formatMediaDur(media.video_duration_sec))}` : ''}`}</span>
      </div>
      <div class="actions">
        ${badges.join('')}
      </div>
    </div>
    ${controlsRow}
    ${timelapseRow}
    <div class="flight-media-grid">
      <div class="flight-media-card">
        <span class="fine">${playerLabel}</span>
        ${mediaElement}
      </div>
      <div class="flight-media-card flight-fft-card">
        <div class="flight-fft-head">
          <span class="fine">${activeTl ? 'Synchronized FFT (cut audio only)' : 'Synchronized FFT (0–4000 Hz)'}</span>
          <div class="flight-fft-pills">
            <span class="badge neutral mono no-wrap" id="flight-fft-tooth">fₜ ${Math.round(ac.toothHz)} Hz</span>
            <span class="badge neutral mono no-wrap" id="flight-fft-peak">${ac.peakChatterHz ? `Chatter ${Math.round(ac.peakChatterHz)} Hz` : 'Peak —'}</span>
            <span class="badge neutral mono no-wrap" id="flight-fft-rms">RMS —</span>
          </div>
        </div>
        ${activeTl
          ? '<p class="fine">Silent timelapse preview — return to cut video or audio for synchronized FFT playback.</p>'
          : `<canvas id="flight-fft-canvas" class="flight-fft-canvas" width="560" height="240" data-rpm="${esc(ac.rpm)}" data-flutes="${esc(ac.flutes)}" data-tooth-hz="${esc(ac.toothHz.toFixed(1))}" data-chatter-hz="${esc(ac.peakChatterHz.toFixed(1))}" data-chatter-index="${esc(ac.peakChatterIndex.toFixed(1))}"></canvas>`}
      </div>
    </div>
  </div>`;
}

export function attachReplayFFTMonitor(root = document, onTick = null) {
  const player = root.querySelector('#flight-media-player');
  const canvas = root.querySelector('#flight-fft-canvas');
  if (!player || !canvas) return () => {};

  const peakEl = root.querySelector('#flight-fft-peak');
  const rmsEl = root.querySelector('#flight-fft-rms');
  const toothHz = Number(canvas.dataset.toothHz) || 0;
  const recordedChatterHz = Number(canvas.dataset.chatterHz) || 0;
  const maxHz = 4000;

  let audioCtx = null;
  let analyser = null;
  let freqData = null;
  let timeData = null;
  let rafId = 0;
  let disposed = false;

  const drawSpectrum = (live) => {
    const ctx2d = canvas.getContext('2d');
    if (!ctx2d) return;
    const W = canvas.width;
    const H = canvas.height;
    const padL = 34;
    const padR = 10;
    const padT = 24;
    const padB = 22;
    const plotW = W - padL - padR;
    const plotH = H - padT - padB;

    ctx2d.clearRect(0, 0, W, H);
    ctx2d.fillStyle = '#0e0e11';
    ctx2d.fillRect(0, 0, W, H);

    // Subtle frequency and dB grid.
    ctx2d.strokeStyle = 'rgba(255,255,255,0.08)';
    ctx2d.lineWidth = 1;
    for (let i = 0; i <= 4; i++) {
      const y = padT + (plotH * i) / 4;
      ctx2d.beginPath();
      ctx2d.moveTo(padL, y);
      ctx2d.lineTo(W - padR, y);
      ctx2d.stroke();
    }
    ctx2d.fillStyle = '#9b968e';
    ctx2d.font = '10px ui-monospace, SFMono-Regular, Menlo, monospace';
    ctx2d.textAlign = 'center';
    for (let hz = 0; hz <= maxHz; hz += 1000) {
      const x = padL + (hz / maxHz) * plotW;
      ctx2d.beginPath();
      ctx2d.moveTo(x, padT);
      ctx2d.lineTo(x, H - padB);
      ctx2d.stroke();
      ctx2d.fillText(hz === 0 ? '0' : `${hz / 1000}k`, x, H - 6);
    }
    ctx2d.textAlign = 'right';
    ctx2d.fillText('-20', padL - 4, padT + 4);
    ctx2d.fillText('-60', padL - 4, padT + plotH * 0.5 + 4);
    ctx2d.fillText('-100', padL - 4, padT + plotH);

    // Highlight recorded chatter band if known from telemetry.
    if (recordedChatterHz >= 100 && recordedChatterHz <= maxHz) {
      const cx = padL + (recordedChatterHz / maxHz) * plotW;
      const bandW = Math.max(8, (110 / maxHz) * plotW);
      ctx2d.fillStyle = 'rgba(245, 158, 11, 0.16)';
      ctx2d.fillRect(cx - bandW / 2, padT, bandW, plotH);
      ctx2d.strokeStyle = 'rgba(245, 158, 11, 0.7)';
      ctx2d.setLineDash([3, 3]);
      ctx2d.beginPath();
      ctx2d.moveTo(cx, padT);
      ctx2d.lineTo(cx, padT + plotH);
      ctx2d.stroke();
      ctx2d.setLineDash([]);
    }

    // Tooth-passing frequency harmonic lines with staggered vertical lanes so labels never overlap.
    if (toothHz >= 40 && toothHz <= maxHz) {
      ctx2d.strokeStyle = 'rgba(56, 189, 248, 0.45)';
      ctx2d.fillStyle = '#7dd3fc';
      ctx2d.textAlign = 'center';
      let lane = 0;
      for (let k = 1; k <= 5; k++) {
        const hz = toothHz * k;
        if (hz > maxHz - 60) break;
        const x = padL + (hz / maxHz) * plotW;
        ctx2d.beginPath();
        ctx2d.moveTo(x, padT);
        ctx2d.lineTo(x, padT + plotH);
        ctx2d.stroke();
        const labelY = lane % 2 === 0 ? 11 : 21;
        ctx2d.fillText(`${k}×fₜ`, x, labelY);
        lane++;
      }
    }

    if (live && analyser && freqData && audioCtx) {
      analyser.getFloatFrequencyData(freqData);
      analyser.getFloatTimeDomainData(timeData);
      const nyquist = audioCtx.sampleRate / 2;
      const maxBin = Math.min(freqData.length - 1, Math.floor((maxHz / nyquist) * freqData.length));

      let sumSq = 0;
      for (let i = 0; i < timeData.length; i++) sumSq += timeData[i] * timeData[i];
      const rms = Math.sqrt(sumSq / Math.max(1, timeData.length));
      const rmsDB = 20 * Math.log10(Math.max(rms, 1e-6));

      let bestHz = 0;
      let bestDB = -120;
      const grad = ctx2d.createLinearGradient(0, padT, 0, padT + plotH);
      grad.addColorStop(0, 'rgba(255, 138, 54, 0.55)');
      grad.addColorStop(1, 'rgba(255, 138, 54, 0.04)');

      ctx2d.beginPath();
      ctx2d.moveTo(padL, padT + plotH);
      for (let b = 1; b <= maxBin; b++) {
        const hz = (b / freqData.length) * nyquist;
        const db = Number.isFinite(freqData[b]) ? Math.max(-100, Math.min(-20, freqData[b])) : -100;
        const norm = (db + 100) / 80;
        const x = padL + (hz / maxHz) * plotW;
        const y = padT + plotH * (1 - norm);
        ctx2d.lineTo(x, y);
        if (hz >= 120 && db > bestDB) {
          bestDB = db;
          bestHz = hz;
        }
      }
      ctx2d.lineTo(padL + plotW, padT + plotH);
      ctx2d.closePath();
      ctx2d.fillStyle = grad;
      ctx2d.fill();

      ctx2d.beginPath();
      for (let b = 1; b <= maxBin; b++) {
        const hz = (b / freqData.length) * nyquist;
        const db = Number.isFinite(freqData[b]) ? Math.max(-100, Math.min(-20, freqData[b])) : -100;
        const norm = (db + 100) / 80;
        const x = padL + (hz / maxHz) * plotW;
        const y = padT + plotH * (1 - norm);
        if (b === 1) ctx2d.moveTo(x, y);
        else ctx2d.lineTo(x, y);
      }
      ctx2d.strokeStyle = '#ff8a36';
      ctx2d.lineWidth = 1.6;
      ctx2d.stroke();

      if (peakEl) peakEl.textContent = bestHz > 0 ? `Peak ${Math.round(bestHz)} Hz` : 'Peak —';
      if (rmsEl) rmsEl.textContent = `${rmsDB.toFixed(0)} dB`;
      return;
    }

    // Idle baseline when paused.
    ctx2d.fillStyle = 'rgba(210, 206, 200, 0.65)';
    ctx2d.font = '12px system-ui, -apple-system, sans-serif';
    ctx2d.textAlign = 'center';
    ctx2d.fillText('Press Play on the video to view synchronized live audio FFT', padL + plotW / 2, padT + plotH / 2 + 4);
  };

  const ensureAudioGraph = () => {
    if (audioCtx) return true;
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return false;
    try {
      audioCtx = new AC();
      const src = audioCtx.createMediaElementSource(player);
      analyser = audioCtx.createAnalyser();
      analyser.fftSize = 2048;
      analyser.smoothingTimeConstant = 0.72;
      src.connect(analyser);
      analyser.connect(audioCtx.destination);
      freqData = new Float32Array(analyser.frequencyBinCount);
      timeData = new Float32Array(analyser.fftSize);
      return true;
    } catch {
      return false;
    }
  };

  const tick = () => {
    if (disposed || player.paused || player.ended) {
      rafId = 0;
      return;
    }
    drawSpectrum(true);
    if (typeof onTick === 'function') onTick();
    rafId = requestAnimationFrame(tick);
  };

  const onPlay = () => {
    if (ensureAudioGraph() && audioCtx?.state === 'suspended') {
      audioCtx.resume().catch(() => {});
    }
    if (!rafId) rafId = requestAnimationFrame(tick);
  };
  const onStop = () => {
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = 0;
    }
  };

  player.addEventListener('play', onPlay);
  player.addEventListener('pause', onStop);
  player.addEventListener('ended', onStop);
  drawSpectrum(false);

  return () => {
    disposed = true;
    onStop();
    player.removeEventListener('play', onPlay);
    player.removeEventListener('pause', onStop);
    player.removeEventListener('ended', onStop);
    if (audioCtx) {
      audioCtx.close().catch(() => {});
      audioCtx = null;
    }
  };
}

export function attachReplayControllers(root = document, selectedRec = null, options = {}) {
  const panel = root.querySelector('#tele-replay-panel');
  if (!panel || !selectedRec) return () => {};

  const {
    selectedMediaSeg = 0,
    pendingSeek = null,
    onPendingSeekConsumed = null,
    onSelectSegment = null,
  } = options;

  const timeline = buildReplayTimeline(selectedRec, selectedMediaSeg);
  const player = panel.querySelector('#flight-media-player');
  const isTimelapsePlayer = !!player?.dataset?.timelapseFile;
  const chartWraps = Array.from(panel.querySelectorAll('.tele-svg-wrap[data-replay-chart]'));
  const readoutEl = panel.querySelector('#replay-scrub-readout');

  const valEls = {
    rpm: panel.querySelector('[data-replay-val="rpm"]'),
    load: panel.querySelector('[data-replay-val="load"]'),
    temp: panel.querySelector('[data-replay-val="temp"]'),
    feed: panel.querySelector('[data-replay-val="feed"]'),
  };
  const badgeEls = {
    rpmTarget: panel.querySelector('[data-replay-badge="rpm-target"]'),
    loadPWM: panel.querySelector('[data-replay-badge="load-pwm"]'),
    tempLimit: panel.querySelector('[data-replay-badge="temp-limit"]'),
    feedRate: panel.querySelector('[data-replay-badge="feed-rate"]'),
  };

  const chartMeta = chartWraps.map(wrap => ({
    wrap,
    id: wrap.dataset.replayChart,
    min: Number(wrap.dataset.min) || 0,
    max: Number(wrap.dataset.max) || 100,
    padX: Number(wrap.dataset.padX) || 4,
    padY: Number(wrap.dataset.padY) || 8,
    W: Number(wrap.dataset.w) || 320,
    H: Number(wrap.dataset.h) || 84,
    line: wrap.querySelector('.tele-scrub-line'),
    dot: wrap.querySelector('.tele-scrub-dot'),
  }));

  const findNearestSampleIndex = frac => {
    const fracs = timeline.xFracs;
    const inGap = timeline.sampleInGap;
    const n = fracs.length;
    if (!n) return -1;
    let bestIdx = -1;
    let bestDist = Infinity;
    for (let i = 0; i < n; i++) {
      if (inGap && inGap[i]) continue;
      const d = Math.abs(fracs[i] - frac);
      if (d < bestDist) {
        bestDist = d;
        bestIdx = i;
      }
    }
    return bestIdx >= 0 ? bestIdx : 0;
  };

  const effectiveMediaDuration = () => {
    if (player && Number.isFinite(player.duration) && player.duration > 0) return player.duration;
    if (timeline.activeSegEntry && timeline.activeSegEntry.durationSec > 0) return timeline.activeSegEntry.durationSec;
    if (timeline.media?.video_duration_sec > 0) return timeline.media.video_duration_sec;
    if (timeline.media?.audio_duration_sec > 0) return timeline.media.audio_duration_sec;
    return 0;
  };

  const videoTimeToChartFrac = sec => {
    const dur = effectiveMediaDuration();
    if (timeline.isSplit && timeline.activeSegEntry) {
      const entry = timeline.activeSegEntry;
      const denom = dur > 0 ? dur : Math.max(0.01, entry.durationSec);
      const local = clamp01(sec / denom);
      return clamp01(entry.startFrac + local * (entry.endFrac - entry.startFrac));
    }
    if (timeline.segments.length > 0) {
      for (const entry of timeline.segments) {
        const endSec = entry.offsetSec + Math.max(0.01, entry.durationSec);
        if (sec >= entry.offsetSec - 0.05 && sec <= endSec + 0.05) {
          const local = clamp01((sec - entry.offsetSec) / Math.max(0.01, entry.durationSec));
          return clamp01(entry.startFrac + local * (entry.endFrac - entry.startFrac));
        }
      }
    }
    if (dur > 0) return clamp01(sec / dur);
    return 0;
  };

  const chartFracToMediaTarget = frac => {
    const f = clamp01(frac);
    const dur = effectiveMediaDuration();
    if (timeline.gapAtXFrac && timeline.gapAtXFrac(f)) {
      return { kind: 'gap' };
    }
    if (timeline.isSplit && timeline.segments.length > 0) {
      const eps = 0.004;
      // Prefer the active segment when clicking right on its edge.
      if (timeline.activeSegEntry) {
        const a = timeline.activeSegEntry;
        if (f >= a.startFrac - eps && f <= a.endFrac + eps) {
          const span = Math.max(1e-6, a.endFrac - a.startFrac);
          const local = clamp01((f - a.startFrac) / span);
          const segDur = dur > 0 ? dur : Math.max(0.01, a.durationSec);
          return { kind: 'active', entry: a, sec: local * segDur };
        }
      }
      for (const entry of timeline.segments) {
        if (f >= entry.startFrac - eps && f <= entry.endFrac + eps) {
          const span = Math.max(1e-6, entry.endFrac - entry.startFrac);
          const local = clamp01((f - entry.startFrac) / span);
          return { kind: 'other', entry, sec: local * Math.max(0.01, entry.durationSec) };
        }
      }
      return { kind: 'gap' };
    }
    if (timeline.segments.length > 0) {
      const eps = 0.008;
      for (const entry of timeline.segments) {
        if (f >= entry.startFrac - eps && f <= entry.endFrac + eps) {
          const span = Math.max(1e-6, entry.endFrac - entry.startFrac);
          const local = clamp01((f - entry.startFrac) / span);
          return { kind: 'active', entry, sec: entry.offsetSec + local * Math.max(0.01, entry.durationSec) };
        }
      }
      return { kind: 'gap' };
    }
    if (dur > 0) return { kind: 'active', entry: null, sec: f * dur };
    return { kind: 'none' };
  };

  let currentFrac = timeline.activeSegEntry ? timeline.activeSegEntry.startFrac : (timeline.hasMedia ? 0 : 1);
  let dragging = false;
  let ignoreVideoUntil = 0;

  const sampleValueForChart = (s, id) => {
    if (!s) return NaN;
    if (id === 'rpm') return Number.isFinite(s.spindle_rpm) ? s.spindle_rpm : NaN;
    if (id === 'load') return sampleLoadPct(s);
    if (id === 'temp') return s.spindle_temp_c != null && Number.isFinite(s.spindle_temp_c) ? s.spindle_temp_c : NaN;
    if (id === 'feed') return Number.isFinite(s.feed_override_pct) ? s.feed_override_pct : NaN;
    return NaN;
  };

  const renderScrubAtFrac = (frac, noteText = '') => {
    currentFrac = clamp01(frac);
    const hitGap = timeline.gapAtXFrac ? timeline.gapAtXFrac(currentFrac) : null;
    const idx = findNearestSampleIndex(currentFrac);
    const s = idx >= 0 ? timeline.samples[idx] : null;
    const pctInt = Math.round(currentFrac * 100);

    for (const cm of chartMeta) {
      const usableW = cm.W - cm.padX * 2;
      const usableH = cm.H - cm.padY * 2;
      const x = cm.padX + currentFrac * usableW;
      const xStr = x.toFixed(1);
      if (cm.line) {
        cm.line.setAttribute('x1', xStr);
        cm.line.setAttribute('x2', xStr);
      }
      if (cm.dot) {
        const val = hitGap ? NaN : sampleValueForChart(s, cm.id);
        if (Number.isFinite(val)) {
          const span = Math.max(1e-6, cm.max - cm.min);
          const norm = clamp01((val - cm.min) / span);
          const y = cm.padY + usableH * (1 - norm);
          const rect = cm.wrap.getBoundingClientRect();
          const rx = rect.width > 10 ? (3.8 * cm.W) / rect.width : 2.2;
          const ry = rect.height > 10 ? (3.8 * cm.H) / rect.height : 3.8;
          cm.dot.setAttribute('cx', xStr);
          cm.dot.setAttribute('cy', y.toFixed(1));
          cm.dot.setAttribute('rx', rx.toFixed(2));
          cm.dot.setAttribute('ry', ry.toFixed(2));
          cm.dot.setAttribute('opacity', '1');
        } else {
          cm.dot.setAttribute('opacity', '0');
        }
      }
      cm.wrap.setAttribute('aria-valuenow', String(pctInt));
    }

    if (hitGap) {
      if (valEls.rpm) valEls.rpm.innerHTML = '0 <small>RPM</small>';
      if (badgeEls.rpmTarget) badgeEls.rpmTarget.textContent = 'Spindle off';
      if (valEls.load) valEls.load.textContent = '0%';
      if (badgeEls.loadPWM) badgeEls.loadPWM.hidden = true;
      if (badgeEls.feedRate) badgeEls.feedRate.textContent = 'Paused';
    } else if (s) {
      if (valEls.rpm) {
        valEls.rpm.innerHTML = `${Number.isFinite(s.spindle_rpm) ? Math.round(s.spindle_rpm) : '—'} <small>RPM</small>`;
      }
      if (badgeEls.rpmTarget) {
        badgeEls.rpmTarget.textContent = Number.isFinite(s.target_rpm) ? `Target ${Math.round(s.target_rpm)}` : 'Target —';
      }
      const lv = sampleLoadPct(s);
      const loadNum = Number.isFinite(lv) ? Math.round(lv) : null;
      if (valEls.load) {
        valEls.load.textContent = loadNum != null ? `${loadNum}%` : 'N/A';
      }
      if (badgeEls.loadPWM) {
        if (Number.isFinite(s.delta_pwm)) {
          const cls = loadNum == null ? 'neutral' : loadNum >= 80 ? 'bad' : loadNum >= 65 ? 'warn' : 'neutral';
          badgeEls.loadPWM.hidden = false;
          badgeEls.loadPWM.className = `badge ${cls} mono`;
          badgeEls.loadPWM.textContent = `ΔPWM +${(s.delta_pwm * 100).toFixed(0)}%`;
        } else {
          badgeEls.loadPWM.hidden = true;
        }
      }
      if (valEls.temp) {
        valEls.temp.textContent = s.spindle_temp_c != null && Number.isFinite(s.spindle_temp_c)
          ? `${s.spindle_temp_c.toFixed(1)} °C`
          : 'N/A';
      }
      if (badgeEls.tempLimit) {
        const maxT = Number(badgeEls.tempLimit.dataset.maxTemp) || 65;
        const hot = s.spindle_temp_c != null && Number.isFinite(s.spindle_temp_c) && s.spindle_temp_c >= maxT;
        badgeEls.tempLimit.className = `badge ${hot ? 'bad' : 'neutral'}`;
      }
      if (valEls.feed) {
        valEls.feed.textContent = Number.isFinite(s.feed_override_pct) ? `${Math.round(s.feed_override_pct)}%` : '—';
      }
      if (badgeEls.feedRate) {
        badgeEls.feedRate.textContent = Number.isFinite(s.feed_mm_min) ? `${Math.round(s.feed_mm_min)} mm/min` : 'Idle';
      }
    }

    if (readoutEl) {
      if (hitGap) {
        readoutEl.textContent = `Break · ${formatCompactDuration(hitGap.durationSec)} · ${hitGap.label}`;
      } else {
        const parts = [];
        if (timeline.useTimestamps) {
          const hasBreaks = timeline.gaps && timeline.gaps.length > 0;
          const elapsedSec = hasBreaks
            ? timeline.xFracToActiveElapsedSec(currentFrac)
            : (currentFrac * timeline.tSpan) / 1000;
          const totalSec = hasBreaks ? timeline.activeTotalSec : (timeline.tSpan / 1000);
          parts.push(`${formatElapsedClock(elapsedSec)} / ${formatElapsedClock(totalSec)}${hasBreaks ? ' cut' : ''}`);
        } else if (timeline.samples.length > 0 && idx >= 0) {
          parts.push(`Sample ${idx + 1}/${timeline.samples.length}`);
        }
        if (s?.line_number > 0) parts.push(`Line ${s.line_number}`);
        if (s?.active_tool > 0) parts.push(`T${s.active_tool}`);
        if (noteText) {
          parts.push(noteText);
        } else if (timeline.segments.length > 0) {
          const hit = timeline.segments.find(e => currentFrac >= e.startFrac - 0.008 && currentFrac <= e.endFrac + 0.008);
          if (hit) parts.push(hit.name);
        }
        readoutEl.textContent = parts.join(' · ') || '—';
      }
    }
  };

  const syncFromVideo = () => {
    if (!player || isTimelapsePlayer || dragging || performance.now() < ignoreVideoUntil) return;
    const frac = videoTimeToChartFrac(player.currentTime || 0);
    renderScrubAtFrac(frac);
  };

  const seekVideoFromChart = (frac, allowSegmentSwitch) => {
    const target = chartFracToMediaTarget(frac);
    if (!player || isTimelapsePlayer || target.kind === 'none') {
      renderScrubAtFrac(frac);
      return;
    }
    if (target.kind === 'gap') {
      if (!player.paused) player.pause();
      renderScrubAtFrac(frac, 'Paused (spindle off / tool change)');
      return;
    }
    if (target.kind === 'other') {
      renderScrubAtFrac(frac, target.entry.name);
      if (allowSegmentSwitch && typeof onSelectSegment === 'function') {
        const wasPlaying = !player.paused && !player.ended;
        onSelectSegment(target.entry.index, target.sec, wasPlaying);
      }
      return;
    }
    renderScrubAtFrac(frac, target.entry?.name || '');
    const dur = Number.isFinite(player.duration) && player.duration > 0 ? player.duration : target.sec;
    const clampedSec = Math.max(0, Math.min(dur, target.sec));
    ignoreVideoUntil = performance.now() + 180;
    try {
      if (Math.abs((player.currentTime || 0) - clampedSec) > 0.02) {
        player.currentTime = clampedSec;
      }
    } catch {
      // Media metadata may not be loaded yet.
    }
  };

  const pointerEventToFrac = (cm, evt) => {
    const rect = cm.wrap.getBoundingClientRect();
    if (!rect || rect.width <= 0) return currentFrac;
    const padPx = (cm.padX / cm.W) * rect.width;
    const usablePx = Math.max(1, rect.width - padPx * 2);
    return clamp01((evt.clientX - rect.left - padPx) / usablePx);
  };

  const cleanups = [];
  for (const cm of chartMeta) {
    let activePointerId = null;
    const onPointerDown = evt => {
      if (evt.button !== 0 && evt.pointerType === 'mouse') return;
      activePointerId = evt.pointerId;
      dragging = true;
      cm.wrap.setPointerCapture?.(evt.pointerId);
      const frac = pointerEventToFrac(cm, evt);
      seekVideoFromChart(frac, false);
    };
    const onPointerMove = evt => {
      if (!dragging || activePointerId !== evt.pointerId) return;
      const frac = pointerEventToFrac(cm, evt);
      seekVideoFromChart(frac, false);
    };
    const finishPointer = evt => {
      if (activePointerId !== evt.pointerId) return;
      activePointerId = null;
      dragging = false;
      cm.wrap.releasePointerCapture?.(evt.pointerId);
      const frac = pointerEventToFrac(cm, evt);
      seekVideoFromChart(frac, true);
    };
    const handleKeyDown = evt => {
      const step = evt.shiftKey ? 0.1 : 0.02;
      let next = null;
      if (evt.key === 'ArrowLeft') next = currentFrac - step;
      else if (evt.key === 'ArrowRight') next = currentFrac + step;
      else if (evt.key === 'Home') next = 0;
      else if (evt.key === 'End') next = 1;
      if (next == null) return;
      evt.preventDefault();
      seekVideoFromChart(clamp01(next), true);
    };

    cm.wrap.addEventListener('pointerdown', onPointerDown);
    cm.wrap.addEventListener('pointermove', onPointerMove);
    cm.wrap.addEventListener('pointerup', finishPointer);
    cm.wrap.addEventListener('pointercancel', finishPointer);
    cm.wrap.addEventListener('keydown', handleKeyDown);
    cleanups.push(() => {
      cm.wrap.removeEventListener('pointerdown', onPointerDown);
      cm.wrap.removeEventListener('pointermove', onPointerMove);
      cm.wrap.removeEventListener('pointerup', finishPointer);
      cm.wrap.removeEventListener('pointercancel', finishPointer);
      cm.wrap.removeEventListener('keydown', handleKeyDown);
    });
  }

  let applyPendingDone = false;
  const applyPendingSeek = () => {
    if (applyPendingDone || !pendingSeek || !player) return;
    const seekableReady = player.seekable && player.seekable.length > 0;
    if (player.readyState < 1 || (!seekableReady && player.readyState < 2)) return;
    applyPendingDone = true;
    const dur = Number.isFinite(player.duration) && player.duration > 0 ? player.duration : pendingSeek.sec;
    const targetSec = Math.max(0, Math.min(dur, Number(pendingSeek.sec) || 0));
    ignoreVideoUntil = performance.now() + 250;
    try {
      player.currentTime = targetSec;
    } catch {
      // Ignore seek failure if stream not seekable yet.
    }
    renderScrubAtFrac(videoTimeToChartFrac(targetSec));
    if (typeof onPendingSeekConsumed === 'function') onPendingSeekConsumed();
    if (pendingSeek.autoplay) {
      player.play().catch(() => {});
    }
  };

  if (player && !isTimelapsePlayer) {
    const onReady = () => {
      if (pendingSeek && !applyPendingDone) {
        applyPendingSeek();
        return;
      }
      syncFromVideo();
    };
    player.addEventListener('loadedmetadata', onReady);
    player.addEventListener('loadeddata', onReady);
    player.addEventListener('canplay', onReady);
    player.addEventListener('timeupdate', syncFromVideo);
    player.addEventListener('seeked', syncFromVideo);
    cleanups.push(() => {
      player.removeEventListener('loadedmetadata', onReady);
      player.removeEventListener('loadeddata', onReady);
      player.removeEventListener('canplay', onReady);
      player.removeEventListener('timeupdate', syncFromVideo);
      player.removeEventListener('seeked', syncFromVideo);
    });
    if (player.readyState >= 1) {
      applyPendingSeek();
    }
  }

  // Initial scrub placement: align to pending seek or active clip start.
  if (pendingSeek && player && !isTimelapsePlayer) {
    renderScrubAtFrac(videoTimeToChartFrac(Number(pendingSeek.sec) || 0));
  } else {
    renderScrubAtFrac(currentFrac);
  }

  const disposeFFT = isTimelapsePlayer ? () => {} : attachReplayFFTMonitor(panel, syncFromVideo);

  return () => {
    disposeFFT();
    for (const fn of cleanups) fn();
  };
}

export function flightReplayMarkup(selectedRec, wd, { date, time, postRunReport = null, selectedMediaSeg = 0, useAuthBlob = false, toolLibrary = [], appliedCalibrations = null, savedCalCount = null, audioFilter = 'raw', audioNoiseReductionDB = null, timelapseMode = 'stepdowns', generatingTimelapse = false, generatingTimelapseOther = false, activeTimelapseFile = '', timelapseVersion = 0 }) {
  if (!selectedRec) return '';
  const recSamples = Array.isArray(selectedRec.samples) ? selectedRec.samples : [];
  const recAlerts = Array.isArray(selectedRec.alerts) ? selectedRec.alerts : [];
  const replayState = { telemetry: { samples: recSamples, alerts: recAlerts, watchdog: wd || {} }, status: null };
  const replayTimeline = buildReplayTimeline(selectedRec, selectedMediaSeg);
  const loadSummary = Number.isFinite(selectedRec.peak_load_pct) && selectedRec.peak_load_pct > 0
    ? ` · Peak load ${Math.round(selectedRec.peak_load_pct)}%${Number.isFinite(selectedRec.peak_delta_pwm) && selectedRec.peak_delta_pwm > 0 ? ` (ΔPWM +${(selectedRec.peak_delta_pwm * 100).toFixed(0)}%)` : ''}`
    : (Number.isFinite(selectedRec.peak_delta_pwm) && selectedRec.peak_delta_pwm > 0
      ? ` · Peak ΔPWM +${(selectedRec.peak_delta_pwm * 100).toFixed(0)}%`
      : '');
  const activeReport = postRunReport && postRunReport.job_id === selectedRec.job_id ? postRunReport : null;
  const showingTimelapse = !!activeTimelapseFile || (!replayTimeline.hasMedia && Array.isArray(selectedRec?.media?.timelapses) && selectedRec.media.timelapses.length > 0);
  const scrubHint = replayTimeline.hasMedia && !showingTimelapse
    ? 'Click or drag any chart to scrub telemetry and seek video'
    : 'Click or drag any chart to inspect telemetry across the run';
  return `<div class="tele-replay-box section-space" id="tele-replay-panel">
    <div class="panel-head">
      <div>
        <h3>Flight Replay · ${esc(selectedRec.job_name || selectedRec.job_id)}</h3>
        <span class="fine">${recSamples.length} recorded samples · ${esc(date(selectedRec.started_at))} → ${esc(date(selectedRec.ended_at))}${esc(loadSummary)}</span>
      </div>
      <div class="actions">
        <button type="button" class="secondary" data-action="analyze-flight-recording" data-job-id="${esc(selectedRec.job_id)}">${activeReport ? 'Refresh analysis' : 'Analyze run'}</button>
        <button type="button" class="secondary" data-action="download-debug-bundle" data-job-id="${esc(selectedRec.job_id)}">Debug bundle (.zip)</button>
        <button type="button" class="quiet" data-action="close-flight-recording">Close replay</button>
      </div>
    </div>
    ${recSamples.length ? `<div class="tele-replay-scrubbar"><span class="fine">${esc(scrubHint)}</span><span class="badge neutral mono no-wrap" id="replay-scrub-readout">—</span></div>${telemetryChartsMarkup(replayState, 'replay', replayTimeline)}` : '<p class="fine">No per-sample telemetry points saved in this recording.</p>'}
    ${recordedMediaMarkup(selectedRec, selectedMediaSeg, useAuthBlob, toolLibrary, audioFilter, audioNoiseReductionDB, { mode: timelapseMode, generating: generatingTimelapse, generatingOther: generatingTimelapseOther, activeFile: activeTimelapseFile, version: timelapseVersion })}
    ${activeReport ? postRunScorecardMarkup(activeReport, { appliedCalibrations, savedCalCount, acousticSamples: selectedRec.acoustic_samples || [] }) : ''}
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

  const mp = state.mediaPolicy?.policy || { enabled: true, record_video: true, record_audio: true, spindle_active_only: true, split_by_operation: true, video_fps: 12, max_storage_mb: 10240 };

  return `<section class="panel machine-telemetry" id="machine-telemetry-panel" aria-labelledby="telemetry-title">
    <div class="panel-head">
      <div>
        <h2 id="telemetry-title">Live Telemetry &amp; Spindle Watchdog</h2>
        <p class="tele-sub">Real-time spindle RPM, load, thermal trend, feed override, and stall protection.</p>
      </div>
      <div class="actions">
        ${shadowTwinBadgeMarkup(state.shadowTwin)}
        <span id="tele-watchdog-badge" class="badge ${wdInfo.cls}">${esc(wdInfo.text)}</span>
        <span id="tele-sample-count" class="badge neutral">${(tele.samples || []).length} samples</span>
      </div>
    </div>

    <div id="tele-charts-live">${telemetryChartsMarkup(state, 'live')}</div>

    <details class="section-space" id="watchdog-config-details">
      <summary>Spindle watchdog &amp; A/V debug recording settings</summary>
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
      <form id="media-policy-form" class="section-space media-policy-form">
        <h3>Job debug bundle A/V recording</h3>
        <div class="media-policy-checks">
          <label class="inline-check">
            <input id="mp-enabled" name="enabled" type="checkbox" ${mp.enabled ? 'checked' : ''}>
            <span>Save webcam MP4 &amp; microphone WAV in job debug bundles</span>
          </label>
          <label class="inline-check">
            <input id="mp-spindle-only" name="spindle_active_only" type="checkbox" ${mp.spindle_active_only ? 'checked' : ''}>
            <span>Pause recording during tool changes &amp; spindle off</span>
          </label>
          <label class="inline-check">
            <input id="mp-split-op" name="split_by_operation" type="checkbox" ${mp.split_by_operation ? 'checked' : ''}>
            <span>Split recordings into separate files per operation</span>
          </label>
        </div>
        <div class="form-grid three">
          <div>
            <label for="mp-fps">Webcam FPS (1–30)</label>
            <input id="mp-fps" name="video_fps" type="number" min="1" max="30" step="1" value="${esc(mp.video_fps ?? 12)}" required>
          </div>
          <div>
            <label for="mp-cap">Retention cap (MB)</label>
            <input id="mp-cap" name="max_storage_mb" type="number" min="100" max="512000" step="256" value="${esc(mp.max_storage_mb ?? 10240)}" required>
          </div>
          <div class="vac-policy-submit">
            <button type="submit" class="secondary">Save media policy</button>
          </div>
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
