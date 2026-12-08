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

export function blankOperation(order = 1) {
  return {
    id: '',
    order,
    name: order === 1 ? 'Op 1' : `Op ${order}`,
    workholding: '',
    wcs: 'G54',
    stock_size_mm: [100, 50, 20],
    required_tools: [],
    probe_notes: '',
    job_id: '',
    program_name: '',
    status: 'pending',
    notes: '',
  };
}

export function blankSetupSheet() {
  return {
    id: '',
    name: '',
    part_number: '',
    material: '',
    notes: '',
    operations: [blankOperation(1)],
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
      required_tools: parseTools(val('[data-op-field="tools"]')),
      probe_notes: val('[data-op-field="probe_notes"]'),
      notes: val('[data-op-field="notes"]'),
    };
  });
  return base;
}

function operationEditorRow(op, index, total) {
  const tools = (op.required_tools || []).join(', ');
  const size = op.stock_size_mm || [0, 0, 0];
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
        <label>Operation name</label>
        <input type="text" data-op-field="name" value="${esc(op.name || '')}" placeholder="e.g. Op 1 — Top" required>
      </div>
      <div>
        <label>WCS</label>
        <select data-op-field="wcs">
          ${WCS_LIST.map(w => `<option value="${w}" ${(op.wcs || 'G54') === w ? 'selected' : ''}>${w}</option>`).join('')}
        </select>
      </div>
      <div>
        <label>Workholding</label>
        <input type="text" data-op-field="workholding" value="${esc(op.workholding || '')}" placeholder="e.g. SMW Mod Vise">
      </div>
    </div>
    <div class="form-grid three">
      <div>
        <label>Stock X (mm)</label>
        <input type="number" min="0" max="1000" step="0.1" data-op-field="stock_x" value="${esc(size[0] ?? 0)}">
      </div>
      <div>
        <label>Stock Y (mm)</label>
        <input type="number" min="0" max="1000" step="0.1" data-op-field="stock_y" value="${esc(size[1] ?? 0)}">
      </div>
      <div>
        <label>Stock Z (mm)</label>
        <input type="number" min="0" max="1000" step="0.1" data-op-field="stock_z" value="${esc(size[2] ?? 0)}">
      </div>
    </div>
    <div class="form-grid">
      <div>
        <label>Required tools (comma-separated #)</label>
        <input type="text" data-op-field="tools" value="${esc(tools)}" placeholder="e.g. 1, 3, 6">
      </div>
      <div>
        <label>Probe notes</label>
        <input type="text" data-op-field="probe_notes" value="${esc(op.probe_notes || '')}" placeholder="e.g. Front-left corner &amp; top">
      </div>
    </div>
    <div class="field">
      <label>Operation notes</label>
      <input type="text" data-op-field="notes" value="${esc(op.notes || '')}" placeholder="Flip orientation, parallel height, or tool notes">
    </div>
  </div>`;
}

function sheetEditor(draft) {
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
        ${ops.map((op, i) => operationEditorRow(op, i, ops.length)).join('')}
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

function operationCard(sheetId, op, jobs, fmt) {
  const meta = STATUS_META[op.status] || STATUS_META.pending;
  const stock = Array.isArray(op.stock_size_mm) && op.stock_size_mm.some(v => v > 0)
    ? `${fmt(op.stock_size_mm[0], 1)} × ${fmt(op.stock_size_mm[1], 1)} × ${fmt(op.stock_size_mm[2], 1)} mm`
    : 'Not specified';
  const tools = op.required_tools?.length ? op.required_tools.map(t => `T${t}`).join(', ') : 'None listed';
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
      <div><dt>Tools</dt><dd class="mono">${esc(tools)}</dd></div>
      <div><dt>Linked job</dt><dd class="mono">${esc(jobLabel || 'Unlinked')}</dd></div>
    </dl>
    ${op.probe_notes ? `<p class="setup-op-note"><strong>Probe:</strong> ${esc(op.probe_notes)}</p>` : ''}
    ${op.notes ? `<p class="setup-op-note"><strong>Notes:</strong> ${esc(op.notes)}</p>` : ''}
    <details class="setup-op-update">
      <summary>Link job or edit op notes</summary>
      <form class="setup-op-link-form" data-sheet-id="${sid}" data-op-id="${oid}" data-status="${esc(op.status || 'pending')}">
        <div class="form-grid">
          <div>
            <label>Job</label>
            <select name="job_id">
              <option value="">No linked job</option>
              ${(jobs || []).map(j => `<option value="${esc(j.id)}" ${op.job_id === j.id ? 'selected' : ''}>${esc(j.name || j.id)} (${esc(j.state)})</option>`).join('')}
            </select>
          </div>
          <div>
            <label>Notes</label>
            <input type="text" name="notes" value="${esc(op.notes || '')}" placeholder="Op notes">
          </div>
        </div>
        <div class="actions"><button type="submit" class="secondary">Update operation</button></div>
      </form>
    </details>
  </div>`;
}

function sheetCard(sheet, jobs, fmt, date) {
  const ops = sheet.operations || [];
  const doneCount = ops.filter(o => o.status === 'completed').length;
  const id = esc(sheet.id);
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
    <div class="setup-ops-list">
      ${ops.length ? ops.map(op => operationCard(sheet.id, op, jobs, fmt)).join('') : '<p class="fine">No operations defined yet.</p>'}
    </div>
    <p class="fine section-space">Updated ${esc(date(sheet.updated_at))}</p>
  </section>`;
}

export function setupSheetsView(state, {fmt, date}) {
  const sheets = state.setupSheets || [];
  const editor = sheetEditor(state.setupSheetDraft);
  const listHtml = sheets.length
    ? sheets.map(s => sheetCard(s, state.jobs, fmt, date)).join('')
    : `<section class="panel"><div class="empty"><strong>No setup sheets yet</strong>Create a multi-operation setup sheet to track workholding, WCS offsets, required cutters, and op completion across flips.</div></section>`;

  return `<div class="setup-sheets-console">
    <div class="setup-sheets-bar">
      <p>Organize multi-operation parts, workholding, WCS offsets, and linked jobs.</p>
      <button type="button" data-action="new-setup-sheet">New setup sheet</button>
    </div>
    ${editor}
    ${listHtml}
  </div>`;
}
