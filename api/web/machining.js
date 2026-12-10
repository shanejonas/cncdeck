const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&':'&amp;', '<':'&lt;', '>':'&gt;', '"':'&quot;', "'":'&#39;'
}[c]));
export const xyz = values => values.map(v => v.toFixed(3)).join(', ') + ' mm';

export function stockControls(records, revision, status) {
  const measurement = records?.measurement;
  const origin = records?.origin;
  const spans = stockSpans(measurement);
  const current = measurement?.state === 'completed' && measurement.result.plan.revision === revision;
  const probeActive=status?.report?.tool?.[0]===999990 && Number.isFinite(status.report.tool[1]) && status.report.tool[1]!==0;
  if (current && origin?.state === 'completed' && origin.result.measurement_id === measurement.id) {
    return `<p>G54 · ${xyz(origin.result.g54)}</p>${spans}
      <div class="actions"><a class="button" href="#run">Continue to run</a>${probeActive?'<button class="quiet" id="ws-review-stock">Probe stock</button>':''}</div>`;
  }
  if(status?.report?.state==='Alarm')return '<p class="ws-problem">The mill is in Alarm. Recover it before probing.</p>';
  const change=records?.cutter;
  if(change?.result?.tool===999990 && change.state==='tool_change_wait'){
    return '<p>Install the 3D Touch Probe (T999990), then confirm below or press the button on the mill.</p><div class="actions"><button id="ws-confirm-probe">Probe installed</button><button class="danger" id="ws-halt-probe-tool">Halt</button></div>';
  }
  if(change?.result?.tool===999990 && change.state==='running')return '<p>Preparing 3D Touch Probe…</p><button class="danger" id="ws-halt-probe-tool">Halt</button>';
  const probeButton=probeActive?'<button id="ws-review-stock">Probe stock</button><button class="quiet" id="ws-prepare-probe">Calibrate probe</button>':'<button id="ws-prepare-probe">Load 3D Touch Probe</button>';
  if (current && records.can_apply_origin && measurement.result.plan.generation === status?.generation) {
    return `<p>Stock corner and top · ${xyz(measurement.result.g54)}</p>${spans}
      <div class="actions"><button id="ws-set-g54">Set G54</button>${probeActive?'<button class="secondary" id="ws-review-stock">Probe stock</button>':probeButton}</div>`;
  }
  return `<div class="actions">${probeButton}</div>${measurement?.error ? '<p class="ws-problem">'+esc(measurement.error)+'</p>' : ''}`;
}

function stockSpans(measurement) {
  const {x_span_mm:x, y_span_mm:y, right_x_from_fixed_jaw_mm:right} = measurement?.result ?? {};
  const ySpan = Number.isFinite(y) ? '<p>Measured Y span · '+y.toFixed(3)+' mm</p>' : '';
  const xLabel = Number.isFinite(right) ? 'X span from fixed jaw' : 'Measured X span';
  const xSpan = Number.isFinite(x) ? '<p>'+xLabel+' · '+x.toFixed(3)+' mm</p>' : '';
  return ySpan + xSpan;
}

export function isProbeTool(tool) {
  return tool === 0 || tool === 999990;
}

export function findLibraryTool(tool, toolLibrary) {
  if (!Array.isArray(toolLibrary) || tool == null) return null;
  const num = Number(tool);
  if (!Number.isFinite(num)) return null;
  return toolLibrary.find(t => Number(t.number) === num) || null;
}

export function toolName(tool, toolLibrary = null) {
  if (tool === 0) return 'Wired Z Probe (T0)';
  if (tool === 999990) return '3D Touch Probe (T999990)';
  if (tool === -1) return 'No tool';
  if (tool == null) return '—';
  const def = findLibraryTool(tool, toolLibrary);
  if (def?.name) return `T${tool} · ${def.name}`;
  return 'T' + tool;
}

export function toolShortLabel(tool, toolLibrary = null) {
  if (tool === 0) return 'T0 · Wired Z Probe';
  if (tool === 999990) return 'T999990 · 3D Probe';
  if (tool === -1) return 'No tool';
  if (tool == null) return '—';
  const def = findLibraryTool(tool, toolLibrary);
  if (def?.name) {
    const dia = Number.isFinite(def.diameter_mm) ? ` (Ø${def.diameter_mm.toFixed(2)})` : '';
    return `T${tool} · ${def.name}${dia}`;
  }
  return 'T' + tool;
}

