import { findLibraryTool, toolShortLabel } from './machining.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const WCS_LIST = ['G54', 'G55', 'G56', 'G57', 'G58', 'G59'];

const STATUS_META = {
  pending: {label: 'Pending', badge: 'neutral'},
  in_progress: {label: 'In progress', badge: 'warn'},
  completed: {label: 'Completed', badge: ''},
  skipped: {label: 'Skipped', badge: 'neutral'},
};

function formatDiameter(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  const s3 = n.toFixed(3);
  return s3.endsWith('0') ? n.toFixed(2) : s3;
}

function normalizeStockSize(size) {
  if (Array.isArray(size) && size.length >= 3 && size.slice(0, 3).every(v => Number.isFinite(Number(v)) && Number(v) > 0)) {
    return [Number(size[0]), Number(size[1]), Number(size[2])];
  }
  return [100, 50, 20];
}

export function blankOperation(order = 1, defaultStock = null) {
  return {
    id: '',
    order,
    name: order === 1 ? 'Op 1' : `Op ${order}`,
    workholding: '',
    wcs: order === 2 ? 'G55' : 'G54',
    stock_size_mm: normalizeStockSize(defaultStock),
    required_tools: [],
    probe_notes: '',
    job_id: '',
    program_name: '',
    status: 'pending',
    notes: '',
  };
}

export function blankSetupSheet(defaultStock = null) {
  return {
    id: '',
    name: '',
    part_number: '',
    material: '',
    notes: '',
    operations: [blankOperation(1, defaultStock)],
  };
}

function parseTools(raw) {
  const seen = new Set();
  const tools = [];
  for (const part of String(raw || '').split(/[,\s]+/)) {
    const cleaned = part.trim().replace(/^T/i, '');
    if (!cleaned) continue;
    const n = Number(cleaned);
    if (Number.isInteger(n) && (n === 0 || (n >= 1 && n <= 99) || n === 999990) && !seen.has(n)) {
      seen.add(n);
      tools.push(n);
    }
  }
  return tools;
}

export function collectSetupSheetDraft(form, existingDraft) {
  const base = existingDraft ? structuredClone(existingDraft) : blankSetupSheet();
  const nameInput = form.querySelector('#sheet-name');
  const partInput = form.querySelector('#sheet-part-number');
  const materialInput = form.querySelector('#sheet-material');
  const notesInput = form.querySelector('#sheet-notes');
  if (nameInput) base.name = nameInput.value;
  if (partInput) base.part_number = partInput.value;
  if (materialInput) base.material = materialInput.value;
  if (notesInput) base.notes = notesInput.value;

  const opRows = [...form.querySelectorAll('[data-sheet-op-row]')];
  base.operations = opRows.map((row, idx) => {
    const prev = base.operations?.[idx] || blankOperation(idx + 1);
    const val = sel => row.querySelector(sel)?.value ?? '';
    const num = (sel, fallback = 0) => {
      const n = Number(val(sel));
      return Number.isFinite(n) && n >= 0 ? n : fallback;
    };
    const checkedTools = [...row.querySelectorAll('input[data-op-tool-check]:checked')]
      .map(el => Number(el.value))
      .filter(n => Number.isInteger(n));
    const typedTools = parseTools(val('[data-op-field="tools"]'));
    const mergedTools = Array.from(new Set([...checkedTools, ...typedTools])).sort((a, b) => a - b);
    const jobSel = row.querySelector('[data-op-field="job_id"]');
    const jobId = jobSel ? jobSel.value : (prev.job_id || '');
    const selectedOpt = jobSel && jobSel.selectedIndex >= 0 ? jobSel.options[jobSel.selectedIndex] : null;
    const progName = jobId ? (selectedOpt?.dataset?.jobName || prev.program_name || '') : '';
    return {
      ...prev,
      order: idx + 1,
      name: val('[data-op-field="name"]') || `Op ${idx + 1}`,
      wcs: val('[data-op-field="wcs"]') || 'G54',
      workholding: val('[data-op-field="workholding"]'),
      stock_size_mm: [
        num('[data-op-field="stock_x"]', 0),
        num('[data-op-field="stock_y"]', 0),
        num('[data-op-field="stock_z"]', 0),
      ],
      required_tools: mergedTools,
      job_id: jobId,
      program_name: progName,
      probe_notes: val('[data-op-field="probe_notes"]'),
      notes: val('[data-op-field="notes"]'),
    };
  });
  return base;
}

