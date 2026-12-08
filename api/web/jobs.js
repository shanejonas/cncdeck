import {toolName,toolProgress,xyz} from './machining.js';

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

function jobActions(job) {
  const id=esc(job.id);
  const primary=job.state==='running'?`<button class="secondary" data-action="pause-job" data-id="${id}">Pause</button>`:
    job.state==='paused'?`<button data-action="resume-job" data-id="${id}">Resume</button>`:
    job.state==='tool_change_wait'?`<button data-action="finish-cutter">Confirm tool installed</button>`:'';
  const cancel=['running','paused','tool_change_wait'].includes(job.state)?
    `<button class="quiet" data-action="cancel-job" data-id="${id}">Cancel job</button>`:'';
  return `<div class="actions">${primary}<button class="danger" data-action="halt-machining">Halt</button>${cancel}</div>`;
}

export function updateJobProgress(status) {
  const section=document.querySelector('[data-current-job]');
  if(!section)return;
  const report=status?.report;
  const percent=report?.progress?.[1];
  const jobState=section.dataset.currentJob;
  const valid=status?.connected && !status.stale &&
    ['running','paused','tool_change_wait'].includes(jobState) &&
    ['Run','Pause','Hold','Wait','Tool'].includes(report?.state) && Number.isFinite(percent) && percent>=0 && percent<=100;
  const progress=section.querySelector('.job-progress');
  progress.hidden=!valid;
  if(!valid)return;
  progress.querySelector('progress').value=percent;
  progress.querySelector('span').textContent=Math.round(percent)+'%';
}

function activeJobCard(job) {
  const toolWaitNote = job.state === 'tool_change_wait'
    ? '<p class="job-tool-wait" role="status">Install the requested tool in the spindle, then confirm to probe TLO and continue the program.</p>'
    : '';
  return `<section class="panel job-active" data-current-job="${esc(job.state)}">
    <header class="job-panel-heading"><div><h2>Current job</h2><p>${esc(jobName(job))}</p></div><span class="job-state">${esc(labels[job.state])}</span></header>
    ${toolWaitNote}
    <div class="job-progress" hidden><progress max="100" aria-label="Program progress"></progress><span></span></div>
    ${jobActions(job)}
  </section>`;
}

function currentOrigin(setup) {
  const origin=setup?.origin;
  const measurement=setup?.measurement;
  return origin?.state==='completed' && origin.result.revision===setup.workspace_revision &&
    measurement?.state==='completed' && origin.result.measurement_id===measurement.id ? origin : null;
}