export function toolProgress(cutter, allowHalt = true, toolLibrary = null) {
  const halt = allowHalt ? '<button class="danger" data-action="halt-machining">Halt</button>' : '';
  if (cutter?.state === 'tool_change_wait') {
    const target = cutter.result?.tool;
    const probe = isProbeTool(target);
    const label = target != null ? toolName(target, toolLibrary) : 'the requested tool';
    return `<p role="status">Install <strong>${esc(label)}</strong>, then confirm below or press the button on the mill.</p><div class="actions"><button data-action="finish-cutter">${probe?'Probe installed':'Cutter installed'}</button>${halt}</div>`;
  }
  if (cutter?.state === 'running') return `<p role="status">Preparing tool…</p>${halt}`;
  return '';
}

function toolControls(cutter, status, disabled, toolLibrary) {
  const progress = toolProgress(cutter, false, toolLibrary);
  if (progress) return progress;
  const tool = status?.report?.tool?.[0];
  const problem = cutter?.error?'<p role="alert">'+esc(cutter.error)+'</p>':'';
  const validTool = isProbeTool(tool) || tool >= 1 && tool <= 99;
  const calibrate = validTool?`<button class="secondary" data-action="calibrate-machine-tool" ${disabled?'disabled':''}>${isProbeTool(tool)?'Calibrate probe':'Calibrate cutter'}</button>`:'';
  return `<div class="actions machine-tool-actions"><button class="secondary" data-action="select-machine-tool" ${disabled?'disabled':''}>Change tool</button>${calibrate}</div>${problem}`;
}

export function machineControls(status, ready, pending, step) {
  const report = status?.report;
  const available = status?.connected && !status.stale;
  const idle = available && report?.state === 'Idle' && report.spindle?.[0] === 0 && !pending;
  const alarm = available && report?.state === 'Alarm' && !pending;
  const jogEnabled = idle && (status?.capability === 'simulator' || ready?.homed !== false);
  const direction = (axis, sign, arrow) => {
    const suffix = sign < 0 ? '−' : '+';
    return `<button class="secondary jog-${axis.toLowerCase()}-${sign<0?'minus':'plus'}" data-action="manual-jog" data-jog-axis="${axis}" data-direction="${sign}" ${jogEnabled?'':'disabled'} aria-label="Jog ${axis} ${sign<0?'negative':'positive'}"><span aria-hidden="true">${arrow}</span>${axis}${suffix}</button>`;
  };
  const sizes = [0.01, 0.1, 1, 5].map(value=>`<label><input type="radio" name="jog-step" value="${value}" ${value===step?'checked':''}><span>${value}</span></label>`).join('');
  const actionLabels = {'jog':'Jogging…','home':'Homing…','clear-alarm':'Clearing alarm…','ext':'Switching EXT…'};
  return {
    motion: `<div class="actions machine-motion-actions"><button class="secondary" data-action="manual-home" ${idle?'':'disabled'}>Home</button><button class="secondary" data-action="manual-clear-alarm" ${alarm?'':'hidden disabled'}>Clear alarm</button><button class="danger" data-action="halt-machining" ${available?'':'disabled'}>Halt</button></div>`,
    jog: `<div class="machine-jog">
      <fieldset class="machine-step"><legend>Jog step · mm</legend><div>${sizes}</div></fieldset>
      <div class="machine-jog-pads">
        <div class="machine-xy-pad" role="group" aria-label="Jog X and Y">
          ${direction('Y',1,'↑')}${direction('X',-1,'←')}${direction('X',1,'→')}${direction('Y',-1,'↓')}
        </div>
        <div class="machine-z-pad" role="group" aria-label="Jog Z">
          ${direction('Z',1,'↑')}${direction('Z',-1,'↓')}
        </div>
      </div>
    </div>`,
    pending: pending ? `<p class="machine-action-status" role="status">${actionLabels[pending.requested_action]??'Working…'}</p>` : '',
  };
}

export function machineToolControls(setup, status, pending, toolLibrary = null) {
  const busy = !status?.connected || status.stale || status.report?.state!=='Idle' || !!pending;
  return toolControls(setup?.cutter, status, busy, toolLibrary);
}
