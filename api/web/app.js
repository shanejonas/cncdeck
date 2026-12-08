import {isProbeTool,machineControls,machineToolControls,toolName} from './machining.js';
import {clearanceIssuesList,jobHistory,jobName,jobReviewSummary,machiningJobs,updateJobProgress} from './jobs.js';
import {agenticView,updateApprovalBadge,updateAutonomyPill} from './agentic.js';
import {blankOperation,blankSetupSheet,collectSetupSheetDraft,setupSheetsView} from './setup-sheets.js';
import {blankToolDefinition,toolLibraryPanel} from './tool-library.js';
import {buildProbeSpec,defaultProbeForm,fetchCameraDataURL,machineExtrasView,updateOverrideLive} from './probing.js';
const $ = (selector, root = document) => root.querySelector(selector);
const esc = value => String(value ?? 'Unknown').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const fmt = (value, digits = 3) => typeof value === 'number' && Number.isFinite(value) ? value.toFixed(digits) : '—';
const time = value => value ? new Date(value).toLocaleTimeString([], {hour:'2-digit', minute:'2-digit', second:'2-digit'}) : 'Unknown';
const date = value => value ? new Date(value).toLocaleString() : 'Unknown';
const bool = (value, yes = 'Yes', no = 'No') => value == null ? 'Unknown' : value ? yes : no;
const badge = (text, style = '') => `<span class="badge ${style}">${esc(text)}</span>`;
const list = items => `<ul class="bullet-list">${(items || []).map(x => `<li>${esc(x)}</li>`).join('')}</ul>`;
const details = value => `<details><summary>View report data</summary><pre>${esc(JSON.stringify(value, null, 2))}</pre></details>`;
const kv = pairs => `<dl class="kv">${pairs.map(([key,value])=>`<dt>${esc(key)}</dt><dd>${esc(value ?? 'Unknown')}</dd>`).join('')}</dl>`;
const table = (head, rows) => `<div class="table-wrap"><table><thead><tr>${head.map(x=>`<th>${esc(x)}</th>`).join('')}</tr></thead><tbody>${rows.map(row=>`<tr>${row.map(x=>`<td>${x}</td>`).join('')}</tr>`).join('')}</tbody></table></div>`;
const panel = (title, body, actions = '') => `<section class="panel"><div class="panel-head"><h2>${esc(title)}</h2>${actions}</div>${body}</section>`;
const empty = (title, message) => `<div class="empty"><strong>${esc(title)}</strong>${esc(message)}</div>`;
const button = (action, title, extra = '', style = 'secondary') => `<button class="${style}" data-action="${action}" ${extra}>${esc(title)}</button>`;
const pages = {
  workspace:['Workspace',''],
  machine:['Machine',''],
  tools:['Tools & inputs','Inspect tool offsets, manage the tool library, and verify physical input transitions.'],
  configuration:['Configuration','Private backups, selected settings, and a profile for this machine.'],
  program:['Program inspection','Understand a program before it ever reaches the machine.'],
  files:['Files & jobs',''],
  firmware:['Firmware','Check release versions and download a verified image.'],
  agent:['Agent & approvals','Configure agent autonomy and approve or reject proposed machine actions.'],
  'setup-sheets':['Setup sheets','Track multi-operation parts, workholding, WCS offsets, and op completion.'],
};
const state = {page:'machine',status:null,readiness:null,tools:null,toolLibrary:[],toolDraft:null,profile:null,configurations:[],files:[],jobs:[],jobFile:null,machining:null,manual:null,jogStep:1,firmware:null,firmwareOperations:[],artifact:null,toolCheck:null,input:null,diff:null,program:null,programText:'',programName:'',events:[],autonomy:null,approvals:[],setupSheets:[],setupSheetDraft:null,probeForm:defaultProbeForm(),probeReview:null,probeResult:null,mdiResult:null,overrideSliders:{feed:100,spindle:100},cameraChecked:false,cameraStatus:null,cameraDataURL:'',cameraCapturedAt:'',cameraError:'',cameraAutoRefresh:false,busy:false,offline:false,authenticated:false,token:'',source:'community'};
let authRequired = false, eventsAbort = null, lastEventID = '', lastEventStatus = '', pageLoad = 0, cameraTimer = null, cameraLoading = false;
const drafts = new Map();
let workspaceUI=null, workspaceLoading=false;

function rememberFields() {
  for(const field of document.querySelectorAll('#content input[id],#content select[id]')) {
    if(field.type === 'file' || field.type === 'range' || field.type === 'checkbox' || field.type === 'radio') continue;
    if(field.closest('#autonomy-form,#tool-library-form,#setup-sheet-form,#probe-routine-form')) continue;
    drafts.set(field.id,field.value);
  }
}
function restoreFields() {
  for(const [id,value] of drafts) {
    const field=document.getElementById(id);
    if(!field || !$('#content').contains(field))continue;
    if(field.tagName!=='SELECT' || Array.from(field.options).some(option=>option.value===value))field.value=value;
  }
}

