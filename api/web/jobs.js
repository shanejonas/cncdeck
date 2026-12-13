import {toolName,toolProgress,toolShortLabel,xyz} from './machining.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&':'&amp;', '<':'&lt;', '>':'&gt;', '"':'&quot;', "'":'&#39;'
}[c]));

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
  const cutterTool = setup?.cutter?.result?.tool;
  if (cutterTool != null) return cutterTool;
  const targetTool = status?.report?.tool?.[2];
  if (Number.isFinite(targetTool) && targetTool >= 0) return targetTool;
  const req = job?.required_tools;
  if (Array.isArray(req) && req.length) return req[0];
  return null;
}

function jobActions(job, waitingToolLabel) {
  const id=esc(job.id);
  const primary=job.state==='running'?`<button class="secondary" data-action="pause-job" data-id="${id}">Pause</button>`:
    job.state==='paused'?`<button data-action="resume-job" data-id="${id}">Resume</button>`:
    job.state==='tool_change_wait'?`<button data-action="finish-cutter">Confirm ${esc(waitingToolLabel || 'tool')} installed</button>`:'';
  const cancel=['running','paused','tool_change_wait'].includes(job.state)?
    `<button class="quiet" data-action="cancel-job" data-id="${id}">Cancel job</button>`:'';
  return `<div class="actions">${primary}<button class="danger" data-action="halt-machining">Halt</button>${cancel}</div>`;
}

export function updateJobProgress(status) {
  const report=status?.report;
  const percent=report?.progress?.[1];
  for (const section of document.querySelectorAll('[data-current-job]')) {
    const jobState=section.dataset.currentJob;
    const valid=status?.connected && !status.stale &&
      ['running','paused','tool_change_wait'].includes(jobState) &&
      ['Run','Pause','Hold','Wait','Tool'].includes(report?.state) && Number.isFinite(percent) && percent>=0 && percent<=100;
    const progress=section.querySelector('.job-progress');
    if (!progress) continue;
    progress.hidden=!valid;
    if (!valid) continue;
    const bar = progress.querySelector('progress');
    const txt = progress.querySelector('span');
    if (bar) bar.value=percent;
    if (txt) txt.textContent=Math.round(percent)+'%';
  }
}

export function activeJobCard(job, setup = null, status = null, toolLibrary = null) {
  const waitingTool = job.state === 'tool_change_wait' ? resolveWaitingTool(job, setup, status) : null;
  const waitingLabel = waitingTool != null ? toolName(waitingTool, toolLibrary) : 'the requested tool';
  const toolWaitNote = job.state === 'tool_change_wait'
    ? `<p class="job-tool-wait" role="status">Install <strong>${esc(waitingLabel)}</strong> in the spindle, then confirm below or press the button on the mill to probe TLO and continue.</p>`
    : '';
  return `<section class="panel job-active" data-current-job="${esc(job.state)}">
    <header class="job-panel-heading"><div><h2>Current job</h2><p>${esc(jobName(job))}</p></div><span class="job-state">${esc(labels[job.state])}</span></header>
    ${toolWaitNote}
    <div class="job-progress" hidden><progress max="100" aria-label="Program progress"></progress><span></span></div>
    ${jobActions(job, waitingTool != null ? `T${waitingTool}` : '')}
  </section>`;
}

