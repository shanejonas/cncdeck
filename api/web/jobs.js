import {sentenceCase,toolName,toolProgress,toolShortLabel,xyz} from './machining.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&':'&amp;', '<':'&lt;', '>':'&gt;', '"':'&quot;', "'":'&#39;'
}[c]));
const isPendingAction = (pa, action, id = '') =>
  !!pa && pa.action === action && (!id || !pa.id || String(pa.id) === String(id));

const transfers = ['created','uploading'];
const running = ['starting','running','tool_change_wait','paused','cancel_requested'];
const labels = {
  created:'Upload queued', uploading:'Uploading', ready:'Ready', starting:'Starting',
  running:'Running', tool_change_wait:'Waiting for tool', paused:'Paused',
  cancel_requested:'Canceling', completed:'Completed', failed:'Failed', halted:'Halted',
  canceled:'Canceled', unknown:'Result unknown',
};

export const jobName = job => job?.name || job?.file?.split('/').at(-1) || 'Program';
export const isActiveJobState = state => running.includes(state);
export const jobStateLabel = state => labels[state] || String(state || '').replaceAll('_', ' ');

function jobTimestampMs(job, rec = null) {
  return (
    (Date.parse(job?.updated_at || '') || 0) ||
    (Date.parse(job?.created_at || '') || 0) ||
    (Date.parse(rec?.ended_at || '') || 0) ||
    (Date.parse(rec?.started_at || '') || 0)
  );
}

function fileSize(bytes) {
  if (!Number.isFinite(bytes)) return '';
  return bytes < 1048576 ? (bytes/1024).toFixed(1)+' KiB' : (bytes/1048576).toFixed(1)+' MiB';
}

function formatRuntime(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return '';
  const total = Math.round(seconds);
  if (total < 60) return `${total}s`;
  const mins = Math.floor(total / 60);
  const secs = total % 60;
  if (mins < 60) return `${mins}m ${secs}s`;
  const hrs = Math.floor(mins / 60);
  return `${hrs}h ${String(mins % 60).padStart(2, '0')}m ${String(secs).padStart(2, '0')}s`;
}

export function resolveWaitingTool(job, setup, status) {
  const activeTool = status?.report?.tool?.[0];
  const targetTool = status?.report?.tool?.[2];
  const reportState = status?.report?.state;
  const req = Array.isArray(job?.required_tools) ? job.required_tools : [];
  const jobExpectsProbe = req.includes(999990);
  const targetAllowedForJob = n =>
    Number.isFinite(n) && n >= 0 && !(job?.state === 'tool_change_wait' && n === 999990 && !jobExpectsProbe);

  // During a live M6 tool change (state === 'Tool' or job.state === 'tool_change_wait'),
  // the controller reports the requested next tool in tool[2], while tool[0] (and any prior
  // completed cutter record in setup.cutter) still holds the previously installed tool.
  if (reportState === 'Tool' && targetAllowedForJob(targetTool)) {
    return targetTool;
  }
  if (job?.state === 'tool_change_wait') {
    if (targetAllowedForJob(targetTool) && targetTool !== activeTool) {
      return targetTool;
    }
    if (setup?.cutter?.state === 'tool_change_wait' && targetAllowedForJob(setup?.cutter?.result?.tool)) {
      return setup.cutter.result.tool;
    }
    if (req.length === 1 && targetAllowedForJob(req[0]) && req[0] !== activeTool) {
      return req[0];
    }
    return null;
  }
  const cutterWait = setup?.cutter?.state === 'tool_change_wait';
  if (cutterWait && setup?.cutter?.result?.tool != null) {
    return setup.cutter.result.tool;
  }
  if (Number.isFinite(targetTool) && targetTool >= 0) return targetTool;
  return null;
}

const lastJobProgress = new Map();

function formatCount(n) {
  return Number.isFinite(n) ? Math.round(n).toLocaleString() : '—';
}

function estimateJobMetrics(job, line, percent, elapsedSec) {
  const totalLines = Number.isFinite(job?.total_lines) && job.total_lines > 0 ? job.total_lines : 0;
  const estTotalSec = Number.isFinite(job?.estimated_seconds) && job.estimated_seconds > 0 ? job.estimated_seconds : 0;
  let cleanLine = Number.isFinite(line) && line >= 0 ? Math.round(line) : null;
  if (totalLines > 0 && cleanLine != null && cleanLine > totalLines && Number.isFinite(percent)) {
    cleanLine = Math.max(0, Math.min(totalLines, Math.round((percent / 100) * totalLines)));
  }
  const remainingLines = totalLines > 0 && cleanLine != null ? Math.max(0, totalLines - cleanLine) : null;

  let remSec = null;
  if (estTotalSec > 0 && Number.isFinite(elapsedSec) && elapsedSec > 0) {
    if (Number.isFinite(percent) && percent >= 3) {
      const rateRem = elapsedSec * (100 - percent) / percent;
      const modelRem = Math.max(0, estTotalSec * (1 - percent / 100));
      // Blend model estimate with observed pace as progress climbs.
      const weight = Math.min(0.85, percent / 25);
      remSec = rateRem * weight + modelRem * (1 - weight);
    } else {
      remSec = Math.max(0, estTotalSec - elapsedSec);
    }
  } else if (Number.isFinite(elapsedSec) && elapsedSec > 10 && Number.isFinite(percent) && percent >= 2) {
    remSec = elapsedSec * (100 - percent) / percent;
  } else if (estTotalSec > 0 && Number.isFinite(percent)) {
    remSec = Math.max(0, estTotalSec * (1 - percent / 100));
  }

  let nextTool = null;
  const schedule = Array.isArray(job?.tool_schedule) ? job.tool_schedule : [];
  if (cleanLine != null && schedule.length > 1) {
    let curIdx = -1;
    for (let i = 0; i < schedule.length; i++) {
      if (cleanLine <= schedule[i].end_line) {
        curIdx = i;
        break;
      }
    }
    if (curIdx >= 0 && curIdx + 1 < schedule.length) {
      const curSeg = schedule[curIdx];
      const nextSeg = schedule[curIdx + 1];
      let nextToolSec = null;
      const segSpan = Math.max(1, (curSeg.end_line || 0) - (curSeg.start_line || 0));
      const fracLeft = Math.max(0, Math.min(1, ((curSeg.end_line || 0) - cleanLine) / segSpan));
      if (Number.isFinite(curSeg.estimated_seconds) && curSeg.estimated_seconds > 0) {
        nextToolSec = curSeg.estimated_seconds * fracLeft;
      } else if (remSec != null && remainingLines != null && remainingLines > 0) {
        const linesToNext = Math.max(0, (nextSeg.start_line || 0) - cleanLine);
        nextToolSec = remSec * Math.min(1, linesToNext / remainingLines);
      }
      nextTool = {
        tool: nextSeg.tool,
        startLine: nextSeg.start_line,
        seconds: nextToolSec,
      };
    }
  }
  return { cleanLine, totalLines, remainingLines, elapsedSec, remSec, nextTool };
}