function headers() { return {'X-CNCdeck-Client':'web', ...(state.token ? {Authorization:`Bearer ${state.token}`} : {})}; }
const newRequestKey=()=>Array.from(crypto.getRandomValues(new Uint8Array(16)),v=>v.toString(16).padStart(2,'0')).join('');
async function api(path, method = 'GET', body = undefined, raw = false) {
  const timeoutMs = path === '/machining/stock/probe' ? 735000 : (path === '/workspace/jaws/indication/run' || path === '/machining/probe-routines/run') ? 370000 : 145000;
  const res = await fetch(path, {method, credentials:'omit', redirect:'error', headers:{...headers(), ...(body !== undefined ? {'Content-Type':raw ? 'application/octet-stream' : 'application/json'} : {}), ...(method==='POST' && (path.startsWith('/jobs?') || path.startsWith('/machining/manual/') || /^\/machining\/jobs\/[^/]+\/start$/.test(path)) ? {'Idempotency-Key':newRequestKey()} : {})}, body:body === undefined ? undefined : raw ? body : JSON.stringify(body), signal:AbortSignal.timeout(timeoutMs)});
  if (res.status === 401) { showLogin(); throw new Error('The API token was not accepted. Enter the token configured on the daemon.'); }
  const text = await res.text();
  let data; try { data = JSON.parse(text); } catch { data = null; }
  if (!res.ok) { const error = new Error(data?.error || text.trim() || `Request failed (${res.status})`); error.status=res.status; error.result=data?.result; throw error; }
  return data;
}
async function optionalProfile() { try { return await api('/profile'); } catch(e) { if(e.status===404) return null; throw e; } }
function stopCameraTimer() { if(cameraTimer) { clearInterval(cameraTimer); cameraTimer = null; } }
function syncCameraTimer() {
  const shouldRun = state.authenticated && state.page === 'machine' && !!state.cameraStatus?.configured && state.cameraAutoRefresh;
  if(!shouldRun) { stopCameraTimer(); return; }
  if(!cameraTimer) cameraTimer = setInterval(() => { refreshCameraSnapshot(); }, 3000);
}
async function refreshCameraSnapshot() {
  if(cameraLoading || !state.authenticated || !state.cameraStatus?.configured) return;
  cameraLoading = true;
  try {
    const url = await fetchCameraDataURL(headers);
    state.cameraDataURL = url;
    state.cameraCapturedAt = new Date().toISOString();
    state.cameraError = '';
    const img = $('#camera-snapshot-img'), ph = $('#camera-placeholder'), ts = $('#camera-captured-at');
    if(img) { img.src = url; img.hidden = false; }
    if(ph) ph.hidden = true;
    if(ts) ts.textContent = 'Captured ' + time(state.cameraCapturedAt);
  } catch(e) {
    state.cameraError = e.message || 'Camera snapshot unavailable';
    const ph = $('#camera-placeholder');
    if(ph && !state.cameraDataURL) { ph.textContent = state.cameraError; ph.hidden = false; }
  } finally {
    cameraLoading = false;
  }
}
async function ensureCameraStatus() {
  if(state.cameraChecked) return;
  state.cameraChecked = true;
  try {
    state.cameraStatus = await api('/camera/status');
    if(state.cameraStatus?.configured) refreshCameraSnapshot();
  } catch {
    state.cameraStatus = {configured: false};
  }
}
async function refreshAgentOverview() {
  if(!state.authenticated) return;
  try {
    const [autonomy, approvals] = await Promise.all([api('/autonomy'), api('/approvals?state=pending')]);
    if(autonomy) { state.autonomy = autonomy; updateAutonomyPill(autonomy); }
    if(Array.isArray(approvals)) {
      const nonPending = state.approvals.filter(p => p.state !== 'pending');
      state.approvals = [...approvals, ...nonPending];
      updateApprovalBadge(approvals);
    }
  } catch {
    // Background badge refresh stays quiet when endpoints are unavailable.
  }
}
async function readAgentPage() {
  const [autonomy, approvals] = await Promise.all([api('/autonomy'), api('/approvals')]);
  state.autonomy = autonomy;
  state.approvals = approvals || [];
  updateApprovalBadge(state.approvals);
  updateAutonomyPill(state.autonomy);
}
async function readToolLibrary() {
  const list = await api('/tool-library');
  state.toolLibrary = Array.isArray(list) ? list : [];
}
async function readSetupSheets() {
  const [sheets, jobs] = await Promise.all([api('/setup-sheets'), api('/jobs').catch(() => [])]);
  state.setupSheets = Array.isArray(sheets) ? sheets : [];
  state.jobs = Array.isArray(jobs) ? jobs : [];
}
function showError(error) { $('#error').textContent = error.message || String(error); $('#error').hidden=false; }
function notify(message) { $('#notice').textContent=message; $('#notice').hidden=false; }
function clearMessages() { $('#error').hidden=true; $('#notice').hidden=true; }
function showLogin() {
  workspaceUI?.dispose();workspaceUI=null;
  stopCameraTimer();
  state.authenticated=false; state.token=''; state.autonomy=null; state.approvals=[]; state.cameraChecked=false; state.cameraStatus=null; eventsAbort?.abort();
  updateApprovalBadge([]); updateAutonomyPill(null);
  $('#login').hidden=false; $('#content').hidden=true; $('#lock').hidden=true;
  $('#connection-label').textContent='Authentication required'; $('#connection-dot').className='dot';
  $('#state-badge').textContent='Locked'; $('#state-badge').className='badge neutral';
}
function updateLive() {
  const s=state.status, r=s?.report, unavailable=state.offline || !s?.connected, stale=unavailable || s?.stale;
  $('#state-badge').textContent=unavailable ? 'Disconnected' : s?.stale ? 'Stale observation' : r?.state || 'Waiting';
  $('#state-badge').className=`badge ${unavailable ? 'bad' : s?.stale || r?.state!=='Idle' ? 'warn' : ''}`;
  $('#connection-dot').className=`dot ${unavailable ? 'offline' : s?.stale ? '' : 'live'}`;
  $('#connection-label').textContent=unavailable ? 'Connection unavailable' : s?.stale ? 'Status is stale' : s?.capability==='simulator' ? 'Simulator connected' : 'Machine connected';
  $('#connection-target').textContent=s?.target || 'Waiting for the daemon';
  $('#access-label').textContent=s?.capability==='simulator' ? 'SIMULATOR' : (s?.capability || 'UNKNOWN ACCESS').replaceAll('-',' ').toUpperCase();
  $('#observed').textContent=`${stale ? 'Last observation' : 'Observed'} ${date(s?.last_observed_at)}${stale ? ' · values may be outdated' : ''}`;
  $('#footer-mode').textContent=s?.capability==='simulator' ? 'simulator connection' : s?.capability==='machining'?'Machine controls enabled':s?.capability==='fixed-jaw-indication' ? 'fixed-jaw indication only' : 'physical motion disabled';
  for(const element of document.querySelectorAll('[data-axis]')) {
    const key=element.dataset.coordinate==='work' ? 'work_position' : 'machine_position';
    element.textContent=fmt(r?.[key]?.[Number(element.dataset.axis)]);
  }
  if($('#rpm')) $('#rpm').textContent=fmt(r?.spindle?.[0],0);
  if($('#active-tool')) $('#active-tool').textContent=toolName(r?.tool?.[0]);
  if($('#active-tlo')) $('#active-tlo').textContent=fmt(r?.tool?.[1]);
  if($('#position-age')) $('#position-age').hidden=!stale;
  if($('#activity')) $('#activity').innerHTML=activity();
  updateOverrideLive(s);
  updateJobProgress(s);
}
function activity() {
  if(!state.events.length) return '<p>Waiting for new machine events.</p>';
  return `<ul class="activity">${state.events.slice(0,6).map(e=>`<li><time>${esc(time(e.at))}</time><span>${esc(e.message)}</span></li>`).join('')}</ul>`;
}
function addEvent(message, at = new Date().toISOString()) { state.events.unshift({message,at}); state.events.length=Math.min(30,state.events.length); updateLive(); }
function checkRow(label, value, yes='Confirmed', no='Needs attention', goodValue=true) {
  return `<li><span>${esc(label)}</span><span class="check-value ${value==null ? 'warn' : value===goodValue ? 'good' : 'warn'}">${esc(bool(value,yes,no))}</span></li>`;
}
function machineView() {
  const s=state.status, r=s?.report, ready=state.readiness, d=ready?.diagnostic;
  const unit={'0':'mm','1':'in'}[r?.fields?.C?.split(',')[2]] || '';
  const hasControls=machiningEnabled();
  const controls=hasControls?machineControls(s,ready,state.manual,state.jogStep):null;
  const axes=['X','Y','Z'].map((axis,i)=>`<tr>
    <th scope="row"><span>${axis}</span></th>
    <td class="axis-value" data-axis="${i}">${fmt(r?.machine_position?.[i])}</td>
    <td data-axis="${i}" data-coordinate="work">${fmt(r?.work_position?.[i])}</td>
  </tr>`).join('');
  const motion=`<section class="panel machine-motion" aria-labelledby="machine-motion-title">
    <header class="machine-panel-heading"><h2 id="machine-motion-title">${hasControls?'Position & jog':'Position'}</h2>${controls?.motion??''}</header>
    <div class="machine-motion-body${hasControls?'':' machine-position-only'}">
      <div>
        <table class="machine-dials" aria-label="Axis positions"><thead><tr><th scope="col">Axis</th><th scope="col">Machine ${unit?`<small>${unit}</small>`:''}</th><th scope="col">Work</th></tr></thead><tbody>${axes}</tbody></table>
        <p id="position-age" class="machine-action-status" hidden>Last reported positions</p>
      </div>
      ${controls?.jog??''}
    </div>
    ${controls?.pending??''}
  </section>`;
  const tool=`<section class="panel machine-tool" aria-labelledby="machine-tool-title">
    <h2 id="machine-tool-title">Tool</h2>
    <dl class="machine-tool-current">
      <div><dt>Active</dt><dd id="active-tool">${esc(toolName(r?.tool?.[0]))}</dd></div>
      <div><dt>TLO</dt><dd><span id="active-tlo">${fmt(r?.tool?.[1])}</span><small> mm</small></dd></div>
    </dl>
    ${hasControls?machineToolControls(state.machining,s,state.manual):''}
    ${controls?.ext??''}
  </section>`;
  const checks=`<ul class="checks machine-checks"><li><span>Spindle</span><span class="check-value"><span id="rpm">${fmt(r?.spindle?.[0],0)}</span> RPM</span></li>${checkRow('XYZ',ready?.homed,'Homed','Needs homing')}${checkRow('E-stop',d?.emergency_stop,'Active','Clear',false)}${checkRow('Probe',d?.probe_triggered,'Contact','Clear',false)}</ul>`;
  const details=`<div class="machine-detail-list">
    <details><summary>Inputs and connection</summary>
      <ul class="checks">${checkRow('Cover',ready?.lid_closed,'Closed','Open')}${checkRow('Spindle enable',d?.spindle_on,'On','Off',false)}${checkRow('Laser enable',d?.laser_on,'On','Off',false)}</ul>
      ${kv([['Model',ready?.identity?.model],['Firmware',ready?.identity?.version],['Connection',s?.target],['Protocol',s?.protocol]])}
    </details>
    <details><summary>Recent activity</summary><div id="activity">${activity()}</div></details>
  </div>`;
  return `<div class="machine-console">${motion}${tool}<section class="panel machine-status"><h2>Machine status</h2>${checks}${details}</section>${machineExtrasView(state,{fmt,date,time})}</div>`;
}