function currentOrigin(setup) {
  const origin=setup?.origin;
  const measurement=setup?.measurement;
  return origin?.state==='completed' && origin.result.revision===setup.workspace_revision &&
    measurement?.state==='completed' && origin.result.measurement_id===measurement.id ? origin : null;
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

function formatCutterError(msg) {
  const text = String(msg || '').trim();
  if (!text) return '';
  if (/^(?:the )?tool length(?: offset)? (?:was )?not verified\.?$/i.test(text)) {
    return 'Tool length offset not verified';
  }
  return text[0].toUpperCase() + text.slice(1);
}

export function setupPanel(setup, status, prepared, busy, origin, fmt, toolLibrary = null) {
  const measurement=setup?.measurement;
  const probed = !origin ? probedOriginInfo(setup) : null;
  const saved=!!origin || !!probed;
  const connected = !!status?.connected && !status?.stale;
  const tool=status?.report?.tool?.[0];
  const needs=prepared?.required_tools?.length===1 ? prepared.required_tools[0] : null;
  const cutterReady=tool>=1 && tool<=99 && Number.isFinite(status?.report?.tool?.[1]);
  const shouldPrepare=needs>=1 && needs<=99 && needs!==tool;
  const toolAction=shouldPrepare?`Prepare T${needs}`:'Change tool';
  const toolAttr=shouldPrepare?`data-tool-number="${needs}"`:'';
  const toolState=toolProgress(setup?.cutter, true, toolLibrary);
  const measuring=['running','tool_change_wait'].includes(setup?.cutter?.state);
  const cutterActions=toolState||`<div class="actions"><button class="${saved&&prepared&&(!cutterReady||shouldPrepare)?'':'secondary'}" data-action="select-machine-tool" ${toolAttr} ${busy?'disabled':''}>${toolAction}</button>${cutterReady?`<button class="quiet" data-action="calibrate-machine-tool" ${busy?'disabled':''}>Measure TLO</button>`:''}</div>`;
  const frame=origin
    ? `<strong>${esc(xyz(origin.result.g54))}</strong><span class="job-subline">Source: SMW ModVise stock probe (G54)</span>`
    : probed
      ? `<strong>${esc(xyz(probed.offset))}</strong><span class="job-subline">Source: 3D Probe (${esc(probed.wcs)} · ${esc(probed.routine)})</span>`
      : '<span class="job-unset">Not set for this setup</span>';
  const reading=measurement?.result;
  const spans=[Number.isFinite(reading?.x_span_mm)?'X '+fmt(reading.x_span_mm)+(reading.right_x_from_fixed_jaw_mm!=null?' (jaw)':''):'',
    Number.isFinite(reading?.y_span_mm)?'Y '+fmt(reading.y_span_mm):''].filter(Boolean);
  const stock=origin&&spans.length?`<span class="job-subline">Stock ${spans.join(' · ')} mm</span>`:'';
  const skewBadge = setup?.stock_angle?.angle_degrees != null
    ? `<span class="job-subline">Skew: ${Number(setup.stock_angle.angle_degrees).toFixed(3)}°</span>` : '';
  const cutterErr = formatCutterError(setup?.cutter?.error);
  return `<section class="panel job-setup"><h2>Setup readiness</h2>
    <div class="job-setup-row"><div><h3>Work origin (${esc(probed?.wcs || 'G54')})</h3>${frame}${stock}${skewBadge}</div>
      <a class="button ${saved?'secondary':''}" href="${saved?'#setup':'#setup?tab=probe'}">${saved?'Setup &amp; stock':'Locate stock'}</a>
    </div>
    <div class="job-setup-row job-setup-tool">
      <div><h3>Active tool</h3><strong>${esc(toolName(tool, toolLibrary))}</strong>${Number.isFinite(status?.report?.tool?.[1])?`<span class="job-subline">TLO <span class="nowrap">${fmt(status.report.tool[1])} mm</span></span>`:''}
      ${!measuring && shouldPrepare?`<span class="job-subline">${esc(jobName(prepared))} uses ${esc(toolShortLabel(needs, toolLibrary))}</span>`:''}</div>
      ${cutterActions}
    </div>
    ${cutterErr?`<p class="job-error" role="alert">${esc(cutterErr)}</p>`:''}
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
      <span>${file?esc(file.name):unavailable?'':'or drop a file here'}</span>
    </div>
    <button type="submit" class="${emphasis}" ${unavailable||!file?'disabled':''}>Upload program</button>
  </form>`;
}

function programRow(job, highlight, unavailable, toolLibrary) {
  const id=esc(job.id);
  const filename=esc(jobName(job));
  const toolBadges=(job.required_tools??[]).map(n=>toolShortLabel(n, toolLibrary));
  const metadata=[...toolBadges, fileSize(job.result?.bytes)].filter(Boolean);
  const review=job.state==='ready'? `<button class="${highlight?'':'secondary'}" data-action="review-job" data-id="${id}" ${unavailable?'disabled':''}>Review start</button>`:
    `<span class="job-state">${esc(labels[job.state]??job.state)}</span>`;
  const prepare=job.file&&job.state==='ready'? `<button class="quiet" data-action="open-job-in-prepare" data-id="${id}" data-path="${esc(job.file)}" data-name="${filename}">Prepare &amp; sim</button>`:'';
  const restart=job.file&&job.state==='ready'? `<button class="secondary" data-action="open-restart-job" data-id="${id}">Restart from line…</button>`:'';
  const download=job.file&&job.state==='ready'? `<button class="quiet job-download" data-action="download-file" data-path="${esc(job.file)}" data-name="${filename}" ${unavailable?'disabled':''} aria-label="Download ${filename}">Download</button>`:'';
  return `<tr><td><strong>${filename}</strong>${metadata.length?`<span class="job-subline">${esc(metadata.join(' · '))}</span>`:''}</td><td><div class="job-row-actions">${review}${prepare}${restart}${download}</div></td></tr>`;
}

export function jobHistory(jobs, date) {
  if(!jobs.length)return '';
  const canRestart = job => !!job.file && ['halted','canceled','failed','unknown','ready','completed'].includes(job.state);
  return `<section class="panel job-history"><h2>Job history</h2><table aria-label="Job history"><tbody>${jobs.map(job=>
    `<tr><td><strong>${esc(jobName(job))}</strong><span class="job-subline">${esc(date(job.updated_at))}</span>${job.error?`<span class="job-error">${esc(job.error)}</span>`:''}</td><td><div class="job-row-actions"><span class="job-state">${esc(labels[job.state]??job.state)}</span>${canRestart(job)?`<button class="quiet" data-action="open-restart-job" data-id="${esc(job.id)}">Restart from line…</button>`:''}</div></td></tr>`).join('')}</tbody></table></section>`;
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

export function machiningJobs(jobs, setup, status, file, fmt, date, toolLibrary = null) {
  const recent=jobs.toReversed();
  const active=recent.find(job=>running.includes(job.state));
  const transferring=recent.some(job=>transfers.includes(job.state));
  const programs=recent.filter(job=>job.state==='ready'||transfers.includes(job.state));
  const history=recent.filter(job=>job.state!=='ready'&&!running.includes(job.state)&&!transfers.includes(job.state));
  const newest=programs.find(job=>job.state==='ready');
  const tool=status?.report?.tool?.[0];
  const origin=currentOrigin(setup);
  const probed=!origin ? probedOriginInfo(setup) : null;
  const originReady=!!origin || !!probed;
  const reviewReady=originReady && tool>=1 && tool<=99 && (!newest?.required_tools?.length || newest.required_tools.length===1 && newest.required_tools[0]===tool);
  const unavailable=!status?.connected || status.stale || status.report?.state!=='Idle' ||
    active || transferring || ['running','tool_change_wait'].includes(setup?.cutter?.state);
  return `<div class="jobs-console">
    ${active?activeJobCard(active, setup, status, toolLibrary):''}
    ${!active||programs.length?`<section class="panel jobs-programs"><div class="panel-head"><h2>Programs &amp; queue</h2><div class="actions"><a class="button quiet" href="#prepare">Open Prepare &amp; simulate</a><button type="button" class="quiet" data-action="open-restart-program">Restart from line…</button></div></div>
      ${active?'':uploadForm(file,unavailable,newest||!originReady)}
      ${programs.length?`<table aria-label="Programs"><tbody>${programs.map(job=>programRow(job,job===newest&&reviewReady&&!file,unavailable,toolLibrary)).join('')}</tbody></table>`:'<p class="fine">Upload a G-code file here or queue an inspected/optimized program from Prepare &amp; simulate.</p>'}
    </section>`:''}
    ${setupPanel(setup,status,newest,unavailable,origin,fmt,toolLibrary)}
    ${jobHistory(history,date)}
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
  const skipped=review.unchecked_moves?`<p>${review.unchecked_moves} moves are outside the straight tool-tip fixture check. Review those paths in CAM.</p>`:'';
  const issues=clearanceIssuesList(review.clearance_issues);
  return `<dl class="job-review-summary">${rows.map(([k,v])=>`<div><dt>${esc(k)}</dt><dd>${esc(v)}</dd></div>`).join('')}</dl>${issues}${skipped}<p>Confirm the stock is clamped, the cutter and path are clear, and the lid is closed.</p>`;
}
