import {isProbeTool,machineControls,machineToolControls,toolName} from './machining.js';
import {clearanceIssuesList,jobHistory,jobName,jobReviewSummary,machiningJobs,restartPlanSummary,updateJobProgress} from './jobs.js';
import {agenticView,updateApprovalBadge,updateAutonomyPill} from './agentic.js';
import {blankOperation,blankSetupSheet,collectSetupSheetDraft,setupSheetsView} from './setup-sheets.js';
import {blankToolDefinition,toolLibraryPanel} from './tool-library.js';
import {buildProbeSpec,defaultProbeForm,fetchCameraDataURL,fetchImageAsDataURL,machineExtrasView,updateOverrideLive} from './probing.js';
import {updateTelemetryCharts,vacuumAndTelemetryView} from './telemetry.js';
import {chatterPanelMarkup,createChatterMonitor} from './chatter.js';
import {metrologyView,SAMPLE_FAI_FEATURES_JSON} from './metrology.js';
import {createGamepadController,pendantView} from './pendant.js';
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
  simulate:['Simulate & verify','Carve the 3D stock billet, inspect cutting forces, compare CAD tolerances, optimize feeds, and preview Op 2 flips.'],
  workspace:['Workspace','Configure the SMW fixture plate, vise jaws, clamps, stock placement, and vendor CAD models.'],
  machine:['Machine',''],
  tools:['Tools & inputs','Inspect tool offsets, manage the tool library, and verify physical input transitions.'],
  configuration:['Configuration','Private backups, selected settings, and a profile for this machine.'],
  program:['Program inspection','Understand a program before it ever reaches the machine.'],
  files:['Files & jobs',''],
  firmware:['Firmware','Check release versions and download a verified image.'],
  agent:['Agent & approvals','Configure agent autonomy and approve or reject proposed machine actions.'],
  'setup-sheets':['Setup sheets','Track multi-operation parts, workholding, WCS offsets, and op completion.'],
  metrology:['Metrology & auto-leveling','Calibrate the 3D probe, measure stock skew, run first-article inspection, and warp G-code to Z height maps.'],
  pendant:['Shop-floor pendant','Touchscreen & gamepad cockpit for jogging, EXT vacuum, overrides, and live agent approvals.'],
};
const state = {page:'machine',status:null,readiness:null,tools:null,toolLibrary:[],toolDraft:null,toolImportResult:null,toolImportOpen:false,toolImportAutoAssign:true,profile:null,configurations:[],files:[],jobs:[],jobFile:null,machining:null,manual:null,jogStep:1,firmware:null,firmwareOperations:[],artifact:null,toolCheck:null,input:null,diff:null,program:null,programText:'',programName:'',pendingSimProgram:null,events:[],autonomy:null,approvals:[],setupSheets:[],setupSheetDraft:null,probeForm:defaultProbeForm(),probeReview:null,probeResult:null,mdiResult:null,overrideSliders:{feed:100,spindle:100},cameraChecked:false,cameraStatus:null,cameraDataURL:'',cameraCapturedAt:'',cameraError:'',cameraAutoRefresh:false,visionCheckpoints:[],checkpointImages:{},visionError:'',vacuum:null,telemetry:null,recordings:[],probeCalibration:null,stockAngleResult:null,gcodeRotateDraft:{},gcodeRotateResult:null,faiReports:[],faiFeaturesDraft:SAMPLE_FAI_FEATURES_JSON,surfaceMaps:[],selectedSurfaceMapId:'',surfaceMapReview:null,surfaceWarpDraft:'',surfaceWarpResult:null,busy:false,offline:false,authenticated:false,token:'',source:'community'};
let authRequired = false, eventsAbort = null, lastEventID = '', lastEventStatus = '', pageLoad = 0, cameraTimer = null, cameraLoading = false;
const drafts = new Map();
let workspaceUI=null, workspaceLoading=false, workspaceMode='';
const chatterMonitor = createChatterMonitor({
  api,
  headers,
  getStatus: () => state.status,
  onUnauthorized: showLogin,
  onFeedNudge(pct) {
    if (Number.isFinite(pct) && pct > 0) state.overrideSliders.feed = pct;
    api('/status').then(s => {
      state.status = s;
      const reported = Number(s?.report?.feed?.[2]);
      if (Number.isFinite(reported) && reported > 0) state.overrideSliders.feed = reported;
      updateLive();
    }).catch(() => {});
  },
});
let contJogInFlight = false;
let contJogPending = null;
let contJogActive = false;
let contJogStopPromise = null;
let contJogBusySince = 0;
let lastContJogErrAt = 0;
let stepJogInFlight = false;

function trackManualCompletion(rec) {
  if (!rec?.id) return;
  const check = async () => {
    if (!state.authenticated || state.manual?.id !== rec.id) return;
    try {
      const latest = await api('/operations/' + rec.id);
      if (manualDone(latest)) {
        if (state.manual?.id === rec.id) state.manual = null;
        if (latest.state !== 'completed') showError(new Error(latest.error || latest.state));
        state.status = await api('/status');
        updateLive();
        return;
      }
    } catch {
      return;
    }
    setTimeout(check, 100);
  };
  setTimeout(check, 100);
}