function verifyStageLabel(vp) {
  if (!vp) return 'Staging & verifying program…';
  if (vp.stage === 'uploading_sd') return 'Staging program to mill SD card…';
  if (vp.stage === 'checking_setup') return 'Checking machine state & safety…';
  if (vp.stage === 'starting_firmware') return 'Starting firmware playback…';
  if (vp.total_bytes > 0) {
    return `Verifying SD card copy (${fileSize(vp.bytes)} / ${fileSize(vp.total_bytes)})…`;
  }
  return 'Verifying program on SD card…';
}

function jobActions(job, waitingToolLabel, confirmingCutter = false, pendingAction = null) {
  const id=esc(job.id);
  const pausing = isPendingAction(pendingAction, 'pause-job', job.id);
  const resuming = isPendingAction(pendingAction, 'resume-job', job.id);
  const canceling = isPendingAction(pendingAction, 'cancel-job', job.id);
  const confirmLabel = confirmingCutter ? 'Confirming & probing TLO…' : `Confirm ${waitingToolLabel || 'tool'} installed`;
  const primary=job.state==='running'?`<button class="secondary" data-action="pause-job" data-id="${id}" ${pausing ? 'disabled' : ''}>${pausing ? esc(pendingAction.label || 'Pausing…') : 'Pause'}</button>`:
    job.state==='paused'?`<button data-action="resume-job" data-id="${id}" ${resuming ? 'disabled' : ''}>${resuming ? esc(pendingAction.label || 'Resuming…') : 'Resume'}</button>`:
    job.state==='tool_change_wait'?`<button data-action="finish-cutter" ${confirmingCutter ? 'disabled' : ''}>${esc(confirmLabel)}</button>`:'';
  const cancel=['running','paused','tool_change_wait'].includes(job.state)?
    `<button class="quiet" data-action="cancel-job" data-id="${id}" ${canceling ? 'disabled' : ''}>${canceling ? esc(pendingAction.label || 'Canceling…') : 'Cancel job'}</button>`:'';
  return `<div class="actions">${primary}<button class="danger" data-action="halt-machining">Halt</button>${cancel}</div>`;
}