function inputView() {
  const r=state.input, v=r?.result, saved=state.profile?.input_checks || {};
  let body=`<p>Verify a closed/open/closed or released/pressed/released transition while the machine stays stopped.</p><form id="input-form"><div class="form-grid"><div><label for="input-kind">Input</label><select id="input-kind" name="input"><option value="cover">Cover</option><option value="probe">Probe / touchplate</option><option value="toolsetter">Tool setter</option><option value="estop">Emergency stop</option></select></div><div><label>Saved checks</label><p>${Object.keys(saved).length ? esc(Object.keys(saved).join(', ')) : 'None yet'}</p></div></div><button type="submit" ${!state.profile?'disabled':''}>Begin input check</button>${!state.profile?'<p>Save a machine profile in Configuration first.</p>':''}</form>`;
  if(r && v) {
    const index=v.samples?.length || 0, next=v.steps?.[index];
    body+=`<div class="section-space"><h3>${esc(v.input)} · ${esc(r.state)}</h3><ol class="step-list">${(v.steps||[]).map((step,i)=>`<li class="${i<index?'done':i===index?'current':''}">${i+1}. ${esc(step)}${i<index?' ✓':''}</li>`).join('')}</ol>`;
    if(r.state==='sampling' && next) body+=`<p>Place <strong>${esc(v.input)}</strong> in state <strong>${esc(next)}</strong> and hold it there. Click below only after you have done this.</p>${button('input-sample',`I have ${next==='pressed'?'pressed':next==='released'?'released':next} it — take readings`,`data-state="${esc(next)}"`,'')}`;
    if(r.state==='completed') body+='<div class="result">Input changed and returned as expected. Verification saved.</div>';
    if(r.error) body+=`<div class="result failed">${esc(r.error)}</div>`;
    if(v.input==='estop') body+='<p class="fine">Pressing E-stop may leave the machine in Alarm. This interface does not unlock it.</p>';
    body+=`<p class="fine">Check ${esc(r.id)}</p></div>`;
  }
  return body;
}
function toolsView() {
  const t=state.tools, c=state.toolCheck;
  const summary=t ? kv([['Active tool',t.active_tool],['Target tool',t.target_tool],['Status TLO',`${fmt(t.status_tlo_mm,4)} mm`],['Coordinate TLO',`${fmt(t.coordinate_tlo_mm,4)} mm`],['Reports agree',bool(t.tlo_reports_consistent)],['Work coordinates',t.coordinate_system],['Current measurement',`${fmt(t.current_tool_measurement_mm)} mm`],['Reference measurement',`${fmt(t.reference_tool_measurement_mm)} mm`],['Setter position',(t.setter_position_machine_mm||[]).map(v=>fmt(v)).join(', ')+' mm'],['Probe input',bool(t.diagnostic?.probe_triggered,'Contact','Clear')],['Tool setter input',bool(t.diagnostic?.calibration_triggered,'Contact','Clear')],['Observed',date(t.status?.last_observed_at)]])+`<p class="fine">Offset agreement does not establish physical calibration. Last probe data may predate this session.</p>${details(t)}` : empty('Tool report unavailable','Refresh to query tool offsets and inputs.');
  const form=`<form id="tool-form"><p>Compare the installed setup with the tool and offset you expect. These values are never written to the machine.</p><div class="form-grid"><div><label for="expected-tool">Expected tool</label><input id="expected-tool" name="tool" type="number" min="0" max="999999" step="1" placeholder="e.g. 3" required></div><div><label for="expected-tlo">Expected TLO (mm, optional)</label><input id="expected-tlo" name="tlo" type="number" step="any" placeholder="e.g. −20.734"></div><div><label for="tolerance">Tolerance (mm)</label><input id="tolerance" name="tolerance" type="number" min="0.0001" max="1" step="any" value="0.002" required></div><div><label for="probe-type">Probe check</label><select id="probe-type" name="probe"><option value="">Tool and TLO only</option><option value="wired-touchplate">Wired touchplate</option><option value="wireless-probe">Wireless probe</option></select></div></div><button type="submit">Check expected setup</button></form>${c?`<div class="result ${c.passed?'':'failed'}"><strong>${c.passed?'Check passed':'Setup needs attention'}</strong>${list(c.problems)}</div>`:''}`;
  return `<div class="grid equal"><div>${panel('Reported tool setup',summary)}</div><div>${panel('Compare expected setup',form)}${panel('Physical input checks',inputView())}</div></div>${toolLibraryPanel(state,{fmt,date})}`;
}
function configurationView() {
  const p=state.profile, configs=state.configurations;
  const rows=['X','Y','Z'].map(axis=>{const l=p?.axes?.[axis];return [esc(axis),esc(l?.minimum_mm ?? 'Unknown'),esc(l?.maximum_mm ?? 'Unknown'),esc(l?.max_feed_mm_min ?? 'Unknown')];});
  const profile=p ? kv([['Machine',p.model],['Firmware',p.firmware],['Protocol',p.protocol],['Backup',p.configuration_id],['Saved',date(p.saved_at)]])+table(['Axis','Min · mm','Max · mm','Feed · mm/min'],rows)+`<p class="fine">Only explicit settings are included. Missing limits remain unknown. Input checks are invalidated when a new backup detects a changed configuration.</p><div class="actions">${button('export-profile','Export connection profile')}</div>` : empty('No machine profile','Take a configuration backup, then save a profile from it.');
  const options=configs.map(c=>`<option value="${esc(c.id)}">${esc(date(c.captured_at))} · ${esc(c.id.slice(0,8))}</option>`).join('');
  const backups=table(['Captured','Firmware','Files','Actions'],[...configs].reverse().map(c=>[esc(date(c.captured_at)),esc(c.identity?.version),esc(c.files?.map(f=>f.local).join(', ')),`<div class="actions">${button('save-profile','Save profile',`data-id="${esc(c.id)}"`)}${button('show-config','Settings',`data-id="${esc(c.id)}"`)}</div>`]));
  const diff=`<form id="diff-form"><div class="form-grid"><div><label for="before">Before</label><select id="before" name="before">${options}</select></div><div><label for="after">After</label><select id="after" name="after">${options}</select></div></div><button type="submit" ${configs.length<2?'disabled':''}>Compare backups</button></form>${state.diff?`<p>Configuration content ${state.diff.content_changed?'changed':'is unchanged'}.</p>${state.diff.settings?.length?table(['Setting','Before','After'],state.diff.settings.map(s=>[esc(s.key),esc(s.before ?? 'Not set'),esc(s.after ?? 'Not set')])):'<p>No selected settings changed.</p>'}<p class="fine">${esc(state.diff.notes)}</p>`:''}`;
  const settings=state.selectedConfig || (p ? {settings:p.settings,id:p.configuration_id}:null);
  return `<div class="grid equal"><div>${panel('Saved profile',profile)}${panel('Compare configuration',diff)}</div><div>${panel('Configuration backups',`<p>Selected SD files are stored privately on the daemon. Public reports show selected settings and hashes, without credentials.</p>${configs.length?backups:empty('No backups yet','Create your first snapshot of the machine configuration.')}`,button('backup','Take backup','',''))}${settings?panel('Selected settings',`<p class="fine">Backup ${esc(settings.id)}</p>${table(['Setting','Value'],Object.entries(settings.settings||{}).sort().map(([k,v])=>[esc(k),esc(v)]))}`):''}</div></div>`;
}
function programResult(result) {
  if(!result) return empty('No program inspected','Choose a local G-code file or paste a program. Inspection never uploads or executes it.');
  const p=result.program || result;
  const extents=Object.entries(p.machine_bounds_mm||{}).map(([a,v])=>[esc(a),fmt(v.min),fmt(v.max)]);
  return `<div class="panel-head"><h2>Inspection result</h2>${badge(p.geometry_complete?'Geometry covered':'Partial geometry',p.geometry_complete?'neutral':'warn')}</div>${kv([['Program',state.programName || 'Pasted program'],['Motion blocks',p.motion_blocks],['Units',(p.units_used||[]).join(', ')||'Unknown'],['Coordinates',(p.coordinate_systems||[]).join(', ')||'Unknown'],['Requested tools',(p.requested_tools||[]).join(', ')||'None'],['Feed range',p.feed_mm_min?`${fmt(p.feed_mm_min.min,1)} – ${fmt(p.feed_mm_min.max,1)} mm/min`:'Not established'],['Spindle commands',p.spindle_rpm_commands?`${fmt(p.spindle_rpm_commands.min,0)} – ${fmt(p.spindle_rpm_commands.max,0)} RPM`:'None']])}${extents.length?`<h3>Machine extents</h3>${table(['Axis','Minimum · mm','Maximum · mm'],extents)}`:''}${result.setup_problems?.length?`<div class="result failed"><strong>Machine setup needs attention</strong>${list(result.setup_problems)}</div>`:''}<h3 class="section-space">Program issues</h3>${p.issues?.length?`<ol class="issues">${p.issues.map(i=>`<li><strong>Line ${esc(i.line)}</strong> · ${esc(i.message)}</li>`).join('')}</ol>`:'<p>No issues reported by the supported checks.</p>'}${p.details_truncated?'<p>Additional details were omitted after the report limit.</p>':''}<p class="fine">Geometry coverage is not a collision check or permission to run. Unknown commands, offsets and limits must be reviewed separately.</p><div class="actions">${button('export-program','Export report')}</div>${details(result)}`;
}
function programView() {
  return `<div class="grid equal">${panel('G-code program',`<div class="field"><label for="program-file">Choose a local file (up to 32 MiB)</label><input id="program-file" type="file" accept=".nc,.gcode,.tap,.txt"></div><label for="program-text">Or paste G-code</label><textarea id="program-text" spellcheck="false" placeholder="G21 G90 G54&#10;G1 X10 F100">${esc(state.programText)}</textarea><p>Offline inspection uses only the program. Machine preflight also queries current offsets, tools and inputs, and uses your saved profile.</p><div class="actions">${button('inspect','Inspect offline','','')}${button('preflight','Check against machine')}</div><p class="fine">The program is sent to the local daemon for analysis. It is never sent to the machine.</p>`)}<section class="panel" id="program-result">${programResult(state.program)}</section></div>`;
}
function storageAllowed() { return ['stationary-storage','firmware-maintenance','simulator'].includes(state.status?.capability); }
function machiningEnabled(){return state.status?.capability==='machining';}
async function readJobs(){
  state.jobs=await api('/jobs');
  if(machiningEnabled())state.machining=await api('/machining/setup');
}
function filesView() {
  if(machiningEnabled())return machiningJobs(state.jobs,state.machining,state.status,state.jobFile,fmt,date);
  const enabled=storageAllowed();
  const rows=state.files.map(f=>[esc(f.name),esc(f.size),esc(f.modified || '—')]);
  const uploaded=state.upload?`<div class="result"><strong>${esc(state.upload.path.split('/').pop())}</strong>
    <div class="actions">${button('download-file','Download',`data-path="${esc(state.upload.path)}"`)}${button('delete-file','Delete',`data-path="${esc(state.upload.path)}"`,'danger')}</div>
  </div>`:'';
  const storage=enabled?`<form id="upload-form" class="job-upload"><div><label for="upload-file">File</label><input id="upload-file" type="file" required></div><button type="submit">Upload file</button></form>
    ${uploaded}${rows.length?table(['Name','Bytes','Modified'],rows):''}
    <details><summary>Download a previously uploaded file</summary><form id="owned-file-form"><label for="owned-path">Machine path</label><input id="owned-path" name="path" required><div class="actions"><button type="submit">Download</button></div></form></details>`:
    '<p>File transfers require machine storage access.</p>';
  return `<div class="jobs-console"><section class="panel jobs-programs"><h2>Files</h2>${storage}</section>${jobHistory(state.jobs.toReversed(),date)}</div>`;
}

