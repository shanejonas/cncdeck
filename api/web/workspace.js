import {jawReviewContents,liveIndication} from './workspace-indicate.js';
import {sentenceCase} from './machining.js';
import {createScene} from './workspace-scene.js';
import {convertModel} from './workspace-models.js';
import {fixtureControls,holdingControls} from './workspace-fixtures.js';
import {mountCutSimInspector,mountWorkholdingInspector} from './cut-sim.js';
import {mountSetupProbeInspector} from './setup-probe.js';

const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const clone=v=>structuredClone(v);
const number=v=>Number(v).toFixed(2);
const pretty=v=>JSON.stringify(v,(_,x)=>typeof x==='number'?Math.round(x*10000)/10000:x,2);

export async function mountWorkspace(host,api,headers,hooks={}) {
  const [initial,catalog,fixtureCatalog,machine,initialMachSetup]=await Promise.all([
    api('/workspace'),api('/workspace/catalog'),api('/workspace/fixtures'),api('/status'),
    api('/machining/setup').catch(()=>null)
  ]);
  let setup=initial, saved=clone(initial), dirty=false, disposed=false;
  let livePlateTransform=initialMachSetup?.resolved_plate_transform||null;
  let liveWorkOrigin=initialMachSetup?.resolved_work_origin||null;
  let models=[], mounts=[], contact=null;
  let picking=null, alternatives=null, candidateIndex=0, previewCandidate=null;
  let activeVise=setup.vises.find(v=>v.id===setup.stock.holding.vise_id)?.id ?? setup.vises[0]?.id;
  let step='fixed', journey='fixture', planningSize=null;
  const simulationInputs=new Map();
  const openSections=new Map();
  const machining = machine.capability === 'machining';
  const liveSweep = machining || machine.capability === 'fixed-jaw-indication';
  const simulator = machine.capability === 'simulator';
  let aboveInsert=null, positionSeen=null, sweep=null, activeSweep=null, reading=null, inspectedPosition=null, readingProgress=false, releasedForJog=!!machine.released_for_jog, loadingProbeTool=false;
  async function readIndication(){reading = await api('/workspace/jaws/indication/latest?vise_id='+encodeURIComponent(activeVise));}
  async function readJawPosition(){
    aboveInsert=null;positionSeen=null;
    if(releasedForJog || hasChanges())return;
    const query=new URLSearchParams({revision:setup.revision,vise_id:activeVise});
    const position=await api('/workspace/jaws/indication/position?'+query);
    aboveInsert=position.at_overhead;
    positionSeen=position.start_machine_mm;
  }
  let machineStatus=machine;
  const initialVise=setup.vises.find(v=>v.id===activeVise);
  if(liveSweep && initialVise?.jaws?.fixed.mounted) {
    await readIndication();
    const holding=setup.stock.holding;
    if(holding.clamp_state==='operator-reported' || (releasedForJog && stockPlaced()))step='check';
    else if(releasedForJog)step='indicate';
    else if(stockPlaced()) {
      const checked=await api('/workspace/jaws/preview','POST',{setup});
      step=checked.contact.valid?'check':'adjustable';
    } else if(reading.matches_fixed_setup || (!reading.record && holding.vise_id===activeVise))step='stock';
    else step='indicate';
  } else if(simulator && initialVise?.jaws?.fixed.mounted && initialVise.jaws.registration?.state==='simulated') {
    step='stock';
    journey='stock';
  }
  const simulateMode = hooks.mode === 'simulate';
  let wsPanel = 'vise';
  if(!host.isConnected)return {dispose(){}};
  if(simulateMode) {
    host.innerHTML=`<div class="ws-summary ws-sim-context"><span class="ws-name"></span>${simulator?'<small>Simulator</small>':''}<small id="ws-revision"></small><small class="ws-sim-stock-pill">Stock <b id="ws-stock-size"></b> mm</small><a class="button quiet ws-sim-edit-link" href="#setup">Edit setup &amp; stock</a></div>
      <div class="ws-error" role="alert" hidden></div>
      <div class="ws-layout ws-layout-simulate"><div><section class="ws-stage" aria-label="3D cut simulation viewport"><div class="ws-toolbar"><div class="ws-views" role="group" aria-label="View orientation">${['perspective','top','front','side'].map(v=>`<button class="secondary" data-view="${v}" aria-pressed="${v==='perspective'}">${v==='perspective'?'3D Perspective':v[0].toUpperCase()+v.slice(1)}</button>`).join('')}</div><div class="ws-toolbar-right"><button class="quiet" id="ws-fit">Reset view</button></div></div>
      <div id="ws-move-inspector" class="ws-move-inspector" hidden></div>
      <div id="ws-cockpit-hud" class="ws-cockpit-hud" hidden></div>
      <div class="ws-canvas" aria-label="3D cut simulation and stock view"><div class="ws-view-label">PLATE COORDINATES</div><div class="ws-legend"><span id="ws-fixture-legend"><i class="ws-key ws-fixture-key"></i>SMW fixtures</span><span id="ws-stock-legend"><i class="ws-key ws-stock-key"></i>Stock</span></div><div class="ws-scale">Drag to orbit · Scroll to zoom</div></div></section></div>
      <aside class="ws-inspector ws-sim-inspector" id="ws-cutsim-mount" aria-label="Cut simulation and optimization controls"></aside></div>`;
  } else {
    host.innerHTML=`<div class="ws-summary"><span class="ws-name"></span>${simulator?'<small>Simulator</small>':''}<small id="ws-revision"></small><span id="ws-unsaved-probe-note" class="ws-dirty-pill" hidden>Unsaved setup edits</span><div class="ws-camcraft-wrap"><button type="button" class="secondary" id="ws-camcraft-btn">Export to CamCraft</button><div id="ws-camcraft-popover" class="ws-camcraft-popover" hidden></div></div><button id="ws-save" disabled>Save setup</button></div>
      <div class="ws-mode-bar"><div class="ws-mode-tabs" role="tablist" aria-label="Setup mode"><button type="button" class="secondary" role="tab" data-ws-panel="vise" aria-selected="true">Vise &amp; Stock</button><button type="button" class="secondary" role="tab" data-ws-panel="workholding" aria-selected="false">Clamps &amp; Fixtures</button><button type="button" class="secondary" role="tab" data-ws-panel="probe" aria-selected="false">Locate &amp; 3D Probe</button></div><a class="button quiet ws-sim-jump-link" href="#prepare">Prepare &amp; simulate →</a></div>
      <div class="ws-journeys" id="ws-vise-journeys"><button class="secondary" data-journey="fixture">Set up fixed jaw</button><button class="secondary" data-journey="stock">Replace stock</button><button class="quiet" data-planning>Plan both jaws</button><button class="quiet" data-settings>Settings</button></div>
      <div class="ws-layout"><div><section class="ws-stage" aria-label="Workspace views"><div class="ws-toolbar"><div class="ws-views" role="group" aria-label="View orientation">${['perspective','top','front','side'].map(v=>`<button class="secondary" data-view="${v}" aria-pressed="${v==='perspective'}">${v==='perspective'?'3D Perspective':v[0].toUpperCase()+v.slice(1)}</button>`).join('')}</div><div class="ws-toolbar-right"><button class="quiet" id="ws-fit">Reset view</button></div></div>
      <div class="ws-canvas" aria-label="3D fixture and stock view"><div class="ws-view-label">PLATE COORDINATES</div><div class="ws-legend"><span id="ws-fixture-legend"><i class="ws-key ws-fixture-key"></i>SMW fixtures</span><span id="ws-stock-legend"><i class="ws-key ws-stock-key"></i>Stock</span></div><div class="ws-scale">Drag to orbit · Scroll to zoom</div></div></section>
      <div class="ws-stock-stat"><span><small>STOCK SIZE</small><b id="ws-stock-size"></b></span><span><small>BOTTOM CENTER / PLATE</small><b id="ws-stock-pos"></b></span></div>
    <div class="ws-library"><details id="ws-model-library" class="ws-card"><summary>Vendor models & imports</summary><div id="ws-models"></div><div class="ws-import"><label for="ws-import-file">Import STEP or STL (up to 32 MiB)</label><input type="file" id="ws-import-file" accept=".step,.stp,.stl"></div><div id="ws-model-list"></div></details></div></div>
      <aside class="ws-inspector"><div class="ws-error" role="alert" hidden></div><div id="ws-vise-inspector"><nav id="ws-steps" aria-label="Setup steps"></nav><div id="ws-fields"></div><div id="ws-step-actions" class="actions"></div><div id="ws-clamp-record"></div><details class="ws-record-tools"><summary>Setup records</summary><button class="quiet" id="ws-revert">Discard edits</button><button class="quiet" id="ws-export">Export JSON</button></details></div><div id="ws-workholding-mount" hidden></div><div id="ws-probe-mount" hidden></div></aside></div>
      <dialog id="ws-jaw-review" aria-labelledby="ws-review-title">
        <h2 id="ws-review-title" tabindex="-1" autofocus></h2>
        <p id="ws-sweep-status" role="status"></p>
        <p id="ws-review-error" role="alert" class="ws-problem" hidden></p>
        <div id="ws-review-body"></div>
        <div class="actions"><button class="danger" id="ws-stop-sweep" hidden>Halt motion</button><button class="quiet" id="ws-close-review">Close</button></div>
      </dialog>`;
  }
  const $=s=>host.querySelector(s),scene=createScene($('.ws-canvas'),fixtureCatalog);
  let camcraftExportData=null;
  async function downloadEndpoint(path,filename,method='GET',body=undefined){
    const res=await fetch(path,{method,credentials:'omit',redirect:'error',headers:{...headers(),...(body!==undefined?{'Content-Type':'application/json'}:{})},body:body===undefined?undefined:JSON.stringify(body),signal:AbortSignal.timeout(120000)});
    if(!res.ok){const txt=await res.text();let errMsg=txt.trim();try{errMsg=JSON.parse(txt).error||errMsg}catch{}throw new Error(errMsg||`Download failed (${res.status})`);}
    const blob=await res.blob();
    const u=URL.createObjectURL(blob),a=document.createElement('a');a.href=u;a.download=filename;a.click();setTimeout(()=>URL.revokeObjectURL(u),1000);
  }
  async function openCamCraftPopover(){
    const pop=$('#ws-camcraft-popover');
    if(!pop)return;
    if(!pop.hidden&&camcraftExportData){pop.hidden=true;return;}
    pop.hidden=false;
    pop.innerHTML='<div class="ws-camcraft-head"><h3>Export to CamCraft</h3><button type="button" class="quiet ws-move-inspector-close" id="ws-camcraft-close">Close</button></div><p class="fine">Building CamCraft context bundle…</p>';
    try{
      const data=await api('/camcraft/export');
      if(disposed)return;
      camcraftExportData=data;
      const c=data.context||{};
      const fs=data.fixture_summary||{};
      const g54=Array.isArray(c.g54_plate_origin_mm)?c.g54_plate_origin_mm.map(v=>Number(v).toFixed(2)).join(', ')+' mm':'—';
      const stock=Array.isArray(c.stock_size_mm)?c.stock_size_mm.map(v=>Number(v).toFixed(1)).join(' × ')+' mm':'—';
      const stlKb=Number.isFinite(data.fixtures_stl_bytes)?`${(data.fixtures_stl_bytes/1024).toFixed(1)} KiB`:'—';
      const tris=fs.triangle_count??fs.triangles??'—';
      pop.innerHTML=`<div class="ws-camcraft-head"><h3>CamCraft Context Bundle</h3><button type="button" class="quiet ws-move-inspector-close" id="ws-camcraft-close">Close</button></div>
        <dl class="ws-camcraft-kv">
          <dt>Workspace rev</dt><dd>Rev ${esc(c.workspace_revision??setup.revision)}</dd>
          <dt>Tools exported</dt><dd>${esc(c.tool_count??0)}</dd>
          <dt>Fixture mesh</dt><dd>${esc(tris)} tris · ${esc(stlKb)}</dd>
          <dt>G54 plate origin</dt><dd>${esc(g54)}</dd>
          <dt>Stock size</dt><dd>${esc(stock)}</dd>
        </dl>
        <div class="ws-camcraft-downloads">
          <button type="button" class="secondary" data-camcraft-dl="machine">machine.mch</button>
          <button type="button" class="secondary" data-camcraft-dl="tools">tools.camtools</button>
          <button type="button" class="secondary" data-camcraft-dl="fixtures">${esc(data.fixture_filename||'fixtures.stl')}</button>
          <button type="button" class="secondary" data-camcraft-dl="context">context.json</button>
        </div>`;
    }catch(e){
      if(!disposed)pop.innerHTML=`<div class="ws-camcraft-head"><h3>Export to CamCraft</h3><button type="button" class="quiet ws-move-inspector-close" id="ws-camcraft-close">Close</button></div><p class="ws-problem">${esc(sentenceCase(e.message||e))}</p>`;
    }
  }
  const cutSim=simulateMode ? mountCutSimInspector($('#ws-cutsim-mount'),{
    api,
    headers,
    scene,
    fixtureCatalog,
    stageEl:$('.ws-stage'),
    hudEl:$('#ws-cockpit-hud'),
    inspectorEl:$('#ws-move-inspector'),
    getSetup:()=>effectiveSceneSetup(),
    getToolLibrary:()=>hooks.getToolLibrary?.()||[],
    syncSpindle:(force=false)=>syncSpindle(machineStatus,force),
    showError:error,
    onSetupMutated:()=>changed(),
    openRestart:hooks.openRestartWithProgram,
    openCamCraft:openCamCraftPopover,
    downloadEndpoint,
    initialProgram:hooks.initialProgram||'',
    initialProgramName:hooks.initialProgramName||'',
    initialSimTab:hooks.initialSimTab||'',
    initialJobId:hooks.initialJobId||'',
    autoSimulate:!!hooks.autoSimulate,
    onProgramChanged:hooks.onProgramChanged,
    consumePendingTransform:hooks.consumePendingTransform,
    onJobQueued:hooks.onJobQueued,
    async importCadModel(file){
      if(file.size>33554432)throw new Error('Model exceeds 32 MiB.');
      const imported=await api(`/workspace/models/import?name=${encodeURIComponent(file.name)}`,'POST',await file.arrayBuffer(),true);
      await loadModels();
      const target=models.find(m=>m.id===imported?.id)||models[0];
      if(target && !target.mesh_available){
        await convertModel(target,headers,api);
        await loadModels();
      }
      return target?.id||'';
    },
  }) : mountWorkholdingInspector($('#ws-workholding-mount'),{
    api,
    fixtureCatalog,
    getSetup:()=>setup,
    showError:error,
    onSetupMutated:()=>changed(),
  });
  const setupProbe = !simulateMode ? mountSetupProbeInspector($('#ws-probe-mount'), {
    api,
    scene,
    initialWcs: hooks.initialWcs || '',
    getDirty: () => dirty,
    getSetup: () => setup,
    getStatus: () => machineStatus,
    getToolLibrary: () => hooks.getToolLibrary?.() || [],
    getProgramBounds: () => hooks.getProgramBounds?.() || null,
    showError: error,
    carrySkewToPrepare: hooks.carrySkewToPrepare,
    carrySurfaceMapToPrepare: hooks.carrySurfaceMapToPrepare,
    onMachiningSetupChanged: (ms) => {
      if (!ms) return;
      livePlateTransform = ms.resolved_plate_transform || livePlateTransform;
      liveWorkOrigin = ms.resolved_work_origin || liveWorkOrigin;
      scene.update(effectiveSceneSetup());
      syncSpindle(machineStatus);
    },
    onProbeCompleted: () => {},
  }) : null;
  function setWorkspacePanel(next){
    if(simulateMode)return;
    wsPanel=next==='workholding'?'workholding':next==='probe'?'probe':'vise';
    host.querySelectorAll('[data-ws-panel]').forEach(btn=>btn.setAttribute('aria-selected',String(btn.dataset.wsPanel===wsPanel)));
    const journeys=$('#ws-vise-journeys');
    if(journeys)journeys.hidden=wsPanel!=='vise';
    const viseBox=$('#ws-vise-inspector');
    if(viseBox)viseBox.hidden=wsPanel!=='vise';
    const whBox=$('#ws-workholding-mount');
    if(whBox)whBox.hidden=wsPanel!=='workholding';
    const probeBox=$('#ws-probe-mount');
    if(probeBox)probeBox.hidden=wsPanel!=='probe';
    if(wsPanel!=='vise')finishPicking();
    if(wsPanel==='probe')setupProbe?.onPanelShown?.();
    else setupProbe?.onPanelHidden?.();
    hooks.onPanelChanged?.(wsPanel);
    controlState();
  }
  const clampPanel=$('#ws-clamp-record');
  const dialog=$('#ws-jaw-review');
  let sweepRunning=false, reviewTrigger='';
  dialog?.addEventListener('cancel',event=>{if(sweepRunning)event.preventDefault()});
  dialog?.addEventListener('close',()=>{
    if(dialog.open)return;
    sweep=null;
    $('#ws-review-body')?.replaceChildren();
    if(!disposed && reviewTrigger)$('#'+reviewTrigger)?.focus({preventScroll:true});
  });
  function reviewError(message){
    sweep=null;
    $('#ws-review-body').replaceChildren();
    $('#ws-sweep-status').textContent='';
    $('#ws-review-error').textContent=sentenceCase(message);
    $('#ws-review-error').hidden=false;
  }
  let view='perspective';
  function error(e){$('.ws-error').textContent=sentenceCase(e?.message||String(e));$('.ws-error').hidden=false}
  let busy=false;const disabledDuringAction=new Map();
  function setupContent(s){const {revision,updated_at,...content}=s;return JSON.stringify(content,(_,v)=>v&&typeof v==='object'&&!Array.isArray(v)?Object.fromEntries(Object.entries(v).sort(([a],[b])=>a.localeCompare(b))):v);}
  function hasChanges(){return setupContent(setup)!==setupContent(saved);}
  function fixedMountValid(){
    return mounts.some(m=>m.vise_id===activeVise && m.kind==='fixed' && m.valid);
  }
  function invalidMount(){
    return mounts.some(m=>m.mounted && !m.valid);
  }
  function stockPlaced(){
    const holding=setup.stock.holding;
    return !setup.stock.removed_for_setup && holding.vise_id===activeVise && holding.seat_state==='planned';
  }
  function controlState(){
    dirty=hasChanges();
    const stockJourney=$('[data-journey="stock"]');
    if(stockJourney)stockJourney.disabled=!fixedMountValid();
    const saveBtn=$('#ws-save');
    if(saveBtn){
      saveBtn.disabled=!dirty || invalidMount();
      saveBtn.hidden=wsPanel==='probe' && !dirty;
    }
    const unsavedNote=$('#ws-unsaved-probe-note');
    if(unsavedNote)unsavedNote.hidden=!(wsPanel==='probe' && dirty);
    const next=$('#ws-next');
    if(next && step==='check' && !machining && saveBtn)next.disabled=saveBtn.disabled;
    if(!busy)return;
    for(const control of host.querySelectorAll('button,input,select')){
      if(control.id==='ws-stop-sweep' || control.id==='ws-close-review')continue;
      if(!disabledDuringAction.has(control))disabledDuringAction.set(control,control.disabled);
      control.disabled=true;
    }
  }
  async function action(fn,clearError=true){if(busy)return;if(clearError)$('.ws-error').hidden=true;busy=true;controlState();try{await fn()}catch(e){if(!disposed)error(e)}finally{busy=false;for(const [b,disabled] of disabledDuringAction)if(b.isConnected)b.disabled=disabled;disabledDuringAction.clear();controlState()}}
  function get(path){return path.split('.').reduce((o,k)=>o[k],setup)}
  function put(path,value,draft=setup){const a=path.split('.'),k=a.pop();a.reduce((o,k)=>o[k],draft)[k]=value}
  const field=(label,path,step='any',min='-1000',max='1000')=>`<div><label for="ws-${path}">${label}</label><input id="ws-${path}" data-path="${path}" type="number" required step="${step}" min="${min}" max="${max}" value="${esc(get(path))}"></div>`;
  const triple=(path,labels=['X','Y','Z'],positive=false)=>`<div class="ws-fields">${labels.map((l,i)=>field(l,`${path}.${i}`,'any',positive?'0.1':'-1000')).join('')}</div>`;
  function viseClampsAlongX(s=setup){
    const v=s.vises?.find(x=>x.id===(s.stock?.holding?.vise_id||activeVise))||s.vises?.[0];
    const yaw=Number(v?.jaws?.fixed?.pose?.yaw_degrees??0);
    const norm=((yaw%180)+180)%180;
    return Math.abs(norm-90)<45;
  }
  function stockDimsFields(){
    const clampsX=viseClampsAlongX(setup);
    const clampAxis=clampsX?'X':'Y', jawAxis=clampsX?'Y':'X';
    const clampSpan=clampsX?setup.stock.size[0]:setup.stock.size[1];
    const jawSpan=clampsX?setup.stock.size[1]:setup.stock.size[0];
    return `<div class="ws-fields">${field('Width X','stock.size.0','any','0.1')}${field('Length Y','stock.size.1','any','0.1')}${field('Height Z','stock.size.2','any','0.1')}</div><p class="fine">Clamped along ${clampAxis} (${esc(number(clampSpan))} mm between jaws) · ${esc(number(jawSpan))} mm along ${jawAxis} jaw face.</p>`;
  }
  function currentVise(){const index=Math.max(0,setup.vises.findIndex(v=>v.id===activeVise));return [setup.vises[index],index]}
  function steps(){return journey==='stock'?['stock','adjustable','check']:['fixed','indicate','stock','adjustable','check']}
  function fields(){
    if(simulateMode)return;
    const [v,index]=currentVise();if(v)activeVise=v.id;
    const fixedOK=fixedMountValid(),locked=setup.stock.holding.clamp_state==='operator-reported';
    const labels={fixed:'Fixed jaw',indicate:'Indicate',stock:'Stock',adjustable:'Adjustable jaw',check:machining?'Ready':'Check',planning:'Plan both jaws',settings:'Settings'};
    const sequence=steps(),at=sequence.indexOf(step);
    $('#ws-steps').innerHTML=at<0?'':sequence.map((name,i)=>`<button class="quiet" data-step="${name}" aria-current="${name===step?'step':'false'}" ${!fixedOK&&i>0?'disabled':''}><span>${i+1}</span>${labels[name]}</button>`).join('');
    host.querySelectorAll('[data-journey]').forEach(b=>b.setAttribute('aria-pressed',b.dataset.journey===journey&&at>=0));
    let html=`<h2>${labels[step]}</h2>`;
    if(step==='indicate' && liveSweep && v) {
      const preparation=releasedForJog?'':indicationPreparation(locked);
      html+=liveIndication(v,reading,releasedForJog,fixtureCatalog.smooth_insert.support_height_mm,setup.machine_from_plate?.yaw_degrees||0,aboveInsert,preparation,machining);
    }
    else if(['fixed','indicate','adjustable','planning'].includes(step))html+=v?fixtureControls(v,index,fixtureCatalog,mounts,picking,step,planningSize??setup.stock.size,stockPlaced(),locked,simulator):'<p>Add a jaw pair in Settings to begin.</p>';
    const reseatCallout = (!setup.stock.removed_for_setup && fixedOK && !locked && setup.stock.holding.seat_state === 'needs-review')
      ? `<div class="ws-problem" role="status"><p>Stock seating needs review against the mounted fixed jaw.</p><div class="actions"><button type="button" class="secondary" id="ws-reseat-stock">Re-seat stock &amp; fit adjustable jaw</button></div></div>`
      : '';
    if(step==='stock')html+=`${reseatCallout}<div class="ws-label">Dimensions (Machine X × Y × Z) · mm</div>${stockDimsFields()}${holdingControls(setup,contact,'stock')}${machining?'':`<details><summary>Material & manual placement</summary><label for="ws-material">Material</label><input id="ws-material" value="${esc(setup.stock.material)}"><label><input type="checkbox" id="ws-example" ${setup.stock.example?'checked':''}> Example stock</label>${triple('stock.pose.position')}${field('XY angle °','stock.pose.yaw_degrees','any','-360','360')}${field('Placement ± mm','stock.placement_uncertainty_mm','any','0','50')}</details>`}`;
    if(step==='check'){
      html+=reseatCallout+holdingControls(setup,contact,'check',simulator);
      if(machining && contact?.valid && stockPlaced()){
        html+=hasChanges()
          ? '<p>Save setup before locating stock.</p>'
          : '<p>Stock and vise setup are saved. Continue to <strong>Locate &amp; 3D Probe</strong> to probe XYZ origin, stock skew, or a Z surface map.</p><div class="actions"><button type="button" data-ws-panel="probe">Locate stock &amp; probe WCS →</button></div>';
      }
      if(!machining && !simulator)html+=stockLocatingControls();
      if(simulator)html+='<details><summary>Work origin & support plane</summary>'+triple('work_origin.position')+field('Work XY angle °','work_origin.yaw_degrees','any','-360','360')+'<button class="secondary" id="ws-origin">Use stock top / lower-left</button><label><input type="checkbox" id="ws-support-known" '+(setup.stock.support_known?'checked':'')+'> Support plane known</label>'+field('Support Z · mm','stock.support_z_mm')+'</details>';
    }
    if(step==='settings')html+=`<details open><summary>Plate & jaw pairs</summary>${triple('plate.size',['Plate X','Plate Y','Thickness'],true)}<label>Jaw pair<select id="ws-active-vise">${setup.vises.map(v=>`<option ${v.id===activeVise?'selected':''}>${esc(v.id)}</option>`).join('')}</select></label><button class="quiet" id="ws-add-vise">Add jaw pair</button>${v?`<button class="quiet" data-remove-vise="${index}">Remove jaw pair</button>`:''}${setup.plate.visual.model_id?triple('plate.visual.offset')+triple('plate.visual.rotation_degrees')+'<button id="ws-clear-plate-model" class="quiet">Use simplified plate</button>':''}</details><button class="quiet" data-models>Vendor models & imports</button>`;
    if(setup.intended_setup&&step==='planning')html+=`<details><summary>Saved intended setup</summary><p>${esc(setup.intended_setup.state.replaceAll('-',' '))}</p><p>Reposition: ${esc(setup.intended_setup.moved_jaws.join(', ')||'stock')}. Recheck seating and affected measurements.</p><button id="ws-view-intended" class="quiet">Preview intended layout</button></details>`;
    const fieldsPanel=$('#ws-fields');
    if(fieldsPanel.dataset.step)openSections.set(fieldsPanel.dataset.step,[...fieldsPanel.querySelectorAll('details[open] > summary')].map(summary=>summary.textContent));
    fieldsPanel.dataset.step=step;
    fieldsPanel.innerHTML=html;
    for(const summary of fieldsPanel.querySelectorAll('details > summary')){
      if(openSections.get(step)?.includes(summary.textContent))summary.parentElement.open=true;
    }
    for(const [id,value] of simulationInputs){
      const input=$('#'+id);
      if(input)input.value=value;
    }
    clampPanel.innerHTML=locked?'<button class="quiet" id="ws-report-released">Stock released</button>':'';
    const liveIndicate=step==='indicate' && liveSweep;
    const measured=reading?.matches_fixed_setup;
    const indicateLabel=liveIndicate
      ? (measured?'Continue to stock':'Skip measurement · use nominal face')
      : (simulator&&v?.jaws.registration?.state==='simulated'?'Continue to stock':'Use nominal face & continue');
    const nextLabel={fixed:'Continue to indication',indicate:indicateLabel,stock:'Place stock & continue',adjustable:machining?'Finish vise setup':'Check setup',check:'Save setup'};
    const back=at>0?`<button class="quiet" data-step="${sequence[at-1]}">Back</button>`:'';
    const nextDisabled=(step==='fixed'&&!fixedOK)||(step==='stock'&&locked);
    const next=machining&&step==='check'?'':`<button id="ws-next" ${liveIndicate&&!measured?'class="quiet"':''} ${nextDisabled?'disabled':''}>${nextLabel[step]}</button>`;
    $('#ws-step-actions').innerHTML=at<0?'<button class="secondary" data-step="fixed">Back to setup</button>':back+next;
    if(locked)host.querySelectorAll('[data-jaw-anchor],[data-slot-vise],[data-jaw-path],[data-path^="plate."],[data-path^="stock.size."],[data-path^="stock.pose."],[data-holding],[data-insert-profile],[data-pick-jaw],[data-rotate-setup],[data-fit-jaw],[data-clear-adjustable],#ws-support-mode,#ws-remove-stock,#ws-sim-clamp,[data-remove-vise],#ws-add-vise').forEach(e=>e.disabled=true);
    candidateCards();controlState();
  }
  function stockLocatingControls(){
    if(!stockPlaced())return '';
    const intro='<h3>Locate stock</h3><p>Live stock probing is unavailable in CNCdeck. Use the Carvera Community Controller to probe the clamped stock and set the same work origin you chose in CAM.</p>';
    if(!liveSweep)return intro;
    if(releasedForJog){
      return intro+'<p>The mill connection is released. Disconnect the Community Controller before reconnecting CNCdeck.</p><button class="secondary" id="ws-reconnect-jog">Reconnect CNCdeck</button>';
    }
    return intro+'<button class="secondary" id="ws-release-jog">Release for Community Controller</button>';
  }
  function indicationPreparation(locked){
    if(locked)return '<p>Release the stock before indicating.</p>';
    if(!setup.stock.removed_for_setup)return `<button id="ws-remove-stock">${machining?'Stock removed':'Record stock removed'}</button>`;
    if(!currentVise()[0]?.jaws?.insert_profile)return '<p>Select SMW smooth inserts on the Fixed jaw step before live indication.</p><button class="secondary" data-step="fixed">Back to fixed jaw</button>';
    if(hasChanges())return '<p>Save your changes before indicating the fixed jaw.</p>';
    const r=machineStatus?.report;
    if(liveSweep && r?.state==='Tool'){
      return '<p>Install the 3D Touch Probe (T999990) in the collet, then confirm to measure TLO.</p><button id="ws-confirm-probe-load">Confirm 3D Probe installed</button>';
    }
    if(liveSweep && r?.tool?.[0]!==999990){
      return `<p>Fixed-jaw indication uses the 3D Touch Probe (T999990).</p><button id="ws-load-probe-tool" ${loadingProbeTool?'disabled':''}>${loadingProbeTool?'Loading 3D Probe…':'Load 3D Probe (T999990)'}</button>`;
    }
    return '';
  }
  function validateEditor(){
    for(const input of $('#ws-fields').querySelectorAll('input[type="number"]')){
      const wasDisabled=disabledDuringAction.get(input) ?? input.disabled;
      if(wasDisabled)continue;
      if(!input.validity.badInput && (!input.required || input.value!=='') &&
        !input.validity.rangeUnderflow && !input.validity.rangeOverflow && !input.validity.stepMismatch)continue;
      let details=input.closest('details');
      while(details){
        details.open=true;
        details=details.parentElement?.closest('details');
      }
      requestAnimationFrame(()=>{
        if(!input.isConnected)return;
        input.scrollIntoView({behavior:'smooth',block:'center'});
        input.focus({preventScroll:true});
        input.reportValidity();
      });
      throw new Error('Correct the highlighted value before continuing.');
    }
  }
  async function saveSetup(checked=null){
    validateEditor();
    if(!checked && !hasChanges())return;
    checked??=await api('/workspace/jaws/preview','POST',{setup});
    if(checked.jaws.some(m=>m.mounted&&!m.valid))throw new Error('Correct the mounting pattern before saving.');
    setup=await api('/workspace','PUT',checked.setup);
    saved=clone(setup);
    mounts=checked.jaws;
    contact=checked.contact;
    changed();
    if(liveSweep && step==='indicate')await readIndication();
    fields();
  }
  async function saveJawAction(action,viseID){
    validateEditor();
    const checked=await api('/workspace/jaws/preview','POST',{setup,action,vise_id:viseID});
    await saveSetup(checked);
  }
  async function searchJaws(mode){
    if(mode==='both'&&hasChanges())throw new Error('Save your current setup before planning a separate layout.');
    finishPicking();
    validateEditor();
    const size=mode==='both'?(planningSize??setup.stock.size).map(Number):setup.stock.size;
    const root=$('#ws-candidates');
    alternatives=null;
    candidateIndex=0;
    update();
    root.setAttribute('aria-busy','true');root.innerHTML='<p role="status">Searching mounting holes…</p>';
    try{
      if(mode==='adjustable'&&!stockPlaced())throw new Error('Place stock in the Stock step before finding adjustable-jaw mounts.');
      alternatives=await api('/workspace/jaws/search','POST',{setup,vise_id:activeVise,mode,stock_size:size});
      candidateCards();
      if(alternatives.candidates.length)showCandidate(alternatives.candidates[0]);
    }catch(e){root.innerHTML=`<p role="alert" class="ws-problem">${esc(sentenceCase(e.message||e))}</p>`;throw e}
    finally{root.setAttribute('aria-busy','false')}
  }
  function finishPicking(){picking=null;scene.pickHoles?.(null);$('.ws-view-label').textContent='PLATE COORDINATES';}
  async function goStep(next,flow=journey){
    if(step!=='planning')validateEditor();
    if(contact===null && hasChanges())await statuses();
    finishPicking();
    sweep=null;
    aboveInsert=null;
    positionSeen=null;
    alternatives=null;
    candidateIndex=0;
    step=next;
    journey=flow;
    inspectedPosition=null;
    update();
    fields();
    if(step==='indicate' && liveSweep && activeVise){
      await readIndication();
      if(!indicationPreparation(setup.stock.holding.clamp_state==='operator-reported')){
        try{await readJawPosition()}finally{fields()}
      } else fields();
    }
  }
  async function nextStep(){
    validateEditor();
    finishPicking();
    if(step==='stock'){
      await saveJawAction('place-stock',activeVise);
      if(machining)await api('/machining/stock/replace','POST',{revision:setup.revision});
      await goStep('adjustable');
      if(!contact?.valid)await searchJaws('adjustable');
      return;
    }
    if(machining && step==='adjustable' && !contact?.valid)throw new Error('Choose a mounting position that fits the stock.');
    await saveSetup();
    const sequence=steps(),index=sequence.indexOf(step);
    if(index<sequence.length-1)await goStep(sequence[index+1]);
  }
  function effectiveSceneSetup(s=setup){
    if(liveWorkOrigin && s===setup && !dirty){
      return {...s, work_origin: liveWorkOrigin, work_origin_probed: true};
    }
    return s;
  }
  function spindlePlatePosition(status){
    const report=status?.report;
    if(!status?.connected||status.stale||!report)return null;
    const mpos=report.machine_position;
    if(setup.machine_from_plate&&Array.isArray(mpos)&&mpos.length>=3&&mpos.every(Number.isFinite)){
      const p=setup.machine_from_plate;
      const dx=mpos[0]-p.position[0],dy=mpos[1]-p.position[1];
      const r=(p.yaw_degrees||0)*Math.PI/180,c=Math.cos(r),s=Math.sin(r);
      return [c*dx+s*dy,-s*dx+c*dy,mpos[2]-p.position[2]];
    }
    if(livePlateTransform?.pose&&Array.isArray(mpos)&&mpos.length>=3&&mpos.every(Number.isFinite)){
      const p=livePlateTransform.pose;
      const dx=mpos[0]-p.position[0],dy=mpos[1]-p.position[1];
      const r=(p.yaw_degrees||0)*Math.PI/180,c=Math.cos(r),s=Math.sin(r);
      const liveTlo=Array.isArray(report.tool)&&Number.isFinite(report.tool[1])?report.tool[1]:livePlateTransform.reference_tlo_mm;
      const refTlo=Number.isFinite(livePlateTransform.reference_tlo_mm)?livePlateTransform.reference_tlo_mm:liveTlo;
      return [c*dx+s*dy,-s*dx+c*dy,mpos[2]-p.position[2]-(liveTlo-refTlo)];
    }
    const wpos=report.work_position;
    const wo=liveWorkOrigin||setup.work_origin;
    if((simulator||machining)&&wo&&Array.isArray(wpos)&&wpos.length>=3&&wpos.every(Number.isFinite)){
      const r=(wo.yaw_degrees||0)*Math.PI/180,c=Math.cos(r),s=Math.sin(r);
      return [wo.position[0]+c*wpos[0]-s*wpos[1],wo.position[1]+s*wpos[0]+c*wpos[1],wo.position[2]+wpos[2]];
    }
    if(Array.isArray(mpos)&&mpos.length>=3&&mpos.every(Number.isFinite)){
      const [w,h,t]=setup.plate.size;
      return [w+mpos[0],h+mpos[1],t+80+mpos[2]];
    }
    return null;
  }
  function liveToolSpecFor(status){
    const num=status?.report?.tool?.[0];
    if(num==null||!Number.isFinite(Number(num)))return null;
    if(Number(num)===999990){
      return {number:999990,kind:'probe',diameter_mm:setup?.probe?.tip_diameter_mm||2,stickout_mm:setup?.probe?.stem_length_mm||22};
    }
    const lib=hooks.getToolLibrary?.()||[];
    const def=Array.isArray(lib)?lib.find(t=>Number(t.number)===Number(num)):null;
    if(def)return def;
    return {number:Number(num),kind:'endmill',diameter_mm:6.35,flute_length_mm:16,stickout_mm:24,holder_diameter_mm:19};
  }
  function syncSpindle(status,force=false){
    if(!force && simulateMode && cutSim?.controlsSpindle?.())return;
    scene.setSpindlePosition?.(spindlePlatePosition(status),status?.report?.state||'Idle',true,liveToolSpecFor(status));
  }
  function stockStats(s,preview=false){
    const szEl=$('#ws-stock-size');
    if(szEl){
      szEl.textContent=s.stock.size.map(number).join(' × ');
      if(!simulateMode&&szEl.previousElementSibling)szEl.previousElementSibling.textContent=preview?'PREVIEW STOCK (X × Y × Z)':'STOCK SIZE (X × Y × Z)';
    }
    const posEl=$('#ws-stock-pos');
    if(posEl){
      posEl.textContent=s.stock.pose.position.map(number).join(', ');
      if(posEl.previousElementSibling)posEl.previousElementSibling.textContent=preview?'PREVIEW BOTTOM CENTER / PLATE':'BOTTOM CENTER / PLATE';
    }
  }
  function update(){dirty=hasChanges();previewCandidate=null;$('.ws-scale').textContent=view==='perspective'?'Drag to orbit · Scroll to zoom':'Scroll to zoom · Right-drag to pan';scene.update(effectiveSceneSetup());scene.setMounts?.(mounts);syncSpindle(machineStatus);cutSim.syncSetup?.();$('#ws-revision').textContent=`Revision ${setup.revision}${dirty?' · Unsaved changes':''}`;$('#ws-revision').className=dirty?'ws-dirty':'';stockStats(setup);$('.ws-name').textContent=setup.name;$('#ws-fixture-legend').innerHTML='<span><i class="ws-key ws-fixed-key"></i>Fixed jaw</span><span><i class="ws-key ws-adjustable-key"></i>Adjustable jaw</span>';$('#ws-stock-legend').innerHTML=`<i class="ws-key ws-stock-key"></i>${setup.stock.example?'Example stock':'Stock'}`;controlState()}
  async function previewJaws(args={}, draft=setup){
    const result=await api('/workspace/jaws/preview','POST',{setup:draft,...args});
    setup=result.setup;
    mounts=result.jaws;
    contact=result.contact;
    changed();
    fields();
  }
  async function editGeometry(path,value){
    const draft=clone(setup);
    put(path,value,draft);
    try{await previewJaws({},draft)}catch(e){fields();throw e}
  }
  async function statuses(){const r=await api('/workspace/jaws/preview','POST',{setup});setup=r.setup;mounts=r.jaws;contact=r.contact;fields();update();}
  function showCandidate(candidate){previewCandidate=candidate;scene.plan(null);scene.preflight?.(null);const draft=clone(setup),v=draft.vises.find(v=>v.id===candidate.vise_id);v.jaws.fixed=clone(candidate.fixed);v.jaws.adjustable=clone(candidate.adjustable);if(candidate.fixed_moved)v.jaws.registration=null;draft.stock=clone(candidate.stock);scene.update(draft);scene.setMounts?.(['fixed','adjustable'].map(kind=>({vise_id:v.id,kind,mounted:true,valid:true,bolt_holes:v.jaws[kind].bolt_holes,pin_holes:v.jaws[kind].pin_holes})));stockStats(draft,true);$('.ws-view-label').textContent='INTENDED CANDIDATE / INSTALLED SETUP UNCHANGED';}
  function candidateOffset(c){const f=c.fixed.pose,a=c.adjustable.pose,r=f.yaw_degrees*Math.PI/180;return c.jaw_offset_mm??((a.position[0]-f.position[0])*Math.cos(r)+(a.position[1]-f.position[1])*Math.sin(r));}
  function candidateAlignment(c){const offset=Math.abs(candidateOffset(c));return offset<.001?'Aligned':number(offset)+' mm offset';}
  function candidateCards(){const root=$('#ws-candidates');if(!root||!alternatives)return;const noAdjustableFit=!alternatives.candidates.length&&step==='adjustable';root.innerHTML=`<p role="status">${alternatives.candidates.length?alternatives.candidates.length+' mounting alternatives found.':'No mounting positions found.'}</p>${alternatives.problems.map(p=>`<p class="ws-problem">${esc(p)}</p>`).join('')}${noAdjustableFit?'<div class="actions"><button type="button" class="secondary" data-planning>Plan both jaws for this stock →</button></div>':''}${alternatives.candidates.length&&Math.abs(candidateOffset(alternatives.candidates[0]))>=.001?'<p class="ws-problem">No aligned mount fits the checked geometry. These alternatives have a lateral offset.</p>':''}${alternatives.candidates.length?`<label>Mounting alternative<select id="ws-candidate-choice">${alternatives.candidates.map((c,i)=>`<option value="${i}" ${i===candidateIndex?'selected':''}>${i+1} · ${candidateAlignment(c)} · ${c.fixed_moved?'Move fixed jaw':'Keep fixed jaw'}</option>`).join('')}</select></label><div id="ws-candidate-detail"></div>`:''}<details><summary>Search details</summary><p>Aligned jaws first, then the smallest lateral offset. Equally aligned mounts favor keeping the fixed jaw, then less repositioning.</p><pre class="ws-result">${esc(pretty(alternatives.rejected))}</pre>${alternatives.warnings.map(w=>`<p>${esc(w)}</p>`).join('')}</details>`;candidateDetail(candidateIndex)}
  function candidateDetail(i){const root=$('#ws-candidate-detail'),c=alternatives?.candidates[i];if(!root||!c)return;root.innerHTML=`<p>Fixed ${esc(c.fixed.bolt_holes.join(' / '))}<br>Adjustable ${esc(c.adjustable.bolt_holes.join(' / '))}<br>Slot ${number(c.adjustable.slot_offset_mm)} mm · overlap ${number(c.contact_check.fixed_lateral_overlap_mm)} / ${number(c.contact_check.adjustable_lateral_overlap_mm)} mm</p><div class="actions"><button class="secondary" data-candidate-view="${i}">Preview</button>${c.mode==='adjustable'?`<button data-candidate-adjustable="${i}" ${setup.stock.holding.clamp_state==='operator-reported'?'disabled':''}>Use this mount</button>`:`<button data-candidate-apply="${i}" ${setup.stock.holding.clamp_state==='operator-reported'?'disabled':''}>Apply to active setup</button><button class="secondary" data-candidate-commit="${i}">Save intended setup</button>`}</div>`;}
  function chooseView(name){view=name;$('.ws-scale').textContent=name==='perspective'?'Orbit: drag · Zoom: scroll · Pan: right-drag':'Zoom: scroll · Pan: right-drag';scene.showModel?.(null);scene.view(name);host.querySelectorAll('[data-view]').forEach(b=>b.setAttribute('aria-pressed',b.dataset.view===name));$('.ws-view-label').textContent=previewCandidate?'INTENDED CANDIDATE / INSTALLED SETUP UNCHANGED':'PLATE COORDINATES';}
  function pickMode(key){if(picking===key){finishPicking();fields();return}picking=key;scene.pickHoles?.(picking?h=>action(async()=>{const [id,kind]=picking.split(':');await previewJaws({action:'mount',vise_id:id,kind,anchor_hole_id:h.id});$('.ws-view-label').textContent=`${kind.toUpperCase()} · ${h.id}`;}):null);if(picking){chooseView('top');$('.ws-view-label').textContent='SELECT '+picking.split(':')[1].toUpperCase()+' LEFT BOLT HOLE';}fields();}
  function changed(){aboveInsert=null;sweep=null;dirty=hasChanges();alternatives=null;scene.showModel?.(null);$('.ws-view-label').textContent=picking?'SELECT COMPONENT MOUNTING HOLE':'PLATE COORDINATES';$('.ws-legend').hidden=false;scene.plan(null);scene.preflight?.(null);update();setupProbe?.onStockChanged?.();}
  function saveFile(name,value){const u=URL.createObjectURL(new Blob([JSON.stringify(value,null,2)],{type:'application/json'}));const a=document.createElement('a');a.href=u;a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(u),1000)}
  function sources(){ if(simulateMode||!$('#ws-models'))return; $('#ws-models').innerHTML=catalog.map(c=>`<div class="ws-source"><strong>${esc(c.name)}</strong><p><a href="${esc(c.source)}" target="_blank" rel="noopener noreferrer">Vendor source ↗</a></p><button class="secondary" data-download-model="${esc(c.id)}">Download STEP</button><details><summary>Dimensions & source notes</summary><ul>${c.notes.map(n=>`<li>${esc(n)}</li>`).join('')}</ul></details></div>`).join(''); }
  host.addEventListener('input',event=>{
    const input=event.target;
    if(input.id.startsWith('ws-search-stock-')){
      planningSize=[0,1,2].map(i=>$('#ws-search-stock-'+i).value);
      alternatives=null;
      $('#ws-candidates').replaceChildren();
      update();
      finishPicking();
      return;
    }
    if(input.id==='ws-face-offset' || input.id==='ws-face-angle')simulationInputs.set(input.id,input.value);
    const path=input.dataset.path;
    if(input.dataset.holding || path?.startsWith('stock.') || path?.startsWith('work_origin.')){
      if(!input.value || !input.validity.valid)return;
      put(path??'stock.holding.'+input.dataset.holding,Number(input.value));
      contact=null;
      changed();
    }
  });
  host.addEventListener('change',event=>{const e=event.target;
    if(e.id==='ws-candidate-choice'){
      candidateIndex=Number(e.value);
      candidateDetail(candidateIndex);
      showCandidate(alternatives.candidates[candidateIndex]);
      return;
    }
    if(e.dataset.insertProfile){action(()=>previewJaws({action:e.value,vise_id:e.dataset.insertProfile}));return}
    if(e.id==='ws-support-mode'){
      const custom=e.value==='custom';
      $('#ws-support-custom').hidden=!custom;
      if(!custom){
        setup.stock.holding.support_height_mm=fixtureCatalog.smooth_insert.support_height_mm;
        $('#ws-support-custom input').value=setup.stock.holding.support_height_mm;
        contact=null;
        changed();
      }
      return;
    }
    if(e.id==='ws-active-vise'){finishPicking();alternatives=null;sweep=null;aboveInsert=null;reading=null;activeVise=e.value;update();fields();if(liveSweep)action(async()=>{await readIndication();fields()});return}
    if(e.dataset.jawPath){const value=e.value===''&&e.dataset.nullable?null:Number(e.value);if(value!==null&&!Number.isFinite(value)){error(new Error('Enter a finite dimension or leave unknown.'));return}action(()=>editGeometry(e.dataset.jawPath,value));return}
    if(e.dataset.jawAnchor&&e.value){action(()=>previewJaws({action:'mount',vise_id:e.dataset.jawAnchor,kind:e.dataset.kind,anchor_hole_id:e.value}));return}
    if(e.dataset.slotVise){action(()=>previewJaws({action:'mount',vise_id:e.dataset.slotVise,kind:'adjustable',slot_offset_mm:Number(e.value)}));return}
    if(e.dataset.path && !e.dataset.path.startsWith('stock.') && !e.dataset.path.startsWith('work_origin.')){const v=Number(e.value);if(!e.value||!e.checkValidity()||!Number.isFinite(v)){error(new Error('Enter a finite value within the field limits.'));return}action(()=>editGeometry(e.dataset.path,v));}
    if(e.id==='ws-material'){setup.stock.material=e.value;changed()}
    if(e.id==='ws-example'){setup.stock.example=e.checked;changed()}
    if(e.id==='ws-support-known'){setup.stock.support_known=e.checked;changed()}
    if(e.id==='ws-import-file'&&e.files[0])action(async()=>{const f=e.files[0];if(f.size>33554432)throw new Error('Model exceeds 32 MiB.');await api(`/workspace/models/import?name=${encodeURIComponent(f.name)}`,'POST',await f.arrayBuffer(),true);await loadModels()});
  });
  host.addEventListener('click',event=>{const b=event.target.closest('button');if(!b)return;
    if(b.dataset.step){action(()=>goStep(b.dataset.step));return}
    if(b.dataset.journey){action(()=>goStep(b.dataset.journey==='stock'?'stock':'fixed',b.dataset.journey));return}
    if(b.hasAttribute('data-planning')){planningSize=[...setup.stock.size];action(()=>goStep('planning'));return}
    if(b.hasAttribute('data-settings')){action(()=>goStep('settings'));return}
    if(b.hasAttribute('data-models')){$('#ws-model-library').open=true;$('#ws-model-library').scrollIntoView({behavior:'smooth'});return}
    if(b.id==='ws-next'){action(nextStep);return}
    if(b.dataset.rotateSetup){action(()=>previewJaws({action:'rotate-setup',vise_id:b.dataset.rotateSetup}));return}
    if(b.dataset.pickJaw){pickMode(b.dataset.pickJaw);return}
    if(b.dataset.rotateJaw)action(()=>{const v=setup.vises.find(v=>v.id===b.dataset.rotateJaw);return previewJaws({action:'mount',vise_id:v.id,kind:b.dataset.kind,rotation_degrees:(v.jaws[b.dataset.kind].pose.yaw_degrees+90)%360})});
    if(b.dataset.fitJaw)action(()=>previewJaws({action:'fit-adjustable',vise_id:b.dataset.fitJaw}));
    if(b.id==='ws-place-stock')action(()=>previewJaws({action:'place-stock',vise_id:activeVise}));
    if(b.id==='ws-sim-clamp')action(()=>saveJawAction('simulate-clamp',setup.stock.holding.vise_id||activeVise));
    if(b.dataset.clearAdjustable)action(()=>previewJaws({action:'clear-adjustable-mount',vise_id:b.dataset.clearAdjustable}));
    if(b.id==='ws-remove-stock')action(async()=>{
      if(liveSweep){
        await saveJawAction('remove-stock',activeVise);
        if(!indicationPreparation(false))try{await readJawPosition()}finally{fields()}
      }else await previewJaws({action:'remove-stock',vise_id:activeVise});
    });
    if(b.id==='ws-release-jog'||b.id==='ws-reconnect-jog')action(async()=>{
      const status=await api('/workspace/jaws/indication/jog-connection','POST',{action:b.id==='ws-release-jog'?'release':'reconnect'});
      sweep=null;
      releasedForJog=!!status.released_for_jog;
      try{if(step==='indicate')await readJawPosition()}finally{fields()}

    });
    if(b.id==='ws-close-review'){if(!sweepRunning)dialog.close();return}
    async function openJawFlow(mode){
      sweep=null;
      $('#ws-review-title').textContent=mode==='find'?'Jaw probe':mode==='overhead'?'Overhead approach':'Manually staged sweep';
      $('#ws-review-error').hidden=true;
      $('#ws-review-body').replaceChildren();
      $('#ws-sweep-status').textContent='Checking machine position and setup…';
      if(!dialog.open)dialog.showModal();
      try{
        if(hasChanges())throw new Error('Save the fixed jaw before indicating.');
        const reviewed=await api('/workspace/jaws/indication/review','POST',{revision:setup.revision,vise_id:activeVise,mode});
        if(!dialog.open || disposed)return;
        if(mode==='overhead' && reviewed.approach?.at_overhead){
          await openJawFlow('find');
          return;
        }
        $('#ws-review-body').innerHTML=jawReviewContents(reviewed);
        $('#ws-sweep-status').textContent='';
        sweep=reviewed;
        aboveInsert=reviewed.approach?.at_overhead ?? null;
        positionSeen=reviewed.approach?.start_machine_mm ?? reviewed.machine_starts_mm?.[0] ?? null;
      }catch(e){if(dialog.open && !disposed)reviewError(e.message)}
    }
    if(b.id==='ws-reseat-stock')action(async()=>{
      validateEditor();
      if(hasChanges())await saveSetup();
      const viseId=setup.stock.holding.vise_id||activeVise;
      let nextSetup=null;
      try{
        const payload={size_mm:setup.stock.size,reseat:true};
        if(Number.isFinite(setup.stock.holding.support_height_mm)){
          payload.support_height_mm=setup.stock.holding.support_height_mm;
        }
        nextSetup=await api('/workspace/stock/update','POST',payload);
      }catch(e){
        if(e.status!==404)throw e;
      }
      if(nextSetup){
        setup=nextSetup;
        saved=clone(setup);
      }else{
        await saveJawAction('place-stock',viseId);
      }
      const v=setup.vises.find(x=>x.id===viseId);
      if(v?.jaws?.adjustable?.mounted){
        try{
          const fitted=await api('/workspace/jaws/preview','POST',{setup,action:'fit-adjustable',vise_id:viseId});
          if(!fitted.jaws.some(m=>m.mounted&&!m.valid)){
            setup=await api('/workspace','PUT',fitted.setup);
            saved=clone(setup);
            mounts=fitted.jaws;
            contact=fitted.contact;
          }
        }catch{ /* keep reseated stock even if adjustable jaw needs manual hole selection */ }
      }
      dirty=false;
      await statuses();
      changed();
      fields();
    });
    if(b.id==='ws-load-probe-tool')action(async()=>{
      loadingProbeTool=true;
      fields();
      try{
        await api('/machining/cutter','POST',{tool:999990,confirmed:true});
        machineStatus=await api('/status');
      }finally{
        loadingProbeTool=false;
        fields();
      }
    });
    if(b.id==='ws-confirm-probe-load')action(async()=>{
      b.disabled=true;
      b.textContent='Confirming & probing TLO…';
      await api('/machining/cutter/continue','POST',{confirmed:true});
      machineStatus=await api('/status');
      fields();
    });
    if(['ws-review-sweep','ws-review-overhead','ws-review-find'].includes(b.id))action(async()=>{
      const mode={'ws-review-overhead':'overhead','ws-review-find':'find'}[b.id]||'';
      reviewTrigger=b.id;
      await openJawFlow(mode);
    });
    if(b.id==='ws-run-sweep')action(async()=>{
      const id=sweep?.id;
      if(!dialog.open||!id||!$('#ws-confirm-sweep')?.checked)return;
      const mode=sweep.mode;
      sweep=null;
      sweepRunning=true;
      if(mode!=='overhead')activeSweep=id;
      $('#ws-review-body').replaceChildren();
      $('#ws-close-review').disabled=true;
      $('#ws-stop-sweep').hidden=false;
      $('#ws-sweep-status').textContent=mode==='overhead'?'Positioning above the insert…':'Measuring the fixed jaw…';
      aboveInsert=null;
      let runError;
      try{
        const r=await api('/workspace/jaws/indication/run','POST',{review_id:id,confirmed_staging_and_clearance:true});
        if(r.state!=='completed')throw new Error(r.error||r.state);
      }catch(e){runError=e}
      try{await readIndication();await readJawPosition()}
      catch(e){if(!runError)runError=e}
      finally{
        sweepRunning=false;
        activeSweep=null;
        $('#ws-close-review').disabled=false;
        $('#ws-stop-sweep').hidden=true;
        fields();
      }
      if(runError)reviewError(runError.message);
      else if(mode==='overhead' && dialog.open && !disposed)await openJawFlow('find');
      else dialog.close();
    });
    if(['ws-stop-sweep','ws-halt-probe-tool'].includes(b.id))api('/control/halt','POST').then(()=>{$('#ws-sweep-status').textContent='Halt sent. Check the machine before recovery.';}).catch(e=>{$('#ws-review-error').textContent=sentenceCase(e.message||e);$('#ws-review-error').hidden=false});
    if(b.dataset.facePlan||b.dataset.faceSim)action(async()=>{
      let draftSetup=setup;
      if(b.dataset.faceSim&&setup.stock.example&&!setup.stock.removed_for_setup){
        draftSetup=clone(setup);
        draftSetup.stock.removed_for_setup=true;
      }
      const q={setup:draftSetup,vise_id:b.dataset.facePlan||b.dataset.faceSim,search_mm:8,clearance_mm:10,simulated_offset_mm:Number($('#ws-face-offset').value),simulated_angle_degrees:Number($('#ws-face-angle').value)};
      if(b.dataset.faceSim){
        const r=await api('/workspace/jaws/indication/simulate','POST',q);
        setup=r.setup;
        await statuses();
        changed();
        scene.plan(r.plan);
        $('#ws-face-result').innerHTML=`<p>${esc(r.state)} · ${r.plan.contacts.length} contacts</p><details><summary>Contact details</summary>${[...r.plan.problems,...r.plan.warnings].map(w=>`<p>${esc(w)}</p>`).join('')}</details>`;
      }else{
        const p=await api('/workspace/jaws/indication/plan','POST',q);
        scene.plan(p);
        $('#ws-face-result').innerHTML=`<p>${p.contacts.length} planned contacts · ${p.simulation_allowed?'simulation available':'resolve clearance/mounting problems'}</p>${p.problems.map(w=>`<p>${esc(w)}</p>`).join('')}`;
      }
    });
    if(b.dataset.searchJaws)action(()=>searchJaws(b.dataset.searchJaws));
    if(b.dataset.candidateView!==undefined)showCandidate(alternatives.candidates[Number(b.dataset.candidateView)]);
    if(b.dataset.candidateAdjustable!==undefined)action(async()=>{const c=alternatives.candidates[Number(b.dataset.candidateAdjustable)];const draft=clone(setup);draft.vises.find(v=>v.id===c.vise_id).jaws.adjustable=clone(c.adjustable);await previewJaws({},draft);});
    if(b.dataset.candidateApply!==undefined)action(async()=>{
      const c=alternatives.candidates[Number(b.dataset.candidateApply)];
      if(!c)return;
      const draft=clone(setup);
      const v=draft.vises.find(x=>x.id===c.vise_id);
      if(!v)throw new Error('Matching jaw pair not found in setup.');
      v.jaws.fixed=clone(c.fixed);
      v.jaws.adjustable=clone(c.adjustable);
      if(c.fixed_moved)v.jaws.registration=null;
      draft.stock=clone(c.stock);
      draft.intended_setup=null;
      const checked=await api('/workspace/jaws/preview','POST',{setup:draft});
      if(checked.jaws.some(m=>m.mounted&&!m.valid))throw new Error('Selected jaw pair does not fit the active setup.');
      setup=await api('/workspace','PUT',checked.setup);
      saved=clone(setup);
      dirty=false;
      mounts=checked.jaws;
      contact=checked.contact;
      alternatives=null;
      previewCandidate=null;
      changed();
      await goStep(c.fixed_moved?'indicate':'check','fixture');
    });
    if(b.dataset.candidateCommit!==undefined)action(async()=>{if(hasChanges())throw new Error('Save or discard setup edits, then search again.');const c=alternatives.candidates[Number(b.dataset.candidateCommit)];setup=await api('/workspace/jaws/commit','POST',{revision:setup.revision,candidate:c});saved=clone(setup);dirty=false;alternatives=null;await statuses();});
    if(b.id==='ws-view-intended')showCandidate(setup.intended_setup.candidate);
    if(b.id==='ws-show-installed'){update();$('.ws-view-label').textContent=hasChanges()?'CURRENT DRAFT':'INSTALLED / RECORDED SETUP';}
    if(b.id==='ws-report-released')action(async()=>{if(dirty)throw new Error('Save setup first.');setup=await api('/workspace/jaws/clamp-report','POST',{revision:setup.revision,vise_id:setup.stock.holding.vise_id||activeVise,action:'report-released',operator_reported:true});saved=clone(setup);dirty=false;await statuses();});
    if(b.dataset.wsPanel){setWorkspacePanel(b.dataset.wsPanel);return;}
    if(b.dataset.view){scene.showModel?.(null);$('.ws-legend').hidden=false;view=b.dataset.view;scene.view(view);host.querySelectorAll('[data-view]').forEach(x=>x.setAttribute('aria-pressed',x===b));$('.ws-view-label').textContent=previewCandidate?'INTENDED CANDIDATE / INSTALLED SETUP UNCHANGED':'PLATE COORDINATES';$('.ws-scale').textContent=view==='perspective'?'Orbit: drag · Zoom: scroll · Pan: right-drag':'Zoom: scroll · Pan: right-drag';return}
    if(b.id==='ws-camcraft-btn'){openCamCraftPopover();return;}
    if(b.id==='ws-camcraft-close'){$('#ws-camcraft-popover').hidden=true;return;}
    if(b.dataset.camcraftDl){
      const kind=b.dataset.camcraftDl;
      if(kind==='context'&&camcraftExportData){saveFile('context.json',camcraftExportData.context||{});return;}
      if(kind==='machine'){action(()=>downloadEndpoint('/camcraft/machine.mch','machine.mch'));return;}
      if(kind==='tools'){action(()=>downloadEndpoint('/camcraft/tools.camtools','tools.camtools'));return;}
      if(kind==='fixtures'){action(()=>downloadEndpoint('/camcraft/fixtures.stl',camcraftExportData?.fixture_filename||'fixtures.stl'));return;}
    }
    if(b.id==='ws-fit'){
      scene.showModel?.(null);
      scene.view(view);
      if(!previewCandidate)update();
      $('.ws-legend').hidden=false;
      return;
    }
    if(b.id==='ws-save')action(saveSetup);
    if(b.id==='ws-revert')action(async()=>{finishPicking();setup=await api('/workspace');saved=clone(setup);activeVise=setup.vises.some(v=>v.id===activeVise)?activeVise:setup.vises[0]?.id;changed();await loadPlate();await statuses();if(liveSweep && step==='indicate' && activeVise){await readIndication();fields()}});
    if(b.id==='ws-export')saveFile('cncdeck-workspace.json',setup);
    if(b.id==='ws-origin'){const p=setup.stock.pose,hx=setup.stock.size[0]/2,hy=setup.stock.size[1]/2;setup.work_origin={position:[p.position[0]-hx,p.position[1]-hy,p.position[2]+setup.stock.size[2]],yaw_degrees:0};fields();changed()}
    if(b.id==='ws-add-vise'&&setup.vises.length<8){const v=clone(setup.vises[0]||{id:'',catalog_id:'smw-hobby-gen3-m6',pose:{position:[153,111,17.8],yaw_degrees:0},opening_mm:80,width_mm:128,support_height_mm:25.4,jaw_height_mm:4.1275,base_depth_mm:50,visual:{model_id:'',offset:[0,0,0],rotation_degrees:[0,0,0]},jaws:{reference:{inset_from_ledge_mm:null,contact_height_mm:28.4,sample_span_mm:60,description:'Unverified insert geometry'},adjustable_inset_mm:null}});v.id='vise-'+Date.now();v.mounting=null;v.jaws.registration=null;v.jaws.registration_history=[];for(const kind of ['fixed','adjustable'])v.jaws[kind]={pose:{position:[153,kind==='fixed'?151:71,17.8],yaw_degrees:0},mounted:false,bolt_holes:['',''],pin_holes:['',''],slot_offset_mm:0,needs_physical_reposition:false};setup.vises.push(v);activeVise=v.id;action(()=>previewJaws());}
    if(b.dataset.removeVise!==undefined){const removed=setup.vises.splice(Number(b.dataset.removeVise),1)[0];if(picking?.startsWith(removed.id+':')){picking=null;scene.pickHoles?.(null)}activeVise=setup.vises[0]?.id;action(()=>previewJaws());}
    if(b.dataset.downloadModel)action(async()=>{await api('/workspace/models/download','POST',{catalog_id:b.dataset.downloadModel});await loadModels()});
    if(b.dataset.previewModel)action(async()=>{const m=models.find(m=>m.id===b.dataset.previewModel);$('.ws-view-label').textContent='CONVERTING LOCAL CAD…';const data=await convertModel(m,headers,api);if(m.id===fixtureCatalog.vise_source.sha256)scene.setViseModel?.(data);if(m.id===fixtureCatalog.smooth_insert.source.sha256)scene.setInsertModel?.(data);scene.showModel(data.meshes);$('.ws-legend').hidden=true;$('.ws-view-label').textContent='VENDOR / IMPORTED CAD · UNREGISTERED SOURCE GEOMETRY';$('.ws-scale').textContent=`Source extents: ${data.bounds.max.map((v,i)=>(v-data.bounds.min[i]).toFixed(2)).join(' × ')} mm`;await loadModels();$('.ws-stage').scrollIntoView({behavior:'instant',block:'start'});});
    if(b.dataset.plateModel)action(async()=>{const m=models.find(m=>m.id===b.dataset.plateModel),data=await convertModel(m,headers,api);setup.plate.visual={model_id:m.id,offset:data.bounds.min.map(v=>-v),rotation_degrees:[0,0,0]};scene.setPlateModel?.(data);fields();changed();$('.ws-stage').scrollIntoView({behavior:'instant',block:'start'});});
    if(b.id==='ws-clear-plate-model'){setup.plate.visual={model_id:'',offset:[0,0,0],rotation_degrees:[0,0,0]};scene.setPlateModel?.(null);fields();changed()}
  });
  async function loadModels(){models=await api('/workspace/models');cutSim.syncModels?.(models);const ml=$('#ws-model-list');if(ml)ml.innerHTML=models.map(m=>`<div class="ws-model-row"><strong>${esc(m.name)}</strong><small>${esc(m.format)} · ${esc(m.bytes)} bytes · ${esc(m.sha256.slice(0,12))}</small><small>${esc(m.source_url||'Local import')}<br>${esc(m.note)}</small><button class="secondary" data-preview-model="${esc(m.id)}">${m.mesh_available?'View cached CAD':'Convert & view CAD'}</button>${m.catalog_id==='smw-air-m6'?`<button class="quiet" data-plate-model="${esc(m.id)}">Use CAD minimum as plate origin</button>`:''}</div>`).join('')}
  async function loadPlate(){if(!setup.plate.visual.model_id){scene.setPlateModel?.(null);return}try{scene.setPlateModel?.(await api(`/workspace/models/${setup.plate.visual.model_id}/mesh`))}catch{scene.setPlateModel?.(null);error(new Error('Assigned plate CAD is unavailable; showing simplified geometry.'))}}
  host.addEventListener('change',e=>{
    if(e.target.id==='ws-confirm-sweep')$('#ws-run-sweep').disabled=!e.target.checked||!sweep?.id;
  });
  sources();
  fields();
  update();
  if (!simulateMode && hooks.initialPanel && ['vise', 'workholding', 'probe'].includes(hooks.initialPanel)) {
    setWorkspacePanel(hooks.initialPanel);
  }
  await action(async()=>{
    await statuses();
    if(step==='indicate' && liveSweep && !releasedForJog && machine.connected && !machine.stale &&
      !indicationPreparation(setup.stock.holding.clamp_state==='operator-reported')){
      try{await readJawPosition()}finally{fields()}
    }
  });
  try{
    await loadModels();
    await loadPlate();
    if(models.some(m=>m.id===fixtureCatalog.vise_source.sha256&&m.mesh_available))scene.setViseModel?.(await api(`/workspace/models/${fixtureCatalog.vise_source.sha256}/mesh`));
    if(models.some(m=>m.id===fixtureCatalog.smooth_insert.source.sha256&&m.mesh_available))scene.setInsertModel?.(await api(`/workspace/models/${fixtureCatalog.smooth_insert.source.sha256}/mesh`));
  }catch(e){if(!disposed && e.status!==404)error(e)}
  async function reportSweepProgress(){
    if(!activeSweep || readingProgress)return;
    const id=activeSweep;
    readingProgress=true;
    try{
      const current=await api('/workspace/jaws/indication/latest?vise_id='+encodeURIComponent(activeVise));
      if(disposed || activeSweep!==id || current.record?.id!==id || current.record.state!=='running')return;
      const count=current.record.result.machine_trigger_centers_mm?.length ?? 0;
      if(count>0)$('#ws-sweep-status').textContent=count===5?'Five contacts measured. Retracting to the reviewed end position.':`Measured ${count} of 5 face contacts.`;
    }catch{
      // The request running the sweep reports command and connection errors.
    }finally{readingProgress=false}
  }
  function observeStatus(status){
    const prevState=machineStatus?.report?.state;
    const prevTool=machineStatus?.report?.tool?.[0];
    machineStatus=status;
    syncSpindle(status);
    cutSim.observeStatus?.(status);
    setupProbe?.observeStatus?.(status);
    if(activeSweep)reportSweepProgress();
    if(sweep?.id && dialog.open){
      if(Date.now()>=Date.parse(sweep.expires_at)){
        reviewError('This review expired. Close it and review the move again.');
      }else if(sweep.generation!==status.generation){
        reviewError('The machine reconnected. Close this review and check the new machine position.');
      }
    }
    if(!liveSweep || step!=='indicate' || busy || releasedForJog)return;
    if(indicationPreparation(setup.stock.holding.clamp_state==='operator-reported')){
      if(prevState!==status?.report?.state || prevTool!==status?.report?.tool?.[0])fields();
      return;
    }
    const xyz=status.report?.machine_position;
    if(!status.connected || status.stale || status.report?.state!=='Idle' || !xyz){
      if(aboveInsert!==null || sweep){
        if(sweep && dialog.open)reviewError('The mill stopped reporting an idle position. Close and review again.');
        aboveInsert=null;positionSeen=null;sweep=null;fields()
      }
      return;
    }
    if(positionSeen && positionSeen.every((x,i)=>x===xyz[i]))return;
    if(!fixedMountValid())return;
    const key=JSON.stringify([setup.revision,activeVise,status.generation,xyz.slice(0,3)]);
    if(key===inspectedPosition)return;
    inspectedPosition=key;
    if(sweep && dialog.open)reviewError('The reported position changed. Close and review again.');
    sweep=null;
    action(async()=>{
      try{await readJawPosition()}catch{
        // The review button performs the full live checks and shows any error.
      }finally{fields()}
    },false);
  }
  return {
    observeStatus,
    setPanel:setWorkspacePanel,
    setInitialWcs(wcs){setupProbe?.setWcs?.(wcs);},
    setInitialSimTab(tab,jobId){cutSim?.setInitialSimTab?.(tab,jobId);},
    dispose(){disposed=true;setupProbe?.dispose?.();cutSim.dispose();scene.dispose()},
  };
}