export function updateJobProgress(status, jobs = null) {
  const report = status?.report;
  const rawLine = report?.progress?.[0];
  const rawPercent = report?.progress?.[1];
  const rawElapsed = report?.progress?.[2];
  const jobMap = new Map((Array.isArray(jobs) ? jobs : []).map(j => [j.id, j]));
  if (Array.isArray(jobs)) {
    for (const cachedId of [...lastJobProgress.keys()]) {
      const matched = jobMap.get(cachedId);
      if (!matched || !isActiveJobState(matched.state)) {
        lastJobProgress.delete(cachedId);
      }
    }
  }

  for (const section of document.querySelectorAll('[data-current-job]')) {
    const jobState = section.dataset.currentJob;
    const jobId = section.dataset.jobId || '';
    const job = jobId ? jobMap.get(jobId) : null;

    if (jobState === 'starting') {
      const vp = job?.verify_progress;
      const progress = section.querySelector('.job-progress');
      if (progress) {
        progress.hidden = false;
        const bar = progress.querySelector('progress');
        const txt = progress.querySelector('span');
        const pct = Number.isFinite(vp?.percent) ? Math.max(0, Math.min(100, vp.percent)) : 0;
        if (bar) bar.value = pct;
        if (txt) txt.textContent = `${Math.round(pct)}%`;
      }
      const meta = section.querySelector('.job-progress-meta');
      if (meta) {
        meta.hidden = false;
        meta.textContent = verifyStageLabel(vp);
      }
      continue;
    }

    const activeState = ['running', 'paused', 'tool_change_wait', 'sd_active'].includes(jobState);
    const liveValid = status?.connected && !status.stale && activeState &&
      ['Run', 'Pause', 'Hold', 'Wait', 'Tool'].includes(report?.state) &&
      Number.isFinite(rawPercent) && rawPercent >= 0 && rawPercent <= 100;

    if (liveValid && jobId) {
      const prev = lastJobProgress.get(jobId);
      // Hold monotonic line/percent across brief 0-value inter-op transitions.
      const line = Number.isFinite(rawLine) && rawLine > 0 ? rawLine : (prev?.line ?? rawLine ?? 0);
      const percent = rawPercent > 0 ? rawPercent : (prev?.percent ?? 0);
      const elapsedSec = Number.isFinite(rawElapsed) && rawElapsed > 0 ? rawElapsed : (prev?.elapsedSec ?? 0);
      lastJobProgress.set(jobId, { line, percent, elapsedSec });
    } else if (!activeState && jobId) {
      lastJobProgress.delete(jobId);
    }

    const cached = jobId ? lastJobProgress.get(jobId) : null;
    const displayPercent = liveValid
      ? (cached?.percent ?? rawPercent)
      : (activeState && cached ? cached.percent : null);
    const displayLine = liveValid
      ? (cached?.line ?? rawLine)
      : (activeState && cached ? cached.line : null);
    const displayElapsed = liveValid
      ? (cached?.elapsedSec ?? rawElapsed)
      : (activeState && cached ? cached.elapsedSec : null);

    const showBar = activeState && Number.isFinite(displayPercent);
    const progress = section.querySelector('.job-progress');
    if (progress) {
      progress.hidden = !showBar;
      if (showBar) {
        const bar = progress.querySelector('progress');
        const txt = progress.querySelector('span');
        if (bar) bar.value = displayPercent;
        if (txt) txt.textContent = `${Math.round(displayPercent)}%`;
      }
    }
    const meta = section.querySelector('.job-progress-meta');
    if (meta) {
      if (!showBar) {
        meta.hidden = true;
      } else {
        const m = estimateJobMetrics(job, displayLine, displayPercent, displayElapsed);
        const parts = [];
        if (m.cleanLine != null) {
          parts.push(m.totalLines > 0
            ? `Line ${formatCount(m.cleanLine)} / ${formatCount(m.totalLines)} (${formatCount(m.remainingLines)} left)`
            : `Line ${formatCount(m.cleanLine)}`);
        }
        if (Number.isFinite(m.elapsedSec) && m.elapsedSec > 0) {
          parts.push(`Elapsed ${formatRuntime(m.elapsedSec)}`);
        }
        if (Number.isFinite(m.remSec) && m.remSec > 0) {
          parts.push(`Est. ${formatRuntime(m.remSec)} left`);
        }
        if (m.nextTool) {
          const eta = Number.isFinite(m.nextTool.seconds) && m.nextTool.seconds > 0
            ? ` in ~${formatRuntime(m.nextTool.seconds)}`
            : '';
          parts.push(`Next tool: T${m.nextTool.tool}${eta}`);
        }
        meta.hidden = parts.length === 0;
        meta.textContent = parts.join(' · ');
      }
    }
  }
}

export function untrackedSDJobCard(status, toolLibrary = null, confirmingCutter = false, pendingAction = null) {
  const r = status?.report;
  const active = status?.connected && !status?.stale &&
    ['Run', 'Tool', 'Pause', 'Hold'].includes(r?.state) &&
    Number(r?.progress?.[3]) === 1;
  if (!active) return '';
  const pct = Number.isFinite(r?.progress?.[1]) ? Math.max(0, Math.min(100, r.progress[1])) : 0;
  const line = Number.isFinite(r?.progress?.[0]) ? Math.round(r.progress[0]) : null;
  const elapsed = Number.isFinite(r?.progress?.[2]) ? r.progress[2] : null;
  const isToolWait = r?.state === 'Tool';
  const isHeld = ['Pause', 'Hold'].includes(r?.state);
  const targetTool = Number.isFinite(r?.tool?.[2]) && r.tool[2] >= 0 ? Math.round(r.tool[2]) : null;
  const waitingLabel = targetTool != null ? toolName(targetTool, toolLibrary) : 'the requested tool';
  const metaParts = [];
  if (line != null) metaParts.push(`Line ${formatCount(line)}`);
  if (elapsed != null && elapsed > 0) metaParts.push(`Elapsed ${formatRuntime(elapsed)}`);
  const confirmLabel = confirmingCutter
    ? 'Confirming & probing TLO…'
    : `Confirm ${targetTool != null ? `T${targetTool}` : 'tool'} installed`;
  const resuming = isPendingAction(pendingAction, 'pendant-resume');
  const holding = isPendingAction(pendingAction, 'pendant-hold');
  const flowAction = isToolWait
    ? `<button data-action="finish-cutter" ${confirmingCutter ? 'disabled' : ''}>${esc(confirmLabel)}</button>`
    : isHeld
      ? `<button data-action="pendant-resume" ${resuming ? 'disabled' : ''}>${resuming ? esc(pendingAction.label || 'Resuming…') : 'Resume'}</button>`
      : `<button class="secondary" data-action="pendant-hold" ${holding ? 'disabled' : ''}>${holding ? esc(pendingAction.label || 'Holding…') : 'Feed Hold'}</button>`;
  return `<section class="panel job-active" data-current-job="sd_active" data-job-id="">
    <header class="job-panel-heading"><div><h2>Controller SD program</h2><p>Active on machine controller</p></div><span class="job-state">${esc(isToolWait ? 'Waiting for tool change' : r.state)}</span></header>
    ${isToolWait ? `<p class="job-tool-wait" role="status">Install <strong>${esc(waitingLabel)}</strong> in the spindle, then confirm below or press the button on the mill to probe TLO and continue.</p>` : ''}
    <div class="job-progress"><progress max="100" value="${Math.round(pct)}" aria-label="Controller SD program progress"></progress><span>${Math.round(pct)}%</span></div>
    <p class="job-progress-meta mono fine"${metaParts.length ? '' : ' hidden'}>${esc(metaParts.join(' · '))}</p>
    <div class="actions">${flowAction}<button class="danger" data-action="halt-machining">Halt</button></div>
  </section>`;
}