function setupPanel(setup, status, prepared, busy, origin, fmt) {
  const measurement=setup?.measurement;
  const saved=!!origin;
  const setNow=!saved && setup?.can_apply_origin && measurement?.result?.plan.revision===setup?.workspace_revision;
  const tool=status?.report?.tool?.[0];
  const needs=prepared?.required_tools?.length===1 ? prepared.required_tools[0] : null;
  const cutterReady=tool>=1 && tool<=99 && Number.isFinite(status?.report?.tool?.[1]);
  const shouldPrepare=needs>=1 && needs<=99 && needs!==tool;
  const toolAction=shouldPrepare?`Prepare T${needs}`:'Change tool';
  const toolAttr=shouldPrepare?`data-tool-number="${needs}"`:'';
  const toolState=toolProgress(setup?.cutter);
  const measuring=['running','tool_change_wait'].includes(setup?.cutter?.state);
  const cutterActions=toolState||`<div class="actions"><button class="${saved&&prepared&&(!cutterReady||shouldPrepare)?'':'secondary'}" data-action="select-machine-tool" ${toolAttr} ${busy?'disabled':''}>${toolAction}</button>${cutterReady?`<button class="quiet" data-action="calibrate-machine-tool" ${busy?'disabled':''}>Calibrate cutter</button>`:''}</div>`;
  const frame=saved?`<strong>${esc(xyz(origin.result.g54))}</strong>`:'<span class="job-unset">Not set for this setup</span>';
  const reading=measurement?.result;
  const spans=[Number.isFinite(reading?.x_span_mm)?'X '+fmt(reading.x_span_mm)+(reading.right_x_from_fixed_jaw_mm!=null?' (jaw)':''):'',
    Number.isFinite(reading?.y_span_mm)?'Y '+fmt(reading.y_span_mm):''].filter(Boolean);
  const stock=saved&&spans.length?`<span class="job-subline">Stock ${spans.join(' · ')} mm</span>`:'';
  return `<section class="panel job-setup"><h2>Setup</h2>
    <div class="job-setup-row"><div><h3>G54 work origin</h3>${frame}${stock}</div>
      <a class="button ${saved?'secondary':''}" href="#workspace">${saved?'Workspace':setNow?'Set G54':'Locate stock'}</a>
    </div>
    <div class="job-setup-row job-setup-tool">
      <div><h3>Active tool</h3><strong>${esc(toolName(tool))}</strong>${Number.isFinite(status?.report?.tool?.[1])?`<span class="job-subline">TLO ${fmt(status.report.tool[1])} mm</span>`:''}
      ${!measuring && shouldPrepare?`<span class="job-subline">${esc(jobName(prepared))} uses T${needs}</span>`:''}</div>
      ${cutterActions}
    </div>
    ${setup?.cutter?.error?`<p class="job-error" role="alert">${esc(setup.cutter.error)}</p>`:''}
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

function programRow(job, highlight, unavailable) {
  const id=esc(job.id);
  const filename=esc(jobName(job));
  const metadata=[...(job.required_tools??[]).map(n=>'T'+n),fileSize(job.result?.bytes)].filter(Boolean);
  const review=job.state==='ready'? `<button class="${highlight?'':'secondary'}" data-action="review-job" data-id="${id}" ${unavailable?'disabled':''}>Review start</button>`:
    `<span class="job-state">${esc(labels[job.state]??job.state)}</span>`;
  const restart=job.file&&job.state==='ready'? `<button class="secondary" data-action="open-restart-job" data-id="${id}">Restart from line…</button>`:'';
  const download=job.file&&job.state==='ready'? `<button class="quiet job-download" data-action="download-file" data-path="${esc(job.file)}" data-name="${filename}" ${unavailable?'disabled':''} aria-label="Download ${filename}">Download</button>`:'';
  return `<tr><td><strong>${filename}</strong>${metadata.length?`<span class="job-subline">${esc(metadata.join(' · '))}</span>`:''}</td><td><div class="job-row-actions">${review}${restart}${download}</div></td></tr>`;
}

export function jobHistory(jobs, date) {
  if(!jobs.length)return '';
  const canRestart = job => !!job.file && ['halted','canceled','failed','ready','completed'].includes(job.state);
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

export function machiningJobs(jobs, setup, status, file, fmt, date) {
  const recent=jobs.toReversed();
  const active=recent.find(job=>running.includes(job.state));
  const transferring=recent.some(job=>transfers.includes(job.state));
  const programs=recent.filter(job=>job.state==='ready'||transfers.includes(job.state));
  const history=recent.filter(job=>job.state!=='ready'&&!running.includes(job.state)&&!transfers.includes(job.state));
  const newest=programs.find(job=>job.state==='ready');
  const tool=status?.report?.tool?.[0];
  const origin=currentOrigin(setup);
  const g54Ready=!!origin;
  const reviewReady=g54Ready && tool>=1 && tool<=99 && (!newest?.required_tools?.length || newest.required_tools.length===1 && newest.required_tools[0]===tool);
  const unavailable=!status?.connected || status.stale || status.report?.state!=='Idle' ||
    active || transferring || ['running','tool_change_wait'].includes(setup?.cutter?.state);
  return `<div class="jobs-console">
    ${active?activeJobCard(active):''}
    ${!active||programs.length?`<section class="panel jobs-programs"><div class="panel-head"><h2>Programs</h2><button type="button" class="quiet" data-action="open-restart-program">Restart G-code from line…</button></div>
      ${active?'':uploadForm(file,unavailable,newest||!g54Ready)}
      ${programs.length?`<table aria-label="Programs"><tbody>${programs.map(job=>programRow(job,job===newest&&reviewReady&&!file,unavailable)).join('')}</tbody></table>`:''}
    </section>`:''}
    ${setupPanel(setup,status,newest,unavailable,origin,fmt)}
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

export function jobReviewSummary(review, fmt) {
  const rows=[['G54',xyz(review.g54)],['Cutter',`T${review.tool} · TLO ${fmt(review.tlo_mm)} mm`],['Program moves',review.program.motion_blocks]];
  const runtime=formatRuntime(review.estimated_seconds);
  if(runtime)rows.push(['Estimated runtime',runtime]);
  if(review.multi_tool && Array.isArray(review.tools) && review.tools.length>1)rows.push(['Tool sequence',review.tools.map(t=>'T'+t).join(' → ')]);
  if(review.tool_library_used)rows.push(['Envelopes','Tool library envelopes active']);
  const skipped=review.unchecked_moves?`<p>${review.unchecked_moves} moves are outside the straight tool-tip fixture check. Review those paths in CAM.</p>`:'';
  const issues=clearanceIssuesList(review.clearance_issues);
  return `<dl class="job-review-summary">${rows.map(([k,v])=>`<div><dt>${k}</dt><dd>${esc(v)}</dd></div>`).join('')}</dl>${issues}${skipped}<p>Confirm the stock is clamped, the cutter and path are clear, and the lid is closed.</p>`;
}