function flushContinuousJog() {
  if (contJogInFlight || !contJogPending || !contJogActive) return;
  const vec = contJogPending;
  contJogPending = null;
  contJogInFlight = true;
  api('/machining/manual/jog/stream', 'POST', {
    confirmed: true,
    vx_mm_min: Math.round(vec.vx * 10) / 10,
    vy_mm_min: Math.round(vec.vy * 10) / 10,
    vz_mm_min: Math.round(vec.vz * 10) / 10,
  }).then(res => {
    contJogInFlight = false;
    contJogBusySince = 0;
    gamepadController.reportStatus(res);
    if (contJogActive && contJogPending) flushContinuousJog();
  }).catch(err => {
    contJogInFlight = false;
    // If a just-issued step jog is still finishing (409 ErrBusy), silently retry
    // on the next heartbeat for up to 2 s instead of aborting continuous mode.
    if (err?.status === 409 && contJogActive) {
      const now = Date.now();
      if (!contJogBusySince) contJogBusySince = now;
      if (now - contJogBusySince < 2000) {
        if (contJogPending) setTimeout(flushContinuousJog, 60);
        return;
      }
    }
    contJogBusySince = 0;
    contJogPending = null;
    contJogActive = false;
    gamepadController.abortContinuous(err?.message || 'Continuous jog refused');
    const now = Date.now();
    if (now - lastContJogErrAt > 1500) {
      lastContJogErrAt = now;
      showError(err);
    }
  });
}

function stopContinuousJogStream() {
  contJogPending = null;
  contJogBusySince = 0;
  if (!contJogActive && !contJogInFlight) return contJogStopPromise;
  contJogActive = false;
  if (!state.authenticated) return null;
  const p = api('/machining/manual/jog/stop', 'POST')
    .then(async () => {
      if (state.authenticated) {
        state.status = await api('/status');
        updateLive();
      }
    })
    .catch(() => {})
    .finally(() => {
      if (contJogStopPromise === p) contJogStopPromise = null;
    });
  contJogStopPromise = p;
  return p;
}

const gamepadController = createGamepadController({
  onJog(axis, dir) {
    if (!state.authenticated || state.busy || state.page !== 'pendant') return;
    if (stepJogInFlight || state.manual) return;
    stepJogInFlight = true;
    (async () => {
      try {
        if (contJogStopPromise) await contJogStopPromise;
        const rec = await api('/machining/manual/jog', 'POST', { confirmed: true, axis, distance_mm: state.jogStep * dir });
        state.manual = rec;
        trackManualCompletion(rec);
      } catch (err) {
        if (err?.status !== 409) showError(err);
      } finally {
        stepJogInFlight = false;
      }
    })();
  },
  onContinuousJog(vec) {
    if (!state.authenticated || state.busy || state.page !== 'pendant') return;
    contJogActive = true;
    contJogPending = vec;
    flushContinuousJog();
  },
  onContinuousStop() {
    stopContinuousJogStream();
  },
  onHalt() {
    contJogPending = null;
    contJogActive = false;
    if (!state.authenticated) return;
    api('/control/halt', 'POST').then(async () => {
      state.status = await api('/status');
      updateLive();
    }).catch(showError);
  },
  onCycleStep() {
    const steps = [0.01, 0.1, 1, 5];
    const next = steps[(steps.indexOf(state.jogStep) + 1) % steps.length];
    state.jogStep = next;
    const radio = document.querySelector(`input[name="jog-step"][value="${next}"]`);
    if (radio) radio.checked = true;
    const readout = $('#pendant-step-readout');
    if (readout) readout.textContent = `${next} mm`;
    return next;
  },
});
function syncGamepad() {
  if (state.authenticated && state.page === 'pendant') gamepadController.start();
  else gamepadController.stop();
}

