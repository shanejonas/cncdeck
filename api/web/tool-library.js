const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

const TOOL_KINDS = [
  ['endmill', 'Flat endmill'],
  ['ballnose', 'Ballnose'],
  ['chamfer', 'Chamfer mill'],
  ['drill', 'Drill'],
  ['facemill', 'Facemill'],
  ['vbit', 'V-bit'],
  ['engraver', 'Engraver'],
  ['threadmill', 'Threadmill'],
  ['probe_3d', '3D Probe'],
  ['probe_z', 'Wired Z probe'],
];

const TOOL_MATERIALS = [
  ['', 'Unspecified'],
  ['carbide', 'Carbide'],
  ['hss', 'HSS'],
  ['diamond', 'Diamond'],
  ['steel', 'Steel'],
  ['ceramic', 'Ceramic'],
];

export function blankToolDefinition(nextNumber = 1) {
  return {
    number: nextNumber,
    name: '',
    kind: 'endmill',
    diameter_mm: 3.175,
    flute_length_mm: 12,
    stickout_mm: 20,
    flutes: 2,
    corner_radius_mm: 0,
    pitch_mm: 0,
    pitch_min_mm: 0,
    tip_angle_deg: 0,
    single_form: false,
    holder_diameter_mm: 16,
    holder_length_mm: 30,
    material: 'carbide',
    notes: '',
  };
}

function formatCutTime(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return '0m';
  const total = Math.round(seconds);
  if (total < 60) return `${total}s`;
  const mins = Math.floor(total / 60);
  if (mins < 60) return `${mins}m ${total % 60}s`;
  const hrs = Math.floor(mins / 60);
  return `${hrs}h ${mins % 60}m`;
}

function toolLabel(number) {
  if (number === 0) return 'T0 (Probe)';
  if (number === 999990) return 'T999990 (3D)';
  return `T${number}`;
}

function kindLabel(kind) {
  return TOOL_KINDS.find(([id]) => id === kind)?.[1] || kind || '—';
}