export function activeJobCard(job, setup = null, status = null, toolLibrary = null, confirmingCutter = false, pendingAction = null) {
  const waitingTool = job.state === 'tool_change_wait' ? resolveWaitingTool(job, setup, status) : null;
  const waitingLabel = waitingTool != null ? toolName(waitingTool, toolLibrary) : 'the requested tool';
  const toolWaitNote = job.state === 'tool_change_wait'
    ? `<p class="job-tool-wait" role="status">Install <strong>${esc(waitingLabel)}</strong> in the spindle, then confirm below or press the button on the mill to probe TLO and continue.</p>`
    : '';
  const isStarting = job.state === 'starting';
  const vp = job.verify_progress;
  const initPct = isStarting ? Math.max(0, Math.min(100, vp?.percent ?? 0)) : (lastJobProgress.get(job.id)?.percent ?? null);
  const showInitBar = isStarting || Number.isFinite(initPct);
  const initMeta = isStarting ? verifyStageLabel(vp) : '';
  return `<section class="panel job-active" data-current-job="${esc(job.state)}" data-job-id="${esc(job.id)}">
    <header class="job-panel-heading"><div><h2>Current job</h2><p>${esc(jobName(job))}</p></div><span class="job-state">${esc(labels[job.state])}</span></header>
    ${toolWaitNote}
    <div class="job-progress"${showInitBar ? '' : ' hidden'}><progress max="100" value="${showInitBar ? Math.round(initPct) : 0}" aria-label="${isStarting ? 'Pre-start verification progress' : 'Program progress'}"></progress><span>${showInitBar ? Math.round(initPct) + '%' : ''}</span></div>
    <p class="job-progress-meta mono fine"${initMeta ? '' : ' hidden'}>${esc(initMeta)}</p>
    ${jobActions(job, waitingTool != null ? `T${waitingTool}` : '', confirmingCutter, pendingAction)}
  </section>`;
}

function currentOrigin(setup) {
  const origin=setup?.origin;
  const measurement=setup?.measurement;
  return origin?.state==='completed' && origin.result.revision===setup.workspace_revision &&
    measurement?.state==='completed' && origin.result.measurement_id===measurement.id ? origin : null;
}

function initialProgramTool(program) {
  const schedFirst = Array.isArray(program?.tool_schedule) && program.tool_schedule.length
    ? Number(program.tool_schedule[0]?.tool)
    : NaN;
  if (Number.isInteger(schedFirst) && schedFirst > 0) return schedFirst;
  const reqTools = Array.isArray(program?.required_tools) ? program.required_tools : [];
  const reqFirst = reqTools.length ? Number(reqTools[0]) : NaN;
  return Number.isInteger(reqFirst) && reqFirst > 0 ? reqFirst : null;
}

function probedOriginInfo(setup) {
  const wcs = setup?.active_wcs || 'G54';
  const probed = setup?.probed_origins?.[wcs];
  const vec = probed?.origin_machine_mm || probed?.offset_mm;
  if (probed && probed.current_session !== false && Array.isArray(vec) && vec.length >= 3) {
    const routine = Array.isArray(probed.routines) && probed.routines.length
      ? probed.routines.join(' + ')
      : (probed.routine || '3D probe');
    return { wcs, offset: vec, routine, at: probed.updated_at || probed.at };
  }
  return null;
}

function otherProbedWcsList(setup) {
  const active = setup?.active_wcs || 'G54';
  const origins = setup?.probed_origins || {};
  const others = [];
  for (const [wcs, info] of Object.entries(origins)) {
    if (wcs === active) continue;
    const vec = info?.origin_machine_mm || info?.offset_mm;
    if (info && info.current_session !== false && Array.isArray(vec) && vec.length >= 3) {
      others.push(wcs);
    }
  }
  return others.sort();
}

function formatCutterError(msg) {
  const text = String(msg || '').trim();
  if (!text) return '';
  if (/^(?:the )?tool length(?: offset)? (?:was )?not verified\.?$/i.test(text)) {
    return 'Tool length offset not verified';
  }
  return sentenceCase(text);
}

function latestSuccessfulOpMs(setup, jobs) {
  let latest = 0;
  const bump = raw => {
    const ms = Date.parse(raw || '');
    if (Number.isFinite(ms) && ms > latest) latest = ms;
  };
  if (Array.isArray(jobs)) {
    for (const j of jobs) {
      if (j?.state === 'completed') bump(j.updated_at || j.created_at);
    }
  }
  if (setup?.origin?.state === 'completed') bump(setup.origin.updated_at || setup.origin.created_at);
  if (setup?.measurement?.state === 'completed') bump(setup.measurement.updated_at || setup.measurement.created_at);
  if (setup?.stock_angle?.measured_at) bump(setup.stock_angle.measured_at);
  for (const info of Object.values(setup?.probed_origins || {})) {
    if (info && info.current_session !== false) bump(info.updated_at || info.at);
  }
  return latest;
}

function cutterErrorKey(cutter) {
  if (!cutter) return '';
  return String(cutter.updated_at || cutter.id || formatCutterError(cutter.error) || '');
}

