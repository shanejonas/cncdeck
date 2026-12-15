import { sentenceCase } from './machining.js';

const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
}[c]));

export const AUTONOMY_TIERS = [
  {
    id: 'observe',
    label: 'Observe',
    short: 'Read-only',
    detail: 'Agents can read telemetry, inspect programs, and query setup state. Proposals and motion are disabled.',
  },
  {
    id: 'propose',
    label: 'Propose',
    short: 'Operator approval',
    detail: 'Agents can plan and submit proposals to the approval inbox. Every machine action waits for operator sign-off.',
  },
  {
    id: 'supervised_probe',
    label: 'Supervised Probe',
    short: 'Probing + small jogs',
    detail: 'Agents may execute reviewed probe routines and jog moves up to the configured step limit. Jobs and WCS writes require approval.',
  },
  {
    id: 'supervised_run',
    label: 'Supervised Run',
    short: 'Reviewed jobs + WCS',
    detail: 'Agents may execute reviewed probes, WCS origin updates, and reviewed jobs. Tool changes and firmware remain operator-approved.',
  },
  {
    id: 'autonomous',
    label: 'Autonomous',
    short: 'Live hardware',
    detail: 'Agents may execute probing, WCS updates, tool-change staging, Digital-Twin-checked jobs, overrides, and MDI on live hardware without approval prompts. Physical tool swaps and firmware remain human-gated, and any alarm, halt, or disconnect automatically drops back to Supervised Run.',
  },
  {
    id: 'autonomous_sim',
    label: 'Autonomous Sim',
    short: 'Simulator only',
    detail: 'Allows automated execution across supported actions in the software simulator without approval prompts.',
    simulatorOnly: true,
  },
];

export function autonomyLevelLabel(level) {
  return AUTONOMY_TIERS.find(t => t.id === level)?.label || level || '—';
}

function stateBadgeClass(proposalState) {
  if (proposalState === 'completed' || proposalState === 'approved') return '';
  if (proposalState === 'pending' || proposalState === 'executing') return 'warn';
  if (proposalState === 'failed') return 'bad';
  return 'neutral';
}

function formatRemaining(expiresAt) {
  if (!expiresAt) return '';
  const diffMs = Date.parse(expiresAt) - Date.now();
  if (!Number.isFinite(diffMs)) return '';
  if (diffMs <= 0) return 'Expired';
  const totalSec = Math.floor(diffMs / 1000);
  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;
  if (mins >= 60) {
    const hrs = Math.floor(mins / 60);
    return `Expires in ${hrs}h ${mins % 60}m`;
  }
  if (mins > 0) return `Expires in ${mins}m ${String(secs).padStart(2, '0')}s`;
  return `Expires in ${secs}s`;
}

function prettyJson(value) {
  if (value == null || value === '') return '';
  if (typeof value === 'string') {
    try { return JSON.stringify(JSON.parse(value), null, 2); } catch { return value; }
  }
  return JSON.stringify(value, null, 2);
}

export function updateApprovalBadge(approvals) {
  const count = (approvals || []).filter(p => p.state === 'pending').length;
  const badge = document.getElementById('approval-badge');
  if (badge) {
    badge.textContent = String(count);
    badge.hidden = count === 0;
  }
  const topBtn = document.getElementById('topbar-approvals-btn');
  const topCount = document.getElementById('topbar-approvals-count');
  if (topCount) topCount.textContent = String(count);
  if (topBtn) topBtn.hidden = count === 0;
}

export function approvalDrawerBody(approvals, date, pendingAction = null) {
  const pending = (approvals || []).filter(p => p.state === 'pending');
  if (!pending.length) {
    return '<div class="empty"><strong>No pending approvals</strong>Agent proposals requiring operator sign-off appear here.</div>';
  }
  return `<div class="approval-list">${pending.map(p => pendingCard(p, date, pendingAction)).join('')}</div>`;
}

function autonomyBadgeClass(level) {
  if (level === 'observe') return 'neutral';
  if (level === 'propose') return 'warn';
  if (level === 'autonomous') return 'bad';
  return '';
}

export function updateAutonomyPill(policy) {
  const pill = document.getElementById('autonomy-pill');
  if (!pill) return;
  if (!policy?.level) {
    pill.hidden = true;
    return;
  }
  pill.hidden = false;
  pill.textContent = `Agent: ${autonomyLevelLabel(policy.level)}`;
  pill.className = `badge autonomy-pill ${autonomyBadgeClass(policy.level)}`.trim();
}

function activityStatusBadge(status) {
  if (status === 'running') return ['Running', 'warn'];
  if (status === 'waiting_human') return ['Waiting', 'warn'];
  if (status === 'error') return ['Error', 'bad'];
  return ['Done', ''];
}