function firmwareView() {
  const f=state.firmware, a=state.artifact;
  return `<div class="grid equal">${panel('Check releases',`<form id="firmware-form"><p>Community releases are the default. Checking a release and downloading it do not install firmware or restart the machine.</p><label for="firmware-source">Release source</label><select id="firmware-source" name="source"><option value="community" ${state.source==='community'?'selected':''}>Carvera Community</option><option value="official" ${state.source==='official'?'selected':''}>Makera official</option></select><div class="actions section-space"><button type="submit">Check for updates</button></div></form>${f?`<div class="section-space">${kv([['Installed',f.installed_version],['Latest',f.latest?.version],['Comparison',f.status?.replaceAll('_',' ')],['Pending installations',f.pending_installations?.length ?? 0]])}<div class="actions">${button('download-firmware','Download this release','','')}</div></div>${details(f)}`:''}${a?`<div class="result"><strong>Firmware downloaded</strong>${kv([['Version',a.release?.version],['Artifact',a.id],['Bytes',a.release?.bytes],['SHA-256',a.release?.sha256]])}</div>`:''}<p class="fine">Installation is available through the CLI in firmware maintenance mode. It resets the controller and may trigger startup movement.</p>`)}${panel('Installation history',state.firmwareOperations.length?table(['Operation','State','Updated'],state.firmwareOperations.map(o=>[esc(o.id),badge(o.state,o.state==='completed'?'':'warn'),esc(date(o.updated_at))])):empty('No installations recorded','Firmware operations are saved in the daemon’s database.'))}</div>`;
}
function render() {
  const [title,description]=pages[state.page]; document.title=`CNCdeck · ${title}`;
  $('#page-title').textContent=title; $('#page-description').textContent=description;
  for(const a of document.querySelectorAll('nav a')) { if(a.dataset.page===state.page) a.setAttribute('aria-current','page'); else a.removeAttribute('aria-current'); }
  if(!state.authenticated) return;
  if(state.page==='workspace') {
    stopCameraTimer();
    if(!$('#workspace-root')) $('#content').innerHTML='<div id="workspace-root"><p>Loading workspace…</p></div>';
    if(!workspaceUI&&!workspaceLoading){
      workspaceLoading=true;const host=$('#workspace-root');
      import('./workspace.js').then(async module=>{if(host.isConnected&&state.authenticated){const ui=await module.mountWorkspace(host,api,headers);if(host.isConnected&&state.authenticated&&state.page==='workspace')workspaceUI=ui;else ui.dispose();}}).catch(showError).finally(()=>{workspaceLoading=false;if(state.authenticated&&state.page==='workspace'&&!workspaceUI&&!host.isConnected)render();});
    }
    $('#refresh').disabled=state.busy;updateLive();return;
  }
  workspaceUI?.dispose();workspaceUI=null;
  rememberFields();
  const views={
    machine:machineView,
    tools:toolsView,
    configuration:configurationView,
    program:programView,
    files:filesView,
    firmware:firmwareView,
    agent:()=>agenticView(state,{date}),
    'setup-sheets':()=>setupSheetsView(state,{fmt,date}),
  };
  $('#content').innerHTML=views[state.page]();
  restoreFields();
  for(const detail of document.querySelectorAll('.machine-detail-list details')){
    detail.open=drafts.get('machine-'+detail.querySelector('summary').textContent)===true;
  }
  const probingDetail=$('#machine-probing-panel');
  if(probingDetail) probingDetail.open=drafts.get('machine-probing-panel')===true || !!state.probeReview || !!state.probeResult;
  for(const b of $('#content').querySelectorAll('button')) { if(state.busy && b.dataset.action!=='halt-machining') b.disabled=true; }
  $('#refresh').disabled=state.busy; updateLive(); syncCameraTimer();
}
async function loadPage() {
  const generation=++pageLoad, page=state.page;
  try {
    if(page==='machine') {
      await readMachine();
      if(['machining','simulator'].includes(state.status?.capability)) await ensureCameraStatus();
    }
    if(page==='tools') {
      state.tools=await api('/tools');
      state.profile=await optionalProfile();
      try { await readToolLibrary(); } catch(e) { if(e.status!==404) throw e; }
    }
    if(page==='configuration') { state.configurations=await api('/configuration'); state.profile=await optionalProfile(); }
    if(page==='files') { await readJobs(); if(!machiningEnabled() && storageAllowed()) state.files=await api('/files'); }
    if(page==='firmware') state.firmwareOperations=await api('/firmware/operations');
    if(page==='agent') await readAgentPage();
    if(page==='setup-sheets') await readSetupSheets();
    if(generation===pageLoad) render();
  } catch(e) { if(generation===pageLoad) showError(e); }
}
async function readMachine() {
  if(machiningEnabled())state.machining=await api('/machining/setup');
  if(!state.status?.connected || state.status.stale || !['Idle','Alarm'].includes(state.status.report?.state))return;
  try {
    state.readiness=await api('/readiness');
  } catch(e) {
    if(e.status!==409)throw e;
  }
}
const manualDone = record => ['completed','failed','canceled','halted','unknown'].includes(record.state);
function machineDisplayState() {
  const status=state.status;
  const d=state.readiness?.diagnostic;
  return JSON.stringify([status?.connected,status?.stale,status?.report?.state,status?.report?.spindle?.[0],
    state.machining?.cutter,state.readiness?.homed,state.readiness?.lid_closed,
    d?.spindle_on,d?.laser_on,d?.emergency_stop,d?.probe_triggered,d?.ext_on,state.manual]);
}
async function runAction(action) {
  if(state.busy) return; clearMessages(); state.busy=true;
  const disabled=[]; for(const b of document.querySelectorAll('#content button,#refresh')) { if(b.dataset.action==='halt-machining')continue; disabled.push([b,b.disabled]); b.disabled=true; }
  try { await action(); } catch(e) { showError(e); } finally { state.busy=false; for(const [b,wasDisabled] of disabled) b.disabled=wasDisabled; render(); }
}
function saveFile(name, data, type='application/json') {
  const blob=data instanceof Blob?data:new Blob([typeof data==='string'?data:JSON.stringify(data,null,2)+'\n'],{type});
  const url=URL.createObjectURL(blob), a=document.createElement('a'); a.href=url; a.download=name; a.click(); setTimeout(()=>URL.revokeObjectURL(url),1000);
}
async function downloadFile(path, name) {
  const res=await fetch(`/files/content?path=${encodeURIComponent(path)}`,{headers:headers(),credentials:'omit',redirect:'error',signal:AbortSignal.timeout(120000)});
  if(!res.ok) { const error=await res.json(); throw new Error(error.error || `Download failed (${res.status})`); }
  saveFile(name || path.split('/').pop(),await res.blob(),'application/octet-stream');
}
function confirmAction(title,detail) {
  const d=$('#confirm-dialog'); $('#confirm-title').textContent=title; $('#confirm-detail').textContent=detail;
  return new Promise(resolve=>{ d.returnValue='cancel'; d.addEventListener('close',()=>resolve(d.returnValue==='confirm'),{once:true}); d.showModal(); });
}
const jobReviewDialog = $('#job-review-dialog');
const jobReviewStart = $('#job-review-start');
let jobReview = null;
let jobReviewRequest = 0;
function jobReviewError(message) {
  const alert=$('#job-review-error');
  alert.hidden=false;
  alert.textContent=message;
}
async function openJobReview(id) {
  const request=++jobReviewRequest;
  jobReview=null;
  jobReviewStart.hidden=true;
  jobReviewStart.disabled=true;
  $('#job-review-close').textContent='Close';
  $('#job-review-error').hidden=true;
  $('#job-review-title').textContent='Start '+jobName(state.jobs.find(job=>job.id===id))+'?';
  const body=$('#job-review-body');
  body.textContent='Checking the program and setup…';
  jobReviewDialog.showModal();
  $('#job-review-title').focus();
  try {
    const result=await api('/machining/jobs/'+encodeURIComponent(id)+'/review','POST');
    if(request!==jobReviewRequest)return;
    if(result.problems.length){
      body.innerHTML=clearanceIssuesList(result.clearance_issues);
      jobReviewError(result.problems.join('\n'));
      return;
    }
    body.innerHTML=jobReviewSummary(result,fmt);
    jobReview=result;
    jobReviewStart.hidden=false;
    jobReviewStart.disabled=false;
    $('#job-review-close').textContent='Cancel';
  } catch(e) {
    if(request===jobReviewRequest){
      body.textContent='';
      jobReviewError(e.message);
    }
  }
}
$('#job-review-close').addEventListener('click',()=>jobReviewDialog.close());
jobReviewDialog.addEventListener('close',()=>{
  jobReviewRequest++;
  jobReview=null;
});
jobReviewStart.addEventListener('click',()=>runAction(async()=>{
  if(!jobReview)return;
  const review=jobReview;
  jobReviewStart.disabled=true;
  try{
    await api('/machining/jobs/'+encodeURIComponent(review.job_id)+'/start','POST',{review_id:review.id,confirmed:true});
    jobReviewDialog.close();
    await readJobs();
  }catch(e){
    jobReviewError(e.message);
  }
}));
function selectJobFile(file) {
  if(!file || state.busy)return;
  if(file.size>33554432){
    state.jobFile=null;
    showError(new Error('Choose a G-code file up to 32 MiB.'));
  }else{
    clearMessages();
    state.jobFile=file;
  }
  render();
}
document.addEventListener('change',event=>{
  if(event.target.id==='job-program')selectJobFile(event.target.files[0]);
});
document.addEventListener('dragover',event=>{
  if(event.target.closest?.('.job-file-pick') && event.dataTransfer.types.includes('Files')){
    event.preventDefault();
    event.dataTransfer.dropEffect=$('#job-program').disabled?'none':'copy';
  }
});
document.addEventListener('drop',event=>{
  if(!event.target.closest?.('.job-file-pick'))return;
  event.preventDefault();
  if(!$('#job-program').disabled && !state.busy)selectJobFile(event.dataTransfer.files[0]);
});

