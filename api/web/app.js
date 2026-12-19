import {findLibraryTool,isProbeTool,sentenceCase,toolName,toolShortLabel} from './machining.js';
import {activeJobCard,clearanceIssuesList,isActiveJobState,jobHistory,jobName,jobReviewSummary,jobStateLabel,machiningJobs,resolveWaitingTool,restartPlanSummary,untrackedSDJobCard,updateJobProgress} from './jobs.js';
import {agentActivityDrawerBody,agenticView,approvalDrawerBody,updateAgentActivityPill,updateApprovalBadge,updateAutonomyPill} from './agentic.js';
import {blankOperation,blankSetupSheet,collectSetupSheetDraft,setupSheetsView} from './setup-sheets.js';
import {blankToolDefinition,syncToolDraftFromForm,toolLibraryPanel,toolLibraryTableMarkup} from './tool-library.js';
import {fetchCameraDataURL,fetchImageAsDataURL,machineExtrasView,updateOverrideLive} from './probing.js';
import {attachReplayControllers,flightReplayMarkup,telemetryPanelView,updateTelemetryCharts,vacuumPolicyView} from './telemetry.js';
import {chatterPanelMarkup,createChatterMonitor} from './chatter.js';
import {attachHeatmapInteractions,blankFaiFeature,blankFaiPlanFromContext,buildFaiProbeSpecFromRow,metrologyView} from './metrology.js';
import {createGamepadController,pendantView} from './pendant.js';
import {createCameraPiPController} from './camera-stream.js';
const $ = (selector, root = document) => root.querySelector(selector);
const esc = value => String(value ?? '—').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const fmt = (value, digits = 3) => typeof value === 'number' && Number.isFinite(value) ? value.toFixed(digits) : '—';
const time = value => value ? new Date(value).toLocaleTimeString([], {hour:'2-digit', minute:'2-digit', second:'2-digit'}) : '—';
const date = value => value ? new Date(value).toLocaleString() : '—';
const bool = (value, yes = 'Yes', no = 'No') => value == null ? '—' : value ? yes : no;
const badge = (text, style = '') => `<span class="badge ${style}">${esc(text)}</span>`;
const list = items => `<ul class="bullet-list">${(items || []).map(x => `<li>${esc(x)}</li>`).join('')}</ul>`;
const details = value => `<details><summary>View report data</summary><pre>${esc(JSON.stringify(value, null, 2))}</pre></details>`;
const kv = pairs => `<dl class="kv">${pairs.map(([key,value])=>`<dt>${esc(key)}</dt><dd>${esc(value ?? '—')}</dd>`).join('')}</dl>`;
const table = (head, rows) => `<div class="table-wrap"><table><thead><tr>${head.map(x=>`<th>${esc(x)}</th>`).join('')}</tr></thead><tbody>${rows.map(row=>`<tr>${row.map(x=>`<td>${x}</td>`).join('')}</tr>`).join('')}</tbody></table></div>`;
const panel = (title, body, actions = '') => `<section class="panel"><div class="panel-head"><h2>${esc(title)}</h2>${actions}</div>${body}</section>`;
const empty = (title, message) => `<div class="empty"><strong>${esc(title)}</strong>${esc(message)}</div>`;
const button = (action, title, extra = '', style = 'secondary') => `<button class="${style}" data-action="${action}" ${extra}>${esc(title)}</button>`;
const pages = {
  pendant:['Control & pendant','Live machine status, jogging, overrides, tool changes, and gamepad control.'],
  setup:['Setup & stock','Configure workholding, stock placement, 3D probing, stock skew, and Z height heatmaps.'],
  prepare:['Prepare & simulate','Inspect G-code, apply transforms or OptiPath, simulate in 3D, and send programs to the mill.'],
  run:['Run & monitor','Manage programs on the mill, review pre-flight safety, and monitor active cuts, chatter FFT, camera, and telemetry.'],
  inspect:['Inspect & ops','Multi-operation setup sheets and first-article inspection.'],
  tools:['Tool library','Tool crib, live offset check, and 3D probe calibration.'],
  agent:['Agent & approvals','Configure agent autonomy and approve or reject proposed machine actions.'],
  system:['System','Machine profile, configuration backups, physical input commissioning, and firmware updates.'],
};
function resolveRoute(rawHash) {
  const cleaned = String(rawHash || '').replace(/^#/, '');
  const [rawName, queryStr] = cleaned.split('?');
  const name = rawName.trim().toLowerCase();
  const params = new URLSearchParams(queryStr || '');
  const tab = params.get('tab') || '';
  const wcs = params.get('wcs') || '';
  const simtab = params.get('simtab') || '';
  const job = params.get('job') || '';
  if (!name || name === 'pendant' || name === 'control') return { page: 'pendant' };
  if (name === 'setup' || name === 'workspace') return { page: 'setup', sub: tab || 'vise', wcs };
  if (name === 'prepare') return { page: 'prepare', sub: tab || 'sim', simtab, job };
  if (name === 'simulate') return { page: 'prepare', sub: 'sim', simtab, job };
  if (name === 'program') return { page: 'prepare', sub: 'inspect' };
  if (name === 'run' || name === 'machine' || name === 'files') return { page: 'run', sub: tab || '' };
  if (name === 'inspect') return { page: 'inspect', sub: tab || 'sheets' };
  if (name === 'setup-sheets') return { page: 'inspect', sub: 'sheets' };
  if (name === 'metrology') return { page: 'inspect', sub: 'metrology' };
  if (name === 'tools') return { page: 'tools', sub: tab || 'crib' };
  if (name === 'agent' || name === 'approvals') return { page: 'agent' };
  if (name === 'system') return { page: 'system', sub: tab || 'profile' };
  if (name === 'configuration') return { page: 'system', sub: 'profile' };
  if (name === 'firmware') return { page: 'system', sub: 'firmware' };
  return { page: 'pendant' };
}
const FOLLOW_STORAGE_KEY = 'cncdeck.followAgent';
function readStoredFollowPref() {
  try { return localStorage.getItem(FOLLOW_STORAGE_KEY) === '1'; } catch { return false; }
}
function saveStoredFollowPref(on) {
  try { localStorage.setItem(FOLLOW_STORAGE_KEY, on ? '1' : '0'); } catch {}
}
const state = {page:'pendant',subtabs:{setup:'vise',prepare:'sim',inspect:'sheets',tools:'crib',system:'profile'},routeParams:{wcs:'',simtab:'',job:''},initialLoadDone:false,workspaceSetup:null,status:null,readiness:null,tools:null,toolLibrary:[],toolDraft:null,toolFilter:'all',toolSearch:'',toolImportFile:null,toolImportResult:null,toolImportPreview:null,toolImportOpen:false,toolImportAutoAssign:true,profile:null,configurations:[],files:[],jobs:[],selectedJobId:'',jobFile:null,machining:null,confirmingCutter:false,confirmingCutterAt:0,pendingAction:null,dismissedCutterErrorAt:'',manual:null,postAlarmNeedsHome:false,jogStep:1,firmware:null,firmwareOperations:[],artifact:null,toolCheck:null,input:null,diff:null,program:null,programText:'',programName:'',pendingSimProgram:null,events:[],autonomy:null,approvals:[],agentActivity:[],followAgent:readStoredFollowPref(),followPaused:false,followNavigating:false,setupSheets:[],setupSheetDraft:null,mdiResult:null,overrideSliders:{feed:100,spindle:100},cameraChecked:false,cameraStatus:null,cameraDataURL:'',cameraCapturedAt:'',cameraError:'',cameraLoading:false,cameraAutoRefresh:false,visionCheckpoints:[],checkpointImages:{},visionError:'',vacuum:null,telemetry:null,shadowTwin:null,mediaPolicy:null,recordings:[],selectedRecording:null,selectedMediaSeg:0,pendingMediaSeek:null,replayAudioFilter:'raw',replayAudioNoiseReductionDB:null,timelapseMode:'stepdowns',generatingTimelapseJobId:'',activeTimelapseFile:'',timelapseVersion:0,postRunReport:null,appliedCalibrations:{},savedCalibrationsCount:null,scrollToReplay:false,machineFingerprint:null,simulatorChaos:null,probeCalibration:null,faiReports:[],faiPlans:[],faiPlanDraft:null,faiFeaturesDraft:'[]',faiRunningPlanId:'',busy:false,offline:false,authenticated:false,token:'',source:'community'};
const isPendingAction = (action, id = '') =>
  !!state.pendingAction && state.pendingAction.action === action && (!id || !state.pendingAction.id || String(state.pendingAction.id) === String(id));
async function withPendingAction(action, id, label, fn) {
  const token = { action, id: id ? String(id) : '', label };
  state.pendingAction = token;
  try {
    updateGlobalRunBar();
    if (typeof approvalDrawer !== 'undefined' && approvalDrawer?.open) renderApprovalDrawer();
    if (['run', 'pendant', 'agent'].includes(state.page) && !editingFormInsideContent()) render();
    return await fn();
  } finally {
    if (state.pendingAction === token) state.pendingAction = null;
  }
}
let authRequired = false, eventsAbort = null, lastEventID = '', lastEventStatus = '', lastMachineState = '', pageLoad = 0, cameraTimer = null, cameraLoading = false;
const drafts = new Map();
let workspaceUI=null, workspaceLoading=false, workspaceMode='', replayFFTDispose=null, lastReplayMediaKey='';
function isReplayMediaPlaying() {
  const player = $('#flight-media-player');
  return !!(player && !player.paused && !player.ended);
}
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

function trackManualCompletion(rec, command = '') {
  if (!rec?.id) return;
  const check = async () => {
    if (!state.authenticated || state.manual?.id !== rec.id) return;
    try {
      const latest = await api('/operations/' + rec.id);
      if (manualDone(latest)) {
        if (state.manual?.id === rec.id) state.manual = null;
        if (latest.state !== 'completed') showError(new Error(latest.error || latest.state));
        state.status = await api('/status');
        if (command === 'clear-alarm' || command === 'home') {
          await readMachine(true).catch(() => {});
          if (state.readiness?.homed === true || state.status?.report?.homed === true) state.postAlarmNeedsHome = false;
        }
        if ((state.page === 'pendant' || command === 'clear-alarm' || command === 'home') && !state.busy && !editingFormInsideContent()) {
          render();
        } else {
          updateLive();
        }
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
      render();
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
    if(field.id === 'job-queue-select' || field.id === 'flight-media-op-select' || field.id === 'flight-timelapse-mode') continue;
    if(field.closest('#autonomy-form,#tool-library-form,#setup-sheet-form,#vacuum-policy-form,#watchdog-policy-form,#media-policy-form,#probe-cal-form,#fai-run-form,#vision-capture-form,#machine-chatter-panel')) continue;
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
  const timeoutMs = (path === '/machining/stock/probe' || path === '/metrology/fai/run' || /^\/metrology\/fai\/plans\/[^/]+\/run$/.test(path)) ? 735000 : (path === '/workspace/jaws/indication/run' || path === '/machining/probe-routines/run' || path === '/metrology/surface-maps/run' || path === '/metrology/probe-calibration/run') ? 370000 : path.endsWith('/timelapse') ? 210000 : 145000;
  const res = await fetch(path, {method, credentials:'omit', redirect:'error', headers:{...headers(), ...(body !== undefined ? {'Content-Type':raw ? 'application/octet-stream' : 'application/json'} : {}), ...(method==='POST' && (path.startsWith('/jobs?') || path.startsWith('/machining/manual/') || path === '/machining/restart/prepare' || /^\/machining\/jobs\/[^/]+\/start$/.test(path)) ? {'Idempotency-Key':newRequestKey()} : {})}, body:body === undefined ? undefined : raw ? body : JSON.stringify(body), signal:AbortSignal.timeout(timeoutMs)});
  if (res.status === 401) { showLogin(); throw new Error('The API token was not accepted. Enter the token configured on the daemon.'); }
  const text = await res.text();
  let data; try { data = JSON.parse(text); } catch { data = null; }
  if (!res.ok) { const error = new Error(data?.error || text.trim() || `Request failed (${res.status})`); error.status=res.status; error.result=data?.result; throw error; }
  return data;
}
async function optionalProfile() { try { return await api('/profile?optional=1'); } catch(e) { if(e.status===404) return null; throw e; } }
function revokeBlobURL(url) {
  if (typeof url === 'string' && url.startsWith('blob:')) {
    try { URL.revokeObjectURL(url); } catch {}
  }
}
function clearCameraObjectURL() {
  revokeBlobURL(state.cameraDataURL);
  state.cameraDataURL = '';
}
function clearCheckpointObjectURLs() {
  for (const u of Object.values(state.checkpointImages || {})) revokeBlobURL(u);
  state.checkpointImages = {};
}
function stopCameraTimer() { if(cameraTimer) { clearInterval(cameraTimer); cameraTimer = null; } }
function syncCameraTimer() {
  const shouldRun = !document.hidden && state.authenticated && state.page === 'run' && !!state.cameraStatus?.configured && state.cameraAutoRefresh && !cameraPiP.isOpen();
  if(!shouldRun) { stopCameraTimer(); return; }
  if(!cameraTimer) cameraTimer = setInterval(() => { refreshCameraSnapshot(); }, 3000);
}
document.addEventListener('visibilitychange', () => {
  syncCameraTimer();
  if (!document.hidden && state.authenticated && state.page === 'run' && state.cameraStatus?.configured && state.cameraAutoRefresh) {
    refreshCameraSnapshot();
  }
});
function syncCameraRefreshButton() {
  const btn = $('#camera-refresh-btn');
  if (!btn) return;
  btn.disabled = !!state.cameraLoading;
  btn.textContent = state.cameraLoading ? 'Refreshing…' : 'Refresh snapshot';
}
async function refreshCameraSnapshot() {
  if(cameraLoading || !state.authenticated || !state.cameraStatus?.configured) return;
  cameraLoading = true;
  state.cameraLoading = true;
  syncCameraRefreshButton();
  try {
    const url = await fetchCameraDataURL(headers);
    const prevUrl = state.cameraDataURL;
    state.cameraDataURL = url;
    state.cameraCapturedAt = new Date().toISOString();
    state.cameraError = '';
    const img = $('#camera-snapshot-img'), ph = $('#camera-placeholder'), ts = $('#camera-captured-at');
    if(img) { img.src = url; img.hidden = false; }
    if(ph) ph.hidden = true;
    if(ts) ts.textContent = 'Captured ' + time(state.cameraCapturedAt);
    if (prevUrl && prevUrl !== url) setTimeout(() => revokeBlobURL(prevUrl), 250);
  } catch(e) {
    state.cameraError = sentenceCase(e.message || 'Camera snapshot unavailable');
    const ph = $('#camera-placeholder');
    if(ph && !state.cameraDataURL) { ph.textContent = state.cameraError; ph.hidden = false; }
  } finally {
    cameraLoading = false;
    state.cameraLoading = false;
    syncCameraRefreshButton();
  }
}
function cameraPiPHudText() {
  if (!state.authenticated || !state.status) return '';
  if (state.offline) return 'Disconnected';
  const r = state.status.report;
  if (!state.status.connected || state.status.stale || !r) return 'Offline';
  const parts = [r.state || 'Idle'];
  if (Array.isArray(r.tool) && Number.isFinite(r.tool[0]) && r.tool[0] >= 0) {
    parts.push(`T${Math.round(r.tool[0])}`);
  }
  const rpm = Array.isArray(r.spindle) && Number.isFinite(r.spindle[0]) ? Math.round(r.spindle[0]) : 0;
  if (rpm > 0) parts.push(`${rpm} RPM`);
  return parts.join(' · ');
}
const cameraPiP = createCameraPiPController({
  container: $('#camera-pip'),
  headEl: $('#camera-pip-head'),
  canvas: $('#camera-pip-canvas'),
  statusEl: $('#camera-pip-status'),
  fpsEl: $('#camera-pip-fps'),
  hudEl: $('#camera-pip-hud'),
  sizeBtn: $('#camera-pip-size-btn'),
  toggleBtn: $('#camera-pip-btn'),
  headersFn: headers,
  getHudText: cameraPiPHudText,
  onUnauthorized: showLogin,
  onOpenChange: () => { syncCameraTimer(); },
});
async function ensureCameraStatus(preloadSnapshot = false) {
  if (!state.cameraChecked) {
    try {
      state.cameraStatus = await api('/camera/status');
      state.cameraChecked = true;
    } catch {
      state.cameraStatus = {configured: false};
    }
  }
  cameraPiP.setAvailable(!!(state.authenticated && state.cameraStatus?.configured));
  if (preloadSnapshot && state.cameraStatus?.configured && !state.cameraDataURL && !cameraPiP.isOpen()) {
    refreshCameraSnapshot();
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
function updateFollowButton() {
  const btn = $('#agent-follow-btn');
  if (!btn) return;
  const active = !!(state.followAgent && !state.followPaused);
  const paused = !!(state.followAgent && state.followPaused);
  btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  btn.classList.toggle('is-following', active);
  btn.classList.toggle('is-paused', paused);
  btn.textContent = paused ? 'Follow paused' : active ? 'Following' : 'Follow';
  btn.title = paused
    ? 'Follow paused after manual navigation — click to resume following physical agent actions'
    : active
      ? 'Automatically following physical agent actions across tabs — click to turn off'
      : 'Automatically follow physical agent actions across tabs (pauses if you navigate away)';
}
function yieldFollowOnManualNav() {
  if (state.followAgent && !state.followPaused) {
    state.followPaused = true;
    updateFollowButton();
  }
}
function upsertAgentAction(act) {
  if (!act || !act.id) return;
  const idx = (state.agentActivity || []).findIndex(a => a.id === act.id);
  if (idx >= 0) {
    state.agentActivity[idx] = act;
  } else {
    state.agentActivity.unshift(act);
    if (state.agentActivity.length > 50) state.agentActivity.length = 50;
  }
  updateAgentActivityPill(state.agentActivity);
}
function maybeFollowAgentAction(act) {
  if (!act || !state.followAgent || state.followPaused) return;
  if (act.phase !== 'physical' && act.phase !== 'handoff') return;
  const followableStatus = act.status === 'running'
    || act.status === 'waiting_human'
    || (act.phase === 'handoff' && act.status === 'error');
  if (!followableStatus) return;
  if (!act.target_route) return;
  const openDialogs = Array.from(document.querySelectorAll('dialog[open]'));
  const hasBlockingModal = openDialogs.some(d => d.id !== 'agent-activity-drawer');
  if (editingFormInsideContent() || hasBlockingModal) {
    state.followPaused = true;
    updateFollowButton();
    return;
  }
  if (openDialogs.length > 0) return;
  const target = act.target_route;
  if (location.hash !== target) {
    state.followNavigating = true;
    state.pendingNotice = `Following agent: ${act.summary || act.tool}`;
    location.hash = target;
  }
}
async function refreshAgentOverview() {
  if(!state.authenticated) return;
  updateFollowButton();
  try {
    const [autonomy, approvals, activity] = await Promise.all([
      api('/autonomy'),
      api('/approvals?state=pending'),
      api('/agent/activity?limit=50').catch(() => null),
    ]);
    if(autonomy) { state.autonomy = autonomy; updateAutonomyPill(autonomy); }
    if(Array.isArray(approvals)) {
      const nonPending = state.approvals.filter(p => p.state !== 'pending');
      state.approvals = [...approvals, ...nonPending];
      updateApprovalBadge(approvals);
    }
    if(Array.isArray(activity)) {
      state.agentActivity = activity;
      updateAgentActivityPill(activity);
    }
  } catch {
    // Background badge refresh stays quiet when endpoints are unavailable.
  }
}
async function readAgentPage() {
  const [autonomy, approvals, activity] = await Promise.all([
    api('/autonomy'),
    api('/approvals'),
    api('/agent/activity?limit=50').catch(() => []),
  ]);
  state.autonomy = autonomy;
  state.approvals = approvals || [];
  state.agentActivity = Array.isArray(activity) ? activity : [];
  updateApprovalBadge(state.approvals);
  updateAutonomyPill(state.autonomy);
  updateAgentActivityPill(state.agentActivity);
  updateFollowButton();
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
async function readVacuumAndTelemetry(includeRecordings = false, refreshVacuum = includeRecordings) {
  const tasks = [
    api('/telemetry?limit=180').then(t => { state.telemetry = t; }).catch(() => {}),
    api('/twin/shadow').then(sw => { state.shadowTwin = sw; }).catch(() => {}),
  ];
  if (refreshVacuum || !state.vacuum || state.vacuum.cooldown_active) {
    tasks.push(api('/vacuum').then(v => { state.vacuum = v; }).catch(() => {}));
  }
  if (includeRecordings) {
    tasks.push(api('/telemetry/recordings').then(r => { state.recordings = Array.isArray(r) ? r : []; }).catch(() => {}));
    tasks.push(api('/telemetry/media-policy').then(m => { state.mediaPolicy = m; }).catch(() => {}));
  }
  await Promise.all(tasks);
}
async function readMetrology() {
  const [fai, plans] = await Promise.all([
    api('/metrology/fai').catch(() => []),
    api('/metrology/fai/plans').catch(() => []),
  ]);
  state.faiReports = Array.isArray(fai) ? fai : [];
  state.faiPlans = Array.isArray(plans) ? plans : [];
}
async function readPendant(includeReadiness = true) {
  const tasks = [
    readMachine(includeReadiness).catch(() => {}),
    api('/approvals?state=pending').then(list => {
      if (Array.isArray(list)) {
        const nonPending = state.approvals.filter(p => p.state !== 'pending');
        state.approvals = [...list, ...nonPending];
        updateApprovalBadge(list);
      }
    }).catch(() => {}),
    api('/jobs').then(j => { if (Array.isArray(j)) state.jobs = j; }).catch(() => {}),
  ];
  if (includeReadiness || !state.vacuum || state.vacuum.cooldown_active) {
    tasks.push(api('/vacuum').then(v => { state.vacuum = v; }).catch(() => {}));
  }
  await Promise.all(tasks);
}
function sentenceCaseError(raw) {
  return sentenceCase(raw);
}
let noticeAutoClearTimer = null;
function showError(error) { $('#error').textContent = sentenceCaseError(error?.message || error); $('#error').hidden=false; }
function notify(message, autoClearMs = 0) {
  if (noticeAutoClearTimer) { clearTimeout(noticeAutoClearTimer); noticeAutoClearTimer = null; }
  $('#notice').textContent = message;
  $('#notice').hidden = false;
  if (autoClearMs > 0) {
    noticeAutoClearTimer = setTimeout(() => {
      noticeAutoClearTimer = null;
      if ($('#notice')?.textContent === message) $('#notice').hidden = true;
    }, autoClearMs);
  }
}
function clearMessages() {
  if (noticeAutoClearTimer) { clearTimeout(noticeAutoClearTimer); noticeAutoClearTimer = null; }
  $('#error').hidden=true; $('#notice').hidden=true;
}
function showLogin() {
  workspaceUI?.dispose();workspaceUI=null;workspaceMode='';
  stopCameraTimer();
  clearCameraObjectURL();
  clearCheckpointObjectURLs();
  chatterMonitor.stop();
  gamepadController.stop();
  cameraPiP.setAvailable(false);
  state.authenticated=false; state.token=''; state.autonomy=null; state.approvals=[]; state.cameraChecked=false; state.cameraStatus=null; eventsAbort?.abort();
  updateApprovalBadge([]); updateAutonomyPill(null);
  $('#login').hidden=false; $('#content').hidden=true; $('#lock').hidden=true;
  $('#connection-label').textContent='Authentication required'; $('#connection-dot').className='dot';
  $('#state-badge').textContent='Locked'; $('#state-badge').className='badge neutral';
}
function updateGlobalRunBar() {
  const bar = $('#global-run-bar');
  if (!bar) return;
  if (!state.authenticated) { bar.hidden = true; bar.classList.remove('is-alarm'); return; }
  const s = state.status;
  const r = s?.report;
  const connected = !!s?.connected && !s?.stale;
  const isAlarm = connected && r?.state === 'Alarm';
  if (state.readiness?.homed === true || r?.homed === true) state.postAlarmNeedsHome = false;
  const showPostAlarmHome = !isAlarm && state.postAlarmNeedsHome && connected && r?.state === 'Idle' && state.readiness?.homed !== true && r?.homed !== true;
  const confirmingCutter = !!state.confirmingCutter;
  const homingBusy = isPendingAction('manual-home') || state.manual?.requested_action === 'home';
  const clearingAlarmBusy = isPendingAction('manual-clear-alarm') || state.manual?.requested_action === 'clear-alarm';

  const activeJob = (state.jobs || []).find(j => isActiveJobState(j.state));
  const untrackedSDActive = !activeJob && connected && ['Run', 'Tool', 'Pause', 'Hold'].includes(r?.state) && Number(r?.progress?.[3]) === 1;
  const liveToolWait = r?.state === 'Tool';
  const cutterTarget = state.machining?.cutter?.result?.tool;
  const cutterDoneOnLive = r?.state === 'Idle' && cutterTarget != null && r?.tool?.[0] === cutterTarget;
  const cutterWait = liveToolWait || (state.machining?.cutter?.state === 'tool_change_wait' && !cutterDoneOnLive);
  const showCutterWaitBar = cutterWait && state.page !== 'pendant';
  const chatterAlert = chatterMonitor.state?.running && (chatterMonitor.state?.chatterActive || (chatterMonitor.state?.chatterIndex ?? 0) >= 35);
  const allAlerts = Array.isArray(state.telemetry?.alerts) ? state.telemetry.alerts : [];
  const safeMs = v => { const ms = Date.parse(v || ''); return Number.isFinite(ms) ? ms : 0; };
  const latestAlert = allAlerts.length
    ? allAlerts.reduce((best, cur) => (safeMs(cur?.at) >= safeMs(best?.at) ? cur : best), allAlerts[0])
    : null;
  const recentAlert = latestAlert && (Date.now() - safeMs(latestAlert.at)) < 120000 ? latestAlert : null;

  const parts = [];
  if (isAlarm) {
    const rawH = String(r?.fields?.H || '').trim();
    const alarmCode = rawH ? `H:${rawH}` : '';
    const alarmDetail = rawH === '41'
      ? 'Spindle hardware alarm (H:41) — clear alarm ($X / M999), or power-cycle the mill if it does not clear.'
      : 'Machine halted in Alarm state — check E-Stop, cover, and clearance before clearing.';
    parts.push(`<div class="global-run-main global-alarm-main">
      <div class="global-run-meta">
        <span class="badge bad">ALARM${alarmCode ? ' · ' + esc(alarmCode) : ''}</span>
        <strong>Machine in Alarm</strong>
        <span class="fine">${esc(alarmDetail)}</span>
      </div>
      <div class="actions">
        <button type="button" class="danger" data-action="manual-clear-alarm" ${state.manual || clearingAlarmBusy ? 'disabled' : ''}>${clearingAlarmBusy ? 'Clearing alarm…' : `Clear Alarm${alarmCode ? ` (${esc(alarmCode)})` : ''}`}</button>
      </div>
    </div>`);
  } else if (showPostAlarmHome) {
    parts.push(`<div class="global-run-main">
      <div class="global-run-meta">
        <span class="badge warn">Homing required</span>
        <strong>Alarm cleared — home XYZ before cutting or probing</strong>
      </div>
      <div class="actions">
        <button type="button" data-action="manual-home" ${state.manual || homingBusy ? 'disabled' : ''}>${homingBusy ? 'Homing…' : 'Home XYZ'}</button>
      </div>
    </div>`);
  }

  if (state.page !== 'run') {
    const waitingTool = (activeJob?.state === 'tool_change_wait' || cutterWait || untrackedSDActive) ? resolveWaitingTool(activeJob, state.machining, s) : null;
    const waitingLabel = waitingTool != null ? toolName(waitingTool, state.toolLibrary) : 'the requested tool';
    if (activeJob) {
      const id = esc(activeJob.id);
      const pausing = isPendingAction('pause-job', activeJob.id);
      const resuming = isPendingAction('resume-job', activeJob.id);
      const primary = activeJob.state === 'running'
        ? `<button type="button" class="secondary" data-action="pause-job" data-id="${id}" ${pausing ? 'disabled' : ''}>${pausing ? esc(state.pendingAction.label || 'Pausing…') : 'Pause'}</button>`
        : activeJob.state === 'paused'
          ? `<button type="button" data-action="resume-job" data-id="${id}" ${resuming ? 'disabled' : ''}>${resuming ? esc(state.pendingAction.label || 'Resuming…') : 'Resume'}</button>`
          : activeJob.state === 'tool_change_wait'
            ? `<button type="button" data-action="finish-cutter" ${confirmingCutter ? 'disabled' : ''}>${confirmingCutter ? 'Confirming &amp; probing TLO…' : `Confirm ${waitingTool != null ? 'T' + esc(waitingTool) : 'tool'}`}</button>`
            : '';
      parts.push(`<div class="global-run-main" data-current-job="${esc(activeJob.state)}" data-job-id="${id}">
        <div class="global-run-meta">
          <span class="badge ${activeJob.state === 'tool_change_wait' || activeJob.state === 'paused' ? 'warn' : ''}">${esc(jobStateLabel(activeJob.state))}</span>
          <strong>${esc(jobName(activeJob))}</strong>
          ${activeJob.state === 'tool_change_wait' ? `<span class="fine">Install ${esc(waitingLabel)} (UI or mill button)</span>` : ''}
        </div>
        <div class="job-progress global-run-progress" hidden><progress max="100" aria-label="Program progress"></progress><span></span></div>
        <div class="actions">
          ${primary}
          <button type="button" class="danger" data-action="halt-machining">Halt</button>
          <a class="button secondary" href="#run">Run cockpit →</a>
        </div>
      </div>`);
    } else if (untrackedSDActive) {
      const isToolWait = r?.state === 'Tool';
      const isHeld = ['Pause', 'Hold'].includes(r?.state);
      const pct = Number.isFinite(r?.progress?.[1]) ? Math.max(0, Math.min(100, Math.round(r.progress[1]))) : 0;
      const resuming = isPendingAction('pendant-resume');
      const holding = isPendingAction('pendant-hold');
      const primary = isToolWait
        ? `<button type="button" data-action="finish-cutter" ${confirmingCutter ? 'disabled' : ''}>${confirmingCutter ? 'Confirming &amp; probing TLO…' : `Confirm ${waitingTool != null ? 'T' + esc(waitingTool) : 'tool'}`}</button>`
        : isHeld
          ? `<button type="button" data-action="pendant-resume" ${resuming ? 'disabled' : ''}>${resuming ? esc(state.pendingAction.label || 'Resuming…') : 'Resume'}</button>`
          : `<button type="button" class="secondary" data-action="pendant-hold" ${holding ? 'disabled' : ''}>${holding ? esc(state.pendingAction.label || 'Holding…') : 'Feed Hold'}</button>`;
      parts.push(`<div class="global-run-main" data-current-job="sd_active" data-job-id="">
        <div class="global-run-meta">
          <span class="badge ${isToolWait || isHeld ? 'warn' : ''}">${esc(isToolWait ? 'Waiting for tool' : r.state)}</span>
          <strong>Controller SD program</strong>
          ${isToolWait ? `<span class="fine">Install ${esc(waitingLabel)}</span>` : ''}
        </div>
        <div class="job-progress global-run-progress"><progress max="100" value="${pct}" aria-label="Controller SD program progress"></progress><span>${pct}%</span></div>
        <div class="actions">
          ${primary}
          <button type="button" class="danger" data-action="halt-machining">Halt</button>
          <a class="button secondary" href="#run">Run cockpit →</a>
        </div>
      </div>`);
    } else if (showCutterWaitBar) {
      parts.push(`<div class="global-run-main">
        <div class="global-run-meta">
          <span class="badge warn">Tool change</span>
          <strong>Install ${esc(waitingLabel)}</strong>
          <span class="fine">Confirm below or press the button on the mill</span>
        </div>
        <div class="actions">
          <button type="button" data-action="finish-cutter" ${confirmingCutter ? 'disabled' : ''}>${confirmingCutter ? 'Confirming &amp; probing TLO…' : 'Confirm installed'}</button>
          <button type="button" class="danger" data-action="halt-machining">Halt</button>
        </div>
      </div>`);
    }
    if (chatterAlert) {
      parts.push(`<a class="badge bad global-alert-pill" href="#run">Chatter detected · open Run &amp; monitor</a>`);
    }
    if (recentAlert) {
      parts.push(`<a class="badge warn global-alert-pill" href="#run">Watchdog: ${esc(sentenceCase(recentAlert.message || recentAlert.code))}</a>`);
    }
  }

  if (!parts.length) {
    bar.hidden = true;
    bar.classList.remove('is-alarm');
    return;
  }
  bar.classList.toggle('is-alarm', isAlarm);
  bar.innerHTML = parts.join('');
  bar.hidden = false;
  updateJobProgress(state.status, state.jobs);
}

function updateLive() {
  if (!state.initialLoadDone && !state.status) {
    if ($('#machine-eyebrow')) $('#machine-eyebrow').textContent = 'CNCDECK';
    if ($('#eyebrow-sep')) $('#eyebrow-sep').hidden = false;
    if ($('#access-label')) { $('#access-label').hidden = false; $('#access-label').textContent = 'CONNECTING'; }
    $('#state-badge').textContent = 'Connecting…';
    $('#state-badge').className = 'badge neutral';
    $('#connection-dot').className = 'dot';
    $('#connection-label').textContent = 'Connecting…';
    $('#connection-target').textContent = 'Waiting for the daemon';
    $('#observed').textContent = 'Connecting to CNCdeck daemon…';
    return;
  }
  const s=state.status, r=s?.report, daemonDown=state.offline, machineOffline=!daemonDown && !s?.connected, identityErr=s?.identity_error || '', stale=daemonDown || machineOffline || s?.stale;
  const isSim = s?.capability === 'simulator';
  const modelName = (state.readiness?.identity?.model || state.profile?.model || 'CARVERA AIR').toUpperCase();
  const machineModel = isSim ? 'SIMULATOR' : modelName;
  const rawAccess = isSim ? modelName : (s?.capability || 'UNKNOWN ACCESS').replaceAll('-',' ').toUpperCase();
  const sameEyebrow = machineModel.toLowerCase() === rawAccess.toLowerCase();
  if($('#machine-eyebrow')) $('#machine-eyebrow').textContent=machineModel;
  if($('#eyebrow-sep')) $('#eyebrow-sep').hidden=sameEyebrow;
  if($('#access-label')) {
    $('#access-label').hidden=sameEyebrow;
    $('#access-label').textContent=rawAccess;
  }
  $('#state-badge').textContent=daemonDown ? 'Disconnected' : identityErr ? 'Identity mismatch' : machineOffline ? 'Machine offline' : s?.stale ? 'Stale observation' : r?.state || 'Waiting';
  cameraPiP.updateHud();
  $('#state-badge').className=`badge ${daemonDown || identityErr || r?.state==='Alarm' ? 'bad' : machineOffline || s?.stale || r?.state!=='Idle' ? 'warn' : ''}`;
  $('#connection-dot').className=`dot ${daemonDown || identityErr ? 'offline' : machineOffline || s?.stale ? '' : 'live'}`;
  $('#connection-label').textContent=daemonDown ? 'Daemon unreachable' : identityErr ? 'Profile mismatch' : machineOffline ? 'Daemon ready · waiting for machine' : s?.stale ? 'Status is stale' : isSim ? 'Simulator connected' : 'Machine connected';
  $('#connection-target').textContent=identityErr || s?.target || 'Waiting for the daemon';
  $('#observed').textContent=machineOffline && !s?.last_observed_at ? 'Machine powered off · local library, workspace & sim ready' : `${stale ? 'Last observation' : 'Observed'} ${date(s?.last_observed_at)}${stale ? ' · values may be outdated' : ''}`;
  $('#footer-mode').textContent=isSim ? 'Simulator connection' : s?.capability==='machining'?'Machine controls enabled':s?.capability==='fixed-jaw-indication' ? 'Fixed-jaw indication only' : 'Physical motion disabled';
  for(const element of document.querySelectorAll('[data-axis]')) {
    const key=element.dataset.coordinate==='work' ? 'work_position' : 'machine_position';
    element.textContent=fmt(r?.[key]?.[Number(element.dataset.axis)]);
  }
  if($('#rpm')) $('#rpm').textContent=fmt(r?.spindle?.[0],0);
  if($('#active-tool')) $('#active-tool').textContent=toolName(r?.tool?.[0], state.toolLibrary);
  if($('#active-tlo')) $('#active-tlo').textContent=fmt(r?.tool?.[1]);
  if($('#position-age')) $('#position-age').hidden=!stale;
  if($('#activity')) $('#activity').innerHTML=activity();
  // Auto-sync active cutter flutes into chatter FFT monitor state when present and not running.
  const activeDef = findLibraryTool(r?.tool?.[0], state.toolLibrary);
  if (activeDef?.flutes > 0) {
    chatterMonitor.syncToolFlutes(activeDef.flutes);
  }
  updateOverrideLive(s);
  updateJobProgress(s, state.jobs);
  updateGlobalRunBar();
  const activeJob = (state.jobs || []).find(j => isActiveJobState(j.state));
  chatterMonitor.maybeAutoStartForJob(activeJob);
  if(state.page==='run' || chatterMonitor.state.running) chatterMonitor.syncFromStatus();
}
function activity() {
  if(!state.events.length) return '<p>Waiting for new machine events.</p>';
  return `<ul class="activity">${state.events.slice(0,6).map(e=>`<li><time>${esc(time(e.at))}</time><span>${esc(e.message)}</span></li>`).join('')}</ul>`;
}
function addEvent(message, at = new Date().toISOString()) { state.events.unshift({message: sentenceCase(message),at}); state.events.length=Math.min(30,state.events.length); updateLive(); }
function subtabBar(group, tabs, active) {
  return `<div class="subtab-bar" role="tablist" aria-label="${esc(group)} sections">
    ${tabs.map(([id, label]) => `<button type="button" role="tab" aria-selected="${active === id ? 'true' : 'false'}" class="subtab-btn${active === id ? ' active' : ''}" data-action="set-subtab" data-group="${esc(group)}" data-tab="${esc(id)}">${esc(label)}</button>`).join('')}
  </div>`;
}
function runView() {
  const s=state.status;
  const activeJob=(state.jobs||[]).find(j=>isActiveJobState(j.state));
  const monitoringPanels = `<div class="run-panels section-space">
    ${telemetryPanelView(state, {time})}
    ${chatterPanelMarkup(state, chatterMonitor.state)}
    ${machineExtrasView(state, {date, time})}
    ${vacuumPolicyView(state, {time})}
  </div>`;
  const historyJobs=(state.jobs||[]).toReversed().filter(j=>!isActiveJobState(j.state)&&j.state!=='ready'&&!['created','uploading','verifying','deleting'].includes(j.state));
  const replay=flightReplayMarkup(state.selectedRecording, state.telemetry?.watchdog, {date, time, postRunReport: state.postRunReport, selectedMediaSeg: state.selectedMediaSeg, useAuthBlob: authRequired, toolLibrary: state.toolLibrary, appliedCalibrations: state.appliedCalibrations, savedCalCount: state.savedCalibrationsCount, audioFilter: state.replayAudioFilter, audioNoiseReductionDB: state.replayAudioNoiseReductionDB, timelapseMode: state.timelapseMode, generatingTimelapse: !!(state.selectedRecording?.job_id && state.generatingTimelapseJobId === state.selectedRecording.job_id), generatingTimelapseOther: !!(state.generatingTimelapseJobId && state.generatingTimelapseJobId !== state.selectedRecording?.job_id), activeTimelapseFile: state.activeTimelapseFile, timelapseVersion: state.timelapseVersion});
  const mergedHistory=jobHistory(historyJobs, date, state.recordings, replay);
  if (activeJob) {
    return `<div class="run-cockpit is-cutting">
      ${activeJobCard(activeJob, state.machining, s, state.toolLibrary, state.confirmingCutter, state.pendingAction)}
      ${monitoringPanels}
      ${mergedHistory}
    </div>`;
  }
  const sdCard = untrackedSDJobCard(s, state.toolLibrary, state.confirmingCutter, state.pendingAction);
  if (sdCard) {
    return `<div class="run-cockpit is-cutting">
      ${sdCard}
      ${monitoringPanels}
      ${mergedHistory}
    </div>`;
  }
  return `<div class="run-cockpit">
    ${filesView()}
    ${monitoringPanels}
    ${mergedHistory}
  </div>`;
}

function inputView() {
  const r=state.input, v=r?.result, saved=state.profile?.input_checks || {};
  const canCheck = !!state.profile && !!state.status?.connected;
  let body=`<p>Verify a closed/open/closed or released/pressed/released transition while the machine stays stopped.</p><form id="input-form"><div class="form-grid"><div><label for="input-kind">Input</label><select id="input-kind" name="input"><option value="cover">Cover</option><option value="probe">Probe / touchplate</option><option value="toolsetter">Tool setter</option><option value="estop">Emergency stop</option></select></div><div><label>Saved checks</label><p>${Object.keys(saved).length ? esc(Object.keys(saved).join(', ')) : 'None yet'}</p></div></div><button type="submit" ${canCheck?'':'disabled'}>Begin input check</button>${!state.profile?'<p class="fine">Save a machine profile in Profile &amp; backups first.</p>':!state.status?.connected?'<p class="fine">Connect to the machine to run live physical input checks.</p>':''}</form>`;
  if(r && v) {
    const index=v.samples?.length || 0, next=v.steps?.[index];
    body+=`<div class="section-space"><h3>${esc(v.input)} · ${esc(r.state)}</h3><ol class="step-list">${(v.steps||[]).map((step,i)=>`<li class="${i<index?'done':i===index?'current':''}">${i+1}. ${esc(step)}${i<index?' ✓':''}</li>`).join('')}</ol>`;
    if(r.state==='sampling' && next) body+=`<p>Place <strong>${esc(v.input)}</strong> in state <strong>${esc(next)}</strong> and hold it there.</p>${button('input-sample',`Confirm ${next==='pressed'?'pressed':next==='released'?'released':next} — take readings`,`data-state="${esc(next)}"`,'')}`;
    if(r.state==='completed') body+='<div class="result">Input changed and returned as expected. Verification saved.</div>';
    if(r.error) body+=`<div class="result failed">${esc(sentenceCase(r.error))}</div>`;
    if(v.input==='estop') body+='<p class="fine">Pressing E-Stop may leave the machine in Alarm. This interface does not unlock it.</p>';
    body+=`<p class="fine">Check ${esc(r.id)}</p></div>`;
  }
  return body;
}
function toolsView() {
  const activeTab = state.subtabs.tools || 'crib';
  const tabs = subtabBar('tools', [['crib', `Tool crib (${(state.toolLibrary || []).length})`], ['offsets', 'Live offset check']], activeTab);
  if (activeTab === 'crib') {
    return `${tabs}${toolLibraryPanel(state, {fmt, date})}`;
  }
  const t=state.tools, c=state.toolCheck;
  const summary=t ? kv([['Active tool',toolName(t.active_tool, state.toolLibrary)],['Target tool',toolName(t.target_tool, state.toolLibrary)],['Status TLO',`${fmt(t.status_tlo_mm,4)} mm`],['Coordinate TLO',`${fmt(t.coordinate_tlo_mm,4)} mm`],['Reports agree',bool(t.tlo_reports_consistent)],['Work coordinates',t.coordinate_system],['Current measurement',`${fmt(t.current_tool_measurement_mm)} mm`],['Reference measurement',`${fmt(t.reference_tool_measurement_mm)} mm`],['Setter position',(t.setter_position_machine_mm||[]).map(v=>fmt(v)).join(', ')+' mm'],['Probe input',bool(t.diagnostic?.probe_triggered,'Contact','Clear')],['Tool setter input',bool(t.diagnostic?.calibration_triggered,'Contact','Clear')],['Observed',date(t.status?.last_observed_at)]])+`<p class="fine">Offset agreement does not establish physical calibration. Last probe data may predate this session.</p>${details(t)}` : !state.status?.connected ? empty('Machine offline','Power on the machine to query live TLO and probe inputs. Tool Crib management works offline.') : empty('Tool report unavailable','Refresh to query tool offsets and inputs.');
  const form=`<form id="tool-form"><p>Compare the installed setup with the tool and offset you expect. These values are never written to the machine.</p><div class="form-grid"><div><label for="expected-tool">Expected tool</label><input id="expected-tool" name="tool" type="number" min="0" max="999999" step="1" placeholder="e.g. 11" required></div><div><label for="expected-tlo">Expected TLO (mm, optional)</label><input id="expected-tlo" name="tlo" type="number" step="any" placeholder="e.g. −20.734"></div><div><label for="tolerance">Tolerance (mm)</label><input id="tolerance" name="tolerance" type="number" min="0.0001" max="1" step="any" value="0.002" required></div><div><label for="probe-type">Probe check</label><select id="probe-type" name="probe"><option value="">Tool and TLO only</option><option value="wired-touchplate">Wired Z probe (T0)</option><option value="wireless-probe">3D Touch Probe (T999990)</option></select></div></div><button type="submit" ${state.status?.connected?'':'disabled'}>Check expected setup</button></form>${c?`<div class="result ${c.passed?'':'failed'}"><strong>${c.passed?'Check passed':'Setup needs attention'}</strong>${list((c.problems||[]).map(sentenceCase))}</div>`:''}`;
  return `${tabs}<div class="grid equal"><div>${panel('Reported tool setup',summary)}</div><div>${panel('Compare expected setup',form)}</div></div>`;
}
function formatBacklashSummary(raw) {
  if (raw == null) return '—';
  if (typeof raw === 'number' && Number.isFinite(raw)) return `${raw.toFixed(3)} mm`;
  if (Array.isArray(raw) && raw.length >= 3) {
    return `X ${fmt(raw[0], 3)} · Y ${fmt(raw[1], 3)} · Z ${fmt(raw[2], 3)} mm`;
  }
  if (typeof raw === 'object') {
    const entries = Object.entries(raw).filter(([, v]) => Number.isFinite(Number(v)));
    if (entries.length) return entries.map(([k, v]) => `${k.toUpperCase()} ${Number(v).toFixed(3)}`).join(' · ') + ' mm';
  }
  return '—';
}
function machineFingerprintPanel() {
  const fp = state.machineFingerprint;
  const maxPWM = Number.isFinite(Number(fp?.max_spindle_pwm)) && Number(fp.max_spindle_pwm) > 0
    ? Number(fp.max_spindle_pwm).toFixed(2)
    : '0.90';
  const curve = Array.isArray(fp?.no_load_pwm_curve) ? fp.no_load_pwm_curve : [];
  const curveTargets = [7000, 10000, 12000];
  let curveSummary = '7k / 10k / 12k RPM baseline';
  if (curve.length) {
    const picked = curveTargets.map(target => {
      let best = null, bestDiff = Infinity;
      for (const pt of curve) {
        const diff = Math.abs((Number(pt.rpm) || 0) - target);
        if (diff < bestDiff) { bestDiff = diff; best = pt; }
      }
      return best && bestDiff <= 1500 ? `${Math.round(target / 1000)}k: ${(Number(best.base_pwm || 0) * 100).toFixed(0)}%` : null;
    }).filter(Boolean);
    curveSummary = picked.length
      ? picked.join(' · ')
      : curve.slice(0, 3).map(pt => `${Math.round((Number(pt.rpm) || 0) / 1000)}k: ${(Number(pt.base_pwm || 0) * 100).toFixed(0)}%`).join(' · ');
  }
  const modes = Array.isArray(fp?.structural_modes) ? fp.structural_modes : [];
  const modesSummary = modes.length
    ? modes.slice(0, 3).map(m => `${Math.round(Number(m.freq_hz) || 0)} Hz${Number.isFinite(Number(m.damping_ratio)) && Number(m.damping_ratio) > 0 ? ` (ζ=${Number(m.damping_ratio).toFixed(2)})` : ''}`).join(' · ')
    : 'None observed yet';
  const driftVal = Number(fp?.thermal_drift_um_per_c);
  const driftSummary = Number.isFinite(driftVal) && driftVal !== 0 ? `${driftVal.toFixed(2)} µm/°C` : '0.00 µm/°C';
  const peakTemp = Number(fp?.observed_peak_temp_c);
  const metaParts = [];
  if (fp) {
    metaParts.push(`${fp.recording_count || 0} recordings · ${fp.sample_count || 0} samples`);
    if (Number.isFinite(Number(fp.torque_slope_pwm_per_w)) && Number(fp.torque_slope_pwm_per_w) > 0) {
      metaParts.push(`Torque slope ${Number(fp.torque_slope_pwm_per_w).toFixed(4)} PWM/W`);
    }
    if (Number.isFinite(peakTemp) && peakTemp > 0) metaParts.push(`Peak temp ${peakTemp.toFixed(1)} °C`);
    const backlash = formatBacklashSummary(fp.axis_backlash_mm);
    if (backlash !== '—') metaParts.push(`Backlash ${backlash}`);
    if (Number.isFinite(Number(fp.probe_repeatability_mm)) && Number(fp.probe_repeatability_mm) > 0) {
      metaParts.push(`Probe ±${Number(fp.probe_repeatability_mm).toFixed(3)} mm`);
    }
    if (Number.isFinite(Number(fp.collar_tlo_repeatability_mm)) && Number(fp.collar_tlo_repeatability_mm) > 0) {
      metaParts.push(`Collar TLO ±${Number(fp.collar_tlo_repeatability_mm).toFixed(3)} mm`);
    }
    if (fp.updated_at && !String(fp.updated_at).startsWith('0001-')) {
      const ts = Date.parse(fp.updated_at);
      if (Number.isFinite(ts) && ts > 0) metaParts.push(`Updated ${date(fp.updated_at)}`);
    }
  }
  const body = `<p>Per-machine spindle PWM, thermal drift, and structural resonance profile fitted from completed flight recordings.</p>
    <div class="twin-fp-grid">
      <div class="twin-fp-kpi"><span class="fine">Max spindle PWM</span><strong class="mono">${esc(maxPWM)}</strong></div>
      <div class="twin-fp-kpi"><span class="fine">No-load PWM curve</span><strong class="mono">${esc(curveSummary)}</strong></div>
      <div class="twin-fp-kpi"><span class="fine">Structural modes</span><strong class="mono">${esc(modesSummary)}</strong></div>
      <div class="twin-fp-kpi"><span class="fine">Thermal drift</span><strong class="mono">${esc(driftSummary)}</strong></div>
    </div>
    <p class="fine mono section-space">${metaParts.length ? esc(metaParts.join(' · ')) : 'Calibrate from flight recordings to fit this machine’s physical baseline.'}</p>`;
  return `<section class="panel section-space" id="machine-fingerprint-panel" aria-labelledby="machine-fingerprint-title">
    <div class="panel-head">
      <h2 id="machine-fingerprint-title">Machine Twin Fingerprint</h2>
      <div class="actions">
        <button type="button" class="secondary" data-action="calibrate-fingerprint">Calibrate from Flight Recordings</button>
      </div>
    </div>
    ${body}
  </section>`;
}
function simulatorChaosTelemetryMarkup(sc) {
  if (!sc) return '<p class="fine">Waiting for simulator state…</p>';
  const halt = Number(sc.halt_code ?? sc.halt_reason) || 0;
  const tloShift = Number(sc.tlo_shift_mm) || 0;
  return `<div class="sim-chaos-telemetry-grid">
    <div class="twin-fp-kpi"><span class="fine">True RPM</span><strong class="mono">${Math.round(Number(sc.spindle_true_rpm) || 0)} RPM</strong></div>
    <div class="twin-fp-kpi"><span class="fine">LPF RPM</span><strong class="mono">${Math.round(Number(sc.spindle_filtered_rpm) || 0)} RPM</strong></div>
    <div class="twin-fp-kpi"><span class="fine">PWM</span><strong class="mono">${((Number(sc.spindle_pwm) || 0) * 100).toFixed(0)}%</strong></div>
    <div class="twin-fp-kpi"><span class="fine">Temp</span><strong class="mono">${Number(sc.spindle_temp_c || 0).toFixed(1)} °C</strong></div>
    <div class="twin-fp-kpi"><span class="fine">Halt code</span><strong class="mono ${halt ? 'bad' : ''}">${halt ? `H:${halt}` : 'None (0)'}</strong></div>
    ${Math.abs(tloShift) > 0.0005 ? `<div class="twin-fp-kpi"><span class="fine">TLO shift</span><strong class="mono warn">${tloShift >= 0 ? '+' : ''}${tloShift.toFixed(2)} mm</strong></div>` : ''}
  </div>`;
}
function simulatorChaosPanel() {
  if (state.status?.capability !== 'simulator') return '';
  const sc = state.simulatorChaos || {};
  const isCarvera = sc.profile === 'carvera-air-2.2.0c';
  const curScale = Math.round(Number(sc.time_scale) || 1);
  const coverOpen = !!sc.cover_open;
  const estop = !!sc.emergency_stop;
  const tloShift = Number(sc.tlo_shift_mm) || 0;
  const scales = [1, 5, 20, 100];
  return `<details id="sim-chaos-details" class="panel sim-chaos-panel section-space">
    <summary class="sim-chaos-summary">
      <span>Virtual Mill Digital Twin &amp; Chaos Lab</span>
      <span class="badge warn no-wrap">Simulator only</span>
    </summary>
    <div class="sim-chaos-body">
      <div class="sim-chaos-controls">
        <div class="sim-chaos-group">
          <span class="fine">Physics profile</span>
          <div class="actions" role="group" aria-label="Simulator physics profile">
            <button type="button" class="${!isCarvera ? 'is-selected-pill' : 'secondary'}" data-action="sim-set-fault" data-sim-field="profile" data-sim-value="" aria-pressed="${!isCarvera ? 'true' : 'false'}">Fast Unit</button>
            <button type="button" class="${isCarvera ? 'is-selected-pill' : 'secondary'}" data-action="sim-set-fault" data-sim-field="profile" data-sim-value="carvera-air-2.2.0c" aria-pressed="${isCarvera ? 'true' : 'false'}">Carvera Air 2.2.0c</button>
          </div>
        </div>
        <div class="sim-chaos-group">
          <span class="fine">Time scale</span>
          <div class="actions" role="group" aria-label="Simulator time scale">
            ${scales.map(s => `<button type="button" class="${curScale === s ? 'is-selected-pill' : 'secondary'}" data-action="sim-set-fault" data-sim-field="time_scale" data-sim-value="${s}" aria-pressed="${curScale === s ? 'true' : 'false'}">${s}×</button>`).join('')}
          </div>
        </div>
      </div>

      <div id="sim-chaos-telemetry" class="section-space">${simulatorChaosTelemetryMarkup(state.simulatorChaos)}</div>

      <div class="sim-chaos-inject section-space">
        <h3>Fault injection &amp; interlocks</h3>
        <div class="actions">
          <button type="button" class="secondary" data-action="sim-inject" data-kind="wifi_drop" data-duration-sec="12">Drop Wi-Fi (12 s)</button>
          <button type="button" class="secondary" data-action="sim-inject" data-kind="h41_stall">Inject H:41 Stall</button>
          <button type="button" class="secondary" data-action="sim-power-cycle">Power Cycle Mill</button>
          <button type="button" class="secondary" data-action="sim-inject" data-kind="tlo_shift" data-delta-mm="0.30">Wrong Cutter (+0.30 mm TLO)</button>
          <button type="button" class="secondary" data-action="sim-inject" data-kind="bogging" data-duration-sec="8">Bogging Overload</button>
          <button type="button" class="secondary" data-action="sim-inject" data-kind="chatter" data-freq-hz="1450" data-duration-sec="6">Chatter Burst</button>
          <button type="button" class="${coverOpen ? 'danger' : 'secondary'}" data-action="sim-set-fault" data-sim-field="cover_open" data-sim-value="${coverOpen ? 'false' : 'true'}" aria-pressed="${coverOpen ? 'true' : 'false'}">Cover Open: ${coverOpen ? 'On' : 'Off'}</button>
          <button type="button" class="${estop ? 'danger' : 'secondary'}" data-action="sim-set-fault" data-sim-field="emergency_stop" data-sim-value="${estop ? 'false' : 'true'}" aria-pressed="${estop ? 'true' : 'false'}">E-Stop: ${estop ? 'Pressed' : 'Released'}</button>
          ${Math.abs(tloShift) > 0.0005 ? '<button type="button" class="quiet" data-action="sim-set-fault" data-sim-field="tlo_shift_mm" data-sim-value="0">Reset TLO Shift</button>' : ''}
        </div>
      </div>
    </div>
  </details>`;
}
function configurationView() {
  const p=state.profile, configs=state.configurations, connected=!!state.status?.connected;
  const rows=['X','Y','Z'].map(axis=>{const l=p?.axes?.[axis];return [esc(axis),esc(l?.minimum_mm ?? '—'),esc(l?.maximum_mm ?? '—'),esc(l?.max_feed_mm_min ?? '—')];});
  const profile=p ? kv([['Machine',p.model],['Firmware',p.firmware],['Protocol',p.protocol],['Backup',p.configuration_id],['Saved',date(p.saved_at)]])+table(['Axis','Min · mm','Max · mm','Feed · mm/min'],rows)+`<p class="fine">Only explicit settings are included. Missing limits remain unknown. Input checks are invalidated when a new backup detects a changed configuration.</p><div class="actions">${button('export-profile','Export connection profile')}</div>` : empty('No machine profile','Take a configuration backup, then save a profile from it.');
  const options=configs.map(c=>`<option value="${esc(c.id)}">${esc(date(c.captured_at))} · ${esc(c.id.slice(0,8))}</option>`).join('');
  const backups=table(['Captured','Firmware','Files','Actions'],[...configs].reverse().map(c=>[esc(date(c.captured_at)),esc(c.identity?.version),esc(c.files?.map(f=>f.local).join(', ')),`<div class="actions">${button('save-profile','Save profile',`data-id="${esc(c.id)}"`)}${button('show-config','Settings',`data-id="${esc(c.id)}"`)}</div>`]));
  const diff=`<form id="diff-form"><div class="form-grid"><div><label for="before">Before</label><select id="before" name="before">${options}</select></div><div><label for="after">After</label><select id="after" name="after">${options}</select></div></div><button type="submit" ${configs.length<2?'disabled':''}>Compare backups</button></form>${state.diff?`<p>Configuration content ${state.diff.content_changed?'changed':'is unchanged'}.</p>${state.diff.settings?.length?table(['Setting','Before','After'],state.diff.settings.map(s=>[esc(s.key),esc(s.before ?? 'Not set'),esc(s.after ?? 'Not set')])):'<p>No selected settings changed.</p>'}<p class="fine">${esc(state.diff.notes)}</p>`:''}`;
  const settings=state.selectedConfig || (p ? {settings:p.settings,id:p.configuration_id}:null);
  return `<div class="grid equal"><div>${panel('Saved profile',profile)}${panel('Compare configuration',diff)}</div><div>${panel('Configuration backups',`<p>Selected SD files are stored privately on the daemon. Public reports show selected settings and hashes, without credentials.</p>${configs.length?backups:empty('No backups yet','Create your first snapshot of the machine configuration.')}`,button('backup','Take backup',connected?'':'disabled',''))}${settings?panel('Selected settings',`<p class="fine">Backup ${esc(settings.id)}</p>${table(['Setting','Value'],Object.entries(settings.settings||{}).sort().map(([k,v])=>[esc(k),esc(v)]))}`):''}</div></div>${machineFingerprintPanel()}${simulatorChaosPanel()}`;
}
function systemView() {
  const activeTab = state.subtabs.system || 'profile';
  const tabs = subtabBar('system', [['profile', 'Profile & backups'], ['inputs', 'Physical input commissioning'], ['firmware', 'Firmware updates']], activeTab);
  if (activeTab === 'inputs') return `${tabs}${panel('Physical input commissioning', inputView())}`;
  if (activeTab === 'firmware') return `${tabs}${firmwareView()}`;
  return `${tabs}${configurationView()}`;
}
function inspectView() {
  const activeTab = state.subtabs.inspect || 'sheets';
  const tabs = subtabBar('inspect', [['sheets', 'Setup sheets & ops'], ['metrology', 'Metrology & FAI']], activeTab);
  if (activeTab === 'metrology') return `${tabs}${metrologyView(state, {fmt, date})}`;
  return `${tabs}${setupSheetsView(state, {fmt, date})}`;
}
function programResult(result) {
  if(!result) return empty('No program inspected','Choose a local G-code file or paste a program. Inspection never uploads or executes it.');
  const p=result.program || result;
  const extents=Object.entries(p.machine_bounds_mm||{}).map(([a,v])=>[esc(a),fmt(v.min),fmt(v.max)]);
  const toolsSummary = (p.requested_tools||[]).length ? (p.requested_tools||[]).map(t => toolShortLabel(t, state.toolLibrary)).join(', ') : 'None';
  return `<div class="panel-head"><h2>Inspection result</h2>${badge(p.geometry_complete?'Geometry covered':'Partial geometry',p.geometry_complete?'neutral':'warn')}</div>${kv([['Program',state.programName || 'Pasted program'],['Motion blocks',p.motion_blocks],['Units',(p.units_used||[]).join(', ')||'—'],['Coordinates',(p.coordinate_systems||[]).join(', ')||'—'],['Requested tools',toolsSummary],['Feed range',p.feed_mm_min?`${fmt(p.feed_mm_min.min,1)} – ${fmt(p.feed_mm_min.max,1)} mm/min`:'Not established'],['Spindle commands',p.spindle_rpm_commands?`${fmt(p.spindle_rpm_commands.min,0)} – ${fmt(p.spindle_rpm_commands.max,0)} RPM`:'None']])}${extents.length?`<h3>Machine extents</h3>${table(['Axis','Minimum · mm','Maximum · mm'],extents)}`:''}${result.setup_problems?.length?`<div class="result failed"><strong>Machine setup needs attention</strong>${list(result.setup_problems.map(sentenceCase))}</div>`:''}<h3 class="section-space">Program issues</h3>${p.issues?.length?`<ol class="issues">${p.issues.map(i=>`<li><strong>Line ${esc(i.line)}</strong> · ${esc(sentenceCase(i.message))}</li>`).join('')}</ol>`:'<p>No issues reported by the supported checks.</p>'}${p.details_truncated?'<p>Additional details were omitted after the report limit.</p>':''}<p class="fine">Geometry coverage is not a collision check or permission to run. Unknown commands, offsets and limits must be reviewed separately.</p><div class="actions">${button('export-program','Export report')}</div>${details(result)}`;
}
function programView() {
  const connected = !!state.status?.connected;
  return `${subtabBar('prepare', [['sim', '3D Cut Sim & OptiPath'], ['inspect', 'G-code Inspect & Preflight']], 'inspect')}<div class="grid equal">${panel('G-code program',`<div class="field"><label for="program-file">Choose a local file (up to 32 MiB)</label><input id="program-file" type="file" accept=".nc,.gcode,.tap,.cnc,.txt"></div><label for="program-text">Or paste G-code</label><textarea id="program-text" spellcheck="false" placeholder="G21 G90 G54&#10;G1 X10 F100">${esc(state.programText)}</textarea><p>Offline inspection uses only the program. Machine preflight also queries current offsets, tools and inputs, and uses your saved profile.</p><div class="actions">${button('inspect','Inspect offline','','')}${button('preflight','Check against machine',connected?'':'disabled')}${button('simulate-program','Simulate in 3D →')}</div><p class="fine">The program is sent to the local daemon for analysis. It is never sent to the machine.</p>`)}<section class="panel" id="program-result">${programResult(state.program)}</section></div>`;
}
function storageAllowed() { return ['stationary-storage','firmware-maintenance','simulator'].includes(state.status?.capability); }
function machiningEnabled(){return ['machining','simulator'].includes(state.status?.capability);}
async function readJobs(){
  state.jobs=await api('/jobs');
  if(machiningEnabled())state.machining=await api('/machining/setup');
}
function filesView() {
  if(machiningEnabled())return machiningJobs(state.jobs,state.machining,state.status,state.jobFile,fmt,date,state.toolLibrary,state.selectedJobId,state.confirmingCutter,state.pendingAction,state.dismissedCutterErrorAt);
  const enabled=storageAllowed();
  const rows=state.files.map(f=>[esc(f.name),esc(f.size),esc(f.modified || '—')]);
  const uploaded=state.upload?`<div class="result"><strong>${esc(state.upload.path.split('/').pop())}</strong>
    <div class="actions">${button('download-file','Download',`data-path="${esc(state.upload.path)}"`)}${button('delete-file','Delete',`data-path="${esc(state.upload.path)}"`,'danger')}</div>
  </div>`:'';
  const storage=enabled?`<form id="upload-form" class="job-upload"><div><label for="upload-file">File</label><input id="upload-file" type="file" required></div><button type="submit">Upload file</button></form>
    ${uploaded}${rows.length?table(['Name','Bytes','Modified'],rows):''}
    <details><summary>Download a previously uploaded file</summary><form id="owned-file-form"><label for="owned-path">Machine path</label><input id="owned-path" name="path" required><div class="actions"><button type="submit">Download</button></div></form></details>`:
    '<p>File transfers require machine storage access.</p>';
  return `<div class="jobs-console"><section class="panel jobs-programs"><div class="panel-head"><h2>Files</h2><button type="button" class="quiet" data-action="open-restart-program">Restart G-code from line…</button></div>${storage}</section></div>`;
}

function firmwareView() {
  const f=state.firmware, a=state.artifact;
  return `<div class="grid equal">${panel('Check releases',`<form id="firmware-form"><p>Community releases are the default. Checking a release and downloading it do not install firmware or restart the machine.</p><label for="firmware-source">Release source</label><select id="firmware-source" name="source"><option value="community" ${state.source==='community'?'selected':''}>Carvera Community</option><option value="official" ${state.source==='official'?'selected':''}>Makera official</option></select><div class="actions section-space"><button type="submit">Check for updates</button></div></form>${f?`<div class="section-space">${kv([['Installed',f.installed_version],['Latest',f.latest?.version],['Comparison',f.status?.replaceAll('_',' ')],['Pending installations',f.pending_installations?.length ?? 0]])}<div class="actions">${button('download-firmware','Download this release','','')}</div></div>${details(f)}`:''}${a?`<div class="result"><strong>Firmware downloaded</strong>${kv([['Version',a.release?.version],['Artifact',a.id],['Bytes',a.release?.bytes],['SHA-256',a.release?.sha256]])}</div>`:''}<p class="fine">Installation is available through the CLI in firmware maintenance mode. It resets the controller and may trigger startup movement.</p>`)}${panel('Installation history',state.firmwareOperations.length?table(['Operation','State','Updated'],state.firmwareOperations.map(o=>[esc(o.id),badge(o.state,o.state==='completed'?'':'warn'),esc(date(o.updated_at))])):empty('No installations recorded','Firmware operations are saved in the daemon’s database.'))}</div>`;
}
function render() {
  const [title,description]=pages[state.page] || pages.pendant; document.title=`CNCdeck · ${title}`;
  $('#page-title').textContent=title; $('#page-description').textContent=description;
  for(const a of document.querySelectorAll('nav a')) { if(a.dataset.page===state.page) a.setAttribute('aria-current','page'); else a.removeAttribute('aria-current'); }
  if(!state.authenticated) return;
  const isWorkspaceStage = state.page==='setup' || (state.page==='prepare' && state.subtabs.prepare==='sim');
  if(isWorkspaceStage) {
    stopCameraTimer();
    gamepadController.stop();
    const targetMode = state.page==='prepare' ? 'simulate' : 'workspace';
    if(workspaceUI && workspaceMode !== targetMode) {
      workspaceUI.dispose();
      workspaceUI = null;
      workspaceMode = '';
      $('#content').innerHTML = '';
    }
    const prepareTabs = state.page==='prepare' ? subtabBar('prepare', [['sim', '3D Cut Sim & OptiPath'], ['inspect', 'G-code Inspect & Preflight']], 'sim') : '';
    if(!$('#workspace-root')) $('#content').innerHTML=`${prepareTabs}<div id="workspace-root"><p>Loading ${targetMode==='simulate'?'3D simulation cockpit':'workspace'}…</p></div>`;
    if(!workspaceUI&&!workspaceLoading){
      workspaceLoading=true;const host=$('#workspace-root');
      const handoff = targetMode === 'simulate' ? (state.pendingSimProgram || (state.programText?.trim() ? state.programText : null)) : null;
      if(state.pendingSimProgram) state.pendingSimProgram = null;
      const initWcs = state.routeParams?.wcs || '';
      const initSimTab = state.routeParams?.simtab || '';
      const initJobId = state.routeParams?.job || '';
      state.routeParams = { wcs: '', simtab: '', job: '' };
      import('./workspace.js').then(async module=>{
        const stillMatches = state.page==='setup' || (state.page==='prepare' && state.subtabs.prepare==='sim');
        if(host.isConnected&&state.authenticated&&stillMatches){
          const ui=await module.mountWorkspace(host,api,headers,{
            mode: targetMode,
            initialPanel: state.page==='setup' ? (state.subtabs.setup || 'vise') : '',
            initialWcs: initWcs,
            initialSimTab: initSimTab,
            initialJobId: initJobId,
            onPanelChanged(panel) {
              if (state.page !== 'setup') return;
              state.subtabs.setup = panel || 'vise';
              const nextHash = state.subtabs.setup === 'vise' ? '#setup' : `#setup?tab=${encodeURIComponent(state.subtabs.setup)}`;
              if (location.hash !== nextHash && !location.hash.startsWith(`${nextHash}&`)) {
                history.replaceState(null, '', nextHash);
              }
            },
            openRestartWithProgram,
            initialProgram: handoff || '',
            initialProgramName: state.programName || '',
            autoSimulate: !!handoff && initSimTab !== 'op2' && !initJobId,
            getToolLibrary: () => state.toolLibrary || [],
            getProgramBounds: () => (state.program?.program || state.program)?.work_bounds_mm || (state.program?.program || state.program)?.machine_bounds_mm || null,
            onProgramChanged(name, text) {
              state.programName = name || state.programName;
              state.programText = text || '';
              state.program = null;
            },
            consumePendingTransform() {
              const p = state.pendingTransform || null;
              state.pendingTransform = null;
              return p;
            },
            onJobQueued(name) {
              state.selectedJobId = '';
              api('/jobs').then(j => { if (Array.isArray(j)) state.jobs = j; }).catch(() => {});
              state.pendingNotice = `Sent ${name} to the mill. Review and start in Run & monitor.`;
              location.hash = '#run';
              notify(state.pendingNotice);
            },
            carrySkewToPrepare(angleDeg) {
              state.pendingTransform = { ...(state.pendingTransform || {}), rotateEnabled: true, rotateAngle: Number(angleDeg.toFixed(4)) };
              state.subtabs.prepare = 'sim';
              state.pendingNotice = `Carried ${angleDeg >= 0 ? '+' : ''}${angleDeg.toFixed(3)}° skew into Prepare & simulate.`;
              location.hash = '#prepare?tab=sim';
              notify(state.pendingNotice);
            },
            carrySurfaceMapToPrepare(mapId) {
              state.pendingTransform = { ...(state.pendingTransform || {}), warpEnabled: true, surfaceMapId: mapId };
              state.subtabs.prepare = 'sim';
              state.pendingNotice = 'Selected Z surface map for Z-Warp in Prepare & simulate.';
              location.hash = '#prepare?tab=sim';
              notify(state.pendingNotice);
            },
          });
          if(host.isConnected&&state.authenticated&&(state.page==='setup'||(state.page==='prepare'&&state.subtabs.prepare==='sim'))){
            workspaceUI=ui;
            workspaceMode=targetMode;
          } else ui.dispose();
        }
      }).catch(showError).finally(()=>{
        workspaceLoading=false;
        const stillMatches = state.page==='setup' || (state.page==='prepare' && state.subtabs.prepare==='sim');
        if(state.authenticated&&stillMatches&&!workspaceUI&&!host.isConnected)render();
      });
    } else if (workspaceUI && workspaceMode === targetMode) {
      if (state.page === 'setup') {
        workspaceUI.setPanel?.(state.subtabs.setup || 'vise');
        if (state.routeParams?.wcs) {
          workspaceUI.setInitialWcs?.(state.routeParams.wcs);
          state.routeParams.wcs = '';
        }
      } else if (state.page === 'prepare') {
        if (state.routeParams?.simtab || state.routeParams?.job) {
          workspaceUI.setInitialSimTab?.(state.routeParams.simtab || '', state.routeParams.job || '');
          state.routeParams.simtab = '';
          state.routeParams.job = '';
        }
      }
    }
    $('#refresh').disabled=state.busy;updateLive();return;
  }
  workspaceUI?.dispose();workspaceUI=null;workspaceMode='';
  rememberFields();
  const nextReplayKey = (state.page === 'run' && state.selectedRecording)
    ? `${state.selectedRecording.job_id}:${state.selectedMediaSeg}:${state.activeTimelapseFile || ''}`
    : '';
  if (nextReplayKey && nextReplayKey === lastReplayMediaKey && !state.pendingMediaSeek) {
    const existingPlayer = $('#flight-media-player');
    if (existingPlayer && (existingPlayer.currentTime > 0.05 || (!existingPlayer.paused && !existingPlayer.ended))) {
      state.pendingMediaSeek = {
        sec: existingPlayer.currentTime || 0,
        autoplay: !existingPlayer.paused && !existingPlayer.ended,
      };
    }
  }
  lastReplayMediaKey = nextReplayKey;
  const views={
    pendant:()=>pendantView(state,{fmt,date}),
    run:runView,
    prepare:programView,
    inspect:inspectView,
    tools:toolsView,
    agent:()=>agenticView(state,{date,time}),
    system:systemView,
  };
  $('#content').innerHTML=(views[state.page] || views.pendant)();
  restoreFields();
  const chatterDetail=$('#machine-chatter-panel');
  const activeJobRunning = (state.jobs||[]).some(j=>isActiveJobState(j.state));
  if(chatterDetail) chatterDetail.open=drafts.has('machine-chatter-panel') ? drafts.get('machine-chatter-panel') : (chatterMonitor.state.running || activeJobRunning);
  const wdDetail=$('#watchdog-config-details');
  if(wdDetail) wdDetail.open=drafts.get('watchdog-config-details')===true;
  const pendantMdi=$('#pendant-mdi-details');
  if(pendantMdi) pendantMdi.open=drafts.get('pendant-mdi-details')===true || !!state.mdiResult;
  const fineSliders=$('#pendant-fine-sliders');
  if(fineSliders) fineSliders.open=drafts.get('pendant-fine-sliders')===true;
  const simChaos=$('#sim-chaos-details');
  if(simChaos) simChaos.open=drafts.get('sim-chaos-details')===true;
  for(const b of $('#content').querySelectorAll('button')) { if(state.busy && b.dataset.action!=='halt-machining') b.disabled=true; }
  $('#refresh').disabled=state.busy; updateLive(); syncCameraTimer(); syncGamepad();
  if(replayFFTDispose){replayFFTDispose();replayFFTDispose=null;}
  if(state.page==='run'){
    chatterMonitor.attach();
    hydrateCheckpointImages();
    hydrateAuthMediaPlayers();
    replayFFTDispose=attachReplayControllers($('#content'), state.selectedRecording, {
      selectedMediaSeg: state.selectedMediaSeg,
      pendingSeek: state.pendingMediaSeek,
      onPendingSeekConsumed() { state.pendingMediaSeek = null; },
      onSelectSegment(segIdx, sec, autoplay) {
        state.selectedMediaSeg = segIdx;
        state.replayAudioNoiseReductionDB = null;
        state.activeTimelapseFile = '';
        state.pendingMediaSeek = { sec, autoplay };
        render();
      },
    });
    if (state.scrollToReplay) {
      state.scrollToReplay = false;
      requestAnimationFrame(() => $('#tele-replay-panel')?.scrollIntoView({ behavior: 'smooth', block: 'nearest' }));
    }
  }
  if(state.page==='inspect' && state.subtabs.inspect==='metrology'){ attachHeatmapInteractions($('#content')); }
}
const authMediaURLs = new Map();
function revokeAuthMediaURLs() {
  for (const entry of authMediaURLs.values()) {
    const u = typeof entry === 'string' ? entry : entry?.url;
    if (u) URL.revokeObjectURL(u);
  }
  authMediaURLs.clear();
}
function updateReplayNoiseReductionBadge(loading = false) {
  const badgeEl = $('#flight-media-nr-badge');
  if (!badgeEl) return;
  if (state.replayAudioFilter !== 'spindle') {
    badgeEl.hidden = true;
    badgeEl.textContent = '';
    return;
  }
  if (loading) {
    badgeEl.hidden = false;
    badgeEl.className = 'badge neutral mono no-wrap';
    badgeEl.textContent = 'Filtering…';
    return;
  }
  if (state.replayAudioNoiseReductionDB === 'error') {
    badgeEl.hidden = false;
    badgeEl.className = 'badge warn no-wrap';
    badgeEl.textContent = 'Filter failed';
    return;
  }
  if (state.replayAudioNoiseReductionDB === 'raw-fallback') {
    badgeEl.hidden = false;
    badgeEl.className = 'badge warn no-wrap';
    badgeEl.textContent = 'Raw video fallback · use Download WAV';
    return;
  }
  const nr = Number(state.replayAudioNoiseReductionDB);
  badgeEl.hidden = false;
  badgeEl.className = 'badge good mono no-wrap';
  badgeEl.textContent = Number.isFinite(nr) && nr > 0 ? `Vacuum −${nr.toFixed(1)} dB` : 'Filtered audio';
}
function applyMediaSourcePreservingPlayback(el, nextSrc) {
  if (!el || !el.isConnected || !nextSrc) return;
  if (el.getAttribute('src') === nextSrc) return;
  const hadSrc = !!el.getAttribute('src');
  const savedTime = hadSrc && Number.isFinite(el.currentTime) ? el.currentTime : 0;
  const wasPlaying = hadSrc && !el.paused && !el.ended;
  if (hadSrc && (savedTime > 0.02 || wasPlaying)) {
    const restore = () => {
      if (!el.isConnected) return;
      const dur = Number.isFinite(el.duration) && el.duration > 0 ? el.duration : savedTime;
      const target = Math.max(0, Math.min(dur, savedTime));
      try {
        if (Math.abs((el.currentTime || 0) - target) > 0.02) el.currentTime = target;
      } catch { /* ignore seek error before buffer ready */ }
      if (wasPlaying) el.play().catch(() => {});
    };
    el.addEventListener('loadedmetadata', restore, { once: true });
  }
  el.src = nextSrc;
}
function hydrateAuthMediaPlayers() {
  for (const el of document.querySelectorAll('#tele-replay-panel [data-auth-src]')) {
    let path = el.dataset.authSrc;
    if (!path) continue;
    const isTimelapse = path.includes('/timelapse/');
    if (!isTimelapse && state.replayAudioFilter === 'spindle' && !path.includes('filter=spindle')) {
      path += (path.includes('?') ? '&' : '?') + 'filter=spindle';
      el.dataset.authSrc = path;
    }
    if (authMediaURLs.has(path)) {
      const cached = authMediaURLs.get(path);
      if (!isTimelapse && state.replayAudioFilter === 'spindle') {
        state.replayAudioNoiseReductionDB = cached?.noiseReductionDB ?? null;
        updateReplayNoiseReductionBadge(false);
      }
      applyMediaSourcePreservingPlayback(el, cached?.url || cached);
      continue;
    }
    if (!isTimelapse && state.replayAudioFilter === 'spindle') updateReplayNoiseReductionBadge(true);
    const reqPath = path;
    fetch(reqPath, { headers: headers(), credentials: 'omit', redirect: 'error' })
      .then(async r => {
        if (!r.ok) return null;
        const filterHdr = r.headers.get('X-CNCdeck-Audio-Filter') || '';
        const nrRaw = r.headers.get('X-CNCdeck-Noise-Reduction-DB');
        const nrVal = nrRaw != null && nrRaw !== '' ? Number(nrRaw) : NaN;
        const blob = await r.blob();
        const nrMeta = filterHdr === 'raw-fallback' ? 'raw-fallback' : (Number.isFinite(nrVal) ? nrVal : null);
        return { blob, noiseReductionDB: nrMeta };
      })
      .then(res => {
        if (!res?.blob) {
          if (!isTimelapse && state.replayAudioFilter === 'spindle') {
            state.replayAudioNoiseReductionDB = 'error';
            updateReplayNoiseReductionBadge(false);
          }
          return;
        }
        const url = URL.createObjectURL(res.blob);
        authMediaURLs.set(reqPath, { url, noiseReductionDB: res.noiseReductionDB });
        if (!el.isConnected || el.dataset.authSrc !== reqPath) return;
        if (!isTimelapse && state.replayAudioFilter === 'spindle') {
          state.replayAudioNoiseReductionDB = res.noiseReductionDB;
          updateReplayNoiseReductionBadge(false);
        }
        applyMediaSourcePreservingPlayback(el, url);
      })
      .catch(() => {
        if (!isTimelapse && state.replayAudioFilter === 'spindle') {
          state.replayAudioNoiseReductionDB = 'error';
          updateReplayNoiseReductionBadge(false);
        }
      });
  }
}
async function loadPage() {
  const generation=++pageLoad, page=state.page;
  try {
    if(page==='pendant') await readPendant();
    if(page==='run') {
      await Promise.all([
        api('/status').then(st => { state.status = st; state.offline = false; }).catch(() => {}),
        readMachine(),
        readJobs(),
      ]);
      if(state.status?.connected && !machiningEnabled() && storageAllowed()) state.files=await api('/files');
      else if(!state.status?.connected) state.files=[];
      if(['machining','simulator'].includes(state.status?.capability)) {
        await Promise.all([ensureCameraStatus(true), readVisionCheckpoints(), readVacuumAndTelemetry(true), chatterMonitor.refreshStatus()]);
      }
    }
    if(page==='tools') {
      state.profile=await optionalProfile();
      try { await readToolLibrary(); } catch(e) { if(e.status!==404) throw e; }
      try {
        const cal = await api('/metrology/probe-calibration');
        state.probeCalibration = (cal && cal.calibrated !== false && Number.isFinite(cal.calibrated_ball_diameter_mm)) ? cal : null;
      } catch(e) {
        if(e.status===404) state.probeCalibration=null;
      }
      if(state.status?.connected && state.status?.report?.state === 'Idle') {
        try { state.tools=await api('/tools'); } catch { state.tools=null; }
      } else {
        state.tools=null;
      }
    }
    if(page==='system') {
      const sysTasks = [
        api('/configuration').then(c => { state.configurations = c; }).catch(() => {}),
        optionalProfile().then(p => { state.profile = p; }).catch(() => {}),
        api('/firmware/operations').then(ops => { state.firmwareOperations = ops; }).catch(() => {}),
        api('/twin/fingerprint').then(fp => { state.machineFingerprint = fp; }).catch(() => {}),
      ];
      if (state.status?.capability === 'simulator') {
        sysTasks.push(api('/simulator/state').then(sc => { state.simulatorChaos = sc; }).catch(() => {}));
      } else {
        state.simulatorChaos = null;
      }
      await Promise.all(sysTasks);
    }
    if(page==='agent') await readAgentPage();
    if(page==='inspect') {
      await Promise.all([
        readSetupSheets().catch(() => {}),
        readMetrology().catch(() => {}),
        api('/workspace').then(ws => { state.workspaceSetup = ws; }).catch(() => {}),
      ]);
    }
    if(generation===pageLoad) render();
  } catch(e) { if(generation===pageLoad) showError(e); }
}
async function readMachine(includeReadiness = true) {
  if(machiningEnabled())state.machining=await api('/machining/setup');
  if(!state.status?.connected){
    state.readiness=null;
    return;
  }
  if(!includeReadiness)return;
  if(state.status.stale || !['Idle','Alarm'].includes(state.status.report?.state))return;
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
    state.machining?.cutter,state.confirmingCutter,state.readiness?.homed,state.readiness?.lid_closed,
    d?.spindle_on,d?.laser_on,d?.emergency_stop,d?.probe_triggered,d?.ext_on,state.manual]);
}
async function runAction(action) {
  if(state.busy) return; clearMessages(); state.busy=true;
  const disabled=[]; for(const b of document.querySelectorAll('#content button,#refresh,#global-run-bar button,#approval-drawer button')) { if(b.dataset.action==='halt-machining')continue; disabled.push([b,b.disabled]); b.disabled=true; }
  try { await action(); } catch(e) { showError(e); } finally { state.busy=false; for(const [b,wasDisabled] of disabled) b.disabled=wasDisabled; render(); if(approvalDrawer.open) renderApprovalDrawer(); }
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
const jobReviewFix = $('#job-review-fix');
const jobReviewOverride = $('#job-review-override');
const jobReviewRecheck = $('#job-review-recheck');
let jobReview = null;
let jobReviewJobId = '';
let jobReviewRequest = 0;
function formatBlockerLine(msg) {
  const text = String(msg || '').trim();
  if (!text) return '';
  if (/^(?:the )?tool length(?: offset)? (?:was )?not verified\.?$/i.test(text)) {
    return 'Tool length offset not verified';
  }
  return text[0].toUpperCase() + text.slice(1);
}
function configureJobReviewFixAction(text, job = null) {
  if (!jobReviewFix) return;
  delete jobReviewFix.dataset.openToolDialog;
  delete jobReviewFix.dataset.toolNumber;
  if (/g54|origin|probe|locate/i.test(text)) {
    jobReviewFix.href = '#setup?tab=probe';
    jobReviewFix.textContent = 'Probe G54 in Setup →';
    jobReviewFix.hidden = false;
  } else if (/stock|setup|workspace|jaw|clamp|fixture|clearance/i.test(text)) {
    jobReviewFix.href = '#setup';
    jobReviewFix.textContent = 'Open Setup & stock →';
    jobReviewFix.hidden = false;
  } else if (/tool|cutter|tlo/i.test(text)) {
    if (state.page === 'run') {
      jobReviewFix.href = '#run';
      jobReviewFix.textContent = 'Change tool';
      jobReviewFix.dataset.openToolDialog = '1';
      const schedFirst = Array.isArray(job?.tool_schedule) && job.tool_schedule.length ? Number(job.tool_schedule[0]?.tool) : NaN;
      const firstTool = Number.isInteger(schedFirst) && schedFirst > 0
        ? schedFirst
        : (Array.isArray(job?.required_tools) && Number.isInteger(Number(job.required_tools[0])) ? Number(job.required_tools[0]) : null);
      if (firstTool != null) jobReviewFix.dataset.toolNumber = String(firstTool);
      jobReviewFix.hidden = false;
    } else {
      jobReviewFix.href = '#pendant';
      jobReviewFix.textContent = 'Open Control & pendant →';
      jobReviewFix.hidden = false;
    }
  } else {
    jobReviewFix.hidden = true;
  }
}
function jobReviewError(message) {
  const alert=$('#job-review-error');
  alert.hidden=false;
  alert.textContent=sentenceCaseError(message);
}
async function openJobReview(id, opts = null) {
  const request=++jobReviewRequest;
  jobReview=null;
  jobReviewJobId=id;
  jobReviewStart.hidden=true;
  jobReviewStart.disabled=true;
  jobReviewStart.textContent='Start job';
  if (jobReviewFix) jobReviewFix.hidden=true;
  if (jobReviewOverride) { jobReviewOverride.hidden=true; jobReviewOverride.disabled=true; }
  if (jobReviewRecheck) jobReviewRecheck.hidden=true;
  $('#job-review-close').textContent='Close';
  $('#job-review-error').hidden=true;
  const targetJob = state.jobs.find(job=>job.id===id) || null;
  $('#job-review-title').textContent='Start '+jobName(targetJob)+'?';
  const body=$('#job-review-body');
  body.textContent='Checking the program and setup…';
  if (!jobReviewDialog.open) jobReviewDialog.showModal();
  $('#job-review-title').focus();
  try {
    const reqBody = opts?.allow_stock_rapid_override ? { allow_stock_rapid_override: true } : undefined;
    const result=await api('/machining/jobs/'+encodeURIComponent(id)+'/review','POST',reqBody);
    if(request!==jobReviewRequest)return;
    if(result.problems.length){
      body.innerHTML=clearanceIssuesList(result.clearance_issues);
      const formatted = result.problems.map(formatBlockerLine).join('\n');
      jobReviewError(formatted);
      configureJobReviewFixAction(formatted, targetJob);
      if (result.stock_rapid_override_allowed && jobReviewOverride) {
        jobReviewOverride.hidden = false;
        jobReviewOverride.disabled = false;
      }
      return;
    }
    body.innerHTML=jobReviewSummary(result,fmt,state.toolLibrary);
    jobReview=result;
    jobReviewStart.hidden=false;
    jobReviewStart.disabled=false;
    $('#job-review-close').textContent='Cancel';
  } catch(e) {
    if(request===jobReviewRequest){
      body.textContent='';
      const formatted = formatBlockerLine(e.message);
      jobReviewError(formatted);
      configureJobReviewFixAction(formatted, targetJob);
    }
  }
}
$('#job-review-close').addEventListener('click',()=>jobReviewDialog.close());
jobReviewFix?.addEventListener('click',event=>{
  const openTool = jobReviewFix.dataset.openToolDialog === '1';
  const suggested = jobReviewFix.dataset.toolNumber ? Number(jobReviewFix.dataset.toolNumber) : NaN;
  jobReviewDialog.close();
  if (openTool) {
    event.preventDefault();
    populateMachineToolSelect(Number.isInteger(suggested) ? suggested : null);
    refreshMachineToolDialog();
    toolDialog.showModal();
  }
});
jobReviewOverride?.addEventListener('click',()=>{
  if (!jobReviewJobId) return;
  openJobReview(jobReviewJobId, { allow_stock_rapid_override: true });
});
jobReviewRecheck?.addEventListener('click',()=>{
  if (!jobReviewJobId) return;
  openJobReview(jobReviewJobId);
});
jobReviewDialog.addEventListener('close',()=>{
  jobReviewRequest++;
  jobReview=null;
  jobReviewJobId='';
});
async function watchJobStartOperation(opId) {
  const deadline = Date.now() + 120000;
  while (Date.now() < deadline) {
    await new Promise(r => setTimeout(r, 1000));
    let op;
    try {
      op = await api('/operations/' + encodeURIComponent(opId));
    } catch {
      return;
    }
    if (!op) return;
    if (op.state === 'failed' || op.state === 'unknown' || op.error) {
      showError(new Error(op.error || 'Job failed to start.'));
      await readJobs().catch(() => {});
      if (state.page === 'run' && !state.busy) render();
      return;
    }
    if (op.state !== 'accepted' && op.state !== 'transmitting') {
      await readJobs().catch(() => {});
      if (state.page === 'run' && !state.busy) render();
      return;
    }
    try {
      const jobs = await api('/jobs');
      if (Array.isArray(jobs)) {
        state.jobs = jobs;
        updateJobProgress(state.status, state.jobs);
      }
    } catch {
      // Ignore transient poll failure while SD verification is in flight.
    }
  }
}
jobReviewStart.addEventListener('click',()=>runAction(async()=>{
  if(!jobReview)return;
  const review=jobReview;
  jobReviewStart.disabled=true;
  jobReviewStart.textContent='Starting…';
  let op=null;
  try{
    op = await withPendingAction('job-review-start', review.job_id, 'Starting…', () =>
      api('/machining/jobs/'+encodeURIComponent(review.job_id)+'/start','POST',{review_id:review.id,confirmed:true}));
  }catch(e){
    jobReviewError(e.message);
    jobReviewStart.disabled=false;
    jobReviewStart.textContent='Start job';
    if (jobReviewRecheck) jobReviewRecheck.hidden=false;
    return;
  }
  jobReviewStart.textContent='Start job';
  jobReviewDialog.close();
  try {
    await readJobs();
  } catch(e) {
    showError(e);
  }
  if (op?.id) watchJobStartOperation(op.id);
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
  if(event.target.matches?.('#autonomy-form input[name="level"]')){
    const form = event.target.closest('#autonomy-form');
    const lvl = event.target.value;
    for (const lbl of form.querySelectorAll('.autonomy-tier')) {
      lbl.classList.toggle('active', lbl.contains(event.target));
    }
    const maxJog = form.querySelector('#autonomy-max-jog');
    const allowOvr = form.querySelector('#autonomy-allow-override');
    const allowMDI = form.querySelector('#autonomy-allow-mdi');
    if (lvl === 'autonomous') {
      if (maxJog) maxJog.value = '25';
      if (allowOvr) allowOvr.checked = true;
      if (allowMDI) allowMDI.checked = true;
    } else if (lvl === 'supervised_run') {
      if (maxJog) maxJog.value = '5';
      if (allowOvr) allowOvr.checked = true;
      if (allowMDI) allowMDI.checked = false;
    } else {
      if (maxJog) maxJog.value = '5';
      if (allowOvr) allowOvr.checked = false;
      if (allowMDI) allowMDI.checked = false;
    }
  }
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

const approvalDrawer = $('#approval-drawer');
function setApprovalDrawerError(message = '') {
  const el = $('#approval-drawer-error');
  if (!el) return;
  const txt = sentenceCase(message);
  el.textContent = txt;
  el.hidden = !txt;
}
function renderApprovalDrawer() {
  const body = $('#approval-drawer-body');
  if (!body) return;
  body.innerHTML = approvalDrawerBody(state.approvals, date, state.pendingAction);
  if (state.busy) {
    for (const btn of body.querySelectorAll('button')) {
      if (btn.dataset.action !== 'halt-machining') btn.disabled = true;
    }
  }
}
function openApprovalDrawer() {
  setApprovalDrawerError('');
  renderApprovalDrawer();
  if (!approvalDrawer.open) approvalDrawer.showModal();
  $('#approval-drawer-title')?.focus();
}
$('#approval-drawer-close')?.addEventListener('click', () => approvalDrawer.close());
$('#approval-drawer-all')?.addEventListener('click', () => approvalDrawer.close());

const agentActivityDrawer = $('#agent-activity-drawer');
function renderAgentActivityDrawer() {
  const body = $('#agent-activity-drawer-body');
  if (!body) return;
  body.innerHTML = agentActivityDrawerBody(state.agentActivity, time);
}
function openAgentActivityDrawer() {
  renderAgentActivityDrawer();
  if (agentActivityDrawer && !agentActivityDrawer.open) agentActivityDrawer.showModal();
  $('#agent-activity-drawer-title')?.focus();
}
let agentActivityJumping = false;
$('#agent-activity-drawer-close')?.addEventListener('click', () => agentActivityDrawer?.close());
$('#agent-activity-drawer-all')?.addEventListener('click', () => {
  agentActivityJumping = true;
  agentActivityDrawer?.close();
});
agentActivityDrawer?.addEventListener('close', () => {
  const wasJumping = agentActivityJumping;
  agentActivityJumping = false;
  if (!wasJumping) {
    const btn = $('#agent-activity-btn');
    if (btn && !btn.hidden) btn.focus();
  }
});
document.querySelector('aside.sidebar nav')?.addEventListener('click', ev => {
  if (ev.target.closest('a[data-page]')) yieldFollowOnManualNav();
});
document.addEventListener('click', ev => {
  if (ev.target.closest?.('button[data-ws-panel]')) yieldFollowOnManualNav();
});

const toolDialog = $('#machine-tool-dialog');
const toolChoice = $('#machine-tool-choice');
const toolNumber = $('#machine-tool-number');
function populateMachineToolSelect(suggested) {
  const cutters = (state.toolLibrary || [])
    .filter(t => t.number >= 1 && t.number <= 99)
    .sort((a, b) => a.number - b.number);
  const probesHtml = `<optgroup label="Probes">
    <option value="0">Wired Z Probe (T0)</option>
    <option value="999990">3D Touch Probe (T999990)</option>
  </optgroup>`;
  const cribHtml = cutters.length
    ? `<optgroup label="Tool Library (${cutters.length})">${cutters.map(t => `<option value="${esc(t.number)}">${esc(toolShortLabel(t.number, state.toolLibrary))}</option>`).join('')}</optgroup>`
    : `<optgroup label="Cutters">${[1,2,3,4,5,6].map(n => `<option value="${n}">T${n}</option>`).join('')}</optgroup>`;
  toolChoice.innerHTML = `<option value="">Select a tool</option>${probesHtml}${cribHtml}<option value="custom">Enter custom tool # (1–99)</option>`;
  if (Number.isInteger(suggested)) {
    const str = String(suggested);
    if (Array.from(toolChoice.options).some(o => o.value === str)) {
      toolChoice.value = str;
      toolNumber.value = '';
    } else if (suggested >= 1 && suggested <= 99) {
      toolChoice.value = 'custom';
      toolNumber.value = str;
    } else {
      toolChoice.value = '';
      toolNumber.value = '';
    }
  } else {
    toolChoice.value = '';
    toolNumber.value = '';
  }
}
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
  detail.textContent = installed
    ? `${toolName(tool, state.toolLibrary)} is already active — confirming will re-measure TLO (swap the bit first if needed).`
    : 'Check that the path to the tool change position is clear.';
  const ready = state.status?.connected && !state.status.stale && state.status.report?.state==='Idle';
  $('#machine-tool-submit').disabled = state.busy || !ready || !valid;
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
  runAction(()=>withPendingAction('prepare-machine-tool', tool, 'Preparing tool…', async()=>{
    state.confirmingCutter = false;
    state.confirmingCutterAt = 0;
    await api('/machining/cutter','POST',{tool,confirmed:true});
    await (state.page==='run'?Promise.all([readJobs(),readMachine()]):readMachine());
  }));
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
  restartPlanKey = '';
  restartPlanSeq++;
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
restartDialog.addEventListener('close', () => { restartPlan = null; restartPlanKey = ''; restartPlanSeq++; restartJobId = ''; });
restartDownloadBtn.addEventListener('click', () => {
  if (!restartPlan?.program) return;
  const name = ($('#restart-job-name').value.trim() || `restart-line-${restartPlan.target_line}.nc`).replace(/[^a-zA-Z0-9_.-]/g, '_');
  saveFile(name, restartPlan.program, 'text/plain');
});
let restartPlanKey = '';
let restartPlanSeq = 0;
function currentRestartInputKey() {
  return JSON.stringify([
    restartJobId,
    $('#restart-target-line')?.value ?? '',
    $('#restart-clearance-z')?.value ?? '',
    $('#restart-plunge-feed')?.value ?? '',
    restartJobId ? '' : ($('#restart-program-text')?.value ?? ''),
  ]);
}
function invalidateRestartPlan() {
  const prevEl = $('#job-restart-preview');
  const hadPendingOrPlan = !!restartPlan || !restartPrepareBtn.hidden || (prevEl && prevEl.textContent.includes('Reconstructing modal state'));
  if (!hadPendingOrPlan) return;
  if (restartPlan && currentRestartInputKey() === restartPlanKey) return;
  restartPlan = null;
  restartPlanKey = '';
  restartPlanSeq++;
  restartPrepareBtn.disabled = true;
  restartPrepareBtn.hidden = true;
  restartDownloadBtn.hidden = true;
  if (prevEl) prevEl.innerHTML = '<p class="fine">Inputs changed — click Preview restart plan to update.</p>';
}
restartForm.addEventListener('input', invalidateRestartPlan);
restartForm.addEventListener('change', invalidateRestartPlan);
restartForm.addEventListener('submit', async event => {
  event.preventDefault();
  const seq = ++restartPlanSeq;
  const inputKey = currentRestartInputKey();
  const errEl = $('#job-restart-error');
  const prevEl = $('#job-restart-preview');
  errEl.hidden = true;
  prevEl.textContent = 'Reconstructing modal state…';
  restartPlan = null;
  restartPlanKey = '';
  restartPrepareBtn.hidden = true;
  restartPrepareBtn.disabled = true;
  restartDownloadBtn.hidden = true;
  const target_line = Number($('#restart-target-line').value);
  const clearance_z_mm = Number($('#restart-clearance-z').value);
  const plunge_feed_mm_min = Number($('#restart-plunge-feed').value);
  try {
    let plan;
    if (restartJobId) {
      plan = await api(`/machining/jobs/${encodeURIComponent(restartJobId)}/restart-plan`, 'POST', { target_line, clearance_z_mm, plunge_feed_mm_min });
    } else {
      const program = $('#restart-program-text').value;
      if (!program.trim()) throw new Error('Paste a G-code program first.');
      plan = await api('/machining/restart/plan', 'POST', { program, target_line, clearance_z_mm, plunge_feed_mm_min });
    }
    if (seq !== restartPlanSeq || currentRestartInputKey() !== inputKey) return;
    restartPlan = plan;
    restartPlanKey = inputKey;
    prevEl.innerHTML = restartPlanSummary(restartPlan, fmt);
    restartDownloadBtn.hidden = false;
    restartPrepareBtn.hidden = false;
    restartPrepareBtn.disabled = false;
  } catch (e) {
    if (seq !== restartPlanSeq) return;
    prevEl.textContent = '';
    errEl.textContent = sentenceCase(e.message || String(e));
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
      const targetLine = Number(restartPlan.target_line || $('#restart-target-line').value);
      const params = new URLSearchParams({
        name: cleanName,
        restart_source_job_id: restartJobId,
        restart_target_line: String(targetLine),
      });
      await api('/jobs?' + params.toString(), 'POST', new TextEncoder().encode(restartPlan.program), true);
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
    state.selectedJobId = '';
    await readJobs();
    notify(`Prepared restart job ${cleanName}.`);
  } catch (e) {
    errEl.textContent = sentenceCase(e.message || String(e));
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
async function ensureProbeToolReady(nextStepLabel) {
  if (state.status?.report?.tool?.[0] === 999990 && state.status?.report?.state === 'Idle') return true;
  await readMachine().catch(() => {});
  if (state.machining?.cutter?.state === 'tool_change_wait' || state.status?.report?.state === 'Tool') {
    notify(`3D Touch Probe (T999990) load is waiting — install the probe and confirm installation, then ${nextStepLabel}.`);
    return false;
  }
  await api('/machining/cutter', 'POST', { tool: 999990, confirmed: true });
  for (let i = 0; i < 4; i++) {
    await new Promise(r => setTimeout(r, 150));
    state.status = await api('/status');
    await readMachine().catch(() => {});
    if (state.status?.report?.tool?.[0] === 999990 && state.status?.report?.state === 'Idle') return true;
    if (state.machining?.cutter?.state === 'tool_change_wait' || state.status?.report?.state === 'Tool') break;
  }
  notify(`3D Touch Probe (T999990) load started — install probe and confirm installation, then ${nextStepLabel}.`);
  return false;
}
function faiRunSummaryNotice(report) {
  const passCount = Number(report?.pass_count ?? 0);
  const failCount = Number(report?.fail_count ?? 0);
  const total = passCount + failCount;
  if (!total) return 'First-article inspection completed.';
  if (report?.passed) return `First-article inspection passed (${passCount}/${total} features within tolerance).`;
  return `First-article inspection finished: ${passCount}/${total} passed (${failCount} failed — inspect report below).`;
}
function isCutterWaitActive() {
  const r = state.status?.report;
  const activeJob = (state.jobs || []).find(j => isActiveJobState(j.state));
  const liveToolWait = r?.state === 'Tool';
  const cutterTarget = state.machining?.cutter?.result?.tool;
  const cutterDoneOnLive = r?.state === 'Idle' && cutterTarget != null && r?.tool?.[0] === cutterTarget;
  const cutterWait = liveToolWait || (state.machining?.cutter?.state === 'tool_change_wait' && !cutterDoneOnLive);
  return activeJob?.state === 'tool_change_wait' || cutterWait;
}
function syncConfirmingCutterState() {
  if (!state.confirmingCutter) return;
  const elapsed = Date.now() - (state.confirmingCutterAt || 0);
  if (!isCutterWaitActive() || elapsed > 45000) {
    state.confirmingCutter = false;
    state.confirmingCutterAt = 0;
  }
}
function canRenderLiveStateChange() {
  if (state.busy || editingFormInsideContent()) return false;
  return state.page === 'run'
    || (state.page === 'pendant' && !contJogActive)
    || state.page === 'tools'
    || (state.page === 'inspect' && state.subtabs.inspect === 'metrology' && !state.faiPlanDraft);
}
function syncFaiDraftHeaderFields() {
  if (!state.faiPlanDraft) return;
  const nameEl = $('#fai-name');
  const pnEl = $('#fai-part-number');
  const notesEl = $('#fai-notes');
  if (nameEl) state.faiPlanDraft.name = nameEl.value;
  if (pnEl) state.faiPlanDraft.part_number = pnEl.value;
  if (notesEl) state.faiPlanDraft.notes = notesEl.value;
}
function syncFaiVisualRowToDraft(changedEl) {
  const builder = $('#fai-visual-builder');
  if (!builder) return;
  const row = changedEl.closest('[data-fai-row]');
  if (!row) return;
  const idx = Number(row.dataset.faiRow);
  let list; try { list = JSON.parse(state.faiFeaturesDraft || '[]'); } catch { list = []; }
  if (!Array.isArray(list)) list = [];
  if (!Number.isInteger(idx) || idx < 0 || idx >= list.length) return;
  const prev = list[idx] || blankFaiFeature(idx + 1);
  const val = k => row.querySelector(`[data-fai-field="${k}"]`)?.value ?? '';
  const parseFinite = (raw, fallback) => {
    const trimmed = String(raw ?? '').trim();
    if (trimmed === '') return fallback;
    const n = Number(trimmed);
    return Number.isFinite(n) ? n : fallback;
  };
  const kind = val('kind') || prev.kind || 'bore_diameter';
  const nominal = parseFinite(val('nominal_mm'), Number.isFinite(prev.nominal_mm) ? prev.nominal_mm : 20);
  const tolP = parseFinite(val('tolerance_plus_mm'), Number.isFinite(prev.tolerance_plus_mm) ? prev.tolerance_plus_mm : 0.05);
  const tolM = parseFinite(val('tolerance_minus_mm'), Number.isFinite(prev.tolerance_minus_mm) ? prev.tolerance_minus_mm : 0.05);
  const wcs = val('wcs') || prev.probe_spec?.wcs || 'G54';
  const axis = val('axis') || prev.probe_spec?.axis || 'X';
  list[idx] = {
    ...prev,
    id: prev.id || `feat-${idx + 1}`,
    name: val('name') || `Feature ${idx + 1}`,
    kind,
    nominal_mm: nominal,
    tolerance_plus_mm: tolP,
    tolerance_minus_mm: tolM,
    probe_spec: buildFaiProbeSpecFromRow(kind, nominal, wcs, axis, prev.probe_spec),
  };
  state.faiFeaturesDraft = JSON.stringify(list, null, 2);
  const ta = $('#fai-features-json');
  if (ta) ta.value = state.faiFeaturesDraft;
}
function buildFaiPlanPayloadFromForm(data) {
  const rawJson = String(data.get('features_json') || state.faiFeaturesDraft || '').trim();
  state.faiFeaturesDraft = rawJson;
  let features;
  try { features = JSON.parse(rawJson); } catch { throw new Error('Features JSON is not valid JSON.'); }
  if (!Array.isArray(features) || !features.length) throw new Error('Features JSON must be a non-empty array.');
  const prev = state.faiPlanDraft || {};
  const plan = {
    id: prev.id || '',
    name: String(data.get('name') || 'First-Article Inspection').trim(),
    part_number: String(data.get('part_number') || '').trim(),
    setup_sheet_id: prev.setup_sheet_id || '',
    job_id: prev.job_id || '',
    source: prev.source || 'manual',
    notes: String(data.get('notes') || '').trim(),
    features,
  };
  if (Number.isFinite(prev.virtual_yield_pct)) {
    plan.virtual_yield_pct = prev.virtual_yield_pct;
  }
  return plan;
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
  if(!['tool-form','input-form','diff-form','upload-form','owned-file-form','firmware-form','job-upload-form','autonomy-form','tool-library-form','setup-sheet-form','mdi-form','vacuum-policy-form','watchdog-policy-form','media-policy-form','probe-cal-form','fai-run-form','vision-capture-form'].includes(form.id)) return;
  event.preventDefault(); const data=new FormData(form);
  if(form.id==='tool-form') runAction(async()=>{const q={expected_tool:Number(data.get('tool')),tolerance_mm:Number(data.get('tolerance'))};if(data.get('tlo')!=='')q.expected_tlo_mm=Number(data.get('tlo'));if(data.get('probe'))q.probe_type=data.get('probe');state.toolCheck=await api(q.probe_type?'/probes/check':'/tools/check','POST',q);state.tools=state.toolCheck.inspection;});
  if(form.id==='input-form') runAction(async()=>{const name=data.get('input');if(state.input?.state==='sampling' && !await confirmAction('Replace the current check?','The existing check will be left incomplete. You will start the new check from its first physical state.'))return;state.input=await api('/input-checks','POST',{input:name});});
  if(form.id==='diff-form') runAction(async()=>{state.diff=await api(`/configuration/diff?before=${encodeURIComponent(data.get('before'))}&after=${encodeURIComponent(data.get('after'))}`);});
  if(form.id==='upload-form') {const file=$('#upload-file').files[0];runAction(async()=>{if(!file||file.size>33554432)throw new Error('Choose a file no larger than 32 MiB.');state.upload=await api(`/files?name=${encodeURIComponent(file.name)}`,'POST',await file.arrayBuffer(),true);state.files=await api('/files');});}
  if(form.id==='job-upload-form')runAction(async()=>{
    const file=state.jobFile;
    if(!file||file.size>33554432)throw new Error('Choose a G-code file up to 32 MiB.');
    const name=file.name.replace(/[^a-zA-Z0-9_.-]/g,'_').slice(-62).replace(/^[^a-zA-Z0-9]/,'p');
    const created=await api('/jobs?name='+encodeURIComponent(name),'POST',await file.arrayBuffer(),true);
    state.jobFile=null;
    state.selectedJobId=created?.job_id || '';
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
    if(allowSpindle && !await confirmAction('Run MDI command with spindle?',`Send "${command}" to the controller? Spindle commands are permitted for this line.`))return;
    const record=await api('/machining/mdi','POST',{command,allow_spindle:allowSpindle,confirmed:true});
    state.mdiResult={...record,command};
    state.status=await api('/status');
    await readMachine();
  });
  if(form.id==='vacuum-policy-form') runAction(async()=>{
    const payload={
      auto_ext:data.get('auto_ext')==='on',
      cooldown_seconds:Number(data.get('cooldown_seconds')),
      pause_during_tool_change:data.get('pause_during_tool_change')==='on',
      power_percent:Number(data.get('power_percent')),
    };
    await api('/vacuum/policy','PUT',payload);
    await readVacuumAndTelemetry(false, true);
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
    if(!await ensureProbeToolReady('run calibration')) return;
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
    state.probeCalibration=await api('/metrology/probe-calibration/run','POST',{spec,confirmed:true});
    notify('3D probe calibration saved.');
  });
  if(form.id==='fai-run-form') runAction(async()=>{
    const plan = buildFaiPlanPayloadFromForm(data);
    const saved = await api('/metrology/fai/plans','POST',plan);
    state.faiPlanDraft = null;
    await readMetrology();
    notify(`Saved inspection plan "${saved.name}".`);
  });
  if(form.id==='media-policy-form') runAction(async()=>{
    const cur=state.mediaPolicy?.policy || {};
    const next={
      enabled: data.get('enabled')==='on',
      record_video: cur.record_video !== false,
      record_audio: cur.record_audio !== false,
      spindle_active_only: data.get('spindle_active_only')==='on',
      split_by_operation: data.get('split_by_operation')==='on',
      video_fps: Number(data.get('video_fps')||12),
      max_storage_mb: Number(data.get('max_storage_mb')||10240),
    };
    const saved=await api('/telemetry/media-policy','PUT',next);
    state.mediaPolicy={...(state.mediaPolicy||{}), policy: saved};
    notify('Job debug bundle media recording settings saved.');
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
      state.visionError=sentenceCase(e.message||'Failed to capture visual checkpoint.');
    }
  });
});
document.addEventListener('click',event=>{
  if(event.target?.id && chatterMonitor.handleClick(event.target)) return;
  const b=event.target.closest('[data-action]');if(!b)return;
  const action=b.dataset.action;
  if(action==='halt-machining'){
    state.confirmingCutter = false;
    state.confirmingCutterAt = 0;
    api('/control/halt','POST').then(async()=>{
      state.status=await api('/status');
      if(state.page==='pendant'||state.page==='run'){
        await readMachine(true).catch(()=>{});
      }
      render();
    }).catch(showError);
    return;
  }
  if(action==='select-machine-tool'||action==='load-tool-direct'){
    const suggested=b.dataset.toolNumber != null ? Number(b.dataset.toolNumber) : NaN;
    populateMachineToolSelect(Number.isInteger(suggested) ? suggested : null);
    refreshMachineToolDialog();
    toolDialog.showModal();
    return;
  }
  if(action==='open-approval-drawer'){openApprovalDrawer();return;}
  if(action==='open-agent-activity'){openAgentActivityDrawer();return;}
  if(action==='toggle-camera-pip'){cameraPiP.toggle();return;}
  if(action==='cycle-camera-pip-size'){cameraPiP.cycleSize();return;}
  if(action==='close-camera-pip'){cameraPiP.setOpen(false);return;}
  if(action==='toggle-agent-follow'){
    if (!state.followAgent) {
      state.followAgent = true;
      state.followPaused = false;
      saveStoredFollowPref(true);
      updateFollowButton();
      notify('Follow enabled: tabs will track physical agent actions.', 4000);
    } else if (state.followPaused) {
      state.followPaused = false;
      updateFollowButton();
      notify('Resumed following physical agent actions.');
    } else {
      state.followAgent = false;
      state.followPaused = false;
      saveStoredFollowPref(false);
      updateFollowButton();
      notify('Follow mode turned off.');
    }
    return;
  }
  if(action==='jump-agent-route'){
    const route = b.dataset.route || '';
    if (agentActivityDrawer?.open) {
      agentActivityJumping = true;
      agentActivityDrawer.close();
    }
    if (route && location.hash !== route) {
      state.followNavigating = true;
      location.hash = route;
    }
    return;
  }
  if(action==='set-subtab'){
    yieldFollowOnManualNav();
    const group=b.dataset.group, tab=b.dataset.tab;
    if(group && tab) {
      state.subtabs[group]=tab;
      state.routeParams={wcs:'',simtab:'',job:''};
      clearMessages();
      const defaults = { setup: 'vise', prepare: 'sim', inspect: 'sheets', tools: 'crib', system: 'profile' };
      const nextHash = defaults[group] === tab ? `#${group}` : `#${group}?tab=${encodeURIComponent(tab)}`;
      if (location.hash !== nextHash) {
        history.replaceState(null, '', nextHash);
      }
      render();
      window.scrollTo(0, 0);
      if (group === 'inspect' && tab === 'metrology' && !state.busy) {
        readMetrology().then(() => {
          if (state.page === 'inspect' && state.subtabs.inspect === 'metrology' && !state.faiPlanDraft) render();
        }).catch(() => {});
      } else if (group === 'inspect' && tab === 'sheets' && !state.busy) {
        Promise.all([readSetupSheets(), readMetrology()]).then(() => {
          if (state.page === 'inspect' && state.subtabs.inspect === 'sheets' && !state.setupSheetDraft) render();
        }).catch(() => {});
      }
    }
    return;
  }
  if(action==='set-tool-filter'){
    state.toolFilter=b.dataset.filter||'all';
    const tlForm=$('#tool-library-form');
    if(tlForm && state.toolDraft) state.toolDraft=syncToolDraftFromForm(tlForm,state.toolDraft);
    const tableBox=$('#tl-table-container');
    if(tableBox){
      tableBox.innerHTML=toolLibraryTableMarkup(state,{fmt,date});
      document.querySelectorAll('.tl-filter-pills button[data-filter]').forEach(btn=>{
        const active=btn.dataset.filter===state.toolFilter;
        btn.className=active?'tl-filter-active':'secondary';
        btn.setAttribute('aria-pressed',active?'true':'false');
      });
    }else{
      render();
    }
    return;
  }
  if(action==='set-replay-audio-filter'){
    const nextFilter = b.dataset.filter === 'spindle' ? 'spindle' : 'raw';
    if (nextFilter === state.replayAudioFilter) return;
    state.replayAudioFilter = nextFilter;
    document.querySelectorAll('.flight-audio-toggle button[data-filter]').forEach(btn => {
      const active = btn.dataset.filter === nextFilter;
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-pressed', active ? 'true' : 'false');
    });
    const player = $('#flight-media-player');
    const rawSrc = player?.dataset?.rawSrc || '';
    if (player && rawSrc) {
      if (nextFilter === 'spindle') {
        const spindleUrl = rawSrc + (rawSrc.includes('?') ? '&' : '?') + 'filter=spindle';
        player.dataset.authSrc = spindleUrl;
        hydrateAuthMediaPlayers();
      } else {
        state.replayAudioNoiseReductionDB = null;
        updateReplayNoiseReductionBadge(false);
        if (authRequired) {
          player.dataset.authSrc = rawSrc;
          hydrateAuthMediaPlayers();
        } else {
          delete player.dataset.authSrc;
          applyMediaSourcePreservingPlayback(player, rawSrc);
        }
      }
    } else {
      if (nextFilter === 'raw') state.replayAudioNoiseReductionDB = null;
      updateReplayNoiseReductionBadge(false);
    }
    return;
  }
  if(action==='download-debug-bundle'||action==='download-flight-mp4'||action==='download-flight-wav'){
    const jobId=b.dataset.jobId || state.selectedRecording?.job_id;
    if(!jobId || b.disabled) return;
    const origText=b.textContent;
    b.disabled=true;
    b.textContent='Downloading…';
    (async()=>{
      try{
        if(action==='download-debug-bundle'){
          const res=await fetch(`/telemetry/recordings/${encodeURIComponent(jobId)}/bundle.zip`,{headers:headers(),credentials:'omit',redirect:'error'});
          if(!res.ok){
            const text=await res.text();
            let data=null; try{data=JSON.parse(text);}catch{}
            throw new Error(data?.error||text.trim()||`Bundle download failed (${res.status})`);
          }
          const blob=await res.blob();
          const url=URL.createObjectURL(blob), a=document.createElement('a');
          a.href=url; a.download=`cncdeck-debug-${jobId}.zip`; a.click();
          setTimeout(()=>URL.revokeObjectURL(url),2000);
          notify(`Downloaded debug bundle for ${state.selectedRecording?.job_name || jobId}.`);
        }else{
          const isVideo=action==='download-flight-mp4';
          const isFilteredWav=!isVideo && state.replayAudioFilter==='spindle';
          const segIdx=Number(b.dataset.segIndex);
          const params=new URLSearchParams();
          if(Number.isInteger(segIdx) && segIdx>=0) params.set('seg', String(segIdx));
          if(isFilteredWav) params.set('filter', 'spindle');
          const query=params.toString() ? `?${params.toString()}` : '';
          const endpoint=isVideo?'video':'audio';
          const res=await fetch(`/telemetry/recordings/${encodeURIComponent(jobId)}/${endpoint}${query}`,{headers:headers(),credentials:'omit',redirect:'error'});
          if(!res.ok){
            const text=await res.text();
            let data=null; try{data=JSON.parse(text);}catch{}
            throw new Error(data?.error||text.trim()||`${isVideo ? 'MP4' : 'WAV'} download failed (${res.status})`);
          }
          const blob=await res.blob();
          const url=URL.createObjectURL(blob), a=document.createElement('a');
          const seg=Number.isInteger(segIdx) && segIdx>=0 ? (state.selectedRecording?.media?.segments||[]).find(s=>s.index===segIdx) : null;
          const segFile=isVideo?seg?.video_file:seg?.audio_file;
          let baseName=segFile ? segFile.split('/').at(-1) : `cncdeck-${isVideo ? 'video' : (isFilteredWav ? 'filtered' : 'audio')}-${jobId}.${isVideo ? 'mp4' : 'wav'}`;
          if(isFilteredWav && segFile) baseName=baseName.replace(/\.wav$/i, '') + '-filtered.wav';
          a.href=url; a.download=baseName; a.click();
          setTimeout(()=>URL.revokeObjectURL(url),2000);
          notify(`Downloaded ${baseName}.`);
        }
      }catch(e){
        showError(e);
      }finally{
        if(b.isConnected){b.disabled=false;b.textContent=origText;}
      }
    })();
    return;
  }

  if(action==='export-profile') {saveFile('cncdeck-profile.json',state.profile);return;}
  if(action==='export-program') {saveFile('cncdeck-inspection.json',state.program);return;}
  if(action==='simulate-program') {
    const raw = $('#program-text')?.value ?? state.programText ?? '';
    state.programText = raw;
    state.pendingSimProgram = raw.trim() ? raw : null;
    state.routeParams = { wcs: '', simtab: '', job: '' };
    state.subtabs.prepare = 'sim';
    location.hash = '#prepare?tab=sim';
    render();
    return;
  }
  if(action==='show-config') {state.selectedConfig=state.configurations.find(c=>c.id===b.dataset.id);render();return;}
  if(action==='copy-text') {copyText(b.dataset.copyValue||'');return;}
  if(action==='close-flight-recording') {state.selectedRecording=null;state.postRunReport=null;state.selectedMediaSeg=0;state.pendingMediaSeek=null;state.replayAudioFilter='raw';state.replayAudioNoiseReductionDB=null;state.activeTimelapseFile='';revokeAuthMediaURLs();render();return;}
  if(action==='dismiss-cutter-error') {
    state.dismissedCutterErrorAt = b.dataset.updatedAt || state.machining?.cutter?.updated_at || String(Date.now());
    render();
    return;
  }
  if(action==='preview-flight-timelapse') {
    const file = b.dataset.file || '';
    if (!file) return;
    state.activeTimelapseFile = state.activeTimelapseFile === file ? '' : file;
    state.pendingMediaSeek = null;
    render();
    return;
  }
  if(action==='download-flight-timelapse') {
    const jobId = b.dataset.jobId || state.selectedRecording?.job_id;
    const file = b.dataset.file || '';
    if (!jobId || !file || b.disabled) return;
    const origText = b.textContent;
    b.disabled = true;
    b.textContent = 'Downloading…';
    (async () => {
      try {
        const res = await fetch(`/flights/${encodeURIComponent(jobId)}/media/timelapse/${encodeURIComponent(file)}`, { headers: headers(), credentials: 'omit', redirect: 'error' });
        if (!res.ok) {
          const text = await res.text();
          let data = null; try { data = JSON.parse(text); } catch {}
          throw new Error(data?.error || text.trim() || `Timelapse download failed (${res.status})`);
        }
        const blob = await res.blob();
        const url = URL.createObjectURL(blob), a = document.createElement('a');
        a.href = url; a.download = file; a.click();
        setTimeout(() => URL.revokeObjectURL(url), 2000);
        notify(`Downloaded ${file}.`);
      } catch (e) {
        showError(e);
      } finally {
        if (b.isConnected) { b.disabled = false; b.textContent = origText; }
      }
    })();
    return;
  }
  if(action==='generate-flight-timelapse') {
    const jobId = b.dataset.jobId || state.selectedRecording?.job_id;
    if (!jobId || state.generatingTimelapseJobId) return;
    const modeSelect = $('#flight-timelapse-mode');
    const mode = (modeSelect?.value || state.timelapseMode || 'stepdowns') === 'passes' ? 'passes' : 'stepdowns';
    state.timelapseMode = mode;
    state.generatingTimelapseJobId = jobId;
    clearMessages();
    render();
    (async () => {
      try {
        const tl = await api(`/flights/${encodeURIComponent(jobId)}/timelapse`, 'POST', { mode });
        const tlPrefix = `/flights/${encodeURIComponent(jobId)}/media/timelapse/`;
        for (const [k, entry] of [...authMediaURLs.entries()]) {
          if (k.startsWith(tlPrefix)) {
            const u = typeof entry === 'string' ? entry : entry?.url;
            if (u) URL.revokeObjectURL(u);
            authMediaURLs.delete(k);
          }
        }
        state.timelapseVersion = (state.timelapseVersion || 0) + 1;
        const refreshed = await api(`/telemetry/recordings/${encodeURIComponent(jobId)}`).catch(() => null);
        if (refreshed && state.selectedRecording?.job_id === jobId) {
          state.selectedRecording = refreshed;
        }
        if (refreshed && Array.isArray(state.recordings)) {
          state.recordings = state.recordings.map(r => r.job_id === jobId ? { ...r, media: refreshed.media } : r);
        }
        notify(`Generated ${tl?.name || (mode === 'passes' ? 'passes timelapse' : 'stepdowns timelapse')}${tl?.frame_count ? ` (${tl.frame_count} frames)` : ''}.`);
      } catch (e) {
        showError(e);
      } finally {
        state.generatingTimelapseJobId = '';
        if (state.page === 'run' && !state.busy && !editingFormInsideContent()) render();
      }
    })();
    return;
  }
  if(action==='export-fai-csv'||action==='export-fai-md') {
    const rep=(state.faiReports||[]).find(r=>r.id===b.dataset.reportId);
    if(!rep) return;
    const rows=rep.features||rep.results||[];
    if(action==='export-fai-csv') {
      const lines=['feature,kind,nominal_mm,measured_mm,deviation_mm,tol_minus_mm,tol_plus_mm,passed,suggested_radial_comp_mm'];
      for(const r of rows) {
        lines.push([JSON.stringify(r.name||r.id||''),r.kind||'',r.nominal_mm??'',r.measured_mm??'',r.deviation_mm??'',r.tolerance_minus_mm??'',r.tolerance_plus_mm??'',r.pass?'PASS':'FAIL',r.suggested_radial_comp_mm??''].join(','));
      }
      saveFile(`fai-${(rep.part_number||rep.id||'report').replace(/[^a-zA-Z0-9_-]/g,'_')}.csv`, lines.join('\n')+'\n', 'text/csv');
    } else {
      const total=(rep.pass_count??0)+(rep.fail_count??0) || rows.length;
      const md=[
        `# First-Article Inspection: ${rep.name||'FAI Report'}`,
        `- Part: ${rep.part_number||'—'}`,
        `- Result: ${rep.passed?'PASS':'FAIL'} (${rep.pass_count??0}/${total})`,
        `- Measured: ${date(rep.completed_at||rep.created_at)}`,
        '',
        '| Feature | Nominal (mm) | Measured (mm) | Deviation (mm) | Status | Radial Comp (mm) |',
        '| :--- | ---: | ---: | ---: | :---: | ---: |',
        ...rows.map(r=>`| ${r.name||r.id||''} | ${fmt(r.nominal_mm,3)} | ${fmt(r.measured_mm,3)} | ${fmt(r.deviation_mm,4)} | ${r.pass?'PASS':'FAIL'} | ${r.suggested_radial_comp_mm!=null?fmt(r.suggested_radial_comp_mm,4):'—'} |`),
      ].join('\n')+'\n';
      saveFile(`fai-${(rep.part_number||rep.id||'report').replace(/[^a-zA-Z0-9_-]/g,'_')}.md`, md, 'text/markdown');
    }
    return;
  }
  if(action==='new-fai-plan') {
    const draft = blankFaiPlanFromContext(state.setupSheets);
    state.faiPlanDraft = draft;
    state.faiFeaturesDraft = JSON.stringify(draft.features, null, 2);
    render();
    $('#fai-name')?.focus();
    return;
  }
  if(action==='edit-fai-plan') {
    const existing = (state.faiPlans || []).find(p => p.id === b.dataset.planId);
    if (!existing) return;
    state.faiPlanDraft = structuredClone(existing);
    state.faiFeaturesDraft = JSON.stringify(existing.features || [], null, 2);
    render();
    $('#fai-name')?.focus();
    return;
  }
  if(action==='cancel-fai-plan') {
    state.faiPlanDraft = null;
    render();
    return;
  }
  if(action==='delete-fai-plan') {
    const pid = b.dataset.planId;
    if (!pid) return;
    const target = (state.faiPlans || []).find(p => p.id === pid);
    runAction(async () => {
      if (!await confirmAction('Delete inspection plan?', `Remove staged inspection plan "${target?.name || pid}"? Saved FAI reports are kept.`)) return;
      await api(`/metrology/fai/plans/${encodeURIComponent(pid)}`, 'DELETE');
      if (state.faiPlanDraft?.id === pid) state.faiPlanDraft = null;
      await readMetrology();
      notify('Deleted staged inspection plan.');
    });
    return;
  }
  if(action==='run-saved-fai-plan') {
    const pid = b.dataset.planId;
    if (!pid) return;
    runAction(async () => {
      if (!await ensureProbeToolReady('run FAI inspection')) return;
      state.faiRunningPlanId = pid;
      render();
      try {
        const rep = await api(`/metrology/fai/plans/${encodeURIComponent(pid)}/run`, 'POST', { confirmed: true });
        await readMetrology();
        notify(faiRunSummaryNotice(rep));
      } finally {
        state.faiRunningPlanId = '';
      }
    });
    return;
  }
  if(action==='save-and-run-fai-plan') {
    const form = $('#fai-run-form');
    if (!form) return;
    const data = new FormData(form);
    runAction(async () => {
      const plan = buildFaiPlanPayloadFromForm(data);
      if (!await ensureProbeToolReady('run FAI inspection')) return;
      const saved = await api('/metrology/fai/plans', 'POST', plan);
      state.faiPlanDraft = null;
      state.faiRunningPlanId = saved.id;
      await readMetrology();
      render();
      try {
        const rep = await api(`/metrology/fai/plans/${encodeURIComponent(saved.id)}/run`, 'POST', { confirmed: true });
        await readMetrology();
        notify(faiRunSummaryNotice(rep));
      } finally {
        state.faiRunningPlanId = '';
      }
    });
    return;
  }
  if(action==='fai-add-feature') {
    syncFaiDraftHeaderFields();
    let list; try { list = JSON.parse(state.faiFeaturesDraft || '[]'); } catch { list = []; }
    if (!Array.isArray(list)) list = [];
    const defaultWcs = list[list.length - 1]?.probe_spec?.wcs || 'G54';
    const usedIds = new Set(list.map(f => String(f?.id || '')));
    let nextIdx = list.length + 1;
    while (usedIds.has(`feat-${nextIdx}`)) nextIdx++;
    list.push(blankFaiFeature(nextIdx, defaultWcs));
    state.faiFeaturesDraft = JSON.stringify(list, null, 2);
    render();
    return;
  }
  if(action==='fai-remove-feature') {
    syncFaiDraftHeaderFields();
    let list; try { list = JSON.parse(state.faiFeaturesDraft || '[]'); } catch { list = []; }
    const idx = Number(b.dataset.index);
    if (Array.isArray(list) && list.length > 1 && idx >= 0 && idx < list.length) {
      list.splice(idx, 1);
      state.faiFeaturesDraft = JSON.stringify(list, null, 2);
      render();
    }
    return;
  }
  if(action==='refresh-camera') {refreshCameraSnapshot();return;}
  if(action==='open-restart-job') {openRestartModal(b.dataset.id||'');return;}
  if(action==='open-restart-program') {openRestartModal('');return;}
  if(action==='toggle-probe-cal') {
    state.probeCalOpen=!state.probeCalOpen;
    render();
    return;
  }
  if(action==='close-probe-cal') {
    state.probeCalOpen=false;
    render();
    return;
  }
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
  if(action==='new-setup-sheet') {state.setupSheetDraft=blankSetupSheet(state.workspaceSetup?.stock?.size);render();return;}
  if(action==='edit-setup-sheet') {
    const found=(state.setupSheets||[]).find(s=>s.id===b.dataset.id);
    if(found){state.setupSheetDraft=structuredClone(found);render();}
    return;
  }
  if(action==='cancel-setup-sheet') {state.setupSheetDraft=null;render();return;}
  if(action==='add-sheet-op') {
    const form=$('#setup-sheet-form');
    const draft=form?collectSetupSheetDraft(form,state.setupSheetDraft):(state.setupSheetDraft||blankSetupSheet(state.workspaceSetup?.stock?.size));
    draft.operations.push(blankOperation(draft.operations.length+1,state.workspaceSetup?.stock?.size));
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
    if(action==='open-job-in-prepare'){
      const url=b.dataset.id ? `/jobs/${encodeURIComponent(b.dataset.id)}/program` : `/files/content?path=${encodeURIComponent(b.dataset.path)}`;
      const res=await fetch(url,{headers:headers(),credentials:'omit',redirect:'error',signal:AbortSignal.timeout(120000)});
      if(!res.ok){const error=await res.json().catch(()=>({}));throw new Error(error.error||`Failed to load program (${res.status})`);}
      const gcode=await res.text();
      state.programText=gcode;
      state.programName=b.dataset.name||b.dataset.path?.split('/').pop()||'program.nc';
      state.program=null;
      state.pendingSimProgram=gcode;
      state.subtabs.prepare='sim';
      location.hash='#prepare?tab=sim';
      return;
    }
    if(action==='download-file'){
      if(b.dataset.id){
        const res=await fetch(`/jobs/${encodeURIComponent(b.dataset.id)}/program`,{headers:headers(),credentials:'omit',redirect:'error',signal:AbortSignal.timeout(120000)});
        if(!res.ok){const error=await res.json().catch(()=>({}));throw new Error(error.error||`Download failed (${res.status})`);}
        saveFile(b.dataset.name||'program.nc',await res.blob(),'application/octet-stream');
      }else{
        await downloadFile(b.dataset.path,b.dataset.name);
      }
    }
    if(action==='delete-file' && await confirmAction('Delete the uploaded file?',b.dataset.path)) {await api(`/files?path=${encodeURIComponent(b.dataset.path)}`,'DELETE');state.upload=null;state.files=await api('/files');notify('Owned file deleted.');}
    if(action==='delete-job'){
      const id=b.dataset.id, name=b.dataset.name||'this program';
      if(await confirmAction(`Delete ${name} from mill?`,'Removes the program record and deletes its uploaded file from the mill SD card.')){
        await api(`/jobs/${encodeURIComponent(id)}`,'DELETE');
        if(state.selectedJobId===id) state.selectedJobId='';
        await readJobs();
        notify(`Deleted ${name} from mill.`);
      }
    }
    if(action==='review-job')await openJobReview(b.dataset.id);
    if(action==='pause-job'||action==='resume-job'||action==='cancel-job'){
      const command=action.split('-')[0];
      if(command==='pause'||await confirmAction(command==='resume'?'Resume job?':'Cancel job?',command==='resume'?'Check that the path is clear and the lid is closed.':'The firmware will abort the program.')){
        const lbl = command==='pause' ? 'Pausing…' : command==='resume' ? 'Resuming…' : 'Canceling…';
        await withPendingAction(action, b.dataset.id, lbl, async()=>{
          await api(`/jobs/${b.dataset.id}/${command}`,'POST');
          await readJobs();
        });
      }
    }
    if(action==='finish-cutter'){
      if(state.confirmingCutter) return;
      state.confirmingCutter = true;
      state.confirmingCutterAt = Date.now();
      render();
      try {
        await api('/machining/cutter/continue','POST',{confirmed:true});
        const [st] = await Promise.all([api('/status').catch(()=>null), readJobs().catch(()=>{}), readMachine().catch(()=>{})]);
        if(st){state.status=st;state.offline=false;}
        syncConfirmingCutterState();
      } catch (err) {
        state.confirmingCutter = false;
        state.confirmingCutterAt = 0;
        throw err;
      }
    }
    if(action==='calibrate-machine-tool'){
      const tool=state.status?.report?.tool?.[0];
      const title=isProbeTool(tool)?`Calibrate ${toolName(tool, state.toolLibrary)}?`:`Measure TLO for ${toolName(tool, state.toolLibrary)}?`;
      if(await confirmAction(title,'Check that the path to the tool setter is clear.')){
        await withPendingAction('calibrate-machine-tool', tool, 'Measuring TLO…', async()=>{
          await api('/machining/tools/calibrate','POST',{tool,confirmed:true});
          await Promise.all([readJobs().catch(()=>{}), readMachine().catch(()=>{})]);
        });
      }
    }
    if(action.startsWith('manual-')){
      const command=action.slice(7);
      const q={confirmed:true};
      if(command==='clear-alarm' && !await confirmAction('Clear alarm?','Check the cause of the alarm and release the E-Stop.'))return;
      if(command==='jog'){
        q.axis=b.dataset.jogAxis;
        q.distance_mm=state.jogStep*Number(b.dataset.direction);
      }
      if(command==='ext')q.enabled=b.dataset.enabled==='true';
      const pendingLabel = command==='home' ? 'Homing…' : command==='clear-alarm' ? 'Clearing alarm…' : '';
      const execManual = async () => {
        state.manual=await api('/machining/manual/'+command,'POST',q);
        if (command==='clear-alarm') state.postAlarmNeedsHome=true;
        if (command==='home') state.postAlarmNeedsHome=false;
        if (manualDone(state.manual)) {
          const done=state.manual;
          state.manual=null;
          if (done.state!=='completed') showError(new Error(done.error||done.state));
          state.status=await api('/status');
          if (command==='clear-alarm'||command==='home') {
            await readMachine(true).catch(()=>{});
            if (state.readiness?.homed===true || state.status?.report?.homed===true) state.postAlarmNeedsHome=false;
          }
        } else {
          trackManualCompletion(state.manual, command);
        }
      };
      if (pendingLabel) {
        await withPendingAction(action, '', pendingLabel, execManual);
      } else {
        await execManual();
      }
    }
    if(action==='download-firmware') {state.artifact=await api('/firmware/downloads','POST',{source:state.source,version:state.firmware.latest.version});}
    if(action==='approve-proposal'||action==='reject-proposal'){
      const id=b.dataset.id, noteSel=`[data-approval-note="${CSS.escape(id)}"]`;
      const noteInput=b.closest('.approval-card')?.querySelector(noteSel) || document.querySelector(noteSel);
      const note=noteInput?.value?.trim()||'';
      const verb=action==='approve-proposal'?'approve':'reject';
      const lbl=verb==='approve'?'Approving…':'Rejecting…';
      setApprovalDrawerError('');
      let drawerErr = false;
      try {
        await withPendingAction(action, id, lbl, () =>
          api(`/approvals/${encodeURIComponent(id)}/${verb}`,'POST',{decided_by:'operator',note}));
        notify(verb==='approve'?'Proposal approved and dispatched.':'Proposal rejected.');
      } catch(e) {
        if (approvalDrawer.open) {
          drawerErr = true;
          setApprovalDrawerError(e?.message || String(e));
        } else {
          throw e;
        }
      } finally {
        await Promise.all([
          readAgentPage().catch(()=>{}),
          readMachine().catch(()=>{}),
          readJobs().catch(()=>{}),
        ]);
        if (approvalDrawer.open) {
          renderApprovalDrawer();
          const pendingCount = (state.approvals || []).filter(p => p.state === 'pending').length;
          if (!drawerErr && pendingCount === 0) approvalDrawer.close();
        }
      }
    }
    if(action==='refresh-approvals') { setApprovalDrawerError(''); await readAgentPage(); if(approvalDrawer.open) renderApprovalDrawer(); }
    if(action==='delete-tool-def'){
      const num=Number(b.dataset.toolNumber);
      if(await confirmAction(`Delete T${num}?`,'Remove this cutter definition from the CNCdeck tool library?')){
        await api(`/tool-library/${encodeURIComponent(num)}`,'DELETE');
        if(state.toolDraft?.number===num) state.toolDraft=null;
        await readToolLibrary();
        notify(`Deleted T${num} from tool library.`);
      }
    }
    if(action==='preview-import-tool-library'||action==='import-tool-library'){
      const isDryRun = action==='preview-import-tool-library';
      const file=$('#tl-import-file')?.files?.[0] || state.toolImportFile;
      if(!file) throw new Error('Choose a .json, .camtools, .tools, or .csv file first.');
      state.toolImportFile = file;
      const mode=$('#tl-import-mode')?.value||'merge';
      const numbering=$('#tl-import-numbering')?.value||'preserve';
      const autoAssign=$('#tl-import-auto-assign')?.checked ?? true;
      state.toolImportAutoAssign=autoAssign;
      if(!isDryRun && mode==='replace' && !await confirmAction('Replace all cutters?','Existing cutters T1–T99 will be replaced by the imported file. Built-in probes T0 and T999990 are kept.')) return;
      const params=new URLSearchParams({
        filename:file.name||'tools',
        mode,
        numbering,
        auto_assign_numbers:autoAssign?'true':'false',
        dry_run:isDryRun?'true':'false',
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
      state.toolImportOpen=true;
      if(isDryRun){
        state.toolImportPreview=data;
        state.toolImportResult=null;
        notify(`Dry run parsed ${Number(data?.imported||0)} tool(s). Review below before confirming.`);
      } else {
        state.toolImportPreview=null;
        state.toolImportFile=null;
        state.toolImportResult=data;
        await readToolLibrary();
        const imported=Number(data?.imported||0), created=Number(data?.created||0), updated=Number(data?.updated||0), skipped=Number(data?.skipped||0);
        const parts=[`${created} created`,`${updated} updated`];
        if(skipped>0) parts.push(`${skipped} skipped`);
        notify(`Imported ${imported} tool${imported===1?'':'s'} (${parts.join(', ')}).`);
      }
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
    if(action==='toggle-vacuum-ext'){
      const enabled=b.dataset.enabled==='true';
      await withPendingAction('toggle-vacuum-ext', '', 'Switching EXT vacuum…', async()=>{
        state.vacuum=await api('/vacuum/ext','POST',{enabled});
        state.status=await api('/status');
      });
      notify(`EXT vacuum turned ${enabled?'on':'off'}.`);
    }
    if(action==='push-op-stock'){
      const sx=Number(b.dataset.stockX), sy=Number(b.dataset.stockY), sz=Number(b.dataset.stockZ);
      if(!(sx>0 && sy>0 && sz>0)) throw new Error('Operation stock dimensions must be positive.');
      const ws=await api('/workspace');
      ws.stock.size=[sx,sy,sz];
      if(ws.stock.pose) ws.stock.pose.yaw_degrees=0;
      const checked=await api('/workspace/jaws/preview','POST',{setup:ws});
      const saved=await api('/workspace','PUT',checked?.setup || ws);
      state.workspaceSetup=saved;
      state.subtabs.setup='vise';
      const jawWarn=checked?.jaws?.some(m=>m.mounted&&!m.valid)||checked?.contact?.problems?.length;
      state.pendingNotice=`Updated Setup & stock dimensions to ${sx} × ${sy} × ${sz} mm.${jawWarn?' Review jaw clamping fit in Setup & stock.':''}`;
      location.hash='#setup';
      notify(state.pendingNotice);
    }
    if(action==='inspect-flight-recording'){
      const jobId=b.dataset.jobId;
      if(!jobId) return;
      state.selectedRecording=await api(`/telemetry/recordings/${encodeURIComponent(jobId)}`);
      state.selectedMediaSeg=state.selectedRecording?.media?.segments?.[0]?.index ?? 0;
      state.pendingMediaSeek=null;
      state.replayAudioFilter='raw';
      state.replayAudioNoiseReductionDB=null;
      state.activeTimelapseFile='';
      state.scrollToReplay=true;
      if(state.postRunReport?.job_id!==jobId) state.postRunReport=null;
    }
    if(action==='analyze-flight-recording'){
      const jobId=b.dataset.jobId || state.selectedRecording?.job_id;
      if(!jobId) return;
      const [rep, cals]=await Promise.all([
        api(`/telemetry/recordings/${encodeURIComponent(jobId)}/analysis`),
        api('/calibrations').catch(()=>null),
      ]);
      state.postRunReport=rep;
      if(Array.isArray(cals)) state.savedCalibrationsCount=cals.length;
      notify('Post-run physics analysis updated.');
    }
    if(action==='apply-calibration'||action==='apply-all-calibrations'){
      const rep=state.postRunReport;
      const props=Array.isArray(rep?.proposed_calibrations)?rep.proposed_calibrations:[];
      const targets=action==='apply-all-calibrations'
        ? props
        : [props[Number(b.dataset.proposalIndex)]].filter(Boolean);
      if(!targets.length) throw new Error('No calibration proposal selected.');
      for(const prop of targets){
        if(!prop?.proposed) continue;
        await api('/calibrations','PUT',prop.proposed);
        state.appliedCalibrations[`${rep.job_id}:${prop.tool_signature}`]=true;
      }
      const cals=await api('/calibrations').catch(()=>null);
      if(Array.isArray(cals)) state.savedCalibrationsCount=cals.length;
      notify(targets.length===1
        ? `Saved learned calibration for ${targets[0].tool_signature} (Kc11 ${Number(targets[0].proposed?.kc11_scale||1).toFixed(2)}×).`
        : `Saved ${targets.length} learned cutting calibrations.`);
    }
    if(action==='apply-fai-wear-comp'){
      const selEl=b.dataset.toolSelect ? document.getElementById(b.dataset.toolSelect) : null;
      const toolNum=Number(selEl ? selEl.value : b.dataset.toolNumber);
      const radialComp=Number(b.dataset.radialComp);
      if(!Number.isInteger(toolNum) || toolNum<1 || toolNum>99 || !Number.isFinite(radialComp)) throw new Error('Select a valid cutter T1–T99 to apply radial wear compensation.');
      const def=findLibraryTool(toolNum, state.toolLibrary);
      if(!def) throw new Error(`T${toolNum} is not in the Tool Library.`);
      const nextDia=Number((Number(def.diameter_mm) + radialComp * 2).toFixed(4));
      if(nextDia<=0.05) throw new Error('Resulting effective tool diameter would be invalid.');
      if(!await confirmAction(`Apply radial wear comp to T${toolNum}?`, `Update ${def.name} effective diameter from ${def.diameter_mm.toFixed(4)} mm to ${nextDia.toFixed(4)} mm (radial Δ ${radialComp>=0?'+':''}${radialComp.toFixed(4)} mm)?`)) return;
      await api(`/tool-library/${encodeURIComponent(toolNum)}`,'PUT',{...def, diameter_mm: nextDia});
      await readToolLibrary();
      notify(`Updated T${toolNum} effective diameter to ${nextDia.toFixed(4)} mm.`);
    }
    if(action==='pendant-hold'){
      await withPendingAction('pendant-hold', '', 'Holding…', async()=>{
        await api('/control/hold','POST');
        state.status=await api('/status');
      });
      notify('Feed hold (!) sent.');
    }
    if(action==='calibrate-fingerprint'){
      state.machineFingerprint=await api('/twin/fingerprint/calibrate','POST',{});
      notify('Machine twin fingerprint calibrated from flight recordings.');
    }
    if(action==='sim-set-fault' && state.status?.capability==='simulator'){
      const field=b.dataset.simField;
      const rawVal=b.dataset.simValue;
      const body={};
      if(field==='profile') body.profile=String(rawVal ?? '');
      else if(field==='time_scale') body.time_scale=Number(rawVal);
      else if(field==='cover_open') body.cover_open=rawVal==='true';
      else if(field==='emergency_stop') body.emergency_stop=rawVal==='true';
      else if(field==='tlo_shift_mm') body.tlo_shift_mm=Number(rawVal);
      const res=await api('/simulator/faults','POST',body);
      state.simulatorChaos=(res && typeof res==='object' && 'spindle_true_rpm' in res) ? res : await api('/simulator/state').catch(()=>state.simulatorChaos);
      state.status=await api('/status').catch(()=>state.status);
      notify(`Updated simulator ${field.replaceAll('_',' ')}.`);
    }
    if(action==='sim-inject' && state.status?.capability==='simulator'){
      const kind=b.dataset.kind;
      const body={kind};
      if(b.dataset.durationSec!=null) body.duration_sec=Number(b.dataset.durationSec);
      if(b.dataset.freqHz!=null) body.freq_hz=Number(b.dataset.freqHz);
      if(b.dataset.deltaMm!=null) body.delta_mm=Number(b.dataset.deltaMm);
      const res=await api('/simulator/inject','POST',body);
      state.simulatorChaos=(res && typeof res==='object' && 'spindle_true_rpm' in res) ? res : await api('/simulator/state').catch(()=>state.simulatorChaos);
      state.status=await api('/status').catch(()=>state.status);
      notify(`Injected simulator fault: ${kind.replaceAll('_',' ')}.`);
    }
    if(action==='sim-power-cycle' && state.status?.capability==='simulator'){
      const res=await api('/simulator/power-cycle','POST',{});
      state.simulatorChaos=(res && typeof res==='object' && 'spindle_true_rpm' in res) ? res : await api('/simulator/state').catch(()=>state.simulatorChaos);
      state.status=await api('/status').catch(()=>state.status);
      notify('Power-cycled virtual mill.');
    }
    if(action==='pendant-resume'){
      await withPendingAction('pendant-resume', '', 'Resuming…', async()=>{
        await api('/control/resume','POST');
        state.status=await api('/status');
      });
      notify('Cycle resume (~) sent.');
    }
  });
});
document.addEventListener('toggle',event=>{
  const detail=event.target;
  if(detail.id==='machine-chatter-panel'){
    drafts.set('machine-chatter-panel',detail.open);
    if(detail.open) chatterMonitor.attach();
  }
  if(detail.id==='watchdog-config-details'){
    drafts.set('watchdog-config-details',detail.open);
  }
  if(detail.id==='pendant-mdi-details'){
    drafts.set('pendant-mdi-details',detail.open);
  }
  if(detail.id==='pendant-fine-sliders'){
    drafts.set('pendant-fine-sliders',detail.open);
  }
  if(detail.id==='sim-chaos-details'){
    drafts.set('sim-chaos-details',detail.open);
    if(detail.open && state.status?.capability==='simulator'){
      api('/simulator/state').then(sc=>{
        state.simulatorChaos=sc;
        const host=$('#sim-chaos-telemetry');
        if(host) host.innerHTML=simulatorChaosTelemetryMarkup(sc);
      }).catch(()=>{});
    }
  }
  if(detail.id==='tool-import-panel'){
    state.toolImportOpen=detail.open;
  }
},true);
document.addEventListener('change',event=>{
  const t=event.target;
  if(t.id==='job-queue-select'){
    state.selectedJobId=t.value;
    render();
    return;
  }
  if(t.id==='flight-media-op-select'){
    const idx=Number(t.value);
    if(Number.isInteger(idx) && idx>=0) { state.selectedMediaSeg=idx; state.replayAudioNoiseReductionDB=null; state.pendingMediaSeek=null; state.activeTimelapseFile=''; render(); }
    return;
  }
  if(t.id==='flight-timelapse-mode'){
    state.timelapseMode = t.value === 'passes' ? 'passes' : 'stepdowns';
    return;
  }
  if(t.id==='chatter-flutes') t.dataset.userEdited='1';
  if(chatterMonitor.handleInputOrChange(t,'change')) return;
  if(t.dataset?.faiField){
    syncFaiDraftHeaderFields();
    syncFaiVisualRowToDraft(t);
    if(t.dataset.faiField==='kind') render();
    return;
  }
  if(t.id==='fai-features-json'){
    state.faiFeaturesDraft=t.value;
    return;
  }
  if(t.id==='tl-import-auto-assign'){
    state.toolImportAutoAssign=t.checked;
  }
  if(t.id==='tl-import-file'){
    state.toolImportFile=t.files?.[0] || null;
    state.toolImportPreview=null;
  }
  if(t.id==='tl-import-mode'||t.id==='tl-import-numbering'){
    state.toolImportPreview=null;
  }
  if(t.id==='tl-kind'){
    const det=$('#tl-threadmill-details');
    if(det && ['threadmill','chamfer','vbit','drill'].includes(t.value)) det.open=true;
  }
  if(t.closest?.('#tool-library-form') && state.toolDraft){
    state.toolDraft=syncToolDraftFromForm($('#tool-library-form'),state.toolDraft);
  }
  if(t.closest?.('#fai-run-form')) syncFaiDraftHeaderFields();
  if(t.name==='jog-step'){
    state.jogStep=Number(t.value);
    const readout=$('#pendant-step-readout');
    if(readout)readout.textContent=`${state.jogStep} mm`;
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
  if(t.id==='chatter-flutes') t.dataset.userEdited='1';
  if(chatterMonitor.handleInputOrChange(t,'input')) return;
  if(t.closest?.('#tool-library-form') && state.toolDraft){
    state.toolDraft=syncToolDraftFromForm($('#tool-library-form'),state.toolDraft);
  }
  if(t.closest?.('#fai-run-form')){
    if(t.id==='fai-features-json'){ state.faiFeaturesDraft=t.value; return; }
    if(t.dataset?.faiField){ syncFaiVisualRowToDraft(t); return; }
    syncFaiDraftHeaderFields();
  }
  if(t.id==='tl-search'){
    state.toolSearch=t.value;
    const tableBox=$('#tl-table-container');
    if(tableBox){
      tableBox.innerHTML=toolLibraryTableMarkup(state,{fmt,date});
    }else{
      const pos=t.selectionStart;
      render();
      const inp=$('#tl-search');
      if(inp){inp.focus();if(pos!=null)inp.setSelectionRange(pos,pos);}
    }
    return;
  }
  if(t.id==='program-text'){state.programText=t.value;state.programName='Pasted program';state.program=null;if($('#program-result'))$('#program-result').innerHTML=programResult(null);}
  if(t.id==='override-feed-slider'){state.overrideSliders.feed=Number(t.value);const el=$('#override-feed-slider-val');if(el)el.textContent=`${t.value}%`;}
  if(t.id==='override-spindle-slider'){state.overrideSliders.spindle=Number(t.value);const el=$('#override-spindle-slider-val');if(el)el.textContent=`${t.value}%`;}
});
function applyHashRoute() {
  const route = resolveRoute(location.hash);
  state.page = route.page;
  state.routeParams = { wcs: route.wcs || '', simtab: route.simtab || '', job: route.job || '' };
  if (route.sub && state.subtabs[route.page] !== undefined) {
    state.subtabs[route.page] = route.sub;
  }
}
document.querySelector('nav a[data-page="setup"]')?.addEventListener('click', () => {
  state.subtabs.setup = 'vise';
  state.routeParams.wcs = '';
  if (state.page === 'setup' && workspaceUI) {
    workspaceUI.setPanel?.('vise');
  }
});
$('#refresh').addEventListener('click',()=>runAction(async()=>{state.status=await api('/status?refresh=true');state.offline=false;state.initialLoadDone=true;if(!state.cameraChecked)ensureCameraStatus(false).catch(()=>{});await loadPage();}));
window.addEventListener('hashchange',()=>{if(state.followNavigating){state.followNavigating=false;}else{yieldFollowOnManualNav();}applyHashRoute();clearMessages();if(state.pendingNotice){notify(state.pendingNotice, 6000);state.pendingNotice='';}render();window.scrollTo(0,0);if(state.authenticated)loadPage();});
$('#login-form').addEventListener('submit',async event=>{event.preventDefault();state.token=$('#token').value;$('#token').value='';clearMessages();try{await connect();}catch(e){showError(e);}});
$('#lock').addEventListener('click',()=>{state.status=null;state.readiness=null;state.tools=null;state.profile=null;showLogin();});

async function connect() {
  state.status=await api('/status');state.authenticated=true;state.offline=false;state.initialLoadDone=true;$('#login').hidden=true;$('#content').hidden=false;$('#lock').hidden=!authRequired;
  await Promise.all([
    readToolLibrary().catch(()=>{}),
    ensureCameraStatus(false).catch(()=>{}),
    api('/jobs').then(j=>{if(Array.isArray(j))state.jobs=j;}).catch(()=>{}),
    readMachine(true).catch(()=>{}),
  ]);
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
          if(e.kind==='status'){
            const r=e.data?.report;
            const prevState=lastMachineState;
            const curState=r?.state || '';
            const key=JSON.stringify([curState,r?.machine_position]);
            if(key!==lastEventStatus){lastEventStatus=key;addEvent(`Machine reports ${curState || 'unknown state'}.`,e.at);}
            if(e.data){
              state.status = state.status ? { ...state.status, ...e.data } : e.data;
              state.offline=false;
              syncConfirmingCutterState();
              if(curState && curState!==prevState){
                lastMachineState=curState;
                updateLive();
                // Immediately refresh setup/tool-change state when the controller enters or exits Tool state
                // (e.g. when an agent triggers POST /machining/cutter externally).
                if((curState==='Tool'||prevState==='Tool') && machiningEnabled()){
                  api('/machining/setup').then(m=>{
                    if(m) state.machining=m;
                    syncConfirmingCutterState();
                    updateGlobalRunBar();
                    if(canRenderLiveStateChange()) render();
                  }).catch(()=>{
                    syncConfirmingCutterState();
                    updateGlobalRunBar();
                    if(canRenderLiveStateChange()) render();
                  });
                } else if(canRenderLiveStateChange()){
                  render();
                }
              }
            }
          }
          else if(['connected','disconnected','job','operation','tool-change','input-check','configuration','file_verified','firmware'].includes(e.kind)){
            addEvent(`${e.kind.replaceAll('-',' ')}${e.data?.state?' · '+e.data.state:''}${e.data?.error?' · '+sentenceCase(e.data.error):''}`,e.at);
            if(e.kind==='tool-change' && machiningEnabled()){
              Promise.all([
                api('/machining/setup').catch(()=>null),
                api('/status').catch(()=>null),
              ]).then(([m, st])=>{
                if(m) state.machining=m;
                if(st){state.status=st;state.offline=false;if(!st.connected)state.readiness=null;}
                syncConfirmingCutterState();
                updateLive();
                if(canRenderLiveStateChange()) render();
              }).catch(()=>{});
            }
            if(e.kind==='connected'||e.kind==='disconnected'){
              if(e.kind==='disconnected') state.readiness=null;
              api('/status').then(st=>{state.status=st;state.offline=false;if(!st?.connected)state.readiness=null;updateLive();if(!state.busy&&['run','pendant','tools','system'].includes(state.page))loadPage();}).catch(()=>{});
            }
            if(e.kind==='job'){
              const prevFilesKey=filesDisplayState();
              const prevActiveIds=new Set((state.jobs||[]).filter(j=>isActiveJobState(j.state)).map(j=>j.id));
              Promise.all([
                api('/jobs').catch(()=>null),
                api('/status').catch(()=>null),
              ]).then(async ([j, st])=>{
                if(st){state.status=st;state.offline=false;}
                if(Array.isArray(j)){
                  state.jobs=j;
                  syncConfirmingCutterState();
                  const finishedIds=[...prevActiveIds].filter(id=>{
                    const cur=j.find(x=>x.id===id);
                    return cur && ['completed','halted','failed','canceled'].includes(cur.state);
                  });
                  updateJobProgress(state.status, state.jobs);
                  updateGlobalRunBar();
                  if(finishedIds.length && ['machining','simulator'].includes(state.status?.capability)){
                    await readVacuumAndTelemetry(true, false).catch(()=>{});
                    // FinishFlightRecording runs in a defer after job state transitions; retry briefly if not persisted yet.
                    scheduleRecordingRefresh(finishedIds);
                  }
                  const changed=prevFilesKey!==filesDisplayState();
                  if(state.page==='run'&&!state.busy&&!editingFormInsideContent()&&(changed||finishedIds.length)) render();
                }
              }).catch(()=>{});
            }
          }
          else if(e.kind==='approval_created'||e.kind==='approval_updated'){
            addEvent(`approval ${e.data?.state||'updated'}${e.data?.title?' · '+e.data.title:''}`,e.at);
            api('/approvals').then(list=>{
              if(!Array.isArray(list))return;
              state.approvals=list;
              updateApprovalBadge(list);
              if(approvalDrawer.open && !isTypingInApprovalDrawer()) renderApprovalDrawer();
              if((state.page==='agent'||state.page==='pendant')&&!state.busy&&!editingFormInsideContent())render();
            }).catch(()=>{});
          }
          else if(e.kind==='autonomy'){
            if(e.data){state.autonomy=e.data;updateAutonomyPill(e.data);}
            addEvent(`autonomy · ${e.data?.level||'updated'}`,e.at);
            if(state.page==='agent'&&!state.busy&&!editingFormInsideContent())render();
          }
          else if(e.kind==='agent_action'){
            if(e.data){
              upsertAgentAction(e.data);
              if(agentActivityDrawer?.open) renderAgentActivityDrawer();
              if(state.page==='agent'&&!state.busy&&!editingFormInsideContent()) render();
              maybeFollowAgentAction(e.data);
            }
          }
          else if(e.kind==='tool_library'){
            addEvent('tool library updated',e.at);
            readToolLibrary().then(()=>{
              updateLive();
              if(state.page==='tools'&&!state.busy&&!state.toolDraft)render();
            }).catch(()=>{});
          }
          else if(e.kind==='setup_sheet'||e.kind==='setup_sheet_deleted'){
            addEvent(e.kind==='setup_sheet_deleted'?'setup sheet deleted':'setup sheet updated',e.at);
            readSetupSheets().then(()=>{
              if(state.page==='inspect'&&!state.busy&&!(state.subtabs.inspect==='sheets'&&state.setupSheetDraft)&&!(state.subtabs.inspect==='metrology'&&state.faiPlanDraft))render();
            }).catch(()=>{});
          }
          else if(e.kind==='fai_plan'||e.kind==='fai_plan_deleted'||e.kind==='fai_report'){
            addEvent(e.kind==='fai_report'?'FAI inspection report recorded':e.kind==='fai_plan_deleted'?'FAI inspection plan deleted':'FAI inspection plan updated',e.at);
            readMetrology().then(()=>{
              if(state.page==='inspect'&&!state.busy&&!(state.subtabs.inspect==='metrology'&&state.faiPlanDraft)&&!(state.subtabs.inspect==='sheets'&&state.setupSheetDraft))render();
            }).catch(()=>{});
          }
        }
      }
    }catch(e){if(signal.aborted)return;}
    await new Promise(resolve=>setTimeout(resolve,2500));
  }
}
function scheduleRecordingRefresh(finishedIds) {
  if (!finishedIds.length || !['machining', 'simulator'].includes(state.status?.capability)) return;
  if (finishedIds.every(id => (state.recordings || []).some(r => r.job_id === id))) return;
  setTimeout(async () => {
    await readVacuumAndTelemetry(true, false).catch(() => {});
    if (state.page === 'run' && !state.busy && !editingFormInsideContent()) render();
  }, 450);
}
function filesDisplayState() {
  const status=state.status;
  // Exclude volatile verify_progress and active-job updated_at ticks so live SD-verification bars update in place without clobbering focus or clicks.
  const stableJobs=(state.jobs||[]).map(j=>j ? {id:j.id,state:j.state,name:j.name,file:j.file,error:j.error,updated_at:isActiveJobState(j.state)?'':j.updated_at,required_tools:j.required_tools} : j);
  const recSummary=(state.recordings||[]).map(r=>`${r.job_id}:${r.sample_count||0}:${Array.isArray(r.alerts)?r.alerts.length:(r.alerts||0)}`);
  return JSON.stringify([stableJobs,recSummary,state.machining,state.confirmingCutter,state.generatingTimelapseJobId,state.timelapseVersion,status?.connected,status?.stale,status?.report?.state,status?.report?.tool,Number(status?.report?.progress?.[3])===1]);
}
function editingFormInsideContent() {
  const active = document.activeElement;
  if (!active || !$('#content')?.contains(active)) return false;
  return ['INPUT', 'TEXTAREA', 'SELECT'].includes(active.tagName);
}
function isTypingInApprovalDrawer() {
  const active = document.activeElement;
  return !!(approvalDrawer?.open && active && approvalDrawer.contains(active) && /^(INPUT|TEXTAREA)$/.test(active.tagName));
}
function pendantDisplayState() {
  const s = state.status;
  return JSON.stringify([
    s?.connected, s?.stale, s?.report?.state, s?.report?.tool?.[0],
    state.readiness?.homed, state.vacuum?.ext_on,
    state.manual?.id, state.manual?.state, state.manual?.requested_action,
    state.approvals.filter(p => p.state === 'pending').map(p => p.id),
    state.machining?.cutter?.state, state.machining?.cutter?.result?.tool, state.confirmingCutter,
    (state.jobs || []).find(j => isActiveJobState(j.state))?.state,
  ]);
}
async function poll() {
  if(state.authenticated)try{
    const oldMachine=machineDisplayState();
    const oldFiles=state.page==='run'?filesDisplayState():null;
    const oldPendant=state.page==='pendant'?pendantDisplayState():null;
    const prevReadinessKey=JSON.stringify([state.status?.connected,state.status?.generation,state.status?.report?.state]);
    const oldLiveKey=JSON.stringify([state.status?.connected,state.status?.stale,state.status?.report?.state,state.status?.report?.tool?.[0],state.machining?.cutter?.state,state.confirmingCutter]);
    state.status=await api('/status');
    if(!state.status?.connected) state.readiness=null;
    syncConfirmingCutterState();
    const nextReadinessKey=JSON.stringify([state.status?.connected,state.status?.generation,state.status?.report?.state]);
    const stateOrConnectionChanged=prevReadinessKey!==nextReadinessKey;
    state.offline=false;
    updateLive();
    workspaceUI?.observeStatus?.(state.status);
    if(toolDialog.open)refreshMachineToolDialog();
    const hasExpiredPending = (state.approvals || []).some(p => {
      if (p?.state !== 'pending' || !p.expires_at) return false;
      const ms = Date.parse(p.expires_at);
      return Number.isFinite(ms) && ms <= Date.now();
    });
    if (hasExpiredPending && !state.busy) {
      api('/approvals').then(list => {
        if (!Array.isArray(list)) return;
        const prevPendingIds = (state.approvals || []).filter(p => p.state === 'pending').map(p => p.id).join(',');
        const nextPending = list.filter(p => p.state === 'pending');
        const nextPendingIds = nextPending.map(p => p.id).join(',');
        state.approvals = list;
        updateApprovalBadge(nextPending);
        if (approvalDrawer.open && prevPendingIds !== nextPendingIds && !isTypingInApprovalDrawer()) renderApprovalDrawer();
        if ((state.page === 'agent' || state.page === 'pendant') && prevPendingIds !== nextPendingIds && !state.busy && !editingFormInsideContent()) render();
      }).catch(() => {});
    }
    let manualJustCompleted=false;
    if(state.manual && !state.busy){
      const latest=await api('/operations/'+state.manual.id);
      if(manualDone(latest)){
        state.manual=null;
        manualJustCompleted=true;
        if(latest.state!=='completed')showError(new Error(latest.error||latest.state));
      }
    }
    const refreshReadiness=stateOrConnectionChanged||manualJustCompleted||!state.readiness;
    const cutterActive = state.status?.report?.state === 'Tool' || ['running', 'tool_change_wait'].includes(state.machining?.cutter?.state);
    if(state.page==='run' && !state.busy){
      const oldVac=JSON.stringify([state.vacuum?.ext_on,state.vacuum?.cooldown_active]);
      const prevActiveIds=new Set((state.jobs||[]).filter(j=>isActiveJobState(j.state)).map(j=>j.id));
      await Promise.all([readMachine(refreshReadiness), readJobs()]);
      syncConfirmingCutterState();
      const finishedIds=[...prevActiveIds].filter(id=>{
        const cur=(state.jobs||[]).find(x=>x.id===id);
        return cur && ['completed','halted','failed','canceled'].includes(cur.state);
      });
      if(['machining','simulator'].includes(state.status?.capability)){
        await readVacuumAndTelemetry(finishedIds.length > 0, stateOrConnectionChanged);
        if (finishedIds.length) scheduleRecordingRefresh(finishedIds);
        updateTelemetryCharts(state, time);
      }
      updateJobProgress(state.status, state.jobs);
      updateGlobalRunBar();
      const activeJob = (state.jobs || []).find(j => isActiveJobState(j.state));
      chatterMonitor.maybeAutoStartForJob(activeJob);
      if(state.page==='run'&&!state.busy&&!editingFormInsideContent()&&!isReplayMediaPlaying()&&(oldMachine!==machineDisplayState()||oldFiles!==filesDisplayState()||oldVac!==JSON.stringify([state.vacuum?.ext_on,state.vacuum?.cooldown_active])))render();
    } else if(state.page==='pendant' && !state.busy && !contJogActive){
      const pendantTasks=[readPendant(refreshReadiness)];
      if((state.jobs||[]).some(j=>isActiveJobState(j.state))){
        pendantTasks.push(api('/telemetry?limit=30').then(t=>{state.telemetry=t;}).catch(()=>{}));
      }
      await Promise.all(pendantTasks);
      syncConfirmingCutterState();
      updateJobProgress(state.status, state.jobs);
      updateGlobalRunBar();
      const activeJob = (state.jobs || []).find(j => isActiveJobState(j.state));
      chatterMonitor.maybeAutoStartForJob(activeJob);
      if(state.page==='pendant'&&!state.busy&&!contJogActive&&!editingFormInsideContent()&&oldPendant!==pendantDisplayState())render();
    } else if(!state.busy) {
      const tasks=[];
      if(cutterActive) tasks.push(readMachine(false).catch(()=>{}));
      if(state.page==='system' && state.subtabs.system==='profile' && state.status?.capability==='simulator' && $('#sim-chaos-details')?.open){
        tasks.push(api('/simulator/state').then(sc=>{
          state.simulatorChaos=sc;
          const host=$('#sim-chaos-telemetry');
          if(host) host.innerHTML=simulatorChaosTelemetryMarkup(sc);
        }).catch(()=>{}));
      }
      if((state.jobs||[]).some(j=>isActiveJobState(j.state))) {
        tasks.push(
          api('/jobs').then(j=>{if(Array.isArray(j))state.jobs=j;}).catch(()=>{}),
          api('/telemetry?limit=30').then(t=>{state.telemetry=t;}).catch(()=>{}),
        );
      }
      if(tasks.length) await Promise.all(tasks);
      syncConfirmingCutterState();
      updateJobProgress(state.status, state.jobs);
      updateGlobalRunBar();
      const activeJob = (state.jobs || []).find(j => isActiveJobState(j.state));
      chatterMonitor.maybeAutoStartForJob(activeJob);
      const newLiveKey=JSON.stringify([state.status?.connected,state.status?.stale,state.status?.report?.state,state.status?.report?.tool?.[0],state.machining?.cutter?.state,state.confirmingCutter]);
      const liveReactivePage = state.page==='tools' || (state.page==='inspect' && state.subtabs.inspect==='metrology' && !state.faiPlanDraft);
      if(liveReactivePage && !editingFormInsideContent() && oldLiveKey!==newLiveKey) render();
    }
  }catch(e){state.offline=true;if(state.authenticated)updateLive();}
  setTimeout(poll,2000);
}
window.addEventListener('pagehide',()=>{stopCameraTimer();clearCameraObjectURL();clearCheckpointObjectURLs();revokeAuthMediaURLs();chatterMonitor.stop();gamepadController.stop();eventsAbort?.abort();});
applyHashRoute();render();
try {const config=await api('/ui/config');authRequired=config.authentication_required;if(authRequired)showLogin();else await connect();}catch(e){showError(e);}
poll();