function routeDisplayLabel(route) {
  if (!route) return '';
  if (route.startsWith('#setup')) return 'Setup';
  if (route.startsWith('#prepare')) return 'Prepare';
  if (route.startsWith('#run')) return 'Run';
  if (route.startsWith('#tools')) return 'Tools';
  if (route.startsWith('#inspect')) return 'Inspect';
  if (route.startsWith('#pendant')) return 'Pendant';
  if (route.startsWith('#agent')) return 'Agent';
  if (route.startsWith('#system')) return 'System';
  return 'View';
}

function formatDurationMs(ms) {
  if (!Number.isFinite(ms) || ms <= 0) return '';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  const sec = ms / 1000;
  if (sec < 60) return `${sec.toFixed(1)} s`;
  const mins = Math.floor(sec / 60);
  const rem = Math.round(sec % 60);
  return `${mins}m ${rem}s`;
}

export function updateAgentActivityPill(actions) {
  const btn = document.getElementById('agent-activity-btn');
  const label = document.getElementById('agent-activity-label');
  if (!btn || !label) return;
  const list = Array.isArray(actions) ? actions : [];
  if (!list.length) {
    btn.hidden = true;
    btn.classList.remove('is-running', 'is-waiting', 'is-error');
    return;
  }
  const active = list.find(a => a.status === 'running') || list.find(a => a.status === 'waiting_human') || list[0];
  btn.hidden = false;
  btn.classList.toggle('is-running', active.status === 'running');
  btn.classList.toggle('is-waiting', active.status === 'waiting_human');
  btn.classList.toggle('is-error', active.status === 'error');
  const prefix = active.status === 'waiting_human' ? 'Waiting: ' : active.status === 'error' ? 'Error: ' : '';
  label.textContent = `${prefix}${active.summary || active.tool || 'Agent activity'}`;
  btn.title = `${active.summary || active.tool} (${active.status}) — click to view recent agent activity`;
}

function activityRowMarkup(act, timeFmt, compact = false) {
  const [stLabel, stCls] = activityStatusBadge(act.status);
  const dur = formatDurationMs(act.duration_ms);
  const metaParts = [act.tool, dur, timeFmt ? timeFmt(act.started_at) : ''].filter(Boolean);
  const jumpBtn = act.target_route
    ? `<button type="button" class="secondary agent-act-jump" data-action="jump-agent-route" data-route="${esc(act.target_route)}">${esc(routeDisplayLabel(act.target_route))} →</button>`
    : '';
  return `<li class="agent-act-item${act.status === 'running' ? ' is-running' : ''}${compact ? ' compact' : ''}">
    <div class="agent-act-main">
      <div class="agent-act-head">
        <span class="badge ${stCls}">${esc(stLabel)}</span>
        <strong class="agent-act-summary">${esc(act.summary || act.tool)}</strong>
      </div>
      <div class="agent-act-meta mono">${esc(metaParts.join(' · '))}</div>
      ${act.error ? `<div class="job-error">${esc(sentenceCase(act.error))}</div>` : ''}
    </div>
    ${jumpBtn ? `<div class="agent-act-actions">${jumpBtn}</div>` : ''}
  </li>`;
}

export function agentActivityDrawerBody(actions, timeFmt) {
  const list = (Array.isArray(actions) ? actions : []).slice(0, 20);
  if (!list.length) {
    return '<div class="empty"><strong>No recent agent actions</strong>MCP actions executed by connected assistants appear here in real time.</div>';
  }
  return `<ul class="agent-activity-list">${list.map(a => activityRowMarkup(a, timeFmt, true)).join('')}</ul>`;
}

function agentActivityPanel(actions, timeFmt) {
  const list = (Array.isArray(actions) ? actions : []).slice(0, 30);
  const running = list.filter(a => a.status === 'running').length;
  const body = list.length
    ? `<ul class="agent-activity-list agent-activity-panel-list">${list.map(a => activityRowMarkup(a, timeFmt, false)).join('')}</ul>`
    : '<div class="empty"><strong>No agent activity yet</strong>Live probing, tool changes, simulations, and job runs triggered over MCP appear here.</div>';
  return `<section class="panel agent-activity-panel" id="agent-activity-panel">
    <div class="panel-head">
      <h2>Recent agent activity</h2>
      <span class="badge ${running ? 'warn' : 'neutral'}">${running ? `${running} running` : `${list.length} recorded`}</span>
    </div>
    ${body}
  </section>`;
}