const toolDialog = $('#machine-tool-dialog');
const toolChoice = $('#machine-tool-choice');
const toolNumber = $('#machine-tool-number');
function chosenMachineTool() {
  if (toolChoice.value === 'custom') return toolNumber.valueAsNumber;
  return toolChoice.value === '' ? NaN : Number(toolChoice.value);
}
function refreshMachineToolDialog() {
  const custom = toolChoice.value === 'custom';
  $('#machine-tool-custom').hidden = !custom;
  toolNumber.disabled = !custom;
  const tool = chosenMachineTool();
  const installed = tool === state.status?.report?.tool?.[0];
  const valid = Number.isInteger(tool) && (custom ? tool >= 1 && tool <= 99 : toolChoice.value !== '');
  const detail = $('#machine-tool-detail');
  detail.hidden = !valid;
  detail.textContent = installed ? toolName(tool)+' is already installed.' : 'Check that the path to the tool change position is clear.';
  const ready = state.status?.connected && !state.status.stale && state.status.report?.state==='Idle';
  $('#machine-tool-submit').disabled = state.busy || !ready || !valid || installed;
}
toolChoice.addEventListener('change',()=>{
  refreshMachineToolDialog();
  if(toolChoice.value==='custom')toolNumber.focus();
});
toolNumber.addEventListener('input',refreshMachineToolDialog);
$('#machine-tool-cancel').addEventListener('click',()=>toolDialog.close());
$('#machine-tool-form').addEventListener('submit',event=>{
  event.preventDefault();
  refreshMachineToolDialog();
  if($('#machine-tool-submit').disabled)return;
  const tool=chosenMachineTool();
  toolDialog.close();
  runAction(async()=>{
    await api('/machining/cutter','POST',{tool,confirmed:true});
    await (state.page==='files'?readJobs():readMachine());
  });
});
async function copyText(value) {
  try {
    if(navigator.clipboard?.writeText) { await navigator.clipboard.writeText(value); notify('Copied to clipboard.'); return; }
  } catch { /* fallback below */ }
  const ta=document.createElement('textarea');
  ta.value=value; ta.setAttribute('readonly',''); ta.className='sr-only';
  document.body.append(ta); ta.select();
  try { document.execCommand('copy'); notify('Copied to clipboard.'); } catch { showError(new Error('Clipboard copy is unavailable in this browser.')); }
  finally { ta.remove(); }
}
document.addEventListener('submit',event=>{
  const form=event.target;
  if(form.classList?.contains('setup-op-link-form')){
    event.preventDefault();
    const data=new FormData(form);
    const sheetId=form.dataset.sheetId, opId=form.dataset.opId, status=form.dataset.status||'pending';
    runAction(async()=>{
      await api(`/setup-sheets/${encodeURIComponent(sheetId)}/operations/${encodeURIComponent(opId)}`,'POST',{status,job_id:String(data.get('job_id')||''),notes:String(data.get('notes')||'')});
      await readSetupSheets();
      notify('Operation updated.');
    });
    return;
  }
  if(!['tool-form','input-form','diff-form','upload-form','owned-file-form','firmware-form','job-upload-form','autonomy-form','tool-library-form','setup-sheet-form','mdi-form','probe-routine-form'].includes(form.id)) return;
  event.preventDefault(); const data=new FormData(form);
  if(form.id==='tool-form') runAction(async()=>{const q={expected_tool:Number(data.get('tool')),tolerance_mm:Number(data.get('tolerance'))};if(data.get('tlo')!=='')q.expected_tlo_mm=Number(data.get('tlo'));if(data.get('probe'))q.probe_type=data.get('probe');state.toolCheck=await api(q.probe_type?'/probes/check':'/tools/check','POST',q);state.tools=state.toolCheck.inspection;});
  if(form.id==='input-form') runAction(async()=>{const name=data.get('input');if(state.input?.state==='sampling' && !await confirmAction('Replace the current check?','The existing check will be left incomplete. You will start the new check from its first physical state.'))return;state.input=await api('/input-checks','POST',{input:name});});
  if(form.id==='diff-form') runAction(async()=>{state.diff=await api(`/configuration/diff?before=${encodeURIComponent(data.get('before'))}&after=${encodeURIComponent(data.get('after'))}`);});
  if(form.id==='upload-form') {const file=$('#upload-file').files[0];runAction(async()=>{if(!file||file.size>33554432)throw new Error('Choose a file no larger than 32 MiB.');state.upload=await api(`/files?name=${encodeURIComponent(file.name)}`,'POST',await file.arrayBuffer(),true);state.files=await api('/files');});}
  if(form.id==='job-upload-form')runAction(async()=>{
    const file=state.jobFile;
    if(!file||file.size>33554432)throw new Error('Choose a G-code file up to 32 MiB.');
    const name=file.name.replace(/[^a-zA-Z0-9_.-]/g,'_').slice(-62).replace(/^[^a-zA-Z0-9]/,'p');
    await api('/jobs?name='+encodeURIComponent(name),'POST',await file.arrayBuffer(),true);
    state.jobFile=null;
    await readJobs();
  });
  if(form.id==='owned-file-form') runAction(()=>downloadFile(data.get('path')));
  if(form.id==='firmware-form') runAction(async()=>{state.source=data.get('source');state.firmware=null;state.artifact=null;state.firmware=await api(`/firmware/updates?source=${state.source}`);});
  if(form.id==='autonomy-form') runAction(async()=>{
    const payload={
      level:String(data.get('level')||'propose'),
      max_agent_jog_mm:Number(data.get('max_agent_jog_mm')),
      allow_feed_override:data.get('allow_feed_override')==='on',
      allow_mdi:data.get('allow_mdi')==='on',
      updated_by:'operator',
    };
    state.autonomy=await api('/autonomy','PUT',payload);
    updateAutonomyPill(state.autonomy);
    notify('Autonomy policy saved.');
  });
  if(form.id==='tool-library-form') runAction(async()=>{
    const number=Number(data.get('number'));
    const payload={
      number,
      name:String(data.get('name')||'').trim(),
      kind:String(data.get('kind')||'endmill'),
      diameter_mm:Number(data.get('diameter_mm')),
      flute_length_mm:Number(data.get('flute_length_mm')),
      stickout_mm:Number(data.get('stickout_mm')),
      flutes:Number(data.get('flutes')),
      corner_radius_mm:Number(data.get('corner_radius_mm')),
      holder_diameter_mm:Number(data.get('holder_diameter_mm')),
      holder_length_mm:Number(data.get('holder_length_mm')),
      material:String(data.get('material')||''),
      notes:String(data.get('notes')||'').trim(),
    };
    await api(`/tool-library/${encodeURIComponent(number)}`,'PUT',payload);
    state.toolDraft=null;
    await readToolLibrary();
    notify(`Saved T${number} to tool library.`);
  });
  if(form.id==='setup-sheet-form') runAction(async()=>{
    const sheet=collectSetupSheetDraft(form,state.setupSheetDraft);
    if(sheet.id) await api(`/setup-sheets/${encodeURIComponent(sheet.id)}`,'PUT',sheet);
    else await api('/setup-sheets','POST',sheet);
    state.setupSheetDraft=null;
    await readSetupSheets();
    notify('Setup sheet saved.');
  });
  if(form.id==='mdi-form') runAction(async()=>{
    const command=String(data.get('command')||'').trim();
    const allowSpindle=data.get('allow_spindle')==='on';
    if(!command)throw new Error('Enter a G-code command first.');
    if(!await confirmAction('Run MDI command?',`Send "${command}" to the controller?${allowSpindle?' Spindle commands are permitted for this line.':''}`))return;
    const record=await api('/machining/mdi','POST',{command,allow_spindle:allowSpindle,confirmed:true});
    state.mdiResult={...record,command};
    state.status=await api('/status');
    await readMachine();
  });
  if(form.id==='probe-routine-form') runAction(async()=>{
    const spec=buildProbeSpec(form);
    state.probeForm={...state.probeForm,...spec};
    state.probeResult=null;
    state.probeReview=await api('/machining/probe-routines/review','POST',spec);
  });
});
document.addEventListener('click',event=>{
  const b=event.target.closest('[data-action]');if(!b)return;
  const action=b.dataset.action;
  if(action==='halt-machining'){
    api('/control/halt','POST').then(async()=>{
      state.status=await api('/status');
      updateLive();
    }).catch(showError);
    return;
  }
  if(action==='select-machine-tool'){
    const suggested=Number(b.dataset.toolNumber);
    toolChoice.value=suggested>=1 && suggested<=6?String(suggested):suggested>6 && suggested<=99?'custom':'';
    toolNumber.value=toolChoice.value==='custom'?String(suggested):'';
    refreshMachineToolDialog();
    toolDialog.showModal();
    return;
  }

  if(action==='export-profile') {saveFile('cncdeck-profile.json',state.profile);return;}
  if(action==='export-program') {saveFile('cncdeck-inspection.json',state.program);return;}
  if(action==='show-config') {state.selectedConfig=state.configurations.find(c=>c.id===b.dataset.id);render();return;}
  if(action==='copy-text') {copyText(b.dataset.copyValue||'');return;}
  if(action==='refresh-camera') {refreshCameraSnapshot();return;}
  if(action==='clear-probe-review') {state.probeReview=null;render();return;}
  if(action==='new-tool-def') {
    const used=new Set((state.toolLibrary||[]).map(t=>t.number));
    let next=1; while(used.has(next)&&next<99) next++;
    state.toolDraft=blankToolDefinition(next); render(); return;
  }
  if(action==='edit-tool-def') {
    const found=(state.toolLibrary||[]).find(t=>t.number===Number(b.dataset.toolNumber));
    if(found){state.toolDraft={...found,_editing:true};render();}
    return;
  }
  if(action==='cancel-tool-edit') {state.toolDraft=null;render();return;}
  if(action==='new-setup-sheet') {state.setupSheetDraft=blankSetupSheet();render();return;}
  if(action==='edit-setup-sheet') {
    const found=(state.setupSheets||[]).find(s=>s.id===b.dataset.id);
    if(found){state.setupSheetDraft=structuredClone(found);render();}
    return;
  }
  if(action==='cancel-setup-sheet') {state.setupSheetDraft=null;render();return;}
  if(action==='add-sheet-op') {
    const form=$('#setup-sheet-form');
    const draft=form?collectSetupSheetDraft(form,state.setupSheetDraft):(state.setupSheetDraft||blankSetupSheet());
    draft.operations.push(blankOperation(draft.operations.length+1));
    state.setupSheetDraft=draft; render(); return;
  }
  if(action==='remove-sheet-op') {
    const form=$('#setup-sheet-form');
    const draft=form?collectSetupSheetDraft(form,state.setupSheetDraft):state.setupSheetDraft;
    const idx=Number(b.dataset.index);
    if(draft&&draft.operations.length>1){draft.operations.splice(idx,1);draft.operations.forEach((op,i)=>{op.order=i+1;});state.setupSheetDraft=draft;render();}
    return;
  }
  if(action==='move-sheet-op') {
    const form=$('#setup-sheet-form');
    const draft=form?collectSetupSheetDraft(form,state.setupSheetDraft):state.setupSheetDraft;
    const idx=Number(b.dataset.index), dir=Number(b.dataset.dir), next=idx+dir;
    if(draft&&next>=0&&next<draft.operations.length){[draft.operations[idx],draft.operations[next]]=[draft.operations[next],draft.operations[idx]];draft.operations.forEach((op,i)=>{op.order=i+1;});state.setupSheetDraft=draft;render();}
    return;
  }
  if(action==='inspect'||action==='preflight') state.programText=$('#program-text').value;
  runAction(async()=>{
    if(action==='backup') {const c=await api('/configuration','POST');state.configurations=await api('/configuration');state.profile=await optionalProfile();state.selectedConfig=c;notify('Private configuration backup saved on the daemon.');}
    if(action==='save-profile') {state.profile=await api('/profile','POST',{configuration_id:b.dataset.id});notify('Machine profile saved.');}
    if(action==='input-sample') {try {state.input=await api(`/input-checks/${state.input.id}/samples`,'POST',{state:b.dataset.state});} catch(e) {state.input=await api(`/input-checks/${state.input.id}`);throw e;}state.profile=await optionalProfile();}
    if(action==='inspect'||action==='preflight') {state.program=null;if(!state.programText.trim())throw new Error('Choose a G-code file or paste a program first.');if(new Blob([state.programText]).size>33554432)throw new Error('Programs must be no larger than 32 MiB.');state.program=await api(`/gcode/${action}`,'POST',state.programText,true);}
    if(action==='download-file') await downloadFile(b.dataset.path,b.dataset.name);
    if(action==='delete-file' && await confirmAction('Delete the uploaded file?',b.dataset.path)) {await api(`/files?path=${encodeURIComponent(b.dataset.path)}`,'DELETE');state.upload=null;state.files=await api('/files');notify('Owned file deleted.');}
    if(action==='review-job')await openJobReview(b.dataset.id);
    if(action==='pause-job'||action==='resume-job'||action==='cancel-job'){
      const command=action.split('-')[0];
      if(command==='pause'||await confirmAction(command==='resume'?'Resume job?':'Cancel job?',command==='resume'?'Check that the path is clear and the lid is closed.':'The firmware will abort the program.')){
        await api(`/jobs/${b.dataset.id}/${command}`,'POST');
        await readJobs();
      }
    }
    if(action==='finish-cutter'){
      const probe=isProbeTool(state.machining?.cutter?.result?.tool);
      if(await confirmAction(probe?'Measure the probe?':'Measure the cutter?',probe?'Confirm the probe is seated.':'Confirm the cutter is seated.')){
        await api('/machining/cutter/continue','POST',{confirmed:true});
        await readJobs();
      }
    }
    if(action==='calibrate-machine-tool'){
      const tool=state.status?.report?.tool?.[0];
      if(await confirmAction('Calibrate '+toolName(tool)+'?','Check that the path to the tool setter is clear.')){
        await api('/machining/tools/calibrate','POST',{tool,confirmed:true});
        await (state.page==='files'?readJobs():readMachine());
      }
    }
    if(action.startsWith('manual-')){
      const command=action.slice(7);
      const q={confirmed:true};
      if(command==='home' && !await confirmAction('Home the mill?','Check that the homing path is clear.'))return;
      if(command==='clear-alarm' && !await confirmAction('Clear alarm?','Check the cause of the alarm and release the E-stop.'))return;
      if(command==='jog'){
        q.axis=b.dataset.jogAxis;
        q.distance_mm=state.jogStep*Number(b.dataset.direction);
      }
      if(command==='ext')q.enabled=b.dataset.enabled==='true';
      state.manual=await api('/machining/manual/'+command,'POST',q);
    }
    if(action==='download-firmware') {state.artifact=await api('/firmware/downloads','POST',{source:state.source,version:state.firmware.latest.version});}
    if(action==='approve-proposal'||action==='reject-proposal'){
      const id=b.dataset.id, noteInput=document.querySelector(`[data-approval-note="${CSS.escape(id)}"]`);
      const note=noteInput?.value?.trim()||'';
      const verb=action==='approve-proposal'?'approve':'reject';
      await api(`/approvals/${encodeURIComponent(id)}/${verb}`,'POST',{decided_by:'operator',note});
      await readAgentPage();
      notify(verb==='approve'?'Proposal approved and dispatched.':'Proposal rejected.');
    }
    if(action==='refresh-approvals') { await readAgentPage(); }
    if(action==='delete-tool-def'){
      const num=Number(b.dataset.toolNumber);
      if(await confirmAction(`Delete T${num}?`,'Remove this cutter definition from the CNCdeck tool library?')){
        await api(`/tool-library/${encodeURIComponent(num)}`,'DELETE');
        if(state.toolDraft?.number===num) state.toolDraft=null;
        await readToolLibrary();
        notify(`Deleted T${num} from tool library.`);
      }
    }
    if(action==='delete-setup-sheet'){
      const sheet=state.setupSheets.find(s=>s.id===b.dataset.id);
      if(await confirmAction('Delete setup sheet?',`Delete "${sheet?.name||b.dataset.id}" and its operation checklist?`)){
        await api(`/setup-sheets/${encodeURIComponent(b.dataset.id)}`,'DELETE');
        if(state.setupSheetDraft?.id===b.dataset.id) state.setupSheetDraft=null;
        await readSetupSheets();
        notify('Setup sheet deleted.');
      }
    }
    if(action==='set-sheet-op-status'){
      await api(`/setup-sheets/${encodeURIComponent(b.dataset.sheetId)}/operations/${encodeURIComponent(b.dataset.opId)}`,'POST',{status:b.dataset.status});
      await readSetupSheets();
    }
    if(action==='set-feed-override'||action==='apply-feed-slider'){
      const percent=action==='set-feed-override'?Number(b.dataset.percent):Number($('#override-feed-slider')?.value||100);
      const res=await api('/machining/overrides/feed','POST',{percent});
      state.overrideSliders.feed=res?.reported_percent ?? percent;
      state.status=await api('/status');
      notify(`Feed override set to ${res?.reported_percent ?? percent}%.`);
    }
    if(action==='set-spindle-override'||action==='apply-spindle-slider'){
      const percent=action==='set-spindle-override'?Number(b.dataset.percent):Number($('#override-spindle-slider')?.value||100);
      const res=await api('/machining/overrides/spindle','POST',{percent});
      state.overrideSliders.spindle=res?.reported_percent ?? percent;
      state.status=await api('/status');
      notify(`Spindle override set to ${res?.reported_percent ?? percent}%.`);
    }
    if(action==='run-probe-routine'){
      if(!state.probeReview?.id)throw new Error('Review a probe routine before running it.');
      const reviewId=state.probeReview.id;
      const record=await api('/machining/probe-routines/run','POST',{review_id:reviewId,confirmed:true});
      state.probeReview=null;
      state.probeResult=record;
      state.status=await api('/status');
      await readMachine();
      notify('Probe routine finished.');
    }
  });
});
document.addEventListener('toggle',event=>{
  const detail=event.target;
  if(detail.matches?.('.machine-detail-list details')){
    drafts.set('machine-'+detail.querySelector('summary').textContent,detail.open);
  }
  if(detail.id==='machine-probing-panel'){
    drafts.set('machine-probing-panel',detail.open);
  }
},true);
document.addEventListener('change',event=>{
  const t=event.target;
  if(t.name==='jog-step')state.jogStep=Number(t.value);
  if(t.id==='probe-routine'){
    const form=$('#probe-routine-form');
    if(form) state.probeForm={...state.probeForm,...buildProbeSpec(form),routine:t.value};
    else state.probeForm.routine=t.value;
    state.probeReview=null;
    render();
  }
  if(t.id==='probe-run-confirm'){
    const submit=$('#probe-run-submit');
    if(submit) submit.disabled=!t.checked;
  }
  if(t.id==='camera-auto-refresh'){
    state.cameraAutoRefresh=t.checked;
    syncCameraTimer();
  }
});
document.addEventListener('change',async event=>{
  if(event.target.id!=='program-file')return;const file=event.target.files[0];if(!file)return;
  try {if(file.size>33554432)throw new Error('Programs must be no larger than 32 MiB.');state.programText=await file.text();state.programName=file.name;state.program=null;render();}catch(e){showError(e);}
});
document.addEventListener('input',event=>{
  const t=event.target;
  if(t.id==='program-text'){state.programText=t.value;state.programName='Pasted program';state.program=null;if($('#program-result'))$('#program-result').innerHTML=programResult(null);}
  if(t.id==='override-feed-slider'){state.overrideSliders.feed=Number(t.value);const el=$('#override-feed-slider-val');if(el)el.textContent=`${t.value}%`;}
  if(t.id==='override-spindle-slider'){state.overrideSliders.spindle=Number(t.value);const el=$('#override-spindle-slider-val');if(el)el.textContent=`${t.value}%`;}
});
$('#refresh').addEventListener('click',()=>runAction(async()=>{state.status=await api('/status?refresh=true');state.offline=false;await loadPage();}));
window.addEventListener('hashchange',()=>{state.page=pages[location.hash.slice(1)]?location.hash.slice(1):'machine';clearMessages();render();if(state.authenticated)loadPage();});
$('#login-form').addEventListener('submit',async event=>{event.preventDefault();state.token=$('#token').value;$('#token').value='';clearMessages();try{await connect();}catch(e){showError(e);}});
$('#lock').addEventListener('click',()=>{state.status=null;state.readiness=null;state.tools=null;state.profile=null;showLogin();});