function activeCutterError(cutter, status, setup = null, jobs = null, dismissedAt = '') {
  const text = formatCutterError(cutter?.error);
  if (!text) return '';
  if (cutter?.state === 'completed') return '';
  const errKey = cutterErrorKey(cutter);
  if (dismissedAt && errKey && errKey === String(dismissedAt)) return '';
  const updatedMs = Date.parse(cutter?.updated_at || '');
  if (Number.isFinite(updatedMs) && Date.now() - updatedMs > 10 * 60 * 1000) return '';
  if (Number.isFinite(updatedMs) && latestSuccessfulOpMs(setup, jobs) > updatedMs) return '';
  const r = status?.report;
  const liveTool = r?.tool?.[0];
  const hasValidTlo = Number.isFinite(r?.tool?.[1]);
  const isActiveOrIdle = status?.connected && !status?.stale && (r?.state === 'Idle' || r?.state === 'Run');
  if (isActiveOrIdle && hasValidTlo) {
    // If the target tool from that record is now loaded with a valid TLO (including while running a job with it), suppress the stale alert.
    if (cutter?.result?.tool != null && Number(cutter.result.tool) === Number(liveTool)) return '';
  }
  return text;
}

export function setupPanel(setup, status, prepared, busy, origin, fmt, toolLibrary = null, confirmingCutter = false, pendingAction = null, jobs = null, dismissedCutterErrorAt = '') {
  const measurement=setup?.measurement;
  const activeWcs = setup?.active_wcs || 'G54';
  const probed = !origin ? probedOriginInfo(setup) : null;
  const otherProbed = !origin && !probed ? otherProbedWcsList(setup) : [];
  const saved=!!origin || !!probed;
  const connected = !!status?.connected && !status?.stale;
  const tool=status?.report?.tool?.[0];
  const liveState = status?.report?.state;
  const liveTargetTool = status?.report?.tool?.[2];
  const needs = initialProgramTool(prepared);
  const cutterReady=tool>=1 && tool<=99 && Number.isFinite(status?.report?.tool?.[1]);
  const shouldPrepare = needs != null && needs >= 1 && needs <= 99 && needs !== tool;
  const preparingToolBusy = isPendingAction(pendingAction, 'prepare-machine-tool');
  const calibratingToolBusy = isPendingAction(pendingAction, 'calibrate-machine-tool');
  const toolAction = preparingToolBusy ? (pendingAction.label || 'Preparing tool…') : (shouldPrepare ? `Prepare T${needs}` : 'Change tool');
  const toolAttr=shouldPrepare?`data-tool-number="${needs}"`:'';
  // If an agent or external client put the mill into Tool state before /machining/setup caught up,
  // synthesize a live tool_change_wait state from controller tool[2] so #run shows Confirm immediately.
  const effectiveCutter = (connected && liveState === 'Tool' && setup?.cutter?.state !== 'tool_change_wait')
    ? { state: 'tool_change_wait', result: { tool: Number.isFinite(liveTargetTool) && liveTargetTool >= 0 ? liveTargetTool : (setup?.cutter?.result?.tool ?? needs) } }
    : setup?.cutter;
  const toolState=toolProgress(effectiveCutter, false, toolLibrary, confirmingCutter);
  const measuring=['running','tool_change_wait'].includes(effectiveCutter?.state);
  const cutterActions=toolState ? '' : `<div class="actions"><button class="${saved&&prepared&&(!cutterReady||shouldPrepare)?'':'secondary'}" data-action="select-machine-tool" ${toolAttr} ${busy || preparingToolBusy?'disabled':''}>${esc(toolAction)}</button>${cutterReady?`<button class="quiet" data-action="calibrate-machine-tool" ${busy || calibratingToolBusy?'disabled':''}>${calibratingToolBusy ? esc(pendingAction.label || 'Measuring TLO…') : 'Measure TLO'}</button>`:''}</div>`;
  const frame=origin
    ? `<strong>${esc(xyz(origin.result.g54))}</strong><span class="job-subline">Source: SMW ModVise stock probe (G54)</span>`
    : probed
      ? `<strong>${esc(xyz(probed.offset))}</strong><span class="job-subline">Source: 3D Probe (${esc(probed.wcs)} · ${esc(probed.routine)})</span>`
      : `<span class="job-unset">Not set for this setup</span>${otherProbed.length ? `<span class="job-subline">${esc(activeWcs)} active · ${esc(otherProbed.join(', '))} probed</span>` : ''}`;
  const reading=measurement?.result;
  const spans=[Number.isFinite(reading?.x_span_mm)?'X '+fmt(reading.x_span_mm)+(reading.right_x_from_fixed_jaw_mm!=null?' (jaw)':''):'',
    Number.isFinite(reading?.y_span_mm)?'Y '+fmt(reading.y_span_mm):''].filter(Boolean);
  const stock=origin&&spans.length?`<span class="job-subline">Stock ${spans.join(' · ')} mm</span>`:'';
  const skewBadge = setup?.stock_angle?.angle_degrees != null
    ? `<span class="job-subline">Skew: ${Number(setup.stock_angle.angle_degrees).toFixed(3)}°</span>` : '';
  const cutterErr = activeCutterError(setup?.cutter, status, setup, jobs, dismissedCutterErrorAt);
  const cutterErrStamp = cutterErrorKey(setup?.cutter);
  return `<section class="panel job-setup"><h2>Setup readiness</h2>
    <div class="job-setup-row"><div><h3>Work origin (${esc(probed?.wcs || activeWcs)})</h3>${frame}${stock}${skewBadge}</div>
      <a class="button ${saved?'secondary':''}" href="${saved?'#setup':'#setup?tab=probe'}">${saved?'Setup &amp; stock':'Locate stock'}</a>
    </div>
    <div class="job-setup-row job-setup-tool">
      <div><h3>Active tool</h3><strong>${esc(toolName(tool, toolLibrary))}</strong>${Number.isFinite(status?.report?.tool?.[1])?`<span class="job-subline">TLO <span class="nowrap">${fmt(status.report.tool[1])} mm</span></span>`:''}
      ${!measuring && shouldPrepare?`<span class="job-subline">${esc(jobName(prepared))} uses ${esc(toolShortLabel(needs, toolLibrary))}</span>`:''}</div>
      ${cutterActions}
    </div>
    ${toolState?`<div class="job-setup-tool-progress">${toolState}</div>`:''}
    ${cutterErr?`<div class="job-error-row"><p class="job-error" role="alert">${esc(cutterErr)}</p><button type="button" class="quiet btn-inline-dismiss" data-action="dismiss-cutter-error" data-updated-at="${esc(cutterErrStamp)}" aria-label="Dismiss tool error">Dismiss</button></div>`:''}
    <div class="job-setup-halt">
      <button type="button" class="danger run-halt-btn" data-action="halt-machining" ${connected ? '' : 'disabled'}>Halt</button>
    </div>
  </section>`;
}