function autonomyCard(policy, status, date) {
  const isSim = status?.capability === 'simulator';
  const current = policy?.level || 'propose';
  const maxJog = Number.isFinite(policy?.max_agent_jog_mm) ? policy.max_agent_jog_mm : 5;
  const allowOverride = !!policy?.allow_feed_override;
  const allowMDI = !!policy?.allow_mdi;

  const tiers = AUTONOMY_TIERS.map(tier => {
    const disabled = !!tier.simulatorOnly && !isSim;
    const checked = current === tier.id;
    return `<label class="autonomy-tier${checked ? ' active' : ''}${disabled ? ' disabled' : ''}">
      <input type="radio" name="level" value="${esc(tier.id)}" ${checked ? 'checked' : ''} ${disabled ? 'disabled' : ''}>
      <span class="autonomy-tier-body">
        <span class="autonomy-tier-head">
          <strong>${esc(tier.label)}</strong>
          <small>${esc(disabled ? 'Disabled on hardware' : tier.short)}</small>
        </span>
        <span class="autonomy-tier-desc">${esc(tier.detail)}</span>
      </span>
    </label>`;
  }).join('');

  const updatedDate = policy?.updated_at ? new Date(policy.updated_at) : null;
  const updated = updatedDate && !Number.isNaN(updatedDate.getTime()) && updatedDate.getUTCFullYear() >= 2000
    ? `<p class="fine">Last updated ${esc(date(policy.updated_at))}${policy.updated_by ? ' by ' + esc(policy.updated_by) : ''}.</p>`
    : '<p class="fine">Using default autonomy policy.</p>';

  return `<section class="panel agent-autonomy">
    <div class="panel-head">
      <h2>Autonomy policy</h2>
      <span class="badge ${autonomyBadgeClass(current)}">${esc(autonomyLevelLabel(current))}</span>
    </div>
    <form id="autonomy-form">
      <div class="autonomy-tiers" role="radiogroup" aria-label="Autonomy level">${tiers}</div>
      <div class="form-grid autonomy-options">
        <div>
          <label for="autonomy-max-jog">Max agent jog step (mm)</label>
          <input id="autonomy-max-jog" name="max_agent_jog_mm" type="number" min="0.1" max="25" step="0.1" value="${esc(maxJog)}" required>
        </div>
        <div class="autonomy-toggles">
          <label class="inline-check"><input id="autonomy-allow-override" name="allow_feed_override" type="checkbox" ${allowOverride ? 'checked' : ''}><span>Allow feed &amp; spindle overrides</span></label>
          <label class="inline-check"><input id="autonomy-allow-mdi" name="allow_mdi" type="checkbox" ${allowMDI ? 'checked' : ''}><span>Allow controlled MDI commands</span></label>
        </div>
      </div>
      <div class="actions">
        <button type="submit">Save policy</button>
      </div>
      ${updated}
    </form>
  </section>`;
}

function pendingCard(proposal, date, pendingAction = null) {
  const id = esc(proposal.id);
  const remaining = formatRemaining(proposal.expires_at);
  const expired = remaining === 'Expired';
  const approving = pendingAction?.action === 'approve-proposal' && String(pendingAction.id || '') === String(proposal.id);
  const rejecting = pendingAction?.action === 'reject-proposal' && String(pendingAction.id || '') === String(proposal.id);
  const actionBusy = approving || rejecting;
  const reviewText = prettyJson(proposal.review_summary);
  const payloadText = prettyJson(proposal.payload);
  const hasDetails = !!(reviewText || payloadText);

  return `<article class="approval-card" data-proposal-id="${id}">
    <div class="approval-card-head">
      <div class="approval-meta">
        <span class="badge warn">${esc(proposal.action || 'action')}</span>
        ${proposal.kind ? `<span class="badge neutral">${esc(proposal.kind)}</span>` : ''}
        <span class="approval-actor">by <strong>${esc(proposal.actor || 'agent')}</strong></span>
      </div>
      <span class="approval-expiry${expired ? ' bad' : ''}">${esc(remaining || date(proposal.expires_at))}</span>
    </div>
    <h3>${esc(proposal.title || proposal.action || 'Agent proposal')}</h3>
    ${proposal.summary ? `<p class="approval-summary">${esc(proposal.summary)}</p>` : ''}
    ${hasDetails ? `<details class="approval-details"><summary>Inspect review &amp; payload</summary>
      ${reviewText ? `<div class="approval-json-label">Review summary</div><pre>${esc(reviewText)}</pre>` : ''}
      ${payloadText ? `<div class="approval-json-label">Payload</div><pre>${esc(payloadText)}</pre>` : ''}
    </details>` : ''}
    <div class="approval-decision-row">
      <input type="text" class="approval-note-input" data-approval-note="${id}" placeholder="Optional operator note…" aria-label="Operator note for ${esc(proposal.title || proposal.id)}">
      <div class="actions">
        <button type="button" data-action="approve-proposal" data-id="${id}" ${expired || actionBusy ? 'disabled' : ''}>${approving ? esc(pendingAction.label || 'Approving…') : 'Approve &amp; execute'}</button>
        <button type="button" class="secondary" data-action="reject-proposal" data-id="${id}" ${actionBusy ? 'disabled' : ''}>${rejecting ? esc(pendingAction.label || 'Rejecting…') : 'Reject'}</button>
      </div>
    </div>
  </article>`;
}

