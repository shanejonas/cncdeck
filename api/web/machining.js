const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&':'&amp;', '<':'&lt;', '>':'&gt;', '"':'&quot;', "'":'&#39;'
}[c]));
export const xyz = values => values.map(v => v.toFixed(3)).join(', ') + '\u00a0mm';

export function sentenceCase(value) {
  const text = String(value ?? '').trim();
  if (!text) return '';
  if (/^[a-z]/.test(text)) return text[0].toUpperCase() + text.slice(1);
  return text;
}

function formatDiameter(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  const s3 = n.toFixed(3);
  return s3.endsWith('0') ? n.toFixed(2) : s3;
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
    const dia = Number.isFinite(def.diameter_mm) ? ` (Ø${formatDiameter(def.diameter_mm)})` : '';
    return `T${tool} · ${def.name}${dia}`;
  }
  return 'T' + tool;
}

export function toolProgress(cutter, allowHalt = true, toolLibrary = null, confirming = false) {
  const halt = allowHalt ? '<button class="danger" data-action="halt-machining">Halt</button>' : '';
  if (cutter?.state === 'tool_change_wait') {
    const target = cutter.result?.tool;
    const probe = isProbeTool(target);
    const label = target != null ? toolName(target, toolLibrary) : 'the requested tool';
    const btnText = confirming ? 'Confirming & probing TLO…' : (probe ? 'Probe installed' : 'Cutter installed');
    return `<p role="status">Install <strong>${esc(label)}</strong>, then confirm below or press the button on the mill.</p><div class="actions"><button data-action="finish-cutter" ${confirming ? 'disabled' : ''}>${esc(btnText)}</button>${halt}</div>`;
  }
  if (cutter?.state === 'running') return `<p role="status">Preparing tool…</p>${halt}`;
  return '';
}