async function connect() {
  state.status=await api('/status');state.authenticated=true;state.offline=false;$('#login').hidden=true;$('#content').hidden=false;$('#lock').hidden=!authRequired;
  render();await loadPage();refreshAgentOverview();eventsAbort?.abort();eventsAbort=new AbortController();followEvents(eventsAbort.signal);addEvent('Connected to the CNCdeck daemon.');
}
async function followEvents(signal) {
  while(!signal.aborted && state.authenticated) {
    try {
      const res=await fetch('/events',{headers:{...headers(),...(lastEventID?{'Last-Event-ID':lastEventID}:{})},credentials:'omit',redirect:'error',signal});
      if(res.status===401){showLogin();return;}
      if(res.status===409){lastEventID='';addEvent('Event history gap; current status refreshed.');state.status=await api('/status');continue;}
      if(!res.ok)throw new Error('Event stream unavailable');
      const reader=res.body.getReader(), decoder=new TextDecoder();let buffer='';
      while(!signal.aborted) {
        const {done,value}=await reader.read();if(done)break;buffer+=decoder.decode(value,{stream:true});
        let boundary;while((boundary=buffer.indexOf('\n\n'))>=0){const message=buffer.slice(0,boundary);buffer=buffer.slice(boundary+2);const data=message.split('\n').find(l=>l.startsWith('data: '));if(!data)continue;const e=JSON.parse(data.slice(6));lastEventID=String(e.id);
          if(e.kind==='status'){const r=e.data?.report;const key=JSON.stringify([r?.state,r?.machine_position]);if(key!==lastEventStatus){lastEventStatus=key;addEvent(`Machine reports ${r?.state || 'unknown state'}.`,e.at);}}
          else if(['connected','disconnected','job','operation','input-check','configuration','file_verified','firmware'].includes(e.kind))addEvent(`${e.kind.replaceAll('-',' ')}${e.data?.state?' · '+e.data.state:''}${e.data?.error?' · '+e.data.error:''}`,e.at);
          else if(e.kind==='approval_created'||e.kind==='approval_updated'){
            addEvent(`approval ${e.data?.state||'updated'}${e.data?.title?' · '+e.data.title:''}`,e.at);
            api('/approvals').then(list=>{
              if(!Array.isArray(list))return;
              state.approvals=list;
              updateApprovalBadge(list);
              if(state.page==='agent'&&!state.busy)render();
            }).catch(()=>{});
          }
          else if(e.kind==='autonomy'){
            if(e.data){state.autonomy=e.data;updateAutonomyPill(e.data);}
            addEvent(`autonomy · ${e.data?.level||'updated'}`,e.at);
            if(state.page==='agent'&&!state.busy)render();
          }
          else if(e.kind==='tool_library'){
            addEvent('tool library updated',e.at);
            if(state.page==='tools'&&!state.busy&&!state.toolDraft)readToolLibrary().then(()=>render()).catch(()=>{});
          }
          else if(e.kind==='setup_sheet'||e.kind==='setup_sheet_deleted'){
            addEvent(e.kind==='setup_sheet_deleted'?'setup sheet deleted':'setup sheet updated',e.at);
            if(state.page==='setup-sheets'&&!state.busy&&!state.setupSheetDraft)readSetupSheets().then(()=>render()).catch(()=>{});
          }
        }
      }
    }catch(e){if(signal.aborted)return;}
    await new Promise(resolve=>setTimeout(resolve,2500));
  }
}
function filesDisplayState() {
  const status=state.status;
  return JSON.stringify([state.jobs,state.machining,status?.connected,status?.stale,status?.report?.state,status?.report?.tool]);
}
async function poll() {
  if(state.authenticated)try{
    const oldMachine=machineDisplayState();
    const oldFiles=state.page==='files'?filesDisplayState():null;
    state.status=await api('/status');
    state.offline=false;
    updateLive();
    workspaceUI?.observeStatus?.(state.status);
    if(toolDialog.open)refreshMachineToolDialog();
    if(state.manual && !state.busy){
      const latest=await api('/operations/'+state.manual.id);
      if(manualDone(latest)){
        state.manual=null;
        if(latest.state!=='completed')showError(new Error(latest.error||latest.state));
      }
    }
    if(state.page==='machine' && !state.busy){
      await readMachine();
      if(state.page==='machine'&&!state.busy&&oldMachine!==machineDisplayState())render();
    }
    if(state.page==='files'&&machiningEnabled()&&!state.busy){
      await readJobs();
      if(state.page==='files'&&!state.busy&&oldFiles!==filesDisplayState())render();
    }
  }catch(e){state.offline=true;if(state.authenticated)updateLive();}
  setTimeout(poll,2000);
}
window.addEventListener('pagehide',()=>{stopCameraTimer();eventsAbort?.abort();});
state.page=pages[location.hash.slice(1)]?location.hash.slice(1):'machine';render();
try {const config=await api('/ui/config');authRequired=config.authentication_required;if(authRequired)showLogin();else await connect();}catch(e){showError(e);}
poll();