function pendingInbox(approvals, date, pendingAction = null) {
  const pending = (approvals || []).filter(p => p.state === 'pending');
  const body = pending.length
    ? `<div class="approval-list">${pending.map(p => pendingCard(p, date, pendingAction)).join('')}</div>`
    : `<div class="empty"><strong>No pending approvals</strong>Agent proposals requiring operator sign-off appear here in real time.</div>`;
  return `<section class="panel agent-pending">
    <div class="panel-head">
      <h2>Pending approvals</h2>
      <div class="actions">
        <span class="badge ${pending.length ? 'warn' : 'neutral'}">${pending.length} pending</span>
        <button type="button" class="secondary" data-action="refresh-approvals">Refresh</button>
      </div>
    </div>
    ${body}
  </section>`;
}

function historyPanel(approvals, date) {
  const history = (approvals || []).filter(p => p.state !== 'pending').slice(0, 30);
  if (!history.length) {
    return `<section class="panel agent-history">
      <h2>Approval history</h2>
      <div class="empty"><strong>No decided proposals yet</strong>Approved, rejected, completed, and expired proposals are recorded here.</div>
    </section>`;
  }
  const rows = history.map(p => {
    const decided = p.decided_at ? `${date(p.decided_at)}${p.decided_by ? ' · ' + p.decided_by : ''}` : date(p.created_at);
    const extra = [
      p.decision_note ? `Note: ${p.decision_note}` : '',
      p.execution_record_id ? `Record: ${p.execution_record_id}` : '',
    ].filter(Boolean).join(' · ');
    return `<tr>
      <td><span class="badge ${stateBadgeClass(p.state)}">${esc(p.state)}</span></td>
      <td>
        <strong>${esc(p.title || p.action)}</strong>
        <span class="job-subline">${esc(p.action)}${p.kind ? ' · ' + esc(p.kind) : ''} · ${esc(p.actor || 'agent')}</span>
        ${extra ? `<span class="job-subline">${esc(extra)}</span>` : ''}
        ${p.error ? `<span class="job-error">${esc(sentenceCase(p.error))}</span>` : ''}
      </td>
      <td class="mono fine">${esc(decided)}</td>
    </tr>`;
  }).join('');

  return `<section class="panel agent-history">
    <h2>Approval history</h2>
    <div class="table-wrap">
      <table>
        <thead><tr><th>State</th><th>Proposal</th><th>Timestamp</th></tr></thead>
        <tbody>${rows}</tbody>
      </table>
    </div>
  </section>`;
}

function mcpConnectionCard() {
  const origin = window.location.origin;
  const httpUrl = `${origin}/mcp`;
  const cliCmd = `cncdeck mcp --url ${origin}`;
  const snippet = JSON.stringify({
    mcpServers: {
      cncdeck: {
        command: 'cncdeck',
        args: ['mcp', '--url', origin],
      },
    },
  }, null, 2);

  return `<section class="panel agent-mcp">
    <h2>MCP connection</h2>
    <p>Connect AI assistants and automation clients to this CNCdeck daemon over Streamable HTTP or local stdio.</p>
    <div class="mcp-copy-grid">
      <div class="mcp-copy-row">
        <div>
          <span class="mcp-copy-label">HTTP MCP endpoint</span>
          <code>${esc(httpUrl)}</code>
        </div>
        <button type="button" class="secondary" data-action="copy-text" data-copy-value="${esc(httpUrl)}">Copy URL</button>
      </div>
      <div class="mcp-copy-row">
        <div>
          <span class="mcp-copy-label">CLI stdio bridge</span>
          <code>${esc(cliCmd)}</code>
        </div>
        <button type="button" class="secondary" data-action="copy-text" data-copy-value="${esc(cliCmd)}">Copy command</button>
      </div>
    </div>
    <details>
      <summary>Client configuration JSON</summary>
      <div class="mcp-snippet-wrap">
        <pre>${esc(snippet)}</pre>
        <div class="actions">
          <button type="button" class="secondary" data-action="copy-text" data-copy-value="${esc(snippet)}">Copy JSON</button>
        </div>
      </div>
    </details>
  </section>`;
}

export function agenticView(state, {date, time}) {
  return `<div class="agentic-console">
    ${pendingInbox(state.approvals, date, state.pendingAction)}
    ${autonomyCard(state.autonomy, state.status, date)}
    ${agentActivityPanel(state.agentActivity, time)}
    ${mcpConnectionCard()}
    ${historyPanel(state.approvals, date)}
  </div>`;
}