function operationEditorRow(op, index, total, toolLibrary, jobs) {
  const selectedSet = new Set((op.required_tools || []).map(Number));
  const cribCutters = (toolLibrary || []).filter(t => t.number >= 1 && t.number <= 99).sort((a, b) => a.number - b.number);
  const cribNums = new Set(cribCutters.map(t => Number(t.number)));
  const extraTools = (op.required_tools || []).filter(n => !cribNums.has(Number(n))).join(', ');
  const size = op.stock_size_mm || [0, 0, 0];

  const cribPicker = cribCutters.length
    ? `<div class="sheet-crib-picker">
        <span class="sheet-crib-heading">Select cutters from Tool Library (${cribCutters.length})</span>
        <div class="sheet-crib-grid">
          ${cribCutters.map(t => `<label class="sheet-crib-chip" for="sheet-op-${index}-tool-${esc(t.number)}">
            <input id="sheet-op-${index}-tool-${esc(t.number)}" type="checkbox" data-op-tool-check value="${esc(t.number)}" ${selectedSet.has(Number(t.number)) ? 'checked' : ''}>
            <span><strong>T${esc(t.number)}</strong> ${esc(t.name)} <small class="mono">Ø${formatDiameter(t.diameter_mm || 0)}</small></span>
          </label>`).join('')}
        </div>
      </div>`
    : '';

  return `<div class="sheet-op-editor" data-sheet-op-row="${index}">
    <div class="sheet-op-editor-head">
      <strong>Operation ${index + 1}</strong>
      <div class="actions">
        ${index > 0 ? `<button type="button" class="quiet" data-action="move-sheet-op" data-index="${index}" data-dir="-1">Move up</button>` : ''}
        ${index < total - 1 ? `<button type="button" class="quiet" data-action="move-sheet-op" data-index="${index}" data-dir="1">Move down</button>` : ''}
        <button type="button" class="quiet" data-action="remove-sheet-op" data-index="${index}" ${total <= 1 ? 'disabled' : ''}>Remove</button>
      </div>
    </div>
    <div class="form-grid three">
      <div>
        <label for="sheet-op-${index}-name">Operation name</label>
        <input id="sheet-op-${index}-name" type="text" data-op-field="name" value="${esc(op.name || '')}" placeholder="e.g. Op 1 — Top" required>
      </div>
      <div>
        <label for="sheet-op-${index}-wcs">WCS</label>
        <select id="sheet-op-${index}-wcs" data-op-field="wcs">
          ${WCS_LIST.map(w => `<option value="${w}" ${(op.wcs || 'G54') === w ? 'selected' : ''}>${w}</option>`).join('')}
        </select>
      </div>
      <div>
        <label for="sheet-op-${index}-workholding">Workholding</label>
        <input id="sheet-op-${index}-workholding" type="text" data-op-field="workholding" value="${esc(op.workholding || '')}" placeholder="e.g. SMW Mod Vise / Soft Jaws">
      </div>
    </div>
    <div class="form-grid three">
      <div>
        <label for="sheet-op-${index}-stock-x">Width X (mm)</label>
        <input id="sheet-op-${index}-stock-x" type="number" min="0" max="1000" step="any" data-op-field="stock_x" value="${esc(size[0] ?? 0)}">
      </div>
      <div>
        <label for="sheet-op-${index}-stock-y">Length Y (mm)</label>
        <input id="sheet-op-${index}-stock-y" type="number" min="0" max="1000" step="any" data-op-field="stock_y" value="${esc(size[1] ?? 0)}">
      </div>
      <div>
        <label for="sheet-op-${index}-stock-z">Height Z (mm)</label>
        <input id="sheet-op-${index}-stock-z" type="number" min="0" max="1000" step="any" data-op-field="stock_z" value="${esc(size[2] ?? 0)}">
      </div>
    </div>
    ${cribPicker}
    <div class="form-grid three">
      <div>
        <label for="sheet-op-${index}-tools">${cribCutters.length ? 'Additional tool # (optional)' : 'Required tools (comma-separated #)'}</label>
        <input id="sheet-op-${index}-tools" type="text" data-op-field="tools" value="${esc(cribCutters.length ? extraTools : (op.required_tools || []).join(', '))}" placeholder="e.g. 1, 11, 32">
      </div>
      <div>
        <label for="sheet-op-${index}-job-id">Linked job</label>
        <select id="sheet-op-${index}-job-id" data-op-field="job_id">
          <option value="">No linked job</option>
          ${(jobs || []).map(j => `<option value="${esc(j.id)}" data-job-name="${esc(j.name || j.id)}" ${op.job_id === j.id ? 'selected' : ''}>${esc(j.name || j.id)} (${esc(j.state)})</option>`).join('')}
        </select>
      </div>
      <div>
        <label for="sheet-op-${index}-probe-notes">Probe notes</label>
        <input id="sheet-op-${index}-probe-notes" type="text" data-op-field="probe_notes" value="${esc(op.probe_notes || '')}" placeholder="e.g. Front-left corner &amp; top">
      </div>
    </div>
    <div class="field">
      <label for="sheet-op-${index}-notes">Operation / flip notes</label>
      <input id="sheet-op-${index}-notes" type="text" data-op-field="notes" value="${esc(op.notes || '')}" placeholder="Flip 180° around X, Op 2 Z offset, parallel height, or tool notes">
    </div>
  </div>`;
}