function uploadForm(file, unavailable, favorite) {
  const emphasis=file ? '' : 'secondary';
  return `<form id="job-upload-form" class="job-upload">
    <div class="job-file-pick">
      <input type="file" id="job-program" accept=".nc,.gcode,.tap,.cnc,.txt" ${unavailable?'disabled':''}>
      <label class="button ${file||favorite?'secondary':''}" for="job-program">${file?'Choose another file':'Choose G-code file'}</label>
      <span>${file?esc(file.name):unavailable?'Unavailable while busy':'or drop a file here'}</span>
    </div>
    <button type="submit" class="${emphasis}" ${unavailable||!file?'disabled':''}>Upload program</button>
  </form>`;
}

function programToolBadge(n, toolLibrary) {
  const lib = Array.isArray(toolLibrary) ? toolLibrary : [];
  const def = lib.find(t => Number(t.number) === Number(n));
  if (def) {
    const dNum = Number(def.diameter_mm || 0);
    const d3 = dNum.toFixed(3);
    const dStr = d3.endsWith('0') ? dNum.toFixed(2) : d3;
    const dia = dNum > 0 ? ` (Ø${dStr})` : '';
    return `<span class="badge">T${esc(n)} · ${esc(def.name)}${esc(dia)}</span>`;
  }
  return `<a class="badge warn" href="#tools">T${esc(n)} · Not in Tool Library</a>`;
}

function programRow(job, highlight, unavailable, toolLibrary) {
  const id=esc(job.id);
  const filename=esc(jobName(job));
  const reqTools = Array.isArray(job.required_tools) ? job.required_tools : [];
  const sizeLabel = fileSize(job.result?.bytes);
  const toolsHtml = reqTools.length
    ? `<div class="job-tool-badges">${reqTools.map(n => programToolBadge(n, toolLibrary)).join('')}</div>`
    : '';
  const review=job.state==='ready'? `<button class="${highlight?'':'secondary'}" data-action="review-job" data-id="${id}" ${unavailable?'disabled':''}>Review start</button>`:
    `<span class="job-state">${esc(labels[job.state]??job.state)}</span>`;
  const prepare=job.state==='ready'? `<button class="quiet" data-action="open-job-in-prepare" data-id="${id}" data-path="${esc(job.file||'')}" data-name="${filename}">Prepare &amp; sim</button>`:'';
  const restart=job.state==='ready'? `<button class="secondary" data-action="open-restart-job" data-id="${id}">Restart from line…</button>`:'';
  const download=job.state==='ready'? `<button class="quiet job-download" data-action="download-file" data-id="${id}" data-path="${esc(job.file||'')}" data-name="${filename}" aria-label="Download ${filename}">Download</button>`:'';
  const remove=job.state==='ready'? `<button class="quiet" data-action="delete-job" data-id="${id}" data-name="${filename}" aria-label="Delete ${filename}">Delete</button>`:'';
  return `<tr><td class="job-queue-cell"><div class="job-queue-summary"><div class="job-prog-head"><strong>${filename}</strong>${sizeLabel?`<span class="mono fine nowrap">${esc(sizeLabel)}</span>`:''}</div>${toolsHtml}</div><div class="job-row-actions">${review}${prepare}${restart}${download}${remove}</div></td></tr>`;
}