function toolEditorForm(draft) {
  if (!draft) return '';
  const editing = !!draft._editing;
  const openThreadFields = draft.kind === 'threadmill' || draft.kind === 'chamfer' || draft.kind === 'vbit' || draft.kind === 'drill' || Number(draft.pitch_mm) > 0 || Number(draft.tip_angle_deg) > 0 || !!draft.single_form;
  return `<form id="tool-library-form" class="tool-library-form">
    <div class="panel-head">
      <h3>${editing ? `Edit ${toolLabel(draft.number)}` : 'Add tool to library'}</h3>
      <button type="button" class="quiet" data-action="cancel-tool-edit">Cancel</button>
    </div>
    <div class="form-grid three">
      <div>
        <label for="tl-number">Tool # (0, 1–99, 999990)</label>
        <input id="tl-number" name="number" type="number" step="1" min="0" max="999990" value="${esc(draft.number)}" ${editing ? 'readonly' : ''} required>
      </div>
      <div>
        <label for="tl-name">Tool name</label>
        <input id="tl-name" name="name" type="text" maxlength="80" value="${esc(draft.name || '')}" placeholder="e.g. 1/8&quot; 2F Carbide Endmill" required>
      </div>
      <div>
        <label for="tl-kind">Kind</label>
        <select id="tl-kind" name="kind">
          ${TOOL_KINDS.map(([id, label]) => `<option value="${id}" ${draft.kind === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}
        </select>
      </div>
    </div>
    <div class="form-grid three">
      <div>
        <label for="tl-diameter">Diameter (mm)</label>
        <input id="tl-diameter" name="diameter_mm" type="number" min="0.05" max="50" step="any" value="${esc(draft.diameter_mm)}" required>
      </div>
      <div>
        <label for="tl-flute-length">Flute length (mm)</label>
        <input id="tl-flute-length" name="flute_length_mm" type="number" min="0" max="100" step="any" value="${esc(draft.flute_length_mm)}" required>
      </div>
      <div>
        <label for="tl-stickout">Stickout (mm)</label>
        <input id="tl-stickout" name="stickout_mm" type="number" min="0.5" max="150" step="any" value="${esc(draft.stickout_mm)}" required>
      </div>
    </div>
    <div class="form-grid three">
      <div>
        <label for="tl-flutes">Flutes</label>
        <input id="tl-flutes" name="flutes" type="number" min="0" max="12" step="1" value="${esc(draft.flutes)}" required>
      </div>
      <div>
        <label for="tl-corner-radius">Corner radius (mm)</label>
        <input id="tl-corner-radius" name="corner_radius_mm" type="number" min="0" max="25" step="any" value="${esc(draft.corner_radius_mm)}" required>
      </div>
      <div>
        <label for="tl-material">Material</label>
        <select id="tl-material" name="material">
          ${TOOL_MATERIALS.map(([id, label]) => `<option value="${id}" ${(draft.material || '') === id ? 'selected' : ''}>${esc(label)}</option>`).join('')}
        </select>
      </div>
    </div>
    <details id="tl-threadmill-details" class="tl-advanced-details" ${openThreadFields ? 'open' : ''}>
      <summary>Threadmill &amp; tip-angle geometry (optional)</summary>
      <div class="form-grid three">
        <div>
          <label for="tl-pitch-mm">Thread pitch (mm)</label>
          <input id="tl-pitch-mm" name="pitch_mm" type="number" min="0" max="25" step="any" value="${esc(draft.pitch_mm ?? 0)}" placeholder="e.g. 1.0">
        </div>
        <div>
          <label for="tl-pitch-min-mm">Min pitch (mm)</label>
          <input id="tl-pitch-min-mm" name="pitch_min_mm" type="number" min="0" max="25" step="any" value="${esc(draft.pitch_min_mm ?? 0)}" placeholder="e.g. 0.5">
        </div>
        <div>
          <label for="tl-tip-angle">Tip / thread angle (°)</label>
          <input id="tl-tip-angle" name="tip_angle_deg" type="number" min="0" max="180" step="any" value="${esc(draft.tip_angle_deg ?? 0)}" placeholder="60° thread / 90° V / 118° drill">
        </div>
      </div>
      <label class="inline-check">
        <input id="tl-single-form" name="single_form" type="checkbox" ${draft.single_form ? 'checked' : ''}>
        <span>Single-form threadmill (supports pitch range pitch_min_mm–pitch_mm)</span>
      </label>
    </details>
    <div class="form-grid three">
      <div>
        <label for="tl-holder-dia">Holder diameter (mm)</label>
        <input id="tl-holder-dia" name="holder_diameter_mm" type="number" min="1" max="80" step="any" value="${esc(draft.holder_diameter_mm)}" required>
      </div>
      <div>
        <label for="tl-holder-len">Holder length (mm)</label>
        <input id="tl-holder-len" name="holder_length_mm" type="number" min="1" max="150" step="any" value="${esc(draft.holder_length_mm)}" required>
      </div>
      <div>
        <label for="tl-notes">Notes</label>
        <input id="tl-notes" name="notes" type="text" maxlength="500" value="${esc(draft.notes || '')}" placeholder="Coating, collet size, speeds">
      </div>
    </div>
    <div class="actions">
      <button type="submit">Save tool</button>
      <button type="button" class="secondary" data-action="cancel-tool-edit">Cancel</button>
    </div>
  </form>`;
}

const IMPORT_FORMAT_LABELS = {
  'cncdeck-json': 'CNCdeck JSON',
  'camcraft-tools': 'CamCraft .camtools',
  fusion360: 'Fusion 360 .tools',
  'fusion360-tools': 'Fusion 360 .tools',
  'fusion360-json': 'Fusion 360 .tools',
  'fusion360-zip': 'Fusion 360 .tools',
  csv: 'CSV',
};

function toolImportResultBox(result) {
  if (!result) return '';
  const formatLabel = IMPORT_FORMAT_LABELS[result.format] || result.format || 'file';
  const imported = Number(result.imported || 0);
  const created = Number(result.created || 0);
  const updated = Number(result.updated || 0);
  const skipped = Number(result.skipped || 0);
  const deleted = Number(result.deleted || 0);
  const counts = [`${created} created`, `${updated} updated`, `${skipped} skipped`];
  if (deleted > 0) counts.push(`${deleted} deleted`);
  const warnings = Array.isArray(result.warnings) ? result.warnings : [];
  const warningHtml = warnings.length
    ? `<ul class="bullet-list">${warnings.map(w => `<li>${esc(w)}</li>`).join('')}</ul>`
    : '';
  return `<div id="tl-import-result" class="result tl-import-result${warnings.length ? ' has-warnings' : ''}">
    <div class="tl-import-result-head">
      <strong>Imported ${esc(imported)} tool${imported === 1 ? '' : 's'}</strong>
      <span class="badge neutral">${esc(formatLabel)}</span>
    </div>
    <p class="fine tl-import-counts">${esc(counts.join(' · '))}</p>
    ${warningHtml}
  </div>`;
}

export function toolLibraryPanel(state, {fmt, date}) {
  const tools = state.toolLibrary || [];
  const rows = tools.map(t => {
    const canDelete = t.number >= 1 && t.number <= 99;
    const tlo = t.last_measured_tlo_mm != null
      ? `<span class="mono">${fmt(t.last_measured_tlo_mm, 3)} mm</span>${t.last_calibrated_at ? `<span class="job-subline">${esc(date(t.last_calibrated_at))}</span>` : ''}`
      : '<span class="fine">Uncalibrated</span>';
    const geometry = `Ø${fmt(t.diameter_mm, 2)} · L${fmt(t.stickout_mm, 1)} mm` +
      (t.flutes ? ` · ${t.flutes}F` : '') +
      (t.corner_radius_mm > 0 ? ` · R${fmt(t.corner_radius_mm, 2)}` : '') +
      (t.pitch_mm > 0 ? ` · P${t.pitch_min_mm > 0 ? fmt(t.pitch_min_mm, 2) + '–' : ''}${fmt(t.pitch_mm, 2)}` : '') +
      (t.tip_angle_deg > 0 ? ` · ${fmt(t.tip_angle_deg, 0)}°` : '') +
      (t.single_form ? ' · 1-form' : '');
    const holder = `Ø${fmt(t.holder_diameter_mm, 1)} × ${fmt(t.holder_length_mm, 1)} mm`;
    const usage = `${formatCutTime(t.usage_seconds)} · ${t.job_count || 0} jobs`;
    return `<tr>
      <td class="mono"><strong>${esc(toolLabel(t.number))}</strong></td>
      <td>
        <strong>${esc(t.name)}</strong>
        <span class="job-subline">${esc(kindLabel(t.kind))}${t.material ? ' · ' + esc(t.material) : ''}</span>
        ${t.notes ? `<span class="job-subline">${esc(t.notes)}</span>` : ''}
      </td>
      <td class="mono">${esc(geometry)}</td>
      <td class="mono">${esc(holder)}</td>
      <td>${tlo}</td>
      <td class="mono">${esc(usage)}</td>
      <td>
        <div class="actions">
          <button type="button" class="secondary" data-action="edit-tool-def" data-tool-number="${esc(t.number)}">Edit</button>
          ${canDelete ? `<button type="button" class="danger" data-action="delete-tool-def" data-tool-number="${esc(t.number)}">Delete</button>` : ''}
        </div>
      </td>
    </tr>`;
  }).join('');

  const importOpen = !!state.toolImportOpen || !!state.toolImportResult;
  const autoAssign = state.toolImportAutoAssign !== false;
  const importPanel = `<details id="tool-import-panel" class="tl-import-panel"${importOpen ? ' open' : ''}>
    <summary>Import &amp; export tools (JSON, .camtools, Fusion 360 .tools, CSV)</summary>
    <div class="tl-import-body">
      <div class="form-grid three">
        <div>
          <label for="tl-import-file">Tool library file</label>
          <input id="tl-import-file" type="file" accept=".json,.camtools,.tools,.csv">
        </div>
        <div>
          <label for="tl-import-mode">Import mode</label>
          <select id="tl-import-mode">
            <option value="merge">Merge (update matching numbers)</option>
            <option value="skip_existing">Skip existing numbers</option>
            <option value="replace">Replace all cutters (T1–T99)</option>
          </select>
        </div>
        <div>
          <label for="tl-import-numbering">Tool numbering</label>
          <select id="tl-import-numbering">
            <option value="preserve">Keep file tool numbers</option>
            <option value="by_kind">Organize by kind (T1–T99 decades)</option>
            <option value="sequential">Sequential from #1</option>
          </select>
        </div>
      </div>
      <label class="inline-check">
        <input id="tl-import-auto-assign" type="checkbox"${autoAssign ? ' checked' : ''}>
        <span>Auto-assign missing or duplicate numbers</span>
      </label>
      <div class="actions tl-import-actions">
        <button type="button" data-action="import-tool-library">Import file</button>
        <button type="button" class="secondary" data-action="export-tool-library" data-format="json">Export JSON</button>
        <button type="button" class="secondary" data-action="export-tool-library" data-format="camtools">Export .camtools</button>
        <button type="button" class="secondary" data-action="export-tool-library" data-format="csv">Export CSV</button>
      </div>
      ${toolImportResultBox(state.toolImportResult)}
    </div>
  </details>`;

  const tableHtml = tools.length
    ? `<div class="table-wrap"><table>
        <thead><tr><th>Tool</th><th>Name &amp; kind</th><th>Cutter</th><th>Holder</th><th>Last TLO</th><th>Usage</th><th>Actions</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div>`
    : `<div class="empty"><strong>No tools in library</strong>Add cutters to populate clearance envelopes and track measured TLO and cut time.</div>`;

  return `<section class="panel tool-library-panel section-space">
    <div class="panel-head">
      <h2>Tool library (Crib)</h2>
      <button type="button" data-action="new-tool-def">Add tool</button>
    </div>
    <p>Stored cutter and probe geometry feeds automatic job review clearance envelopes and records TLO history.</p>
    ${importPanel}
    ${toolEditorForm(state.toolDraft)}
    ${tableHtml}
  </section>`;
}