function sheetEditor(draft, toolLibrary, jobs) {
  if (!draft) return '';
  const ops = draft.operations?.length ? draft.operations : [blankOperation(1)];
  const editing = !!draft.id;
  return `<section class="panel sheet-editor-panel">
    <div class="panel-head">
      <h2>${editing ? 'Edit setup sheet' : 'New setup sheet'}</h2>
      <button type="button" class="quiet" data-action="cancel-setup-sheet">Cancel</button>
    </div>
    <form id="setup-sheet-form">
      <div class="form-grid three">
        <div>
          <label for="sheet-name">Part name</label>
          <input id="sheet-name" name="name" type="text" maxlength="120" value="${esc(draft.name || '')}" placeholder="e.g. Bearing Bracket" required>
        </div>
        <div>
          <label for="sheet-part-number">Part number</label>
          <input id="sheet-part-number" name="part_number" type="text" maxlength="80" value="${esc(draft.part_number || '')}" placeholder="e.g. BRK-042-B">
        </div>
        <div>
          <label for="sheet-material">Material</label>
          <input id="sheet-material" name="material" type="text" maxlength="80" value="${esc(draft.material || '')}" placeholder="e.g. 6061-T6 Aluminum">
        </div>
      </div>
      <div class="field">
        <label for="sheet-notes">Setup sheet notes</label>
        <input id="sheet-notes" name="notes" type="text" maxlength="2000" value="${esc(draft.notes || '')}" placeholder="General notes, revision, tolerances">
      </div>
      <div class="sheet-ops-header">
        <h3>Ordered operations</h3>
        <button type="button" class="secondary" data-action="add-sheet-op">Add operation</button>
      </div>
      <div class="sheet-ops-editor-list">
        ${ops.map((op, i) => operationEditorRow(op, i, ops.length, toolLibrary, jobs)).join('')}
      </div>
      <div class="actions section-space">
        <button type="submit">${editing ? 'Save changes' : 'Create setup sheet'}</button>
        <button type="button" class="secondary" data-action="cancel-setup-sheet">Cancel</button>
      </div>
    </form>
  </section>`;
}

function opActions(sheetId, op) {
  const sid = esc(sheetId);
  const oid = esc(op.id);
  const st = op.status || 'pending';
  if (st === 'pending') {
    return `<button type="button" data-action="set-sheet-op-status" data-sheet-id="${sid}" data-op-id="${oid}" data-status="in_progress">Start op</button>
      <button type="button" class="quiet" data-action="set-sheet-op-status" data-sheet-id="${sid}" data-op-id="${oid}" data-status="skipped">Skip</button>`;
  }
  if (st === 'in_progress') {
    return `<button type="button" data-action="set-sheet-op-status" data-sheet-id="${sid}" data-op-id="${oid}" data-status="completed">Mark completed</button>
      <button type="button" class="secondary" data-action="set-sheet-op-status" data-sheet-id="${sid}" data-op-id="${oid}" data-status="pending">Reset</button>
      <button type="button" class="quiet" data-action="set-sheet-op-status" data-sheet-id="${sid}" data-op-id="${oid}" data-status="skipped">Skip</button>`;
  }
  return `<button type="button" class="secondary" data-action="set-sheet-op-status" data-sheet-id="${sid}" data-op-id="${oid}" data-status="pending">Reopen</button>`;
}