export function jobHistory(jobs, date, recordings = [], replayMarkup = '') {
  const recList = Array.isArray(recordings) ? recordings : [];
  const recByJob = new Map(recList.map(r => [r.job_id, r]));
  const seenJobIds = new Set();
  const rows = [];
  for (const job of (Array.isArray(jobs) ? jobs : [])) {
    seenJobIds.add(job.id);
    rows.push({ job, rec: recByJob.get(job.id) || null });
  }
  for (const rec of recList) {
    if (!seenJobIds.has(rec.job_id)) {
      rows.push({
        job: {
          id: rec.job_id,
          name: rec.job_name || rec.job_id,
          state: 'completed',
          updated_at: rec.ended_at || rec.started_at,
        },
        rec,
      });
    }
  }
  rows.sort((a, b) => jobTimestampMs(b.job, b.rec) - jobTimestampMs(a.job, a.rec));
  if (!rows.length && !replayMarkup) return '';
  const canRestart = job => !!job.file && ['halted', 'canceled', 'failed', 'unknown', 'ready', 'completed'].includes(job.state);
  const formatTelemetrySummary = rec => {
    if (!rec) return '<span class="fine">—</span>';
    const parts = [];
    if (Number.isFinite(rec.peak_rpm) && rec.peak_rpm > 0) parts.push(`${Math.round(rec.peak_rpm)} RPM`);
    if (Number.isFinite(rec.peak_temp_c) && rec.peak_temp_c > 0) parts.push(`${rec.peak_temp_c.toFixed(1)}°C`);
    if (Number.isFinite(rec.peak_load_pct) && rec.peak_load_pct > 0) parts.push(`Peak load ${Math.round(rec.peak_load_pct)}%`);
    else if (Number.isFinite(rec.peak_delta_pwm) && rec.peak_delta_pwm > 0) parts.push(`ΔPWM +${(rec.peak_delta_pwm * 100).toFixed(0)}%`);
    const sampleNote = Number.isFinite(rec.sample_count) && rec.sample_count > 0 ? `${rec.sample_count} pts` : '';
    return `<span class="mono nowrap">${esc(parts.join(' · ') || 'Recorded')}</span>${sampleNote ? `<span class="job-subline mono">${esc(sampleNote)}</span>` : ''}`;
  };
  return `<section class="panel job-history" id="job-history-panel" aria-labelledby="job-history-title">
    <div class="panel-head">
      <div>
        <h2 id="job-history-title">Job history &amp; flight recordings</h2>
        <p class="tele-sub">Completed and interrupted runs paired with saved spindle telemetry replays.</p>
      </div>
      <span class="badge neutral">${rows.length} run${rows.length === 1 ? '' : 's'}</span>
    </div>
    <div class="table-wrap"><table aria-label="Job history" class="job-history-table">
      <thead><tr><th>Program</th><th>Status</th><th>Telemetry</th><th>Alerts</th><th class="col-actions">Actions</th></tr></thead>
      <tbody>${rows.map(({ job, rec }) => {
        const alertCount = rec ? (Array.isArray(rec.alerts) ? rec.alerts.length : (rec.alerts ?? 0)) : 0;
        const ts = date(job.updated_at || rec?.ended_at || rec?.started_at);
        const stateText = labels[job.state] ?? job.state;
        const stateCls = job.state === 'completed' ? 'good' : (job.state === 'failed' || job.state === 'halted' ? 'bad' : 'neutral');
        return `<tr>
          <td><strong>${esc(jobName(job))}</strong><span class="job-subline">${esc(ts)}</span>${job.error ? `<span class="job-error">${esc(formatCutterError(job.error))}</span>` : ''}</td>
          <td class="nowrap"><span class="badge ${stateCls}">${esc(stateText)}</span></td>
          <td>${formatTelemetrySummary(rec)}</td>
          <td class="mono nowrap">${rec ? (alertCount > 0 ? `<span class="badge warn">${alertCount}</span>` : '0') : '—'}</td>
          <td class="col-actions"><div class="job-row-actions">${rec ? `<button type="button" class="quiet" data-action="inspect-flight-recording" data-job-id="${esc(rec.job_id)}">Replay</button>` : ''}${canRestart(job) ? `<button type="button" class="quiet" data-action="open-restart-job" data-id="${esc(job.id)}">Restart from line…</button>` : ''}</div></td>
        </tr>`;
      }).join('')}</tbody>
    </table></div>
    ${replayMarkup}
  </section>`;
}

export function restartPlanSummary(plan, fmt) {
  if (!plan) return '';
  const m = plan.modal || {};
  const resume = Array.isArray(plan.resume_xyz_mm) ? plan.resume_xyz_mm.map(v => fmt(v, 3)).join(', ') + ' mm' : '—';
  const rows = [
    ['Target line', `${plan.target_line} of ${plan.total_lines} (${plan.remaining_lines} lines remaining)`],
    ['WCS / Plane / Units', `${m.coordinate_system || 'G54'} · ${m.plane || 'G17'} · ${m.units || 'mm'} (${m.distance_mode || 'G90'})`],
    ['Active tool', m.tool ? `T${m.tool}` : 'Unchanged'],
    ['Spindle', `${m.spindle_state || 'M5'}${m.spindle_rpm ? ' · ' + Math.round(m.spindle_rpm) + ' RPM' : ''}`],
    ['EXT Vacuum', m.ext_on ? `On (${Math.round(m.ext_power || 100)}%)` : 'Off'],
    ['Feed rate', m.feed_mm_min ? `${fmt(m.feed_mm_min, 1)} mm/min` : '—'],
    ['Resume XYZ', resume],
    ['Safe clearance / plunge', `Z ${fmt(plan.clearance_z_mm, 2)} mm · F${fmt(plan.safe_plunge_feed_mm_min, 0)} mm/min`],
  ];
  const warnings = Array.isArray(plan.warnings) && plan.warnings.length
    ? `<div class="result failed"><strong>Restart warnings</strong><ul class="bullet-list">${plan.warnings.map(w => `<li>${esc(w)}</li>`).join('')}</ul></div>`
    : '';
  const leadIn = Array.isArray(plan.lead_in_commands) && plan.lead_in_commands.length
    ? `<div class="section-space"><h3>Reconstructed lead-in sequence</h3><pre class="mono">${esc(plan.lead_in_commands.join('\n'))}</pre></div>`
    : '';
  return `<dl class="job-review-summary">${rows.map(([k, v]) => `<div><dt>${esc(k)}</dt><dd>${esc(v)}</dd></div>`).join('')}</dl>${warnings}${leadIn}`;
}