function rememberFields() {
  for(const field of document.querySelectorAll('#content input[id],#content select[id]')) {
    if(field.type === 'file' || field.type === 'range' || field.type === 'checkbox' || field.type === 'radio') continue;
    if(field.closest('#autonomy-form,#tool-library-form,#setup-sheet-form,#probe-routine-form,#vacuum-policy-form,#watchdog-policy-form,#probe-cal-form,#stock-angle-form,#gcode-rotate-form,#fai-run-form,#surface-map-review-form,#surface-warp-form,#vision-capture-form,#machine-chatter-panel')) continue;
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
  const timeoutMs = path === '/machining/stock/probe' ? 735000 : (path === '/workspace/jaws/indication/run' || path === '/machining/probe-routines/run' || path === '/metrology/surface-maps/run' || path === '/metrology/probe-calibration/run' || path === '/metrology/fai/run') ? 370000 : 145000;
  const res = await fetch(path, {method, credentials:'omit', redirect:'error', headers:{...headers(), ...(body !== undefined ? {'Content-Type':raw ? 'application/octet-stream' : 'application/json'} : {}), ...(method==='POST' && (path.startsWith('/jobs?') || path.startsWith('/machining/manual/') || path === '/machining/restart/prepare' || /^\/machining\/jobs\/[^/]+\/start$/.test(path)) ? {'Idempotency-Key':newRequestKey()} : {})}, body:body === undefined ? undefined : raw ? body : JSON.stringify(body), signal:AbortSignal.timeout(timeoutMs)});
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
async function readVisionCheckpoints() {
  try {
    const list = await api('/vision/checkpoints?limit=12');
    state.visionCheckpoints = Array.isArray(list) ? list : [];
    hydrateCheckpointImages();
  } catch {
    // Keep existing list if endpoint is unavailable.
  }
}
const checkpointLoading = new Set();
function hydrateCheckpointImages() {
  for (const cp of state.visionCheckpoints || []) {
    if (!cp?.id || state.checkpointImages[cp.id] || checkpointLoading.has(cp.id)) continue;
    checkpointLoading.add(cp.id);
    fetchImageAsDataURL(`/vision/checkpoints/${encodeURIComponent(cp.id)}/image`, headers)
      .then(url => {
        state.checkpointImages[cp.id] = url;
        const slot = document.querySelector(`[data-checkpoint-img="${CSS.escape(cp.id)}"]`);
        if (slot && slot.tagName !== 'IMG') {
          const img = document.createElement('img');
          img.className = 'vision-thumb';
          img.dataset.checkpointImg = cp.id;
          img.src = url;
          img.alt = `Checkpoint ${cp.stage || ''}`;
          slot.replaceWith(img);
        } else if (slot && slot.tagName === 'IMG') {
          slot.src = url;
        }
      })
      .catch(() => {})
      .finally(() => {
        checkpointLoading.delete(cp.id);
      });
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
async function readVacuumAndTelemetry(includeRecordings = false) {
  const tasks = [
    api('/vacuum').then(v => { state.vacuum = v; }).catch(() => {}),
    api('/telemetry?limit=180').then(t => { state.telemetry = t; }).catch(() => {}),
  ];
  if (includeRecordings) {
    tasks.push(api('/telemetry/recordings').then(r => { state.recordings = Array.isArray(r) ? r : []; }).catch(() => {}));
  }
  await Promise.all(tasks);
}
async function readMetrology() {
  const [cal, fai, maps] = await Promise.all([
    api('/metrology/probe-calibration').catch(e => e.status === 404 ? null : null),
    api('/metrology/fai').catch(() => []),
    api('/metrology/surface-maps').catch(() => []),
  ]);
  state.probeCalibration = cal;
  state.faiReports = Array.isArray(fai) ? fai : [];
  state.surfaceMaps = Array.isArray(maps) ? maps : [];
  if (!state.selectedSurfaceMapId && state.surfaceMaps.length) {
    state.selectedSurfaceMapId = state.surfaceMaps[0].id;
  }
}
async function readPendant() {
  await Promise.all([
    readMachine().catch(() => {}),
    api('/vacuum').then(v => { state.vacuum = v; }).catch(() => {}),
    api('/approvals?state=pending').then(list => {
      if (Array.isArray(list)) {
        const nonPending = state.approvals.filter(p => p.state !== 'pending');
        state.approvals = [...list, ...nonPending];
        updateApprovalBadge(list);
      }
    }).catch(() => {}),
    api('/jobs').then(j => { if (Array.isArray(j)) state.jobs = j; }).catch(() => {}),
  ]);
}
function showError(error) { $('#error').textContent = error.message || String(error); $('#error').hidden=false; }
function notify(message) { $('#notice').textContent=message; $('#notice').hidden=false; }
function clearMessages() { $('#error').hidden=true; $('#notice').hidden=true; }
function showLogin() {
  workspaceUI?.dispose();workspaceUI=null;workspaceMode='';
  stopCameraTimer();
  chatterMonitor.stop();
  gamepadController.stop();
  state.authenticated=false; state.token=''; state.autonomy=null; state.approvals=[]; state.cameraChecked=false; state.cameraStatus=null; eventsAbort?.abort();
  updateApprovalBadge([]); updateAutonomyPill(null);
  $('#login').hidden=false; $('#content').hidden=true; $('#lock').hidden=true;
  $('#connection-label').textContent='Authentication required'; $('#connection-dot').className='dot';
  $('#state-badge').textContent='Locked'; $('#state-badge').className='badge neutral';
}
function updateLive() {
  const s=state.status, r=s?.report, daemonDown=state.offline, machineOffline=!daemonDown && !s?.connected, identityErr=s?.identity_error || '', stale=daemonDown || machineOffline || s?.stale;
  $('#state-badge').textContent=daemonDown ? 'Disconnected' : identityErr ? 'Identity mismatch' : machineOffline ? 'Machine offline' : s?.stale ? 'Stale observation' : r?.state || 'Waiting';
  $('#state-badge').className=`badge ${daemonDown || identityErr ? 'bad' : machineOffline || s?.stale || r?.state!=='Idle' ? 'warn' : ''}`;
  $('#connection-dot').className=`dot ${daemonDown || identityErr ? 'offline' : machineOffline || s?.stale ? '' : 'live'}`;
  $('#connection-label').textContent=daemonDown ? 'Daemon unreachable' : identityErr ? 'Profile mismatch' : machineOffline ? 'Daemon ready · waiting for machine' : s?.stale ? 'Status is stale' : s?.capability==='simulator' ? 'Simulator connected' : 'Machine connected';
  $('#connection-target').textContent=identityErr || s?.target || 'Waiting for the daemon';
  $('#access-label').textContent=s?.capability==='simulator' ? 'SIMULATOR' : (s?.capability || 'UNKNOWN ACCESS').replaceAll('-',' ').toUpperCase();
  $('#observed').textContent=machineOffline && !s?.last_observed_at ? 'Machine powered off · local library, workspace & sim ready' : `${stale ? 'Last observation' : 'Observed'} ${date(s?.last_observed_at)}${stale ? ' · values may be outdated' : ''}`;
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
  if(state.page==='machine') chatterMonitor.syncFromStatus();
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
  return `<div class="machine-console">${motion}${tool}<section class="panel machine-status"><h2>Machine status</h2>${checks}${details}</section>${machineExtrasView(state,{fmt,date,time})}${chatterPanelMarkup(state,chatterMonitor.state)}${vacuumAndTelemetryView(state,{time,date})}</div>`;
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
  const summary=t ? kv([['Active tool',t.active_tool],['Target tool',t.target_tool],['Status TLO',`${fmt(t.status_tlo_mm,4)} mm`],['Coordinate TLO',`${fmt(t.coordinate_tlo_mm,4)} mm`],['Reports agree',bool(t.tlo_reports_consistent)],['Work coordinates',t.coordinate_system],['Current measurement',`${fmt(t.current_tool_measurement_mm)} mm`],['Reference measurement',`${fmt(t.reference_tool_measurement_mm)} mm`],['Setter position',(t.setter_position_machine_mm||[]).map(v=>fmt(v)).join(', ')+' mm'],['Probe input',bool(t.diagnostic?.probe_triggered,'Contact','Clear')],['Tool setter input',bool(t.diagnostic?.calibration_triggered,'Contact','Clear')],['Observed',date(t.status?.last_observed_at)]])+`<p class="fine">Offset agreement does not establish physical calibration. Last probe data may predate this session.</p>${details(t)}` : !state.status?.connected ? empty('Machine offline','Tool Library and bulk import/export below work offline. Power on the machine to query live TLO and probe inputs.') : empty('Tool report unavailable','Refresh to query tool offsets and inputs.');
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
  return `<div class="grid equal">${panel('G-code program',`<div class="field"><label for="program-file">Choose a local file (up to 32 MiB)</label><input id="program-file" type="file" accept=".nc,.gcode,.tap,.txt"></div><label for="program-text">Or paste G-code</label><textarea id="program-text" spellcheck="false" placeholder="G21 G90 G54&#10;G1 X10 F100">${esc(state.programText)}</textarea><p>Offline inspection uses only the program. Machine preflight also queries current offsets, tools and inputs, and uses your saved profile.</p><div class="actions">${button('inspect','Inspect offline','','')}${button('preflight','Check against machine')}${button('simulate-program','Simulate in 3D →')}</div><p class="fine">The program is sent to the local daemon for analysis. It is never sent to the machine.</p>`)}<section class="panel" id="program-result">${programResult(state.program)}</section></div>`;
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
  return `<div class="jobs-console"><section class="panel jobs-programs"><div class="panel-head"><h2>Files</h2><button type="button" class="quiet" data-action="open-restart-program">Restart G-code from line…</button></div>${storage}</section>${jobHistory(state.jobs.toReversed(),date)}</div>`;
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
  if(state.page==='workspace' || state.page==='simulate') {
    stopCameraTimer();
    chatterMonitor.stop();
    gamepadController.stop();
    const targetMode = state.page;
    if(workspaceUI && workspaceMode !== targetMode) {
      workspaceUI.dispose();
      workspaceUI = null;
      workspaceMode = '';
      $('#content').innerHTML = '';
    }
    if(!$('#workspace-root')) $('#content').innerHTML=`<div id="workspace-root"><p>Loading ${targetMode==='simulate'?'3D simulation cockpit':'workspace'}…</p></div>`;
    if(!workspaceUI&&!workspaceLoading){
      workspaceLoading=true;const host=$('#workspace-root');
      const handoff = targetMode === 'simulate' ? state.pendingSimProgram : null;
      if(handoff) state.pendingSimProgram = null;
      import('./workspace.js').then(async module=>{
        if(host.isConnected&&state.authenticated&&state.page===targetMode){
          const ui=await module.mountWorkspace(host,api,headers,{
            mode: targetMode,
            openRestartWithProgram,
            initialProgram: handoff || '',
            autoSimulate: !!handoff,
          });
          if(host.isConnected&&state.authenticated&&state.page===targetMode){
            workspaceUI=ui;
            workspaceMode=targetMode;
          } else ui.dispose();
        }
      }).catch(showError).finally(()=>{
        workspaceLoading=false;
        if(state.authenticated&&(state.page==='workspace'||state.page==='simulate')&&!workspaceUI&&!host.isConnected)render();
      });
    }
    $('#refresh').disabled=state.busy;updateLive();return;
  }
  workspaceUI?.dispose();workspaceUI=null;workspaceMode='';workspaceMode='';
  if(state.page!=='machine') chatterMonitor.stop();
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
    metrology:()=>metrologyView(state,{fmt,date}),
    pendant:()=>pendantView(state,{fmt}),
  };
  $('#content').innerHTML=views[state.page]();
  restoreFields();
  for(const detail of document.querySelectorAll('.machine-detail-list details')){
    detail.open=drafts.get('machine-'+detail.querySelector('summary').textContent)===true;
  }
  const probingDetail=$('#machine-probing-panel');
  if(probingDetail) probingDetail.open=drafts.get('machine-probing-panel')===true || !!state.probeReview || !!state.probeResult;
  const chatterDetail=$('#machine-chatter-panel');
  if(chatterDetail) chatterDetail.open=drafts.get('machine-chatter-panel')===true || chatterMonitor.state.running;
  const wdDetail=$('#watchdog-config-details');
  if(wdDetail) wdDetail.open=drafts.get('watchdog-config-details')===true;
  for(const b of $('#content').querySelectorAll('button')) { if(state.busy && b.dataset.action!=='halt-machining') b.disabled=true; }
  $('#refresh').disabled=state.busy; updateLive(); syncCameraTimer(); syncGamepad();
  if(state.page==='machine'){ chatterMonitor.attach(); hydrateCheckpointImages(); }
}
async function loadPage() {
  const generation=++pageLoad, page=state.page;
  try {
    if(page==='machine') {
      await readMachine();
      if(['machining','simulator'].includes(state.status?.capability)) {
        await Promise.all([ensureCameraStatus(), readVisionCheckpoints(), readVacuumAndTelemetry(true), chatterMonitor.refreshStatus()]);
      }
    }
    if(page==='tools') {
      state.profile=await optionalProfile();
      try { await readToolLibrary(); } catch(e) { if(e.status!==404) throw e; }
      if(state.status?.connected) {
        try { state.tools=await api('/tools'); } catch { state.tools=null; }
      } else {
        state.tools=null;
      }
    }
    if(page==='configuration') { state.configurations=await api('/configuration'); state.profile=await optionalProfile(); }
    if(page==='files') { await readJobs(); if(state.status?.connected && !machiningEnabled() && storageAllowed()) state.files=await api('/files'); else if(!state.status?.connected) state.files=[]; }
    if(page==='firmware') state.firmwareOperations=await api('/firmware/operations');
    if(page==='agent') await readAgentPage();
    if(page==='setup-sheets') await readSetupSheets();
    if(page==='metrology') await readMetrology();
    if(page==='pendant') await readPendant();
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
const restartDialog = $('#job-restart-dialog');
const restartForm = $('#job-restart-form');
const restartPrepareBtn = $('#job-restart-prepare');
const restartDownloadBtn = $('#job-restart-download');
let restartJobId = '';
let restartPlan = null;
function openRestartModal(jobId = '', opts = null) {
  restartJobId = jobId;
  restartPlan = null;
  const job = jobId ? state.jobs.find(j => j.id === jobId) : null;
  $('#job-restart-title').textContent = job ? `Restart ${jobName(job)} from line` : 'Restart G-code from line';
  $('#job-restart-subtitle').textContent = job
    ? 'Reconstructs active G54/tool/spindle/EXT modal state up to the target line and builds a safe clearance-Z lead-in.'
    : 'Paste G-code to reconstruct modal state and generate a safe clearance-Z mid-job restart program.';
  $('#restart-program-wrap').hidden = !!jobId;
  $('#restart-program-text').required = !jobId;
  if (opts?.program !== undefined) $('#restart-program-text').value = opts.program;
  if (opts?.targetLine != null) $('#restart-target-line').value = String(opts.targetLine);
  $('#restart-job-name').value = job ? `restart-${jobName(job)}` : (opts?.targetLine != null ? `restart-line-${opts.targetLine}.nc` : '');
  $('#job-restart-error').hidden = true;
  $('#job-restart-preview').innerHTML = '';
  restartPrepareBtn.hidden = true;
  restartPrepareBtn.disabled = true;
  restartDownloadBtn.hidden = true;
  restartDialog.showModal();
  $('#job-restart-title').focus();
  if (opts?.autoPreview) {
    requestAnimationFrame(() => {
      if (restartDialog.open) restartForm.requestSubmit();
    });
  }
}
function openRestartWithProgram(program, targetLine) {
  openRestartModal('', { program, targetLine, autoPreview: true });
}
$('#job-restart-close').addEventListener('click', () => restartDialog.close());
restartDialog.addEventListener('close', () => { restartPlan = null; restartJobId = ''; });
restartDownloadBtn.addEventListener('click', () => {
  if (!restartPlan?.program) return;
  const name = ($('#restart-job-name').value.trim() || `restart-line-${restartPlan.target_line}.nc`).replace(/[^a-zA-Z0-9_.-]/g, '_');
  saveFile(name, restartPlan.program, 'text/plain');
});
restartForm.addEventListener('submit', async event => {
  event.preventDefault();
  const errEl = $('#job-restart-error');
  const prevEl = $('#job-restart-preview');
  errEl.hidden = true;
  prevEl.textContent = 'Reconstructing modal state…';
  restartPlan = null;
  restartPrepareBtn.hidden = true;
  restartPrepareBtn.disabled = true;
  restartDownloadBtn.hidden = true;
  const target_line = Number($('#restart-target-line').value);
  const clearance_z_mm = Number($('#restart-clearance-z').value);
  const plunge_feed_mm_min = Number($('#restart-plunge-feed').value);
  try {
    if (restartJobId) {
      restartPlan = await api(`/machining/jobs/${encodeURIComponent(restartJobId)}/restart-plan`, 'POST', { target_line, clearance_z_mm, plunge_feed_mm_min });
    } else {
      const program = $('#restart-program-text').value;
      if (!program.trim()) throw new Error('Paste a G-code program first.');
      restartPlan = await api('/machining/restart/plan', 'POST', { program, target_line, clearance_z_mm, plunge_feed_mm_min });
    }
    prevEl.innerHTML = restartPlanSummary(restartPlan, fmt);
    restartDownloadBtn.hidden = false;
    restartPrepareBtn.hidden = false;
    restartPrepareBtn.disabled = false;
  } catch (e) {
    prevEl.textContent = '';
    errEl.textContent = e.message || String(e);
    errEl.hidden = false;
  }
});
restartPrepareBtn.addEventListener('click', () => runAction(async () => {
  if (!restartPlan) return;
  const errEl = $('#job-restart-error');
  errEl.hidden = true;
  restartPrepareBtn.disabled = true;
  const rawName = $('#restart-job-name').value.trim() || `restart-line-${restartPlan.target_line}.nc`;
  const cleanName = rawName.replace(/[^a-zA-Z0-9_.-]/g, '_').slice(-62).replace(/^[^a-zA-Z0-9]/, 'r');
  try {
    if (restartJobId) {
      await api('/jobs?name=' + encodeURIComponent(cleanName), 'POST', new TextEncoder().encode(restartPlan.program), true);
    } else {
      await api('/machining/restart/prepare', 'POST', {
        name: cleanName,
        program: $('#restart-program-text').value,
        target_line: Number($('#restart-target-line').value),
        clearance_z_mm: Number($('#restart-clearance-z').value),
        plunge_feed_mm_min: Number($('#restart-plunge-feed').value),
      });
    }
    restartDialog.close();
    await readJobs();
    notify(`Prepared restart job ${cleanName}.`);
  } catch (e) {
    errEl.textContent = e.message || String(e);
    errEl.hidden = false;
    restartPrepareBtn.disabled = false;
  }
}));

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
  if(!['tool-form','input-form','diff-form','upload-form','owned-file-form','firmware-form','job-upload-form','autonomy-form','tool-library-form','setup-sheet-form','mdi-form','probe-routine-form','vacuum-policy-form','watchdog-policy-form','probe-cal-form','stock-angle-form','gcode-rotate-form','fai-run-form','surface-map-review-form','surface-warp-form','vision-capture-form'].includes(form.id)) return;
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
    const pitchMM=Number(data.get('pitch_mm')||0);
    const pitchMinMM=Number(data.get('pitch_min_mm')||0);
    const tipAngleDeg=Number(data.get('tip_angle_deg')||0);
    const payload={
      number,
      name:String(data.get('name')||'').trim(),
      kind:String(data.get('kind')||'endmill'),
      diameter_mm:Number(data.get('diameter_mm')),
      flute_length_mm:Number(data.get('flute_length_mm')),
      stickout_mm:Number(data.get('stickout_mm')),
      flutes:Number(data.get('flutes')),
      corner_radius_mm:Number(data.get('corner_radius_mm')),
      pitch_mm:Number.isFinite(pitchMM)?pitchMM:0,
      pitch_min_mm:Number.isFinite(pitchMinMM)?pitchMinMM:0,
      tip_angle_deg:Number.isFinite(tipAngleDeg)?tipAngleDeg:0,
      single_form:data.get('single_form')==='on',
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
  if(form.id==='vacuum-policy-form') runAction(async()=>{
    const payload={
      auto_ext:data.get('auto_ext')==='on',
      cooldown_seconds:Number(data.get('cooldown_seconds')),
      pause_during_tool_change:data.get('pause_during_tool_change')==='on',
      power_percent:Number(data.get('power_percent')),
    };
    await api('/vacuum/policy','PUT',payload);
    await readVacuumAndTelemetry(false);
    notify('EXT vacuum policy saved.');
  });
  if(form.id==='watchdog-policy-form') runAction(async()=>{
    const payload={
      enabled:data.get('enabled')==='on',
      rpm_droop_percent:Number(data.get('rpm_droop_percent')),
      min_target_rpm:Number(data.get('min_target_rpm')),
      consecutive_samples:Number(data.get('consecutive_samples')),
      max_spindle_temp_c:Number(data.get('max_spindle_temp_c')),
      action:String(data.get('action')||'alert'),
    };
    await api('/telemetry/watchdog','PUT',payload);
    await readVacuumAndTelemetry(false);
    notify('Spindle watchdog policy saved.');
  });
  if(form.id==='probe-cal-form') runAction(async()=>{
    const spec={
      reference_kind:String(data.get('reference_kind')||'ring'),
      known_x_mm:Number(data.get('known_x_mm')),
      known_y_mm:Number(data.get('known_y_mm')),
      nominal_ball_diameter_mm:Number(data.get('nominal_ball_diameter_mm')),
      probe_depth_mm:Number(data.get('probe_depth_mm')),
      search_mm:Number(data.get('search_mm')),
      clearance_mm:Number(data.get('clearance_mm')),
      feed_mm_min:Number(data.get('feed_mm_min')),
    };
    if(!await confirmAction('Run 3D probe calibration?',`Probe the ${spec.reference_kind} reference (${spec.known_x_mm} × ${spec.known_y_mm} mm)? Verify the 3D probe is seated and clear.`))return;
    state.probeCalibration=await api('/metrology/probe-calibration/run','POST',{spec,confirmed:true});
    notify('3D probe calibration saved.');
  });
  if(form.id==='stock-angle-form') runAction(async()=>{
    const spec={
      wcs:String(data.get('wcs')||'G54'),
      edge:String(data.get('edge')||'front_y'),
      span_mm:Number(data.get('span_mm')),
      search_mm:Number(data.get('search_mm')),
      feed_mm_min:Number(data.get('feed_mm_min')),
      apply_rotation:data.get('apply_rotation')==='on',
    };
    if(!await confirmAction('Measure stock angle?',`Probe 2 points along ${spec.edge} across ${spec.span_mm} mm?${spec.apply_rotation?' Measured rotation will be written to '+spec.wcs+'.':''}`))return;
    state.stockAngleResult=await api('/metrology/stock-angle','POST',{spec,confirmed:true});
    notify(`Measured stock angle: ${state.stockAngleResult.angle_degrees.toFixed(4)}°.`);
  });
  if(form.id==='fai-run-form') runAction(async()=>{
    const rawJson=String(data.get('features_json')||'').trim();
    state.faiFeaturesDraft=rawJson;
    let features;
    try{features=JSON.parse(rawJson);}catch{throw new Error('Features JSON is not valid JSON.');}
    if(!Array.isArray(features)||!features.length)throw new Error('Features JSON must be a non-empty array.');
    const plan={
      name:String(data.get('name')||'First-Article Inspection').trim(),
      part_number:String(data.get('part_number')||'').trim(),
      features,
    };
    if(!await confirmAction('Run First-Article Inspection?',`Probe ${features.length} feature(s) for "${plan.name}"? Confirm 3D probe clearance.`))return;
    await api('/metrology/fai/run','POST',{plan,confirmed:true});
    await readMetrology();
    notify('First-article inspection completed.');
  });
  if(form.id==='surface-map-review-form') runAction(async()=>{
    const spec={
      wcs:String(data.get('wcs')||'G54'),
      origin_x_mm:Number(data.get('origin_x_mm')),
      origin_y_mm:Number(data.get('origin_y_mm')),
      width_x_mm:Number(data.get('width_x_mm')),
      height_y_mm:Number(data.get('height_y_mm')),
      nx:Number(data.get('nx')),
      ny:Number(data.get('ny')),
      clearance_z_mm:Number(data.get('clearance_z_mm')),
      search_depth_mm:Number(data.get('search_depth_mm')),
      feed_mm_min:Number(data.get('feed_mm_min')),
      reference_z_mode:String(data.get('reference_z_mode')||'origin'),
    };
    state.surfaceMapReview=await api('/metrology/surface-maps/review','POST',spec);
  });
  if(form.id==='surface-warp-form') runAction(async()=>{
    const mapId=state.selectedSurfaceMapId||state.surfaceMaps[0]?.id;
    if(!mapId)throw new Error('Select or probe a surface map first.');
    const program=String(data.get('program')||'');
    state.surfaceWarpDraft=program;
    if(!program.trim())throw new Error('Paste a G-code program to warp.');
    const max_segment_mm=Number(data.get('max_segment_mm'))||2.0;
    state.surfaceWarpResult=await api(`/metrology/surface-maps/${encodeURIComponent(mapId)}/warp`,'POST',{program,max_segment_mm});
    notify('G-code warped to Z surface map.');
  });
  if(form.id==='gcode-rotate-form') runAction(async()=>{
    const gcode=String(data.get('gcode')||'');
    const origin_x=Number(data.get('origin_x')||0);
    const origin_y=Number(data.get('origin_y')||0);
    const angle_degrees=Number(data.get('angle_degrees')||0);
    state.gcodeRotateDraft={gcode,origin_x,origin_y,angle_degrees};
    if(!gcode.trim())throw new Error('Paste a G-code program to rotate.');
    state.gcodeRotateResult=await api('/gcode/rotate','POST',{gcode,origin_x,origin_y,angle_degrees});
    notify(`Rotated G-code by ${angle_degrees.toFixed(3)}°.`);
  });
  if(form.id==='vision-capture-form') runAction(async()=>{
    const stage=String(data.get('stage')||'manual');
    const notes=String(data.get('notes')||'').trim();
    state.visionError='';
    try {
      await api('/vision/checkpoints','POST',{stage,notes});
      await readVisionCheckpoints();
      notify(`Captured ${stage.replaceAll('_',' ')} visual checkpoint.`);
    } catch(e) {
      state.visionError=e.message||'Failed to capture visual checkpoint.';
    }
  });
});
document.addEventListener('click',event=>{
  if(event.target?.id && chatterMonitor.handleClick(event.target)) return;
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
  if(action==='simulate-program') {
    const raw = $('#program-text')?.value ?? state.programText ?? '';
    state.programText = raw;
    state.pendingSimProgram = raw.trim() ? raw : null;
    location.hash = '#simulate';
    return;
  }
  if(action==='show-config') {state.selectedConfig=state.configurations.find(c=>c.id===b.dataset.id);render();return;}
  if(action==='copy-text') {copyText(b.dataset.copyValue||'');return;}
  if(action==='refresh-camera') {refreshCameraSnapshot();return;}
  if(action==='clear-probe-review') {state.probeReview=null;render();return;}
  if(action==='clear-surface-review') {state.surfaceMapReview=null;render();return;}
  if(action==='load-sample-fai') {state.faiFeaturesDraft=SAMPLE_FAI_FEATURES_JSON;const ta=$('#fai-features-json');if(ta)ta.value=SAMPLE_FAI_FEATURES_JSON;return;}
  if(action==='copy-warped-gcode') {if(state.surfaceWarpResult?.program)copyText(state.surfaceWarpResult.program);return;}
  if(action==='download-warped-gcode') {if(state.surfaceWarpResult?.program)saveFile('warped-autolevel.nc',state.surfaceWarpResult.program,'text/plain');return;}
  if(action==='use-measured-skew') {
    const ang=state.stockAngleResult?.angle_degrees;
    if(Number.isFinite(ang)){
      state.gcodeRotateDraft={...state.gcodeRotateDraft,angle_degrees:Number(ang.toFixed(4))};
      const inp=$('#rotate-angle-deg');if(inp)inp.value=String(Number(ang.toFixed(4)));
    }
    return;
  }
  if(action==='copy-rotated-gcode') {if(state.gcodeRotateResult?.program)copyText(state.gcodeRotateResult.program);return;}
  if(action==='download-rotated-gcode') {if(state.gcodeRotateResult?.program)saveFile('rotated-xy.nc',state.gcodeRotateResult.program,'text/plain');return;}
  if(action==='open-restart-job') {openRestartModal(b.dataset.id||'');return;}
  if(action==='open-restart-program') {openRestartModal('');return;}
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
    if(action==='import-tool-library'){
      const file=$('#tl-import-file')?.files?.[0];
      if(!file) throw new Error('Choose a .json, .camtools, .tools, or .csv file first.');
      const mode=$('#tl-import-mode')?.value||'merge';
      const numbering=$('#tl-import-numbering')?.value||'preserve';
      const autoAssign=$('#tl-import-auto-assign')?.checked ?? true;
      state.toolImportAutoAssign=autoAssign;
      if(mode==='replace' && !await confirmAction('Replace all cutters?','Existing cutters T1–T99 will be replaced by the imported file. Built-in probes T0 and T999990 are kept.')) return;
      const params=new URLSearchParams({
        filename:file.name||'tools',
        mode,
        numbering,
        auto_assign_numbers:autoAssign?'true':'false',
        dry_run:'false',
      });
      const res=await fetch('/tool-library/import?'+params.toString(),{
        method:'POST',
        headers:{...headers(),'X-CNCdeck-Raw-Import':'1','Content-Type':'application/octet-stream'},
        body:file,
        credentials:'omit',
        redirect:'error',
        signal:AbortSignal.timeout(120000),
      });
      if(res.status===401){showLogin();throw new Error('The API token was not accepted. Enter the token configured on the daemon.');}
      const text=await res.text();
      let data; try{data=JSON.parse(text);}catch{data=null;}
      if(!res.ok){const error=new Error(data?.error||text.trim()||`Import failed (${res.status})`);error.status=res.status;throw error;}
      state.toolImportResult=data;
      state.toolImportOpen=true;
      await readToolLibrary();
      const imported=Number(data?.imported||0), created=Number(data?.created||0), updated=Number(data?.updated||0), skipped=Number(data?.skipped||0);
      const parts=[`${created} created`,`${updated} updated`];
      if(skipped>0) parts.push(`${skipped} skipped`);
      notify(`Imported ${imported} tool${imported===1?'':'s'} (${parts.join(', ')}).`);
    }
    if(action==='export-tool-library'){
      const format=b.dataset.format||'json';
      const fallbackNames={json:'cncdeck-tools.json',camtools:'cncdeck-tools.camtools',csv:'cncdeck-tools.csv'};
      const res=await fetch(`/tool-library/export?format=${encodeURIComponent(format)}`,{
        headers:headers(),
        credentials:'omit',
        redirect:'error',
        signal:AbortSignal.timeout(120000),
      });
      if(res.status===401){showLogin();throw new Error('The API token was not accepted. Enter the token configured on the daemon.');}
      if(!res.ok){
        const text=await res.text();
        let data; try{data=JSON.parse(text);}catch{data=null;}
        throw new Error(data?.error||text.trim()||`Export failed (${res.status})`);
      }
      const disp=res.headers.get('Content-Disposition')||'';
      const match=disp.match(/filename="?([^";]+)"?/i);
      const filename=match?.[1]||fallbackNames[format]||'cncdeck-tools.json';
      const blob=await res.blob();
      saveFile(filename,blob,blob.type||'application/octet-stream');
      notify(`Exported ${filename}.`);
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
    if(action==='toggle-vacuum-ext'){
      const enabled=b.dataset.enabled==='true';
      state.vacuum=await api('/vacuum/ext','POST',{enabled});
      state.status=await api('/status');
      notify(`EXT vacuum turned ${enabled?'on':'off'}.`);
    }
    if(action==='run-surface-map'){
      if(!state.surfaceMapReview?.id)throw new Error('Review a surface map before running it.');
      const reviewId=state.surfaceMapReview.id;
      await api('/metrology/surface-maps/run','POST',{review_id:reviewId,confirmed:true});
      state.surfaceMapReview=null;
      await readMetrology();
      if(state.surfaceMaps.length)state.selectedSurfaceMapId=state.surfaceMaps[0].id;
      notify('Z surface map completed.');
    }
    if(action==='pendant-hold'){
      const res=await api('/machining/overrides/feed','POST',{percent:10});
      state.overrideSliders.feed=res?.reported_percent ?? 10;
      state.status=await api('/status');
      notify('Feed override dropped to 10% hold crawl.');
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
  if(detail.id==='machine-chatter-panel'){
    drafts.set('machine-chatter-panel',detail.open);
    if(detail.open) chatterMonitor.attach();
  }
  if(detail.id==='watchdog-config-details'){
    drafts.set('watchdog-config-details',detail.open);
  }
  if(detail.id==='tool-import-panel'){
    state.toolImportOpen=detail.open;
  }
},true);
document.addEventListener('change',event=>{
  const t=event.target;
  if(chatterMonitor.handleInputOrChange(t,'change')) return;
  if(t.id==='tl-import-auto-assign'){
    state.toolImportAutoAssign=t.checked;
  }
  if(t.id==='tl-kind'){
    const det=$('#tl-threadmill-details');
    if(det && ['threadmill','chamfer','vbit','drill'].includes(t.value)) det.open=true;
  }
  if(t.name==='jog-step'){
    state.jogStep=Number(t.value);
    const readout=$('#pendant-step-readout');
    if(readout)readout.textContent=`${state.jogStep} mm`;
  }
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
  if(t.id==='surface-run-confirm'){
    const submit=$('#surface-run-submit');
    if(submit) submit.disabled=!t.checked;
  }
  if(t.id==='metro-surface-select'){
    state.selectedSurfaceMapId=t.value;
    state.surfaceWarpResult=null;
    render();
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
  if(chatterMonitor.handleInputOrChange(t,'input')) return;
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
          else if(['connected','disconnected','job','operation','input-check','configuration','file_verified','firmware'].includes(e.kind)){
            addEvent(`${e.kind.replaceAll('-',' ')}${e.data?.state?' · '+e.data.state:''}${e.data?.error?' · '+e.data.error:''}`,e.at);
            if(e.kind==='connected'||e.kind==='disconnected'){
              api('/status').then(st=>{state.status=st;state.offline=false;updateLive();if(!state.busy&&['machine','pendant','tools','files'].includes(state.page))loadPage();}).catch(()=>{});
            }
          }
          else if(e.kind==='approval_created'||e.kind==='approval_updated'){
            addEvent(`approval ${e.data?.state||'updated'}${e.data?.title?' · '+e.data.title:''}`,e.at);
            api('/approvals').then(list=>{
              if(!Array.isArray(list))return;
              state.approvals=list;
              updateApprovalBadge(list);
              if((state.page==='agent'||state.page==='pendant')&&!state.busy)render();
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
      const oldVac=JSON.stringify([state.vacuum?.ext_on,state.vacuum?.cooldown_active]);
      await readMachine();
      if(['machining','simulator'].includes(state.status?.capability)){
        await readVacuumAndTelemetry(false);
        updateTelemetryCharts(state);
      }
      if(state.page==='machine'&&!state.busy&&(oldMachine!==machineDisplayState()||oldVac!==JSON.stringify([state.vacuum?.ext_on,state.vacuum?.cooldown_active])))render();
    }
    if(state.page==='pendant' && !state.busy && !contJogActive){
      const oldPendant=JSON.stringify([state.vacuum?.ext_on,state.approvals.filter(p=>p.state==='pending').map(p=>p.id),state.status?.report?.state]);
      await readPendant();
      if(state.page==='pendant'&&!state.busy&&!contJogActive&&oldPendant!==JSON.stringify([state.vacuum?.ext_on,state.approvals.filter(p=>p.state==='pending').map(p=>p.id),state.status?.report?.state]))render();
    }
    if(state.page==='files'&&machiningEnabled()&&!state.busy){
      await readJobs();
      if(state.page==='files'&&!state.busy&&oldFiles!==filesDisplayState())render();
    }
  }catch(e){state.offline=true;if(state.authenticated)updateLive();}
  setTimeout(poll,2000);
}
window.addEventListener('pagehide',()=>{stopCameraTimer();chatterMonitor.stop();gamepadController.stop();eventsAbort?.abort();});
state.page=pages[location.hash.slice(1)]?location.hash.slice(1):'machine';render();
try {const config=await api('/ui/config');authRequired=config.authentication_required;if(authRequired)showLogin();else await connect();}catch(e){showError(e);}
poll();