function operationCard(sheetId, op, jobs, toolLibrary, fmt) {
  const meta = STATUS_META[op.status] || STATUS_META.pending;
  const hasStock = Array.isArray(op.stock_size_mm) && op.stock_size_mm.every(v => Number(v) > 0);
  const stock = hasStock
    ? `${fmt(op.stock_size_mm[0], 1)} × ${fmt(op.stock_size_mm[1], 1)} × ${fmt(op.stock_size_mm[2], 1)} mm`
    : 'Not specified';
  const toolBadges = op.required_tools?.length
    ? op.required_tools.map(n => {
        const def = findLibraryTool(n, toolLibrary);
        const tloTag = def?.last_measured_tlo_mm != null ? ' · TLO ✓' : '';
        return `<span class="badge ${def ? '' : 'warn'}">${esc(toolShortLabel(n, toolLibrary))}${tloTag}</span>`;
      }).join(' ')
    : '<span class="fine">None listed</span>';
  const linkedJob = op.job_id ? (jobs || []).find(j => j.id === op.job_id) : null;
  const jobLabel = op.program_name || linkedJob?.name || op.job_id || '';
  const sid = esc(sheetId);
  const oid = esc(op.id);

  return `<div class="setup-op-card status-${esc(op.status || 'pending')}">
    <div class="setup-op-head">
      <div class="setup-op-title">
        <span class="setup-op-order">Op ${esc(op.order)}</span>
        <h3>${esc(op.name)}</h3>
        <span class="badge ${meta.badge}">${esc(meta.label)}</span>
        <span class="badge neutral">${esc(op.wcs || 'G54')}</span>
      </div>
      <div class="actions">${opActions(sheetId, op)}</div>
    </div>
    <dl class="setup-op-meta">
      <div><dt>Workholding</dt><dd>${esc(op.workholding || '—')}</dd></div>
      <div><dt>Stock XYZ</dt><dd class="mono">${esc(stock)}</dd></div>
      <div><dt>Linked job</dt><dd class="mono">${esc(jobLabel || 'Unlinked')}${linkedJob ? ` · ${esc(linkedJob.state)}` : ''}</dd></div>
    </dl>
    <div class="setup-op-tools-row">${toolBadges}</div>
    ${op.probe_notes ? `<p class="setup-op-note"><strong>Probe:</strong> ${esc(op.probe_notes)}</p>` : ''}
    ${op.notes ? `<p class="setup-op-note"><strong>Notes:</strong> ${esc(op.notes)}</p>` : ''}
    <div class="actions setup-op-exec-bar">
      ${hasStock ? `<button type="button" class="secondary" data-action="push-op-stock" data-stock-x="${esc(op.stock_size_mm[0])}" data-stock-y="${esc(op.stock_size_mm[1])}" data-stock-z="${esc(op.stock_size_mm[2])}">Push Stock to Setup</button>` : ''}
      <a class="button secondary" href="#setup?tab=probe&amp;wcs=${encodeURIComponent(op.wcs || 'G54')}">Probe ${esc(op.wcs || 'G54')} →</a>
      <a class="button secondary" href="#prepare?tab=sim${op.order > 1 ? '&amp;simtab=op2' : ''}${op.job_id ? '&amp;job=' + encodeURIComponent(op.job_id) : ''}">Simulate ${op.order > 1 ? 'Op 2 Flip' : 'Cut'} →</a>
      ${linkedJob?.state === 'ready' ? `<button type="button" data-action="review-job" data-id="${esc(linkedJob.id)}">Review &amp; Run Job →</button>` : ''}
    </div>
    <details class="setup-op-update">
      <summary>Link job or edit op notes</summary>
      <form class="setup-op-link-form" data-sheet-id="${sid}" data-op-id="${oid}" data-status="${esc(op.status || 'pending')}">
        <div class="form-grid">
          <div>
            <label for="op-link-${esc(String(sheetId).replace(/[^a-zA-Z0-9_-]/g, '_'))}-${esc(String(op.id || op.order).replace(/[^a-zA-Z0-9_-]/g, '_'))}-job">Job</label>
            <select id="op-link-${esc(String(sheetId).replace(/[^a-zA-Z0-9_-]/g, '_'))}-${esc(String(op.id || op.order).replace(/[^a-zA-Z0-9_-]/g, '_'))}-job" name="job_id">
              <option value="">No linked job</option>
              ${(jobs || []).map(j => `<option value="${esc(j.id)}" ${op.job_id === j.id ? 'selected' : ''}>${esc(j.name || j.id)} (${esc(j.state)})</option>`).join('')}
            </select>
          </div>
          <div>
            <label for="op-link-${esc(String(sheetId).replace(/[^a-zA-Z0-9_-]/g, '_'))}-${esc(String(op.id || op.order).replace(/[^a-zA-Z0-9_-]/g, '_'))}-notes">Notes</label>
            <input id="op-link-${esc(String(sheetId).replace(/[^a-zA-Z0-9_-]/g, '_'))}-${esc(String(op.id || op.order).replace(/[^a-zA-Z0-9_-]/g, '_'))}-notes" type="text" name="notes" value="${esc(op.notes || '')}" placeholder="Op notes">
          </div>
        </div>
        <div class="actions"><button type="submit" class="secondary">Update operation</button></div>
      </form>
    </details>
  </div>`;
}