export function machiningJobs(jobs, setup, status, file, fmt, date, toolLibrary = null, selectedJobId = '', confirmingCutter = false, pendingAction = null, dismissedCutterErrorAt = '') {
  const recent=[...(Array.isArray(jobs) ? jobs : [])].sort((a, b) => jobTimestampMs(b) - jobTimestampMs(a));
  const active=recent.find(job=>running.includes(job.state));
  const transferring=recent.some(job=>transfers.includes(job.state));
  const programs=recent.filter(job=>job.state==='ready'||transfers.includes(job.state));
  const newest=programs.find(job=>job.state==='ready') || programs[0] || null;
  const displayedProgram = programs.find(job => job.id === selectedJobId) || newest;
  const tool=status?.report?.tool?.[0];
  const origin=currentOrigin(setup);
  const probed=!origin ? probedOriginInfo(setup) : null;
  const originReady=!!origin || !!probed;
  const firstTool = initialProgramTool(displayedProgram);
  const reviewReady=originReady && tool>=1 && tool<=99 && (firstTool == null || firstTool === tool);
  const unavailable=!status?.connected || status.stale || status.report?.state!=='Idle' ||
    active || transferring || ['running','tool_change_wait'].includes(setup?.cutter?.state);
  const queuePicker = programs.length > 1
    ? `<div class="job-queue-picker">
        <label for="job-queue-select" class="fine">Loaded (${programs.length})</label>
        <select id="job-queue-select" aria-label="Select loaded program">${programs.map((job, idx) => {
          const sz = fileSize(job.result?.bytes);
          const tag = idx === 0 ? ' (Latest)' : '';
          return `<option value="${esc(job.id)}"${displayedProgram && job.id === displayedProgram.id ? ' selected' : ''}>${esc(jobName(job))}${sz ? ' · ' + esc(sz) : ''}${tag}</option>`;
        }).join('')}</select>
      </div>`
    : '';
  const headerActions = displayedProgram
    ? (queuePicker ? `<div class="actions">${queuePicker}</div>` : '')
    : `<div class="actions"><a class="button quiet" href="#prepare">Open Prepare &amp; simulate</a><button type="button" class="quiet" data-action="open-restart-program">Restart from line…</button></div>`;
  return `<div class="jobs-console">
    ${active?activeJobCard(active, setup, status, toolLibrary, confirmingCutter, pendingAction):''}
    ${!active||programs.length?`<section class="panel jobs-programs"><div class="panel-head"><h2>Programs</h2>${headerActions}</div>
      ${active?'':uploadForm(file,!!active||transferring,displayedProgram||!originReady)}
      ${displayedProgram?`<div class="table-wrap"><table aria-label="Programs" class="jobs-queue-table"><tbody>${programRow(displayedProgram,reviewReady&&!file,unavailable,toolLibrary)}</tbody></table></div>`:'<p class="fine">Upload a G-code file here or send a prepared program from Prepare &amp; simulate. Stored locally in CNCdeck; staged to the mill SD card when started.</p>'}
    </section>`:''}
    ${setupPanel(setup,status,displayedProgram,unavailable,origin,fmt,toolLibrary,confirmingCutter,pendingAction,jobs,dismissedCutterErrorAt)}
  </div>`;
}

export function clearanceIssuesList(issues) {
  if (!Array.isArray(issues) || !issues.length) return '';
  const items = issues.slice(0, 15).map(issue => {
    const meta = [
      issue.line ? `Line ${issue.line}` : '',
      issue.motion || '',
      issue.tool != null ? `T${issue.tool}` : '',
      issue.part ? issue.part.replaceAll('_', ' ') : '',
      issue.obstacle || '',
    ].filter(Boolean).join(' · ');
    return `<li><strong>${esc(meta || issue.code || 'Clearance issue')}</strong>${issue.message ? ' — ' + esc(issue.message) : ''}</li>`;
  }).join('');
  const more = issues.length > 15 ? `<p class="fine">+ ${issues.length - 15} more clearance issues.</p>` : '';
  return `<div class="job-review-issues"><h3>Clearance issues (${issues.length})</h3><ul class="bullet-list">${items}</ul>${more}</div>`;
}

export function jobReviewSummary(review, fmt, toolLibrary = null) {
  const wcsLabel = review.wcs || 'G54';
  const sourceLabel = review.origin_source === 'probe_routine' ? ' (3D probed)' : review.origin_source === 'smw_stock' ? ' (SMW ModVise)' : '';
  const rows=[
    [wcsLabel + sourceLabel, xyz(review.g54)],
    ['Cutter', `${toolName(review.tool, toolLibrary)} · TLO ${fmt(review.tlo_mm)} mm`],
    ['Program moves', review.program.motion_blocks],
  ];
  const runtime=formatRuntime(review.estimated_seconds);
  if(runtime)rows.push(['Estimated runtime',runtime]);
  if(review.multi_tool && Array.isArray(review.tools) && review.tools.length>1)rows.push(['Tool sequence',review.tools.map(t=>toolShortLabel(t, toolLibrary)).join(' → ')]);
  if(review.tool_library_used)rows.push(['Envelopes','Tool library envelopes active']);
  const skipped = review.unchecked_moves
    ? (review.multi_tool
      ? `<p class="fine">${review.unchecked_moves} post-tool-change positioning moves start from runtime M490.2 coordinates at clearance Z.</p>`
      : `<p class="fine">${review.unchecked_moves} moves had unknown start coordinates; review those paths in CAM.</p>`)
    : '';
  const issues=clearanceIssuesList(review.clearance_issues);
  const overrideNote=review.stock_rapid_overridden
    ? '<div class="result failed"><strong>Rapid-into-stock override active</strong><p>Rapid-into-prior-stock warnings were acknowledged for this start. Confirm the cut region is physically cleared before pressing Start job.</p></div>'
    : '';
  return `<dl class="job-review-summary">${rows.map(([k,v])=>`<div><dt>${esc(k)}</dt><dd>${esc(v)}</dd></div>`).join('')}</dl>${overrideNote}${issues}${skipped}<p>Confirm the stock is clamped, the cutter and path are clear, and the lid is closed.</p>`;
}