function sheetCard(sheet, state, fmt, date) {
  const ops = sheet.operations || [];
  const doneCount = ops.filter(o => o.status === 'completed').length;
  const id = esc(sheet.id);
  const linkedFai = (state.faiReports || []).filter(r => r.setup_sheet_id === sheet.id || (sheet.part_number && r.part_number === sheet.part_number));
  const linkedFaiPlans = (state.faiPlans || []).filter(p => p.setup_sheet_id === sheet.id || (sheet.part_number && p.part_number === sheet.part_number));
  const linkedVision = (state.visionCheckpoints || []).filter(c => c.setup_sheet_id === sheet.id);
  const firstPlanFeats = linkedFaiPlans[0]?.features?.length || 0;
  const planLinkLabel = linkedFaiPlans.length > 1
    ? `${linkedFaiPlans.length} FAI plans ready →`
    : `FAI plan ready (${firstPlanFeats} feature${firstPlanFeats === 1 ? '' : 's'}) →`;
  const linkedSummary = (linkedFai.length || linkedFaiPlans.length || linkedVision.length)
    ? `<div class="setup-sheet-links fine">
        ${linkedFaiPlans.length ? `<a class="badge good" href="#inspect?tab=metrology">${esc(planLinkLabel)}</a>` : ''}
        ${linkedFai.length ? `<a class="badge ${linkedFai[0].passed ? 'good' : 'bad'}" href="#inspect?tab=metrology">FAI: ${linkedFai.length} report${linkedFai.length === 1 ? '' : 's'} (${linkedFai[0].passed ? 'Pass' : 'Fail'})</a>` : ''}
        ${linkedVision.length ? `<span class="badge neutral">Vision checkpoints: ${linkedVision.length}</span>` : ''}
      </div>`
    : '';
  return `<section class="panel setup-sheet-card">
    <div class="panel-head">
      <div class="setup-sheet-heading">
        <h2>${esc(sheet.name)}</h2>
        <div class="setup-sheet-tags">
          ${sheet.part_number ? `<span class="badge neutral">${esc(sheet.part_number)}</span>` : ''}
          ${sheet.material ? `<span class="badge neutral">${esc(sheet.material)}</span>` : ''}
          <span class="badge ${doneCount === ops.length && ops.length > 0 ? '' : 'warn'}">${doneCount} / ${ops.length} completed</span>
        </div>
      </div>
      <div class="actions">
        <button type="button" class="secondary" data-action="edit-setup-sheet" data-id="${id}">Edit</button>
        <button type="button" class="danger" data-action="delete-setup-sheet" data-id="${id}">Delete</button>
      </div>
    </div>
    ${sheet.notes ? `<p>${esc(sheet.notes)}</p>` : ''}
    ${linkedSummary}
    <div class="setup-ops-list">
      ${ops.length ? ops.map(op => operationCard(sheet.id, op, state.jobs, state.toolLibrary, fmt)).join('') : '<p class="fine">No operations defined yet.</p>'}
    </div>
    <p class="fine section-space">Updated ${esc(date(sheet.updated_at))}</p>
  </section>`;
}

export function setupSheetsView(state, {fmt, date}) {
  const sheets = state.setupSheets || [];
  const editor = sheetEditor(state.setupSheetDraft, state.toolLibrary, state.jobs);
  const listHtml = sheets.length
    ? sheets.map(s => sheetCard(s, state, fmt, date)).join('')
    : `<section class="panel"><div class="empty"><strong>No setup sheets yet</strong>Create a multi-operation setup sheet to track workholding, WCS offsets, required cutters, and op completion across flips.</div></section>`;

  return `<div class="setup-sheets-console">
    <div class="setup-sheets-bar">
      <p>Organize multi-operation parts, select cutters from your Tool Library, push stock to Setup, and launch linked jobs.</p>
      ${state.setupSheetDraft ? '' : '<button type="button" data-action="new-setup-sheet">New setup sheet</button>'}
    </div>
    ${editor}
    ${listHtml}
  </div>`;
}
