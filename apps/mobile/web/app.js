// V-Agents — phone-first web client for hostd.
// Talks only to the documented REST + WebSocket API. No third-party scripts.
'use strict';

const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];
const esc = (v) => String(v ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const short = (id) => (id || '').slice(0, 8);
const ago = (t) => {
  if (!t) return '—';
  const s = Math.max(0, (Date.now() - new Date(t).getTime()) / 1000);
  if (s < 60) return `${Math.floor(s)}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return new Date(t).toLocaleDateString();
};
const fmtBytes = (b) => { if (!b) return '0'; const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0; while (b >= 1024 && i < 4) { b /= 1024; i++; } return `${b.toFixed(1)} ${u[i]}`; };
const applyWidths = (root) => $$('[data-w]', root).forEach((e) => { e.style.width = `${Math.min(100, Math.max(0, +e.dataset.w))}%`; });
const applyLefts = (root) => $$('[data-l]', root).forEach((e) => { e.style.left = `${Math.min(100, Math.max(0, +e.dataset.l))}%`; });

// ---------------------------------------------------------------- profiles
// A connection profile describes how to reach a host through whatever network the
// OS already provides (localhost, LAN, FortiClient VPN, Tailscale, SSH tunnel).
const CONN_TYPES = ['Localhost', 'LAN', 'Corporate VPN (FortiClient)', 'Tailscale', 'SSH tunnel', 'Other'];
const store = {
  get(k, d) { try { return JSON.parse(localStorage.getItem(k)) ?? d; } catch { return d; } },
  set(k, v) { localStorage.setItem(k, JSON.stringify(v)); },
};
function profiles() {
  let ps = store.get('profiles', null);
  if (!ps) {
    ps = [{ id: crypto.randomUUID(), name: 'This host', host: '', type: 'Localhost', protocol: location.protocol.replace(':', ''),
      port: location.port || '', sshPort: 22, sshUser: '', authRef: 'token', tls: 'system trust store', timeout: 8, lastSuccess: null }];
    store.set('profiles', ps);
    store.set('activeProfile', ps[0].id);
  }
  return ps;
}
const activeProfile = () => profiles().find((p) => p.id === store.get('activeProfile')) || profiles()[0];
const tokenKey = (p) => `token:${p.id}`;
const cursorKey = (p) => `cursor:${p.id}`;
function baseURL(p) {
  if (!p.host) return '';
  return `${p.protocol || 'https'}://${p.host}${p.port ? ':' + p.port : ''}`;
}
function wsURL(p, path = '/api/v1/events/stream') {
  const b = baseURL(p);
  if (!b) return `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}${path}`;
  return b.replace(/^http/, 'ws') + path;
}

class ApiError extends Error { constructor(msg, status, kind, data) { super(msg); this.status = status; this.kind = kind; this.data = data; } }
// A proxy in front of hostd (tailscale serve, a reverse proxy) answers 502, 503 or 504 itself
// when hostd is stopped or restarting. hostd's own errors always carry a JSON {error}, so a
// gateway status without one means the network works and hostd does not.
const GATEWAY_DOWN = new Set([502, 503, 504]);
const hostDownMessage = (status) => `hostd is not responding (HTTP ${status} from the proxy in front of it). The network reaches the Mac, but hostd is stopped or restarting; launchd starts it again within about 10 s. If it stays down, read hostd's log on the Mac (by default ~/.personal-ai-workspace/hostd.log).`;

async function api(path, opts = {}, profile = activeProfile()) {
  const ctl = new AbortController();
  const secs = opts.timeout || profile.timeout || 8; // worktree checks may read many files
  const timer = setTimeout(() => ctl.abort(), secs * 1000);
  const headers = { 'Content-Type': 'application/json' };
  const tok = localStorage.getItem(tokenKey(profile));
  if (tok) headers.Authorization = `Bearer ${tok}`;
  let res;
  try {
    res = await fetch(baseURL(profile) + path, { ...opts, headers, signal: ctl.signal, body: opts.body ? JSON.stringify(opts.body) : undefined });
  } catch (e) {
    clearTimeout(timer);
    if (e.name === 'AbortError') throw new ApiError(`Timed out after ${secs}s — host unreachable or a firewall/VPN policy is dropping traffic`, 0, 'timeout');
    const tlsHint = (profile.protocol === 'https') ? ' If the host uses HTTPS, its certificate may not be trusted by this device (certificate checks are never disabled).' : '';
    throw new ApiError(`Cannot reach ${baseURL(profile) || location.host}: network error.${tlsHint} Check the address, that hostd listens there, and that your network (LAN/VPN/Tailscale) routes to it.`, 0, 'network');
  }
  clearTimeout(timer);
  let data = null;
  try { data = await res.json(); } catch { /* empty body */ }
  if (!res.ok) {
    if (GATEWAY_DOWN.has(res.status) && !(data && data.error)) throw new ApiError(hostDownMessage(res.status), res.status, 'host_down');
    const kind = res.status === 401 ? 'auth' : res.status === 429 ? 'locked' : 'http';
    throw new ApiError((data && data.error) || `HTTP ${res.status}`, res.status, kind, data);
  }
  return data;
}

// ---------------------------------------------------------------- state
const S = {
  tab: 'work', taskFilter: 'active', inboxFilter: 'all', tasks: [], providers: [], repos: [],
  session: null, termTimer: null, ctrl: false, follow: true, ws: null, wsBackoff: 1000, seen: new Set(),
  unread: 0, chatPending: null, drafts: {}, inboxStale: false,
  focusTask: null, focusScrolled: false, // task an alert link opened the Inbox at
  inboxSeq: 0, // latest_seq of the Inbox list on screen: events up to it are already in it
  inboxEarlier: {}, // task id -> its folded earlier replies ({id, created_at, read_at}) on screen
  qdrafts: {}, // approval id -> question index -> { picks: [labels], other: text }, kept across redraws
  termWS: null, termLines: [], termGot: false, termBackoff: 1000, termRetry: null, // live terminal stream
  earlierOpen: new Set(), // task ids whose earlier replies are unfolded in the Inbox
  qdata: {}, // approval id -> its checked questions; answers are keyed by their exact text
  lastReplies: {}, sheetStale: null, // task id whose open sheet needs a redraw
  checksStale: null, // task id whose open sheet needs its checks block reloaded
};

function toast(msg, sev = 'info') {
  const t = $('#toast');
  t.textContent = msg; t.className = `toast ${sev}`;
  clearTimeout(toast.t); toast.t = setTimeout(() => t.classList.add('hidden'), 3800);
}

function setConn(state, label) {
  $('#connDot').className = `dot ${state === 'on' ? 'dot-on' : state === 'wait' ? 'dot-wait' : 'dot-off'}`;
  $('#profileName').textContent = label || activeProfile().name;
}

// ---------------------------------------------------------------- tabs
const TITLES = { work: 'Work', terminal: 'Terminal', resources: 'Resources', chat: 'Chat', inbox: 'Inbox' };
// tabHistory holds the tabs left behind, newest last, so a back swipe can return to them.
const tabHistory = [];
function showTab(tab, { back = false } = {}) {
  if (!back && tab !== S.tab) { tabHistory.push(S.tab); if (tabHistory.length > 20) tabHistory.shift(); }
  S.tab = tab;
  if (!back) $$('.view.noanim').forEach((v) => v.classList.remove('noanim'));
  if (tab !== 'inbox') S.focusTask = null;
  $$('.view').forEach((v) => v.classList.toggle('active', v.id === `view-${tab}`));
  $$('#tabbar button').forEach((b) => b.classList.toggle('on', b.dataset.tab === tab));
  $('#title').textContent = TITLES[tab];
  stopTerm();
  if (tab === 'work') loadTasks();
  if (tab === 'terminal') loadSessions();
  if (tab === 'resources') loadResources();
  if (tab === 'chat') loadChatHints();
  if (tab === 'inbox') loadInbox();
}

// ---------------------------------------------------------------- sheet
// sheetGen changes whenever the sheet is opened or closed, so a slow load can tell that
// the user has moved on and must not draw over what is shown now. key names what the
// sheet shows (e.g. "task:<id>"), so a refresh of the same thing skips the placeholder.
let sheetGen = 0;
function openSheet(title, html, key = '') {
  sheetGen++;
  $('#sheet').dataset.key = key;
  $('#sheetTitle').textContent = title;
  $('#sheetContent').innerHTML = html;
  $('#sheet').classList.remove('hidden');
  applyWidths($('#sheetContent')); applyLefts($('#sheetContent'));
}
const closeSheet = () => { sheetGen++; $('#sheet').dataset.key = ''; $('#sheet').classList.add('hidden'); };
const sheetShows = (key) => !$('#sheet').classList.contains('hidden') && $('#sheet').dataset.key === key;
const SKELETON = '<div class="skel w40"></div><div class="skel w70"></div><div class="skel tall"></div><div class="skel"></div><div class="skel w70"></div>';

// ---------------------------------------------------------------- work
async function loadTasks() {
  try {
    const q = S.taskFilter === 'active' ? '?active=1' : S.taskFilter === 'archived' ? '?archived=1' : '';
    const data = await api('/api/v1/tasks' + q);
    S.tasks = (data.tasks || []).filter((t) => S.taskFilter !== 'archived' || t.archived);
    S.lastReplies = data.last_replies || {}; // task id -> the agent's last reply (older hosts send none)
    renderTasks();
  } catch (e) { $('#summary').className = 'hidden'; renderError('#taskList', e); }
}
function renderError(sel, e) {
  const authHint = e.kind === 'auth' ? '<p>Open the connection profile and paste a client token.</p>' : '';
  $(sel).innerHTML = `<div class="empty">${esc(e.message)}${authHint}<p><button class="btn" data-act="profiles">Connection profiles</button></p></div>`;
}
// Short status words for people; the raw state stays in the class for its colour.
const STATUS_LABEL = { CREATED: 'Not started', QUEUED: 'Queued', RUNNING: 'Running', WAITING_FOR_INPUT: 'Needs reply',
  WAITING_FOR_APPROVAL: 'Needs approval', COMPLETED: 'Done', FAILED: 'Failed', CANCELLED: 'Cancelled' };
const statusPill = (s) => `<span class="status st-${esc(s)}" title="${esc(s)}">${esc(STATUS_LABEL[s] || s.replace(/_/g, ' ').toLowerCase())}</span>`;
// renderSummary answers "does anything need me" in one line above the Active list. Counts
// come from the loaded list, so the band shows only on the Active filter, where they match
// the cards under it. When something needs the user it is a button that opens the Inbox.
function renderSummary() {
  const box = $('#summary');
  const n = (st) => S.tasks.filter((t) => t.status === st).length;
  const [appr, reply, run, queued] = [n('WAITING_FOR_APPROVAL'), n('WAITING_FOR_INPUT'), n('RUNNING'), n('QUEUED')];
  if (S.taskFilter !== 'active' || !(appr + reply + run + queued)) { box.className = 'hidden'; box.innerHTML = ''; return; }
  const need = (k) => (k === 1 ? 'needs' : 'need');
  const needs = [appr && `${appr} ${need(appr)} approval`, reply && `${reply} ${need(reply)} reply`].filter(Boolean);
  const busy = [run && `${run} running`, queued && `${queued} queued`].filter(Boolean);
  const text = [...(needs.length ? needs : ['Nothing needs you']), ...busy].join(' · ');
  box.className = '';
  box.innerHTML = needs.length
    ? `<button type="button" class="summary needs" data-act="inbox">${esc(text)}</button>`
    : `<div class="summary">${esc(text)}</div>`;
}
// A redraw of the task list between a press and its release swallows the tap: the press
// was on a card that is gone, so the click reaches neither it nor its replacement, and the
// task sheet does not open. While a press on the list lasts, a redraw waits; it runs after
// the release, once the tap's click has been handled.
const listPress = { down: false, pending: false };
$('#taskList').addEventListener('pointerdown', () => { listPress.down = true; });
function releaseTaskList() {
  if (!listPress.down) return;
  listPress.down = false;
  if (listPress.pending) { listPress.pending = false; setTimeout(renderTasks); }
}
document.addEventListener('pointerup', releaseTaskList);
document.addEventListener('pointercancel', releaseTaskList);
function renderTasks() {
  if (listPress.down) { listPress.pending = true; return; }
  renderSummary();
  if (!S.tasks.length) {
    $('#taskList').innerHTML = `<div class="empty">No ${S.taskFilter === 'all' ? '' : S.taskFilter} tasks.<br>Create one with “+ Task”.</div>`;
    return;
  }
  // A card says what, where and when: the registered repository name, else the folder name
  // (full path on hover), the agent and the last activity, plus why it is in its state and
  // the agent's last reply (plain text, 2 lines). Paths, branch, mode and ID live in the
  // task sheet.
  $('#taskList').innerHTML = S.tasks.map((t) => {
    const path = t.repo_path || t.working_dir;
    // One paragraph: blank lines in the reply must not use up the card's 2 lines.
    const reply = String((S.lastReplies || {})[t.id] || '').replace(/\s+/g, ' ').trim();
    return `
    <div class="card task" data-task="${esc(t.id)}">
      <div class="row1"><div class="title">${esc(t.title)}</div>${statusPill(t.status)}</div>
      <div class="meta"><span title="${esc(path)}">${esc(t.repo_name || '—')}</span> · ${esc(t.provider)} · ${ago(t.last_activity_at)}</div>
      ${t.status_reason ? `<div class="meta reason" title="${esc(t.status_reason)}">${esc(t.status_reason)}</div>` : ''}
      ${reply ? `<div class="reply clamp2">${esc(reply)}</div>` : ''}
    </div>`;
  }).join('');
}

// Task sheet buttons by the id hostd sends: the click handler each uses and its style.
// Resume and Restart both resume; Archive asks about a live worktree first; Run check asks
// hostd to run the repository's verify command. Unknown ids are not drawn; a disabled one
// (a check already running) is drawn greyed out.
const TASK_ACTIONS = {
  start: { act: 'start', cls: 'primary' },
  complete: { act: 'complete', cls: 'ok' },
  verify: { act: 'verify' },
  cancel: { act: 'cancel', cls: 'danger' },
  resume: { act: 'resume' },
  restart: { act: 'resume' },
  open_terminal: { act: 'openterm' },
  archive: { act: 'archive' },
  remove_worktree: { act: 'wtsheet' },
};
function taskActionHTML(a, t) {
  const h = TASK_ACTIONS[a.id];
  if (!h) return '';
  const target = h.act === 'openterm' ? `data-session="${esc(t.session_id)}"` : `data-id="${esc(t.id)}"`;
  const extra = (h.act === 'archive' && t.worktree_live ? ' data-wt="1"' : '') + (h.act === 'wtsheet' ? ' data-mode="remove"' : '');
  return `<button class="${h.cls ? `btn ${h.cls}` : 'btn'}" data-act="${h.act}" ${target}${extra}${a.disabled ? ' disabled' : ''}>${esc(a.label)}</button>`;
}
// Timeline of the task sheet, newest first, with a date line where the day changes.
// usage.updated repeats the Usage row and agent.waiting_for_input always comes with the
// status change to WAITING_FOR_INPUT, so both are left out. Event messages name the task;
// inside its own sheet the title is cut. A status change reads in the pill's words, with
// its reason unless that only restates the new state.
const TIMELINE_SKIP = new Set(['usage.updated', 'agent.waiting_for_input']);
const ROUTINE_REASON = new Set(['agent finished its turn', 'agent is working']);
const stateWord = (s) => STATUS_LABEL[s] || String(s || '').replace(/_/g, ' ').toLowerCase();
function timelineText(e, title) {
  if (e.type === 'task.status_changed') {
    let p = {};
    try { p = JSON.parse(e.payload || '{}'); } catch { /* old payload: fall back to the message */ }
    if (p.to) return `${stateWord(p.from)} → ${stateWord(p.to)}${p.reason && !ROUTINE_REASON.has(p.reason) ? ` · ${p.reason}` : ''}`;
  }
  const text = String(e.message || '').replace(title, '').replace(/^[\s:·-]+|[\s:·-]+$/g, '');
  return text ? text[0].toUpperCase() + text.slice(1) : e.type;
}
function timelineHTML(events, title) {
  let day = '';
  return events.filter((e) => !TIMELINE_SKIP.has(e.type)).slice(-30).reverse().map((e) => {
    const at = new Date(e.created_at);
    const d = at.toLocaleDateString();
    const head = d === day ? '' : `<div class="day">${esc(d)}</div>`;
    day = d;
    return `${head}<div>${at.toLocaleTimeString()} · ${esc(timelineText(e, title))}</div>`;
  }).join('') || '—';
}

// taskReq numbers openTask loads: when refreshes overlap (a reply, an event, a focusout),
// only the newest one draws, so an older response never replaces a fresher one.
let taskReq = 0;
async function openTask(id) {
  // Show the sheet at once (placeholder lines) and fill it when the data arrives; a
  // refresh of the task already shown keeps its content until then.
  const key = `task:${id}`;
  const req = ++taskReq;
  if (!sheetShows(key)) {
    const known = S.tasks.find((x) => x.id === id);
    openSheet(known ? known.title : 'Task', SKELETON, key);
  }
  const gen = sheetGen;
  let d;
  try { d = await api(`/api/v1/tasks/${id}`); } catch (e) {
    if (gen === sheetGen && req === taskReq) $('#sheetContent').innerHTML = `<div class="empty">${esc(e.message)}</div>`;
    else toast(e.message, 'error');
    return;
  }
  // Opening a task counts as reading all of its Inbox items.
  api(`/api/v1/notifications/read-all?task_id=${encodeURIComponent(id)}`, { method: 'POST' }).then(refreshUnread).catch(() => {});
  const t = d.task;
  const live = d.session && d.session.alive;
  const pending = (d.approvals || []).filter((a) => a.status === 'pending');
  if (gen !== sheetGen || req !== taskReq) return; // closed, another sheet opened, or a newer load started
  const usage = (d.usage || []).map((u) => `${u.model ? `${esc(u.model)}: ` : ''}${u.input_tokens} in / ${u.output_tokens} out tokens${u.cost_usd != null ? ` · $${u.cost_usd.toFixed(4)}` : ''} <span class="meta">(${esc(u.source)})</span>`).join('<br>') || '<span class="meta">Not reported by the provider</span>';
  // What the user acts on comes first: pending approvals (they block the agent), then the
  // agent's last reply (notifications are newest first) with a reply box while it waits,
  // then the actions. IDs, paths, sessions, usage and the timeline sit under "Technical
  // details", kept open across refreshes; the live output is one tap away in the terminal.
  const lastReply = (d.notifications || []).find((n) => n.type === 'agent.waiting_for_input' && n.detail);
  // hostd decides the buttons and whether a reply can be sent (a reply moves the task to
  // RUNNING there, so a second Send is refused).
  const canReply = !!d.can_reply;
  const techOpen = sheetShows(key) && !!$('#sheetContent details.tech[open]');
  const criteriaOpen = sheetShows(key) && !!$('#sheetContent details.criteria[open]');
  const criteria = t.acceptance_criteria || [];
  openSheet(t.title, `
    ${statusPill(t.status)}
    ${t.status_reason ? `<div class="meta">${esc(t.status_reason)}</div>` : ''}
    ${pending.map((a) => approvalCard(a)).join('')}
    ${lastReply || canReply ? `<div class="card lastreply">
      ${lastReply ? `<h3>Agent's last reply</h3>${lastMessageHTML(lastReply.detail)}` : ''}
      ${canReply ? replyFormHTML(t.id) : ''}</div>` : ''}
    <div class="actions">${(d.actions || []).map((a) => taskActionHTML(a, t)).join('')}</div>
    ${t.working_dir ? `<h3>Checks</h3><div id="checks" data-task="${esc(t.id)}"><div class="meta">Loading…</div></div>
    <div id="guardedSummary" class="meta warn" hidden></div><h3>Changes</h3><div id="changes" data-task="${esc(t.id)}" data-ref="${esc(t.base_ref || '')}"><div class="meta">Loading…</div></div>` : ''}
    ${t.description ? `<h3>Description</h3><div class="card desc">${esc(t.description)}</div>` : ''}
    ${criteria.length ? `<details class="adv criteria"${criteriaOpen ? ' open' : ''}><summary>Acceptance criteria (${criteria.length})</summary>
      <ol class="card">${criteria.map((c) => `<li>${esc(c)}</li>`).join('')}</ol></details>` : ''}
    <details class="adv tech"${techOpen ? ' open' : ''}><summary>Technical details</summary>
    <dl class="kv card">
      <dt>Task ID</dt><dd class="mono">${esc(t.id)}</dd>
      <dt>Agent</dt><dd>${esc(t.provider)} (${esc(t.mode)})</dd>
      <dt>Model</dt><dd class="mono">${esc(t.model || 'agent default')}</dd>
      <dt>Effort</dt><dd>${esc(t.effort || 'agent default')}</dd>
      <dt>Directory</dt><dd class="mono">${esc(t.working_dir)}</dd>
      <dt>Branch</dt><dd>${esc(t.branch || '—')}${t.worktree_path ? (t.worktree_removed_at ? ' (worktree removed)' : ' (isolated worktree)') : ''}</dd>
      <dt>Session</dt><dd class="mono">${esc(t.session_id ? short(t.session_id) : '—')} ${d.session ? (live ? '· live' : d.session.exists ? '· agent exited' : '· ended') : ''}</dd>
      <dt>Provider session</dt><dd class="mono">${esc(t.provider_session_id || '—')}</dd>
      <dt>Created</dt><dd>${new Date(t.created_at).toLocaleString()}</dd>
      <dt>Usage</dt><dd>${usage}</dd>
    </dl>
    <h3>Timeline</h3>
    <div class="timeline">${timelineHTML(d.events || [], t.title)}</div>
    </details>
  `, key);
  const rf = $('#sheetContent form[data-reply]');
  if (rf) rf.elements.text.value = S.drafts[t.id] || ''; // drafts are shared with the Inbox
  $$('#sheetContent form[data-question]').forEach(paintQuestion);
  if (t.working_dir) {
    if (S.checksStale === t.id) S.checksStale = null;
    loadChecks(t.id);
    loadChanges(t.id);
  }
}

// ---------------------------------------------------------------- worktree removal
// Archiving a worktree task first asks hostd what removing the worktree would block on
// (blockers) or delete (losses). Nothing to lose: archive at once (hostd removes it).
// Something to lose: the user chooses, and "delete" carries the hash of the list shown,
// so hostd refuses (409 + new list) if the worktree changed in between.
const WT_TIMEOUT = 120; // seconds: a preview compares ignored files with the main checkout
async function worktreeSheet(id, mode, note = '') {
  let p;
  try { p = await api(`/api/v1/tasks/${id}/worktree`, { timeout: WT_TIMEOUT }); } catch (e) { toast(e.message, 'error'); return; }
  renderWorktreeSheet(id, mode, p, note);
}
const LOSS_TEXT = {
  ignored_files: (l) => `${l.files} file${l.files === 1 ? '' : 's'}, ${fmtBytes(l.bytes)} not in the main checkout`,
  nested_repository: () => 'a repository inside the worktree',
  too_large_to_compare: () => 'too many files to compare with the main checkout',
  reflog_commits: (l) => `${l.commits} commit${l.commits === 1 ? '' : 's'} only in this worktree's history`,
};
function renderWorktreeSheet(id, mode, p, note) {
  const archive = mode === 'archive';
  const blockers = p.blockers || [], losses = p.losses || [];
  if (archive && !note && !blockers.length && !losses.length) { worktreeAction(id, 'archive', {}, 'archive'); return; }
  const branch = p.branch_action === 'delete' ? `Branch ${esc(p.branch)} has no commits and will be deleted.`
    : `Branch ${esc(p.branch || '—')} is kept${p.branch_reason ? `: ${esc(p.branch_reason)}` : ''}.`;
  let buttons;
  if (blockers.length) {
    buttons = archive ? `<button class="btn primary" data-act="wtarchive" data-id="${esc(id)}">Archive</button>` : '';
  } else if (archive) {
    buttons = `<button class="btn primary" data-act="wtarchive" data-id="${esc(id)}" data-keep="1">Archive, keep worktree</button>
      <button class="btn danger" data-act="wtarchive" data-id="${esc(id)}" data-remove="1" data-hash="${esc(p.loss_hash)}">Archive and delete</button>`;
  } else {
    buttons = `<button class="btn danger" data-act="wtremove" data-id="${esc(id)}" data-hash="${esc(p.loss_hash)}">Remove worktree</button>`;
  }
  openSheet(archive ? 'Archive task' : 'Remove worktree', `
    ${note ? `<div class="card warnnote">${esc(note)}</div>` : ''}
    <div class="meta mono">${esc(p.path)}</div>
    ${!p.exists ? '<p>The worktree folder is already gone; only git\'s record of it is cleared.</p>' : ''}
    ${blockers.length ? `<h3>Worktree will be kept</h3><ul class="wtlist">${blockers.map((b) => `<li>${esc(b.message)}${(b.paths || []).length ? `<ul>${b.paths.map((x) => `<li class="mono">${esc(x)}</li>`).join('')}</ul>` : ''}</li>`).join('')}</ul>` : ''}
    ${!blockers.length && losses.length ? `<h3>Removing it deletes</h3><ul class="wtlist">${losses.map((l) => `<li><span class="mono">${esc(l.path)}</span> — ${esc((LOSS_TEXT[l.kind] || (() => l.kind))(l))}</li>`).join('')}</ul>` : ''}
    ${!blockers.length && !losses.length ? '<p>Nothing would be lost: only copies of the main checkout\'s local files are in it.</p>' : ''}
    ${blockers.length ? '' : `<p class="meta">${branch}</p>`}
    <div class="actions">${buttons}<button class="btn" data-act="nav" data-tab="work" data-task="${esc(id)}">Back</button></div>`);
}
function worktreeToast(w) {
  if (!w) return 'Task archived';
  if (w.removed) return `Worktree removed${w.branch_deleted ? ', branch deleted' : ', branch kept'}`;
  if (w.kept_reason === 'user_choice') return 'Task archived, worktree kept';
  const why = { blockers: 'it has work to commit first', unconfirmed_losses: 'removing it would delete files', error: 'git could not remove it' }[w.kept_reason] || w.kept_reason;
  return `Worktree kept: ${why}`;
}
async function worktreeAction(id, path, body, mode) {
  try {
    const r = await api(`/api/v1/tasks/${id}/${path}`, { method: 'POST', body, timeout: WT_TIMEOUT });
    toast(worktreeToast(r.worktree), r.worktree && !r.worktree.removed ? 'warning' : 'info');
    openTask(id); loadTasks();
  } catch (err) {
    if (err.status === 409 && err.data && err.data.preview) {
      renderWorktreeSheet(id, mode, err.data.preview, 'The list changed since it was shown. Check it again before deleting.');
      return;
    }
    toast(err.message, 'error');
  }
}

// Test, build and lint runs in the task's work tree: those the agent ran, as its hooks or
// transcript reported them (recorded, not verified), and the verify runs hostd ran itself.
// Each row says which. checksReq numbers loads so an older response never replaces a newer one.
const CHECK_ICON = { pass: '✓', fail: '✗', unknown: '•', interrupted: '⏹' };
let checksReq = 0;
async function loadChecks(id) {
  const req = ++checksReq;
  let d;
  try { d = await api(`/api/v1/tasks/${id}/checks`); } catch (e) { d = { error: e.message }; }
  const box = $('#checks');
  if (req !== checksReq || !box || box.dataset.task !== id) return; // newer load, or the sheet moved on
  if (d.error) { box.innerHTML = `<div class="meta">${esc(d.error)}</div>`; return; }
  if (!d.checks.length) { box.innerHTML = '<div class="meta">No check result recorded</div>'; return; }
  box.innerHTML = `<ul class="files checks">${d.checks.map((c) => checkRowHTML(c, d)).join('')}</ul>`;
}

const CHECK_SOURCE = { hostd: 'run by hostd', agent: 'reported by agent' };
function checkRowHTML(c, d) {
  const meta = [`<span class="csrc ${esc(c.source)}">${esc(CHECK_SOURCE[c.source] || c.source)}</span>`, ago(c.observed_at)];
  if (c.result === 'fail') meta.push(`exit ${esc(c.exit_code)}`);
  if (c.result === 'unknown') meta.push('result unknown');
  if (c.result === 'interrupted') meta.push('interrupted');
  if (c.stale) meta.push('<span class="warn">code changed since</span>');
  const expands = c.result === 'fail' || c.result === 'interrupted';
  // The chevron sits on the first line, next to the check; the meta line wraps below.
  const head = `<span class="cst ${esc(c.result)}">${CHECK_ICON[c.result] || '•'}</span>
    <span class="cname" title="${esc(c.check)}">${esc(c.check)}</span>${expands ? '<span class="chev">▸</span>' : ''}
    <span class="cmeta">${meta.join(' · ')}</span>`;
  if (!expands) return `<li><div class="filebtn checkrow">${head}</div></li>`;
  // A hostd run happened in no session: there is no terminal to open.
  const term = c.source !== 'hostd' && c.session_id && c.session_id === d.session_id && d.session_live
    ? `<button class="btn" data-act="openterm" data-session="${esc(c.session_id)}">Open Terminal</button>` : '';
  return `<li><button class="filebtn checkrow" data-act="checktail">${head}</button>
    <div class="checktail hidden"><div class="output">${esc(c.output_tail || 'No output recorded.')}</div>${term}</div></li>`;
}

// Run check: hostd runs the repository's verify command in the task's work tree. The button
// stays disabled until the result arrives as a check.recorded event, which redraws the sheet.
// A refusal (409: an agent turn started, a run already going, the worktree changing) shows
// hostd's own message, and the sheet is redrawn with the buttons hostd offers now.
async function runCheck(btn) {
  const id = btn.dataset.id;
  btn.disabled = true; btn.textContent = 'Check running…';
  try {
    const r = await api(`/api/v1/tasks/${id}/verify`, { method: 'POST' });
    toast(`Check started: ${r.check}`);
  } catch (err) {
    toast(err.message, 'error');
    if (sheetShows(`task:${id}`)) openTask(id);
  }
}

// An open check output or file diff would close on a redraw of its block.
const checksBusy = () => !!($('#checks .checktail:not(.hidden)') || $('#changes .patch:not(.hidden)'));

const FILE_STATUS = { added: 'A', modified: 'M', deleted: 'D', renamed: 'R', copied: 'C', type_changed: 'T', untracked: 'U' };

// Lock files and generated code, by path only: listed after the others, folded away.
const GENERATED = /(^|\/)(go\.sum|package-lock\.json|pnpm-lock\.yaml)$|\.(lock|map)$|\.min\.(js|css)$|\.pb\.go$|_gen\.go$|\.gen\.[^/]+$/;
const isGenerated = (path) => GENERATED.test(path);

// What the task changed since it started. The list is one request; each file's diff is
// fetched only when tapped, to keep mobile data low.
async function loadChanges(id) {
  let d;
  try { d = await api(`/api/v1/tasks/${id}/diff`); } catch (e) { d = { error: e.message }; }
  const box = $('#changes');
  if (!box || box.dataset.task !== id) return; // the sheet moved on to another task
  if (d.error) { box.innerHTML = `<div class="meta">${esc(d.error)}</div>`; return; }
  const summary = $('#guardedSummary');
  summary.hidden = !d.guarded_count;
  summary.textContent = d.guarded_count
    ? `${d.guarded_count} guarded file${d.guarded_count === 1 ? '' : 's'} changed${d.guarded_removed_count ? `, ${d.guarded_removed_count} with removed lines` : ''}`
    : '';
  const sum = (fs) => `<span class="d-add">+${fs.reduce((n, f) => n + f.additions, 0)}</span> <span class="d-del">−${fs.reduce((n, f) => n + f.deletions, 0)}</span>`;
  const count = d.files.length ? `${d.files.length} file${d.files.length === 1 ? '' : 's'} · ${sum(d.files)}` : 'No changes';
  const gen = d.files.filter((f) => isGenerated(f.path));
  const row = (f, cls = '') => `<li${cls}>
      <button class="filebtn" data-act="difffile" data-id="${esc(id)}" data-path="${esc(f.path)}" aria-expanded="false">
        <span class="fst" title="${esc(f.status)}">${FILE_STATUS[f.status] || '?'}</span>
        <span class="fpath">${f.guarded ? (f.guarded_kind === 'added_only' ? '<span class="warn-soft">Guarded</span> ' : '<strong class="warn">Guarded</strong> ') : ''}${esc(f.old_path ? `${f.old_path} → ${f.path}` : f.path)}</span>
        <span class="fnum">${f.binary ? 'binary' : `<span class="d-add">+${f.truncated ? '≥' : ''}${f.additions}</span> <span class="d-del">−${f.deletions}</span>`}</span>
      </button><div class="patch hidden"></div></li>`;
  box.innerHTML = `
    <div class="meta">${count}${d.truncated ? ' · list cut at 500 files' : ''} · since ${box.dataset.ref ? `${esc(box.dataset.ref)} ` : ''}<code>${esc(d.base.slice(0, 8))}</code></div>
    ${d.note ? `<div class="meta warn">${esc(d.note)}</div>` : ''}
    <ul class="files">${d.files.filter((f) => !isGenerated(f.path)).map((f) => row(f)).join('')}
    ${gen.length ? `<li><button class="filebtn gen" data-act="genfiles" aria-expanded="false">
      <span class="fpath">Lock and generated files (${gen.length})</span><span class="fnum">${sum(gen)}</span></button></li>
      ${gen.map((f) => row(f, ' class="gen hidden"')).join('')}` : ''}</ul>`;
}

// toggleFileDiff opens or closes one file's diff; the patch is fetched once. Every diff but
// the last file's ends with a "Next file" step.
async function toggleFileDiff(btn) {
  const box = btn.nextElementSibling;
  const open = !box.classList.toggle('hidden');
  btn.setAttribute('aria-expanded', String(open));
  if (!open || box.dataset.loaded) return;
  box.innerHTML = '<div class="meta">Loading…</div>';
  try {
    const d = await api(`/api/v1/tasks/${btn.dataset.id}/diff?path=${encodeURIComponent(btn.dataset.path)}`);
    const files = $$('#changes [data-act="difffile"]');
    box.dataset.loaded = '1';
    box.innerHTML = (d.binary ? '<div class="meta">Binary file: no text diff.</div>'
      : `${patchToHtml(d.patch)}${d.truncated ? '<div class="meta">Diff cut at 256 KB.</div>' : ''}`)
      + (files[files.length - 1] !== btn ? '<button class="btn next" data-act="nextfile">Next file ›</button>' : '');
    // The CSP refuses inline style attributes; the number column width is set through CSSOM.
    const out = $('.output.diff', box);
    if (out) out.style.setProperty('--nw', `${+out.dataset.nw}ch`);
  } catch (e) { box.innerHTML = `<div class="meta">${esc(e.message)}</div>`; }
}

// showGenerated folds the generated files in or out; folding closes their open diffs.
function showGenerated(show) {
  $('#changes [data-act="genfiles"]').setAttribute('aria-expanded', String(show));
  $$('#changes li.gen').forEach((li) => {
    li.classList.toggle('hidden', !show);
    if (!show) { li.querySelector('.patch').classList.add('hidden'); li.firstElementChild.setAttribute('aria-expanded', 'false'); }
  });
}

// nextFile closes the file whose diff holds the button and opens the one after it.
function nextFile(btn) {
  const files = $$('#changes [data-act="difffile"]');
  const cur = btn.closest('li').querySelector('[data-act="difffile"]');
  const next = files[files.indexOf(cur) + 1];
  if (!next) return;
  toggleFileDiff(cur);
  const li = next.closest('li');
  if (li.classList.contains('hidden')) showGenerated(true);
  if (next.nextElementSibling.classList.contains('hidden')) toggleFileDiff(next);
  li.scrollIntoView({ block: 'start', behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
}

// patchToHtml draws one file's unified patch as numbered rows. The file header (from
// "diff " to the first "@@") becomes short notes; only there do "---"/"+++" lines name
// files. Inside hunks a line's first character alone decides (a removed line may itself
// start with "--"). Added and context lines carry the new line number, removed lines the
// old one. An empty line is a blank context line (git drops its leading space under
// diff.suppressBlankEmpty); any other line matches nothing known and gets no number.
const HUNK_RE = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)$/;
function patchToHtml(patch) {
  let header = false, oldNo = 0, newNo = 0, oldMode = '', maxNo = 0;
  const note = (t) => `<div class="fmeta">${esc(t)}</div>`;
  const row = (cls, no, sg, tx) => {
    maxNo = Math.max(maxNo, +no || 0);
    return `<div class="ln${cls}"><span class="no">${no}</span><span class="sg">${sg}</span><span class="tx">${esc(tx) || ' '}</span></div>`;
  };
  const html = patch.replace(/\n$/, '').split('\n').map((l) => {
    if (l.startsWith('diff ')) { header = true; return ''; }
    const h = HUNK_RE.exec(l);
    if (h) {
      header = false; oldNo = +h[1]; newNo = +h[2];
      const ctx = h[3].trim().replace(/\s*\{$/, '');
      return `<div class="hunk">⋯ line ${newNo || oldNo}${ctx ? ` · ${esc(ctx.length > 60 ? `${ctx.slice(0, 60)}…` : ctx)}` : ''}</div>`;
    }
    if (header) {
      if (l.startsWith('new file')) return note('New file'); // "new file mode", or hostd's "new file (untracked)"
      if (l.startsWith('deleted file mode')) return note('Deleted file');
      if (l.startsWith('rename from ')) return note(`renamed from ${l.slice(12)}`);
      if (l.startsWith('old mode ')) { oldMode = l.slice(9); return ''; }
      if (l.startsWith('new mode ')) return note(`mode ${oldMode} → ${l.slice(9)}`);
      return ''; // index, ---, +++, similarity index, rename to
    }
    if (l.startsWith('+')) return row(' a', newNo++, '+', l.slice(1));
    if (l.startsWith('-')) return row(' r', oldNo++, '−', l.slice(1));
    if (l.startsWith(' ') || l === '') { oldNo++; return row('', newNo++, '', l.slice(1)); }
    if (l.startsWith('\\')) return note(l.slice(2));
    return row('', '', '', l);
  }).join('');
  // The number column is as wide as the largest number shown, at least three digits.
  return `<div class="output diff" data-nw="${Math.max(3, String(maxNo).length)}">${html}</div>`;
}

// shownCommand escapes the server's marked-up target (target_shown: invisible characters
// already replaced by ⟨TAB⟩, ⟨U+202E⟩, …) and highlights the markers. Escape first, then mark.
function shownCommand(a) {
  return esc(a.target_shown ?? a.target).replace(/⟨(TAB|CR|U\+[0-9A-F]{4,6})⟩/g, '<mark class="inv">$&</mark>');
}

function approvalCard(a) {
  if (a.action === 'AskUserQuestion') return questionCard(a);
  const t = a.target || '';
  const lines = t.split('\n').length;
  const size = `${[...t].length} characters${lines > 1 ? `, ${lines} lines` : ''}${a.input_cut ? ' — cut, not the whole request' : ''}`;
  return `<div class="card">
    <h3>Approval needed · risk ${esc(a.risk_level)}</h3>
    <div><b>${esc(a.action)}</b> <span class="meta">${size}</span></div>
    <pre class="cmd">${shownCommand(a)}</pre>
    ${a.reason ? `<div class="meta">${esc(a.reason)}</div>` : ''}
    <div class="meta">Expires ${new Date(a.expires_at).toLocaleTimeString()}</div>
    ${a.input_cut ? '<div class="meta warn">Too long to review on the phone: reject it here, or answer the agent\'s prompt in the terminal.</div>' : ''}
    <div class="actions">
      <button class="btn ok" data-act="approve" data-id="${a.id}" data-task="${a.task_id}"${a.input_cut ? ' disabled' : ''}>Approve</button>
      <button class="btn danger" data-act="reject" data-id="${a.id}" data-task="${a.task_id}">Reject</button>
    </div></div>`;
}

// ---------------------------------------------------------------- agent questions
// An agent question (Claude's AskUserQuestion) is answered, not approved: Approve alone would
// do nothing in Claude. Its questions come whole from the stored request; a cut one can only
// be answered in the terminal (or rejected here).
function questionsOf(a) {
  if (a.input_cut) return null;
  try { return checkedQuestions(JSON.parse(a.tool_input).questions); } catch { return null; }
}
// checkedQuestions accepts only the shape Claude sends; anything else is answered in the
// terminal, so a malformed request cannot break the sheet.
function checkedQuestions(qs) {
  const str = (v) => typeof v === 'string';
  const ok = Array.isArray(qs) && qs.length && qs.every((q) => q && str(q.question) && q.question.trim()
    && Array.isArray(q.options) && q.options.every((o) => o && str(o.label)));
  return ok ? qs : null;
}
function questionCard(a) {
  const qs = questionsOf(a);
  return `<div class="card">
    <h3>The agent asks</h3>
    ${qs ? questionFormHTML(a.id, a.task_id, qs) : `<div class="meta warn">Too long to show on the phone: answer it in the terminal, or reject it here.</div>
      <div class="actions"><button class="btn danger" data-act="reject" data-id="${esc(a.id)}" data-task="${esc(a.task_id)}">Reject</button></div>`}
    <div class="meta">Expires ${new Date(a.expires_at).toLocaleTimeString()}</div></div>`;
}
// questionFormHTML: tapping an option only selects it; Send delivers, so a wrong tap can
// still be changed. Multi-select questions toggle; the text box replaces the options.
function questionFormHTML(approvalId, taskId, qs) {
  S.qdata[approvalId] = qs;
  return `<form class="question" data-question="${esc(approvalId)}" data-task="${esc(taskId)}">
    ${qs.map((q, i) => `<fieldset data-q="${i}"${q.multiSelect ? ' data-multi="1"' : ''}>
      ${q.header || q.multiSelect ? `<div class="meta">${esc([typeof q.header === 'string' && q.header, q.multiSelect && 'choose one or more'].filter(Boolean).join(' · '))}</div>` : ''}
      <div class="qtext">${esc(q.question)}</div>
      <div class="opts">${q.options.map((o) => `<button type="button" class="btn opt" aria-pressed="false" data-opt="${esc(o.label)}">${esc(o.label)}${typeof o.description === 'string' && o.description ? `<span class="meta">${esc(o.description)}</span>` : ''}</button>`).join('')}</div>
      <input name="other" maxlength="2000" placeholder="Or type your own answer" autocomplete="off">
    </fieldset>`).join('')}
    <div class="acts"><button class="btn ok" type="submit" disabled>Send answer</button>
    <button class="btn danger" type="button" data-qreject>Reject</button></div></form>`;
}
function qState(id, i) {
  const d = (S.qdrafts[id] ||= {});
  return (d[i] ||= { picks: [], other: '' });
}
// paintQuestion shows the kept selection and enables Send once every question has an answer.
function paintQuestion(f) {
  let complete = true;
  f.querySelectorAll('fieldset').forEach((fs) => {
    const st = qState(f.dataset.question, fs.dataset.q);
    fs.querySelectorAll('[data-opt]').forEach((b) => {
      const on = st.picks.includes(b.dataset.opt);
      b.classList.toggle('on', on); b.setAttribute('aria-pressed', String(on));
    });
    const inp = fs.querySelector('input');
    if (inp.value !== st.other) inp.value = st.other;
    if (!st.picks.length && !st.other.trim()) complete = false;
  });
  f.querySelector('[type=submit]').disabled = !complete;
}
function pickOption(b) {
  const f = b.closest('form'), fs = b.closest('fieldset'), st = qState(f.dataset.question, fs.dataset.q), label = b.dataset.opt;
  if (fs.dataset.multi) st.picks = st.picks.includes(label) ? st.picks.filter((x) => x !== label) : [...st.picks, label];
  else st.picks = st.picks[0] === label ? [] : [label];
  st.other = '';
  $$(`form[data-question="${CSS.escape(f.dataset.question)}"]`).forEach(paintQuestion); // Inbox and sheet may both show it
}
// questionAnswers maps each question's exact text (from the parsed request, not the page) to
// its answer: the typed text, or the picked labels in the agent's order joined with ", "
// (what Claude expects for multi-select).
function questionAnswers(f) {
  const qs = S.qdata[f.dataset.question], out = {};
  if (!qs) return null;
  for (const fs of f.querySelectorAll('fieldset')) {
    const st = qState(f.dataset.question, fs.dataset.q);
    const labels = [...fs.querySelectorAll('[data-opt]')].map((b) => b.dataset.opt).filter((l) => st.picks.includes(l));
    const v = st.other.trim() || labels.join(', ');
    if (!v) return null;
    out[qs[fs.dataset.q].question] = v;
  }
  return out;
}
function markNoteRead(el) {
  const note = el.closest('[data-note].note');
  if (note) readCard(note); else refreshUnread();
}
function afterQuestion(f) {
  const task = f.dataset.task;
  markNoteRead(f);
  if (sheetShows(`task:${task}`)) openTask(task);
  if (S.tab === 'inbox') { S.inboxStale = false; afterInboxAction(); }
}
async function sendAnswer(f) {
  const btn = f.querySelector('[type=submit]'), id = f.dataset.question;
  const answers = questionAnswers(f);
  if (!answers || btn.disabled) return;
  btn.disabled = true;
  try {
    await api(`/api/v1/approvals/${id}/answer`, { method: 'POST', body: { task_id: f.dataset.task, answers } });
    delete S.qdrafts[id];
    toast('Answer sent to the agent');
  } catch (e) { toast(e.message, 'error'); btn.disabled = false; return; }
  afterQuestion(f);
}

async function newTaskForm() {
  try {
    const [p, r] = await Promise.all([api('/api/v1/providers'), api('/api/v1/repositories')]);
    S.providers = p; S.repos = r.repositories || [];
    S.roots = r.allowed_roots || [];
    S.defaultIsolation = r.default_isolation || 'auto';
    S.defaultBaseRef = r.default_base_ref || '';
  } catch (e) { toast(e.message, 'error'); return; }
  const cats = ['coding', 'code_review', 'testing', 'debugging', 'research', 'design', 'documentation', 'operations'];
  // Instructions and repository up front; the title defaults to the first line of the
  // instructions (titleFrom). The rest sits under "Advanced options", preset from the
  // previous task. A task is created with a registered repository; with none registered the
  // form says so and offers "Register repository…".
  const last = store.get('taskDefaults', {});
  openSheet('New task', `
    <form id="taskForm">
      <div class="field"><label>Instructions</label><textarea name="description" required placeholder="What should the agent do?"></textarea></div>
      <div class="field"><label>Acceptance criteria (optional, one per line)</label><textarea name="acceptance_criteria" rows="3" placeholder="What must be true when the task is done?"></textarea></div>
      ${S.repos.length
        ? `<div class="field"><label>Repository</label><select name="repository_id">${S.repos.map((x) => `<option value="${esc(x.id)}">${esc(x.name)}</option>`).join('')}</select></div>`
        : '<div class="field"><input type="hidden" name="repository_id" value=""><div class="meta norepo">No repository is registered yet. Tap “Register repository…” below, then create the task.</div></div>'}
      <details class="adv"><summary>Advanced options</summary>
        <div class="field"><label>Title (optional)</label><input name="title" maxlength="200" placeholder="First line of the instructions"></div>
        <div class="row">
          <div class="field"><label>Agent</label><select name="provider">${S.providers.map((x) => `<option value="${esc(x.provider)}" ${x.available ? '' : 'disabled'}>${esc(x.display_name)}${x.available ? '' : ' (not installed)'}</option>`).join('')}</select></div>
          <div class="field"><label>Category</label><select name="category">${cats.map((c) => `<option value="${c}">${c.replace('_', ' ')}</option>`).join('')}</select></div>
        </div>
        <div class="field"><label>Mode</label><select name="mode"><option value="interactive">interactive (terminal)</option><option value="headless">headless (structured)</option></select></div>
        <div class="field"><label>Isolation</label><select name="isolation"><option value="auto">auto — git worktree when the repo is busy</option><option value="worktree">always a new git worktree</option><option value="none">none</option></select></div>
        <div class="field"><label>Branch from (new worktree only)</label><input name="branch_from" maxlength="200" autocapitalize="off" autocorrect="off" spellcheck="false" placeholder="${esc(S.defaultBaseRef || 'main checkout HEAD')}"></div>
        <div class="meta">Allowed roots: ${S.roots.length ? S.roots.map(esc).join(', ') : 'none configured (set workspace.allowed_repository_paths)'}</div>
      </details>
      <details class="agentopts"><summary>Model and effort (optional)</summary>
        <div class="row">
          <div class="field"><label>Model</label><input name="model" maxlength="100" autocapitalize="off" autocorrect="off" spellcheck="false" placeholder="agent default"></div>
          <div class="field"><label>Effort</label><select name="effort"></select></div>
        </div>
      </details>
      <div class="actions"><button class="btn primary"${S.repos.length ? '' : ' disabled'}>Create task</button><button type="button" class="btn" data-act="addrepo">Register repository…</button></div>
    </form>`);
  const form = $('#taskForm');
  // Restore a remembered choice only while it is still offered (and, for agents, installed).
  const pick = (name, value) => {
    const opt = value != null && [...form.elements[name].options].find((o) => o.value === value && !o.disabled);
    if (opt) form.elements[name].value = value;
    return !!opt;
  };
  if (!pick('provider', last.provider)) {
    const first = S.providers.find((x) => x.available);
    if (first) form.elements.provider.value = first.provider;
  }
  pick('category', last.category); pick('mode', last.mode); pick('repository_id', last.repository_id);
  syncAgentOpts();
  form.elements.provider.addEventListener('change', syncAgentOpts);
  const iso = form.elements.isolation;
  syncIsolation();
  form.elements.repository_id.addEventListener('change', (e) => {
    if (!iso.dataset.touched) syncIsolation(); else syncBranchFrom();
  });
  iso.addEventListener('change', () => { iso.dataset.touched = '1'; syncBranchFrom(); });
}

// The model and effort fields offer only what the chosen agent takes (its capabilities); a
// disabled field is not sent, and the section hides when the agent takes neither.
function syncAgentOpts() {
  const form = $('#taskForm');
  const p = S.providers.find((x) => x.provider === form.elements.provider.value) || {};
  const efforts = p.efforts || [];
  const model = form.elements.model, effort = form.elements.effort;
  const keep = effort.value;
  effort.innerHTML = `<option value="">agent default</option>${efforts.map((e) => `<option value="${esc(e)}">${esc(e)}</option>`).join('')}`;
  if (efforts.includes(keep)) effort.value = keep;
  model.disabled = !p.model; model.closest('.field').classList.toggle('hidden', !p.model);
  effort.disabled = !efforts.length; effort.closest('.field').classList.toggle('hidden', !efforts.length);
  $('.agentopts', form).classList.toggle('hidden', !p.model && !efforts.length);
}

// Preselect the chosen repository's isolation (its config override or the default) until
// the user picks one; auto when there is no repository.
function syncIsolation() {
  const repo = S.repos.find((x) => x.id === $('#taskForm [name=repository_id]').value);
  $('#taskForm [name=isolation]').value = repo ? (repo.isolation || S.defaultIsolation) : 'auto';
  syncBranchFrom();
}
// "Branch from" only applies to a new worktree; a disabled field is not sent. Its
// placeholder is where the worktree starts when left empty: the chosen repository's start
// point (its config override or the default).
function syncBranchFrom() {
  const field = $('#taskForm [name=branch_from]');
  const repo = S.repos.find((x) => x.id === $('#taskForm [name=repository_id]').value);
  field.placeholder = (repo ? repo.base_ref : S.defaultBaseRef) || 'main checkout HEAD';
  field.disabled = $('#taskForm [name=isolation]').value !== 'worktree';
}

// Starting a task can wait for its worktree's start point to be fetched (up to 30 s when
// the remote is unreachable) and for the worktree to be checked out, so launch requests get
// more time than the default.
const LAUNCH_TIMEOUT = 45;

// titleFrom makes a task title from its instructions: the first non-empty line, trimmed,
// cut to 80 characters at the last space (hard cut without one), with "…" when cut. A
// trailing ":" ";" or "," is dropped: the line usually introduces what follows.
function titleFrom(text) {
  const line = (String(text).split('\n').map((l) => l.trim()).find(Boolean) || '').replace(/\s+/g, ' ').replace(/\s*[:;,]+$/, '');
  const chars = [...line];
  if (chars.length <= 80) return line;
  const head = chars.slice(0, 80).join('');
  const sp = chars[80] === ' ' ? head.length : head.lastIndexOf(' '); // a word ending at 80 stays whole
  return (sp > 0 ? head.slice(0, sp) : head).trimEnd() + '…';
}

async function submitTask(form) {
  const f = new FormData(form);
  const body = Object.fromEntries(f.entries());
  body.start = true;
  if (!String(body.title || '').trim()) body.title = titleFrom(body.description);
  if (!body.title) { toast('Write what the agent should do first', 'error'); form.elements.description.focus(); return; }
  // One criterion per non-empty line; hostd checks the count and length.
  const criteria = String(body.acceptance_criteria || '').split('\n').map((l) => l.trim()).filter(Boolean);
  if (criteria.length) body.acceptance_criteria = criteria; else delete body.acceptance_criteria;
  // One request at a time: a second tap while the first is still fetching makes a duplicate task.
  const btn = form.querySelector('button.primary');
  const label = btn.textContent;
  btn.disabled = true;
  btn.textContent = 'Creating…'; // short: a longer label wraps and moves the form
  try {
    const t = await api('/api/v1/tasks', { method: 'POST', body, timeout: LAUNCH_TIMEOUT });
    // Remembered for the next form; a storage failure must not report the created task as failed.
    try { store.set('taskDefaults', { provider: body.provider, category: body.category, mode: body.mode, repository_id: body.repository_id }); } catch { /* not remembered */ }
    closeSheet(); toast(`${t.status === 'CREATED' ? 'Created' : STATUS_LABEL[t.status] || t.status}: ${t.title}`);
    S.taskFilter = 'active'; $$('#taskFilter button').forEach((b) => b.classList.toggle('on', b.dataset.f === 'active'));
    loadTasks();
  } catch (e) {
    toast(e.message, 'error');
    btn.disabled = false; btn.textContent = label;
  }
}

function addRepoForm() {
  openSheet('Register repository', `
    <form id="repoForm">
      <div class="field"><label>Path to a git repository</label><input name="path" required placeholder="${esc((S.roots || [])[0] || '/path/to/repo')}"></div>
      <div class="field"><label>Name (optional)</label><input name="name" placeholder="api-server"></div>
      <div class="actions"><button class="btn primary">Register</button></div>
    </form>`);
}

// ---------------------------------------------------------------- terminal
// The terminal opens on the session of the task the user came from; the picker (behind
// "Switch session") lists the sessions of tasks that are not archived, plus the open one.
async function loadSessions(selectId) {
  let sessions = [];
  try {
    // Each session comes with its task's title, status, archived flag and repository name.
    const s = await api('/api/v1/sessions?with_task=1');
    sessions = (s.sessions || []).map((x) => ({ ...x, title: (x.task && x.task.title) || short(x.task_id) }));
  } catch (e) { $('#term').textContent = e.message; setTermStatus('Host unreachable', 'err'); return; }
  const want = selectId || S.session;
  const shown = sessions.filter((x) => !(x.task && x.task.archived) || x.id === want);
  const pick = $('#sessionPick');
  pick.innerHTML = shown.length ? shown.map((x) => `<option value="${esc(x.id)}">${esc(x.title)} · ${esc(x.state)}</option>`).join('') : '<option value="">No sessions yet</option>';
  if (want && shown.some((x) => x.id === want)) pick.value = want;
  S.session = pick.value || null;
  $('#switchBtn').classList.toggle('hidden', shown.length < 2);
  pick.classList.add('hidden');
  const cur = shown.find((x) => x.id === S.session);
  paintTermHead(cur);
  $('#sshInfo').classList.add('hidden');
  if (S.session) startTerm(); else { $('#term').textContent = 'Start a task to get a terminal session.'; setTermStatus('No session', ''); }
}
// Which task this terminal belongs to: its title, repository and status pill.
function paintTermHead(cur) {
  const t = cur && cur.task;
  $('#termName').textContent = cur ? cur.title : 'Terminal';
  $('#termRepo').textContent = t ? `· ${t.repo_name || ''}` : '';
  $('#termTask').innerHTML = t ? statusPill(t.status) : '';
}
function setTermStatus(text, cls) { const p = $('#termStatus'); p.textContent = text; p.className = `pill ${cls || ''}`; }
function stopTerm() {
  clearInterval(S.termTimer); S.termTimer = null;
  clearTimeout(S.termRetry); S.termRetry = null;
  if (S.termWS) { S.termWS.onclose = null; S.termWS.close(); S.termWS = null; }
  S.termGot = false;
}
// Opening a session fits it to this screen, so a phone does not get a 120-column
// pane cut off on the right. The host refuses while a laptop/SSH client is attached.
// The screen then arrives over a WebSocket, only when it changes; if that cannot be
// opened the tab polls once a second as before.
function startTerm() { stopTerm(); S.termLines = []; S.termBackoff = 1000; fitTerm(true); openTermStream(true); }
function startTermPolling() {
  stopTerm();
  refreshTerm(true);
  S.termTimer = setInterval(() => refreshTerm(false), 1000);
}
// The text, scroll position and status line of the terminal view. first scrolls to the end.
function paintTerm(text, live, alive, first) {
  const term = $('#term');
  const atBottom = term.scrollHeight - term.scrollTop - term.clientHeight < 30;
  const html = ansiToHtml(text);
  if (term._last !== html) { term.innerHTML = html; term._last = html; }
  if (first || (S.follow && atBottom)) term.scrollTop = term.scrollHeight;
  if (live && alive) setTermStatus('● Live', 'live');
  else if (live) setTermStatus('Agent exited · last output', 'ended');
  else setTermStatus('Session ended · showing saved output', 'ended');
}
function openTermStream(first) {
  const sid = S.session, p = activeProfile();
  const tok = localStorage.getItem(tokenKey(p));
  if (!sid || !tok) { startTermPolling(); return; }
  let ws;
  try { ws = new WebSocket(wsURL(p, `/api/v1/sessions/${sid}/stream`)); } catch { startTermPolling(); return; }
  S.termWS = ws; S.termGot = false;
  let firstScreen = first;
  ws.onopen = () => ws.send(JSON.stringify({ type: 'auth', token: tok, lines: 1000, ansi: true }));
  ws.onmessage = (m) => {
    if (S.termWS !== ws || S.tab !== 'terminal') return;
    let msg; try { msg = JSON.parse(m.data); } catch { return; }
    if (msg.type === 'hello') checkHostVersion(p, msg.version);
    else if (msg.type === 'screen') {
      S.termGot = true; S.termBackoff = 1000;
      // Keep the lines before `from`, replace the rest: only the changed tail is sent.
      S.termLines = S.termLines.slice(0, msg.from).concat(msg.lines);
      paintTerm(S.termLines.join('\n'), msg.live, msg.alive, firstScreen);
      firstScreen = false;
      if (!msg.live) { ws.onclose = null; ws.close(); S.termWS = null; } // ended: nothing more will come
    } else if (msg.type === 'error') {
      ws.onclose = null; ws.close(); S.termWS = null;
      if (S.termGot) setTermStatus(msg.error, 'err'); else startTermPolling();
    }
  };
  ws.onclose = () => {
    if (S.termWS !== ws) return;
    S.termWS = null;
    if (!S.termGot) { startTermPolling(); return; } // never worked here (proxy, old host): poll
    setTermStatus('Disconnected · retrying', 'err');
    S.termRetry = setTimeout(() => { if (S.tab === 'terminal' && S.session === sid) openTermStream(false); }, S.termBackoff);
    S.termBackoff = Math.min(S.termBackoff * 2, 10000);
  };
}
// Right after typing or a resize the next screen is wanted at once; a stream pushes it,
// polling has to ask.
const pokeTerm = (ms) => { if (S.termTimer) setTimeout(() => refreshTerm(false), ms); };
async function refreshTerm(first) {
  if (!S.session || S.tab !== 'terminal') return;
  try {
    const d = await api(`/api/v1/sessions/${S.session}/output?ansi=1&lines=1000`);
    let alive = false;
    if (d.live) { const st = await api(`/api/v1/sessions/${S.session}`).catch(() => null); alive = !!(st && st.alive); }
    paintTerm(d.output.replace(/\n+$/, ''), d.live, alive, first);
  } catch (e) {
    setTermStatus(e.kind === 'host_down' ? 'hostd not responding · retrying'
      : e.kind === 'network' || e.kind === 'timeout' ? 'Disconnected · retrying' : e.message, 'err');
  }
}
async function sendTerm(text, keys) {
  if (!S.session) return;
  try { await api(`/api/v1/sessions/${S.session}/input`, { method: 'POST', body: { text, keys } }); pokeTerm(150); }
  catch (e) { toast(e.message, 'error'); }
}
// quiet: automatic fit on open; stays silent when the host declines (another device
// attached, or the session has ended).
async function fitTerm(quiet = false) {
  if (!S.session) return;
  const term = $('#term');
  const probe = document.createElement('span'); probe.textContent = 'M'.repeat(10); term.appendChild(probe);
  const cw = probe.getBoundingClientRect().width / 10; const ch = probe.getBoundingClientRect().height || 16; probe.remove();
  const cols = Math.max(20, Math.floor((term.clientWidth - 20) / cw)); const rows = Math.max(5, Math.floor((term.clientHeight - 20) / ch));
  try {
    await api(`/api/v1/sessions/${S.session}/resize`, { method: 'POST', body: { cols, rows } });
    if (!quiet) toast(`Resized to ${cols}×${rows}`);
    pokeTerm(300);
  } catch (e) {
    if (!quiet) toast(e.message, e.status === 409 ? 'info' : 'error');
  }
}
async function showSSH() {
  const box = $('#sshInfo');
  try {
    const [info, sess] = await Promise.all([api('/api/v1/host/ssh'), api(`/api/v1/sessions/${S.session}`)]);
    const p = activeProfile();
    const host = p.host || location.hostname;
    const user = p.sshUser || info.username;
    const cmd = `ssh -t -p ${p.sshPort || info.port} ${user}@${host} ${sess.attach_command}`;
    box.innerHTML = `<h3>Attach with any SSH app</h3>
      <div class="mono">${esc(cmd)}</div>
      <p class="meta">Uses your SSH key; the session keeps running when you disconnect (detach with Ctrl+B then D).</p>
      <h3>Host key fingerprints — compare on first connect</h3>
      ${(info.host_key_fingerprints || []).map((f) => `<div class="mono">${esc(f)}</div>`).join('') || '<div class="meta">No readable host keys (is Remote Login / sshd enabled?)</div>'}
      <p class="meta">${esc(info.note)}</p>
      <button class="btn small" data-act="copytext" data-text="${esc(cmd)}">Copy command</button>`;
    box.classList.remove('hidden');
  } catch (e) { toast(e.message, 'error'); }
}

// Minimal SGR renderer: colours (16 + bright), bold/dim/italic/underline, reset.
function ansiToHtml(text) {
  let out = ''; let open = false; let cls = new Set();
  const re = /\x1b\[([0-9;?]*)([A-Za-z])|\x1b\][^\x07]*\x07|\x1b[()][A-Z0-9]|\x1b[=>]/g;
  let last = 0; let m;
  const flush = (s) => { if (s) out += esc(s); };
  while ((m = re.exec(text))) {
    flush(text.slice(last, m.index)); last = re.lastIndex;
    if (m[2] !== 'm') continue;
    const codes = (m[1] || '0').split(';').map((x) => parseInt(x || '0', 10));
    for (let i = 0; i < codes.length; i++) {
      const c = codes[i];
      if (c === 0) cls = new Set();
      else if (c === 1) cls.add('a-b'); else if (c === 2) cls.add('a-d'); else if (c === 3) cls.add('a-i'); else if (c === 4) cls.add('a-u');
      else if (c === 22) { cls.delete('a-b'); cls.delete('a-d'); } else if (c === 23) cls.delete('a-i'); else if (c === 24) cls.delete('a-u');
      else if ((c >= 30 && c <= 37) || (c >= 90 && c <= 97)) { [...cls].filter((k) => k.startsWith('f')).forEach((k) => cls.delete(k)); cls.add('f' + c); }
      else if (c === 39) [...cls].filter((k) => k.startsWith('f')).forEach((k) => cls.delete(k));
      else if ((c >= 40 && c <= 47) || (c >= 100 && c <= 107)) { [...cls].filter((k) => k.startsWith('b') && k !== 'a-b').forEach((k) => cls.delete(k)); cls.add('b' + c); }
      else if (c === 49) [...cls].filter((k) => /^b\d/.test(k)).forEach((k) => cls.delete(k));
      else if (c === 38 || c === 48) { i += codes[i + 1] === 5 ? 2 : 4; } // 256/true colour: skipped
    }
    if (open) { out += '</span>'; open = false; }
    if (cls.size) { out += `<span class="${[...cls].join(' ')}">`; open = true; }
  }
  flush(text.slice(last));
  if (open) out += '</span>';
  return out;
}

// ---------------------------------------------------------------- resources
function loadResources() { loadAgentCards(); loadHost(); }

// Agent cards: drawn from GET /usage/agents as the host sends them, one card per installed
// agent and no provider name in this file. Sections without data are left out; nothing is
// estimated. The period is remembered on this device, an open Details per card in memory.
const PERIOD_NEXT = { today: '7d', '7d': 'all' };
const PERIOD_WORDS = { today: ['today', 'today'], '7d': ['in 7 days', '7 days'], all: ['yet', 'all'] };
let agentPeriod = store.get('agentPeriod', 'today');
const isPeriod = (p) => Object.hasOwn(PERIOD_WORDS, p);
if (!isPeriod(agentPeriod)) agentPeriod = 'today';
let agentCards = null; let agentCardsReq = 0; let usageReload = 0;
const agentOpen = new Set();
const fmtCount = (n) => {
  if (n < 1000) return String(n);
  const [d, u] = n < 999_500 ? [1e3, 'K'] : [1e6, 'M']; const v = n / d; // 999,999 is "1M", not "1000K"
  return `${v < 100 ? +v.toFixed(1) : Math.round(v)}${u}`;
};
const pad2 = (n) => String(n).padStart(2, '0');
const hhmm = (d) => `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
const DOW = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
// whenText: clock time in this device's zone, with the day when it is not today ("Sun 27/12 07:58").
const whenText = (d, now) => (d.toDateString() === now.toDateString() ? hhmm(d) : `${DOW[d.getDay()]} ${pad2(d.getDate())}/${pad2(d.getMonth() + 1)} ${hhmm(d)}`);
// spanText: a duration as "2h 14m", "3d 4h" or "31m".
const spanText = (ms) => {
  const m = Math.max(0, Math.round(ms / 60000)); const d = Math.floor(m / 1440); const h = Math.floor(m % 1440 / 60);
  return d ? `${d}d ${h}h` : h ? `${h}h ${m % 60}m` : `${m}m`;
};
const windowText = (min, name) => (!min ? name : min === 10080 ? 'Week' : min % 1440 === 0 ? `${min / 1440}d` : min % 60 === 0 ? `${min / 60}h` : `${min}m`);
// modelText drops the agent's own name from a model ("claude-opus-5-5" → "opus-5-5") when a name is left.
const modelText = (model, provider) => { const rest = model.startsWith(`${provider}-`) ? model.slice(provider.length + 1) : ''; return /[a-z]/i.test(rest) ? rest : model; };

function limitRowHtml(l, now, name) {
  const win = esc(windowText(l.window_minutes, l.window)); const reset = new Date(l.resets_at);
  // Stale also when the reset passed after the cards were loaded (the phone was asleep). The
  // old percentage no longer holds and none is guessed: the next session of the agent, in a
  // hostd task or not, brings the new window's reading.
  if (l.stale || reset <= now) {
    return `<div class="limit-row"><div class="lbl muted"><span>${win}</span><span>reset, no reading yet</span></div>
      <div class="bar stale" role="img" aria-label="${esc(name)} ${win} window: reset at ${whenText(reset, now)}, no reading yet"></div>
      <div class="meta">Reset at ${whenText(reset, now)}${reset.toDateString() === now.toDateString() ? ' today' : ''} · updates with the next ${esc(name)} session</div></div>`;
  }
  const left = Math.max(0, Math.min(100, Math.round(100 - l.used_percent)));
  return `<div class="limit-row"><div class="lbl"><span>${win}</span><b>${left}% left</b></div>
    <div class="bar" role="meter" aria-label="${esc(name)} ${win} window, ${left} percent left" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${left}" aria-valuetext="${left}% left"><i class="${left <= 10 ? 'hot' : left <= 30 ? 'warn' : ''}" data-w="${left}"></i></div>
    <div class="meta">Resets ${whenText(reset, now)} · in ${spanText(reset - now)}</div></div>`;
}

function agentCardHtml(a, period, now) {
  const name = a.provider.charAt(0).toUpperCase() + a.provider.slice(1);
  const t = a.totals;
  let html = `<div class="agent-head"><h2>${esc(name)}</h2>${a.version ? `<span class="pill">${esc(a.version)}</span>` : ''}
    <span class="live-state${a.running_tasks ? ' on' : ''}">${a.running_tasks ? `${a.running_tasks} active` : 'idle'}</span></div>`;
  if (a.limits.length) {
    const seen = new Date(Math.max(...a.limits.map((l) => new Date(l.observed_at).getTime())));
    html += `<div class="limits">${a.limits.map((l) => limitRowHtml(l, now, name)).join('')}
      <div class="meta">As of ${whenText(seen, now)} (${spanText(now - seen)} ago), from the last ${esc(name)} session.</div></div>`;
  }
  if (!t.tasks) {
    const next = PERIOD_NEXT[period];
    return `${html}<div class="empty-period"><span>No ${esc(name)} sessions ${PERIOD_WORDS[period][0]}.</span>${next ? `<button class="btn small" data-period="${next}">Show ${PERIOD_WORDS[next][1]}</button>` : ''}</div>`;
  }
  const tile = (num, lbl) => `<div class="tile"><div class="num">${num}</div><div class="lbl">${lbl}</div></div>`;
  html += `<div class="tiles">${tile(fmtCount(t.output_tokens), 'Output')}${tile(fmtCount(t.input_tokens), 'Input, uncached')}${tile(t.cache_hit_percent == null ? '—' : `${Math.round(t.cache_hit_percent)}%`, 'Cache hit')}</div>`;
  const pct = (n) => (t.output_tokens ? Math.round(n / t.output_tokens * 100) : 0);
  const models = a.by_model.map((m, i) => ({ ...m, short: modelText(m.model, a.provider), c: `c${Math.min(i, 3)}` }));
  const tasks = `${t.tasks} task${t.tasks === 1 ? '' : 's'}`;
  const open = agentOpen.has(a.provider);
  if (open) {
    html += `<div><div class="sub">Output by model · from the transcripts</div>
      <div class="stack" role="img" aria-label="${esc(models.map((m) => `${m.short} ${pct(m.output_tokens)} percent`).join(', '))}">${models.map((m) => `<i class="${m.c}" data-w="${pct(m.output_tokens)}"></i>`).join('')}</div>
      <div class="legend">${models.map((m) => `<span><i class="${m.c}" aria-hidden="true"></i><b>${esc(m.short)}</b> ${fmtCount(m.output_tokens)} · ${pct(m.output_tokens)}%</span>`).join('')}</div></div>
      ${a.top_tasks.length ? `<div><div class="sub">Top tasks by output</div>${a.top_tasks.map((x) => `<button class="top-task" data-open-task="${esc(x.task_id)}"><span class="t">${esc(x.title || short(x.task_id))}</span><span class="meta">${fmtCount(x.output_tokens)}</span><span aria-hidden="true">›</span></button>`).join('')}</div>` : ''}`;
  }
  const sum = open ? `${tasks} ${PERIOD_WORDS[period][0]}` : [...models.slice(0, 2).map((m) => `<b>${esc(m.short)}</b> ${pct(m.output_tokens)}%`), tasks].join(' · ');
  return `${html}<button class="details-toggle" data-agent="${esc(a.provider)}" aria-expanded="${open}"><span class="sum">${sum}</span><span class="go">${open ? 'Hide details ▴' : 'Details ▾'}</span></button>`;
}

function drawAgentCards() {
  if (!agentCards) return;
  const now = new Date();
  $('#agentCards').innerHTML = agentCards.agents.map((a) => `<section class="card agent-card" data-agent="${esc(a.provider)}" aria-label="${esc(a.provider)}">${agentCardHtml(a, agentCards.period, now)}</section>`).join('');
  applyWidths($('#agentCards'));
}

async function loadAgentCards() {
  $$('#agentPeriod button').forEach((b) => { b.classList.toggle('on', b.dataset.p === agentPeriod); b.setAttribute('aria-pressed', String(b.dataset.p === agentPeriod)); });
  const req = ++agentCardsReq;
  try {
    const d = await api(`/api/v1/usage/agents?period=${encodeURIComponent(agentPeriod)}`);
    if (req !== agentCardsReq) return; // a newer period was asked for meanwhile
    agentCards = d; drawAgentCards();
  } catch (e) { if (req === agentCardsReq) renderError('#agentCards', e); }
}

function setAgentPeriod(p) {
  if (!isPeriod(p)) return;
  agentPeriod = p;
  try { store.set('agentPeriod', p); } catch { /* storage off: the choice lasts this visit */ }
  loadAgentCards();
}

async function loadHost() {
  try {
    const [st, rs] = await Promise.all([api('/api/v1/host/status'), api('/api/v1/host/resources?hours=1')]);
    const c = rs.current;
    const hbAge = (Date.now() - new Date(st.last_heartbeat).getTime()) / 1000;
    const g = (name, val, th, detail) => `<div class="gauge"><div class="lbl"><span>${name}</span><span>${val.toFixed(1)}% ${detail ? '· ' + detail : ''}</span></div>
      <div class="bar"><i class="${val >= th && th > 0 ? 'hot' : val >= th * 0.8 ? 'warn' : ''}" data-w="${val}"></i>${th > 0 ? `<b data-l="${th}"></b>` : ''}</div></div>`;
    const wasOpen = $('#hostCard details.more')?.open;
    $('#hostCard').innerHTML = `<h3>${esc(st.hostname)} <span class="pill ${hbAge < 60 ? 'live' : 'ended'}">${hbAge < 60 ? 'online' : 'stale'}</span></h3>
      ${g('CPU', c.cpu_percent, c.thresholds.cpu_percent, `load ${c.load1.toFixed(2)}`)}
      ${g('Memory', c.mem_percent, c.thresholds.memory_percent, `${fmtBytes(c.mem_used_bytes)} / ${fmtBytes(c.mem_total_bytes)}`)}
      ${g('Disk', c.disk_percent, c.thresholds.disk_percent, `${fmtBytes(c.disk_used_bytes)} / ${fmtBytes(c.disk_total_bytes)}`)}
      ${spark(rs.history || [])}
      <div class="meta">Last hour · CPU (blue) and memory (purple)</div>
      <details class="more"${wasOpen ? ' open' : ''}><summary>Details</summary>
      <dl class="kv"><dt>Last heartbeat</dt><dd>${ago(st.last_heartbeat)}</dd>
      <dt>Uptime</dt><dd>${Math.floor(st.uptime_seconds / 3600)}h ${Math.floor(st.uptime_seconds % 3600 / 60)}m</dd>
      <dt>Agent sessions</dt><dd>${st.active_sessions} live</dd>
      <dt>Running tasks</dt><dd>${st.running_tasks} / ${st.max_concurrent_tasks} slots</dd>
      <dt>Pending approvals</dt><dd>${st.pending_approvals}</dd>
      <dt>Sleep</dt><dd>${!st.keep_awake?.enabled ? 'not managed' : st.keep_awake.active ? 'kept awake (tasks active)' : 'allowed (no active tasks)'}</dd>
      <dt>tmux</dt><dd>${st.tmux.available ? esc(st.tmux.version) : '<span class="bad">not installed</span>'}</dd>
      <dt>Listening</dt><dd>${esc(st.bind_address)}${st.tls ? ' · TLS' : ''}${st.loopback_only ? ' · localhost only' : ''}</dd>
      <dt>Platform</dt><dd>${esc(c.os)}/${esc(c.arch)} · ${c.cpu_cores} cores</dd></dl></details>`;
    applyWidths($('#hostCard')); applyLefts($('#hostCard'));
    $('#thresholdCard').innerHTML = `<h3>Alert thresholds</h3>
      <form id="thForm" class="row">
        <div class="field"><label>CPU %</label><input name="cpu_percent" type="number" min="0" max="100" value="${c.thresholds.cpu_percent}"></div>
        <div class="field"><label>Memory %</label><input name="memory_percent" type="number" min="0" max="100" value="${c.thresholds.memory_percent}"></div>
        <div class="field"><label>Disk %</label><input name="disk_percent" type="number" min="0" max="100" value="${c.thresholds.disk_percent}"></div>
        <div class="actions"><button class="btn">Save</button></div>
      </form><div class="meta">The gauges above are measured against these values. Crossings are recorded as events, not Inbox notifications (0 disables).</div>`;
  } catch (e) { renderError('#hostCard', e); }
}
function spark(hist) {
  if (hist.length < 2) return '<div class="meta">Collecting history…</div>';
  const w = 300; const h = 60;
  const line = (key) => hist.map((p, i) => `${(i / (hist.length - 1) * w).toFixed(1)},${(h - p[key] / 100 * h).toFixed(1)}`).join(' ');
  return `<svg class="spark" viewBox="0 0 ${w} ${h}" preserveAspectRatio="none"><polyline fill="none" stroke="#5b8cff" stroke-width="2" points="${line('cpu_percent')}"/><polyline fill="none" stroke="#a57cff" stroke-width="2" points="${line('mem_percent')}"/></svg>`;
}

// ---------------------------------------------------------------- chat
function chatMsg(who, html) {
  const d = document.createElement('div'); d.className = `msg ${who}`; d.innerHTML = html;
  $('#chatLog').appendChild(d); d.scrollIntoView({ block: 'end' }); return d;
}
async function loadChatHints() {
  if ($('#chatHints').childElementCount) return;
  try {
    const d = await api('/api/v1/commands');
    $('#chatHints').innerHTML = d.commands.flatMap((c) => c.examples.slice(0, 1)).map((x) => `<button data-hint="${esc(x)}">${esc(x)}</button>`).join('');
    if (!$('#chatLog').childElementCount) chatMsg('bot', 'Hi — ask about tasks, the host or usage in English or Tiếng Việt. Actions that change something always ask you to confirm.');
  } catch { /* shown when sending */ }
}
async function sendChat(text) {
  chatMsg('me', esc(text));
  try {
    const intent = await api('/api/v1/commands/parse', { method: 'POST', body: { text } });
    if (!intent.command) {
      chatMsg('bot', intent.language === 'vi' ? 'Mình chưa hiểu yêu cầu. Thử: “danh sách task”, “tình trạng máy chủ”, “hủy task 1a2b3c4d”.' : 'I did not recognise a command. Try “list tasks”, “host status”, “cancel task 1a2b3c4d”.');
      return;
    }
    await runCommand({ command: intent.command, args: intent.args, language: intent.language, input: text });
  } catch (e) { chatMsg('bot', esc(e.message)); }
}
async function runCommand(req) {
  try {
    const r = await api('/api/v1/commands/execute', { method: 'POST', body: req });
    const argStr = Object.entries(r.args || {}).map(([k, v]) => `${k}=${v}`).join(' ');
    let acts = '';
    if (r.needs_confirmation) {
      S.chatPending = { ...req, confirm_token: r.confirm_token };
      acts = `<div class="acts"><button class="btn small ok" data-act="confirm">Confirm</button><button class="btn small" data-act="dismiss">Cancel</button></div>`;
    }
    if (r.navigate) acts += `<div class="acts"><button class="btn small" data-act="nav" data-tab="${esc(r.navigate.tab)}" data-task="${esc(r.navigate.task_id || '')}" data-session="${esc(r.navigate.session_id || '')}">Open ${esc(r.navigate.tab)}</button></div>`;
    chatMsg('bot', `<span class="cmd">→ ${esc(r.command)} ${esc(argStr)}</span><br>${esc(r.text)}${acts}`);
  } catch (e) { chatMsg('bot', `<span class="cmd">→ ${esc(req.command)}</span><br>${esc(e.message)}`); }
}

// ---------------------------------------------------------------- inbox
// hostd sends the Inbox ready to show (GET /inbox): filtered, folded per task, each card
// with its buttons and whether it takes a reply. The app only draws it and decides when to
// load it again: a load is skipped when the events seen are already in the list on screen
// (seq <= latest_seq), an older response never overwrites a newer one, and an event that
// arrives during a load triggers one more load only if the list did not include it.
let inboxGen = 0, inboxInFlight = false, inboxDirtySeq = 0, inboxFallback = null;
async function loadInbox() {
  clearTimeout(inboxFallback);
  const gen = ++inboxGen;
  inboxInFlight = true; inboxDirtySeq = 0;
  try {
    const d = await api(`/api/v1/inbox?filter=${encodeURIComponent(S.inboxFilter)}&limit=200`);
    if (gen !== inboxGen) return; // a newer load started: its answer wins
    S.inboxSeq = d.latest_seq || 0;
    setUnread(d.unread);
    renderInbox(d.items || []);
  } catch (e) {
    if (gen === inboxGen) renderError('#inboxList', e);
  } finally {
    if (gen === inboxGen) {
      inboxInFlight = false;
      if (inboxDirtySeq > S.inboxSeq) loadInboxUnlessTyping();
    }
  }
}
// loadInboxUnlessTyping: redrawing the Inbox while a reply is typed would close the phone
// keyboard, so the load waits until the field loses focus (see the focusout handler).
function loadInboxUnlessTyping() {
  if (replyFocused()) S.inboxStale = true; else loadInbox();
}
// scheduleInbox reacts to events up to seq: nothing if the list already has them, a note
// for later while a load is running, else a load.
function scheduleInbox(seq) {
  if (inboxInFlight) { inboxDirtySeq = Math.max(inboxDirtySeq, seq); return; }
  if (seq > S.inboxSeq) loadInbox();
}
// afterInboxAction: an approve, answer, reply or Mark done causes events that reload the
// Inbox. A fallback load covers an action whose event never comes; any load started
// meanwhile cancels it. Without the event stream, load soon.
function afterInboxAction() {
  clearTimeout(inboxFallback);
  if (S.tab !== 'inbox') return;
  const gen = inboxGen, live = S.ws && S.ws.readyState === WebSocket.OPEN;
  inboxFallback = setTimeout(() => { if (gen === inboxGen && S.tab === 'inbox') loadInboxUnlessTyping(); }, live ? 1500 : 300);
}
function renderInbox(items) {
  S.inboxEarlier = {};
  $('#inboxList').innerHTML = items.length ? items.map((n) => {
    const qs = n.open ? checkedQuestions(n.questions) : null; // answered here, not approved
    const acts = n.card_actions || [];
    const earlier = n.earlier || [];
    if (earlier.length) S.inboxEarlier[n.task_id] = earlier; // older cards of the task have none
    const olderUnread = earlier.filter((o) => !o.read_at).map((o) => o.id);
    return `<div class="card note ${n.read_at && !olderUnread.length ? '' : 'unread'}" data-note="${esc(n.id)}" data-older-unread="${esc(olderUnread.join(','))}" data-for="${esc(n.task_id)}">
      <div class="sev ${n.outcome ? 'closed' : esc(n.severity)}"></div>
      <div class="body"><div class="msgtext">${esc(n.message)}</div>
      <div class="meta">${esc([n.outcome ? OUTCOME_LABEL[n.outcome] || n.outcome : noteLabel(n.type), n.repo_name, ago(n.created_at)].filter(Boolean).join(' · '))}</div>
      ${lastMessageHTML(n.detail)}${n.reply_allowed ? replyFormHTML(n.task_id) : ''}${qs ? questionFormHTML(n.approval_id, n.task_id, qs) : ''}
      ${acts.length ? `<div class="acts">${acts.map((a) => `<button class="btn small ${a.id === 'approve' || a.id === 'complete' ? 'ok' : a.id === 'reject' ? 'danger' : ''}" data-nact="${esc(a.id)}" data-note="${esc(n.id)}" data-task="${esc(n.task_id)}" data-session="${esc(n.session_id)}" data-approval="${esc(n.approval_id)}">${esc(a.label)}</button>`).join('')}</div>` : ''}
      ${earlierRepliesHTML(n.task_id, earlier)}
      </div></div>`;
  }).join('') : '<div class="empty">Nothing here.</div>';
  $$('#inboxList form[data-reply]').forEach((f) => { f.elements.text.value = S.drafts[f.dataset.reply] || ''; });
  $$('#inboxList form[data-question]').forEach(paintQuestion);
  if (S.focusTask) focusInboxTask();
  for (const id of S.earlierOpen) if (S.inboxEarlier[id]) loadEarlier(id);
}
// Earlier replies of a card come without their text; it is fetched on the first unfold and
// kept by item id (a stored reply never changes).
const earlierText = new Map();
// The fold under a card: closed unless opened on this device (kept across redraws).
function earlierRepliesHTML(taskId, older) {
  if (!older.length) return '';
  const open = S.earlierOpen.has(taskId);
  const label = `${older.length} earlier repl${older.length === 1 ? 'y' : 'ies'}`;
  return `<button type="button" class="linkbtn earlier-toggle" data-earlier="${esc(taskId)}" data-label="${esc(label)}">${open ? '▾' : '▸'} ${esc(label)}</button>
    <div class="earlier${open ? '' : ' hidden'}">${earlierBodyHTML(older)}</div>`;
}
function earlierBodyHTML(older) {
  const time = (s) => new Date(s).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return older.map((o) => `<div><div class="meta">${esc(time(o.created_at))} · ${esc(ago(o.created_at))}</div>${earlierText.has(o.id)
    ? lastMessageHTML(earlierText.get(o.id), 3) : '<div class="meta earlier-loading">Loading…</div>'}</div>`).join('');
}
// loadEarlier fetches the text of a task's folded replies not cached yet: its newest
// len+1 questions cover them; if some are still missing (the Unread view folds unread
// ones only), one wider request follows.
async function loadEarlier(taskId) {
  const missing = () => (S.inboxEarlier[taskId] || []).filter((o) => !earlierText.has(o.id));
  if (!missing().length) return;
  for (const limit of [(S.inboxEarlier[taskId] || []).length + 1, 200]) {
    try {
      const d = await api(`/api/v1/notifications?task_id=${encodeURIComponent(taskId)}&type=agent.waiting_for_input&limit=${limit}`);
      for (const n of d.notifications || []) earlierText.set(n.id, n.detail || '');
    } catch { return; }
    if (!missing().length) break;
  }
  for (const o of missing()) earlierText.set(o.id, ''); // gone (pruned): show its time only
  const box = $(`#inboxList [data-earlier="${CSS.escape(taskId)}"]`);
  if (box) box.nextElementSibling.innerHTML = earlierBodyHTML(S.inboxEarlier[taskId] || []);
}
// readCard marks an Inbox card read (its item and the unread earlier replies folded into
// it) in place: no reload. The badge takes the lowest unread count the host answered,
// since the responses can arrive in any order; any failure reloads the Inbox.
async function readCard(card) {
  const ids = [card.dataset.note, ...(card.dataset.olderUnread ? card.dataset.olderUnread.split(',') : [])];
  const rs = await Promise.all(ids.map((id) => api(`/api/v1/notifications/${id}/read`, { method: 'POST' }).catch(() => null)));
  if (rs.some((r) => !r)) { if (S.tab === 'inbox') loadInboxUnlessTyping(); return; }
  card.classList.remove('unread'); card.dataset.olderUnread = '';
  const counts = rs.map((r) => r.unread).filter((n) => typeof n === 'number');
  if (counts.length) setUnread(Math.min(...counts));
}
// Inbox items say what happened in words, never as an event type.
const NOTE_LABEL = { 'agent.waiting_for_input': 'Needs reply', 'agent.permission_requested': 'Needs approval',
  'agent.approval_requested': 'Needs approval', 'approval.decided': 'Approval answered', 'agent.failed': 'Failed',
  'agent.completed': 'Done', 'agent.stalled': 'No activity', 'worktree.warning': 'Worktree warning', 'host.threshold_exceeded': 'Host alert' };
const noteLabel = (type) => NOTE_LABEL[type] || type.replace(/[._]/g, ' ');
// How an item that needed the user ended (`outcome` from the server); such items get a grey bar.
const OUTCOME_LABEL = { approved: 'Approved', rejected: 'Rejected', expired: 'Expired', cancelled: 'Cancelled',
  answered: 'Answered', replied: 'Replied', task_completed: 'Task done', task_cancelled: 'Task cancelled',
  task_failed: 'Task failed', closed: 'Closed' };
// focusInboxTask highlights the newest item of the task an alert link named and shows its
// whole message; it scrolls there once. Redraws (e.g. replayed events right after opening)
// keep the highlight until the user taps in the list or leaves the tab. An unknown task
// leaves the plain Inbox.
function focusInboxTask() {
  const card = $(`#inboxList .note[data-for="${CSS.escape(S.focusTask)}"]`);
  if (!card) { S.focusTask = null; return; }
  const msg = card.querySelector('.lastmsg.clamp');
  if (msg) { msg.classList.remove('clamp'); msg.nextElementSibling.textContent = 'Show less'; }
  card.classList.add('focus');
  if (!S.focusScrolled) { S.focusScrolled = true; card.scrollIntoView({ block: 'start' }); }
}
// The agent's last reply, as plain text (never rendered as HTML), clamped when long
// (6 lines; 3 for earlier replies, whose CSS clamp matches).
function lastMessageHTML(text, lines = 6) {
  if (!text) return '';
  const long = text.split('\n').length > lines || text.length > lines * 60;
  return `<div class="lastmsg${long ? ' clamp' : ''}">${esc(text)}</div>${long ? '<button type="button" class="linkbtn" data-more>Show all</button>' : ''}`;
}
// Asked before "Mark done" on the task screen and in the Inbox: it closes the agent session.
const CONFIRM_COMPLETE = 'Mark this task done and close its agent session?';
function replyFormHTML(taskId) {
  return `<form class="reply" data-reply="${esc(taskId)}">
    <div class="termform"><input name="text" maxlength="2000" placeholder="Reply to the agent" autocomplete="off" enterkeyhint="send">
    <button class="btn primary small" type="submit">Send</button></div></form>`;
}
const replyFocused = () => !!(document.activeElement && document.activeElement.closest && document.activeElement.closest('form[data-reply], form[data-question]'));
// sendReply answers a waiting task from its Inbox item or its task sheet. The answer is one
// line: the server turns newlines into spaces so Enter is pressed only once. Afterwards the
// sheet (when it shows the task) and the Inbox (when it is the tab) are redrawn.
async function sendReply(f) {
  const inp = f.elements.text, btn = f.querySelector('[type=submit]'), id = f.dataset.reply;
  const text = inp.value.trim();
  if (!text || btn.disabled) { inp.focus(); return; }
  btn.disabled = true;
  let moved = false;
  try {
    await api(`/api/v1/tasks/${id}/reply`, { method: 'POST', body: { text } });
    delete S.drafts[id]; inp.value = ''; inp.blur();
    toast('Reply sent to the agent');
    // The host moved the task to RUNNING; its status event closes the card everywhere.
    // Until that load, this card shows no reply box and no Mark done.
    if (f.closest('#inboxList')) {
      const card = f.closest('.note');
      f.remove();
      if (card) card.querySelectorAll('[data-nact="complete"]').forEach((b) => b.remove());
    }
  } catch (e) {
    moved = e.status === 409;
    if (moved) toast('No longer waiting: the task has moved on', 'info'); else toast(e.message, 'error');
  }
  btn.disabled = false;
  if (sheetShows(`task:${id}`)) openTask(id);
  if (S.tab === 'inbox') { S.inboxStale = false; if (moved) loadInbox(); else afterInboxAction(); }
  refreshUnread();
}
function setUnread(n) {
  S.unread = n; const b = $('#inboxBadge');
  b.textContent = n > 99 ? '99+' : n; b.classList.toggle('hidden', !n);
  // Home Screen icon badge; a push sets it while the app is closed.
  if (navigator.setAppBadge) (n ? navigator.setAppBadge(n) : navigator.clearAppBadge()).catch(() => {});
}
async function decide(id, taskId, approve) {
  try {
    await api(`/api/v1/approvals/${id}/${approve ? 'approve' : 'reject'}`, { method: 'POST', body: { task_id: taskId } });
    toast(approve ? 'Approved — delivered to the agent' : 'Rejected — delivered to the agent');
  } catch (e) { toast(e.message, 'error'); }
}

// ---------------------------------------------------------------- events
function connectEvents() {
  const p = activeProfile();
  const tok = localStorage.getItem(tokenKey(p));
  if (S.ws) { S.ws.onclose = null; S.ws.close(); S.ws = null; }
  if (!tok) { setConn('off', `${p.name} · no token`); return; }
  setConn('wait', `${p.name} · connecting`);
  let ws;
  try { ws = new WebSocket(wsURL(p)); } catch { scheduleReconnect(); return; }
  S.ws = ws;
  ws.onopen = () => ws.send(JSON.stringify({ type: 'auth', token: tok, since: store.get(cursorKey(p), 0) }));
  ws.onmessage = (m) => {
    let msg; try { msg = JSON.parse(m.data); } catch { return; }
    if (msg.type === 'hello') { S.wsBackoff = 1000; setConn('on', p.name); markSuccess(p); checkHostVersion(p, msg.version); refreshUnread(); }
    else if (msg.type === 'error') { setConn('off', `${p.name} · ${msg.error}`); ws.onclose = null; ws.close(); }
    else if (msg.type === 'event') onEvent(msg.event, ws, p);
    else if (msg.type === 'heartbeat') setConn('on', p.name);
  };
  ws.onclose = () => { setConn('off', `${p.name} · reconnecting`); scheduleReconnect(); explainDrop(p, ws); };
}
// explainDrop asks /health why the event stream closed, so the top bar can say that hostd is
// down while the network still reaches the Mac. Any other outcome keeps "reconnecting"; a
// newer connection attempt (or another profile) owns the label by then.
async function explainDrop(p, ws) {
  try { await api('/health', { timeout: 4 }, p); } catch (e) {
    if (e.kind === 'host_down' && S.ws === ws && activeProfile().id === p.id) setConn('off', `${p.name} · hostd not responding`);
  }
}
// hostd's build (version + web app hash) per profile, from the first stream hello since
// this page loaded. Another build means hostd was redeployed or rolled back (a hostd older
// than this field sends none, which counts as another build): reload so app.js matches it,
// unless the user is typing or has unsent text, which a reload would lose.
const hostVersions = {};
function checkHostVersion(p, v) {
  v = v || '';
  if (!(p.id in hostVersions)) { hostVersions[p.id] = v; return; }
  if (hostVersions[p.id] === v) return;
  hostVersions[p.id] = v; // once per build: a flapping host cannot loop
  if (hasUnsentInput()) showReloadBanner(); else location.reload();
}
function hasUnsentInput() {
  const a = document.activeElement;
  if (a && (a.tagName === 'INPUT' || a.tagName === 'TEXTAREA' || a.tagName === 'SELECT')) return true;
  if (Object.values(S.drafts).some(Boolean)) return true;
  if (Object.values(S.qdrafts).some((qs) => Object.values(qs).some((d) => (d.picks && d.picks.length) || d.other))) return true;
  // Text typed anywhere else (chat, terminal, an open form), focused or not.
  return $$('input:not([type]), input[type=text], input[type=search], input[type=url], textarea').some((el) => el.value.trim());
}
function showReloadBanner() {
  if ($('#reloadBanner')) return;
  const b = document.createElement('button');
  b.id = 'reloadBanner'; b.className = 'reload-banner'; b.type = 'button';
  b.textContent = 'New version — tap to reload';
  b.addEventListener('click', () => location.reload());
  document.body.appendChild(b);
}
function scheduleReconnect() {
  clearTimeout(S.reconnect);
  S.reconnect = setTimeout(connectEvents, S.wsBackoff);
  S.wsBackoff = Math.min(S.wsBackoff * 2, 30000);
}
function markSuccess(p) {
  const ps = profiles(); const x = ps.find((q) => q.id === p.id);
  if (x) { x.lastSuccess = new Date().toISOString(); store.set('profiles', ps); }
}
let refreshTimer = null, refreshMaxSeq = 0;
// Events that change the first screen of a task sheet (status, last reply, approvals).
// They come about once per agent turn; each redraw reloads the Changes list (an open file
// diff closes). Tool events are left out, as they would redraw many times per turn.
const SHEET_REFRESH = new Set(['task.status_changed', 'agent.waiting_for_input', 'agent.permission_requested', 'agent.approval_requested']);
// An event's payload is a JSON string; an unreadable one reads as empty.
function eventPayload(ev) {
  if (ev.payload && typeof ev.payload === 'object') return ev.payload;
  try { return JSON.parse(ev.payload || '{}') || {}; } catch { return {}; }
}
function onEvent(ev, ws, p) {
  const cur = store.get(cursorKey(p), 0);
  if (ev.seq <= cur || S.seen.has(ev.id)) return; // duplicate (replay overlap)
  S.seen.add(ev.id);
  store.set(cursorKey(p), ev.seq);
  ws.send(JSON.stringify({ type: 'ack', seq: ev.seq }));
  const live = Date.now() - new Date(ev.created_at).getTime() < 60000;
  if (live && (ev.severity !== 'info' || ['agent.completed', 'agent.waiting_for_input'].includes(ev.type))) toast(ev.message, ev.severity);
  if (ev.task_id && SHEET_REFRESH.has(ev.type) && sheetShows(`task:${ev.task_id}`)) S.sheetStale = ev.task_id;
  // New usage redraws the agent cards while Resources is open: one load per 2 s, no polling.
  if (ev.type === 'usage.updated' && S.tab === 'resources') { clearTimeout(usageReload); usageReload = setTimeout(() => { if (S.tab === 'resources') loadAgentCards(); }, 2000); }
  // A recorded check reloads only the checks block, never the whole sheet or the file list;
  // a hostd run's result also ends its run, so the sheet's Run check button comes back.
  if (ev.type === 'check.recorded' && ev.task_id && sheetShows(`task:${ev.task_id}`)) {
    if (eventPayload(ev).source === 'hostd') S.sheetStale = ev.task_id;
    else S.checksStale = ev.task_id;
  }
  refreshMaxSeq = Math.max(refreshMaxSeq, ev.seq);
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => {
    const seq = refreshMaxSeq; refreshMaxSeq = 0;
    refreshUnread();
    if (S.tab === 'work') loadTasks();
    // The open task sheet shows the agent's new reply or approval; not while a reply is typed.
    if (!S.sheetStale || !sheetShows(`task:${S.sheetStale}`)) S.sheetStale = null;
    else if (!replyFocused()) { openTask(S.sheetStale); S.sheetStale = null; } // else: on focusout
    // Checks: not while an output or diff is open there; then the next sheet open reloads them.
    if (S.checksStale && !sheetShows(`task:${S.checksStale}`)) S.checksStale = null;
    else if (S.checksStale && !checksBusy()) { const id = S.checksStale; S.checksStale = null; loadChecks(id); }
    // Redrawing the Inbox while the user types a reply would close the phone keyboard;
    // refresh once the field loses focus instead.
    if (S.tab === 'inbox') { if (replyFocused()) S.inboxStale = true; else scheduleInbox(seq); }
    if (S.tab === 'terminal' && ev.type.startsWith('agent.started')) loadSessions(S.session);
  }, 300);
}
// The Inbox tab gets its unread count with each load and each mark-read.
async function refreshUnread() { if (S.tab === 'inbox') return; try { setUnread((await api('/api/v1/notifications?unread=1&limit=1')).unread); } catch { /* offline */ } }

// ---------------------------------------------------------------- web push
// Alerts reach the phone while the app is closed through Web Push. A web app origin has
// one push subscription, so alerts come from one host: the profile they were turned on
// from (pushProfileId). iOS only asks for permission from a tap, so the host's key and the
// worker registration are fetched when the sheet opens and the tap goes straight to
// requestPermission/subscribe.
const TASK_LINK = /^\/#tab=inbox&task=[0-9a-f-]{36}$/;
const PENDING_LINK = '/__pending-link';
const pushSupported = () => window.isSecureContext && 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;
const isIOS = () => /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
const isStandalone = () => matchMedia('(display-mode: standalone)').matches || navigator.standalone === true;
const b64url = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const unb64url = (s) => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0));
const pushProfile = () => profiles().find((p) => p.id === store.get('pushProfileId'));
const subBody = (sub, key) => { const j = sub.toJSON(); return { endpoint: j.endpoint, keys: j.keys, application_server_key: key }; };
const forgetPush = () => { localStorage.removeItem('pushProfileId'); localStorage.removeItem('pushServerKey'); };
const isAlertLink = (u) => u === '/' || TASK_LINK.test(u || '');
let swReady = null; // resolves to the active registration; rejects when the worker cannot register

function registerWorker() {
  if (!swReady) {
    swReady = navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready);
    swReady.catch(() => {}); // reported when the sheet asks for it
  }
  return swReady;
}
async function currentSub() {
  const reg = await navigator.serviceWorker.getRegistration('/');
  return reg ? reg.pushManager.getSubscription() : null;
}
// subKey is the host key a subscription was made with: the browser's own record when it
// exposes one, else the key remembered at subscribe time. The host prunes rows of other
// keys, so its status alone cannot reveal a key change.
function subKey(sub) {
  const k = sub.options && sub.options.applicationServerKey;
  return k ? b64url(k) : store.get('pushServerKey', '');
}
// pushSync checks an existing subscription against its host and registers it again when
// the host lost it. Returns 'on' (with status), 'stale' (made with another key) or 'disabled'.
async function pushSync(sub, profile) {
  const info = await api('/api/v1/push', {}, profile);
  if (!info.enabled) return { kind: 'disabled', info };
  if (subKey(sub) !== info.public_key) return { kind: 'stale', info };
  let status = await api('/api/v1/push/status', { method: 'POST', body: { endpoint: sub.endpoint } }, profile);
  if (!status.subscribed) {
    try {
      await api('/api/v1/push/subscriptions', { method: 'POST', body: subBody(sub, info.public_key) }, profile);
      status = { subscribed: true };
    } catch (e) {
      if (e.data && e.data.code === 'key_changed') return { kind: 'stale', info };
      throw e;
    }
  }
  return { kind: 'on', info, status };
}
// pushState decides what the sheet shows for the active profile.
async function pushState() {
  if (!pushSupported()) return { kind: isIOS() && !isStandalone() ? 'install' : 'unsupported' };
  let reg;
  try { reg = await registerWorker(); } catch (e) { return { kind: 'unsupported', error: e.message }; }
  const act = activeProfile(); const owner = pushProfile();
  const sub = await reg.pushManager.getSubscription();
  // A subscription whose profile was deleted (or lost) can only be turned off or moved.
  if (sub && !owner && store.get('pushProfileId')) {
    const info = await api('/api/v1/push', {}, act).catch(() => null);
    return { kind: 'orphan', info, sub, reg };
  }
  if (sub && owner && owner.id !== act.id) {
    // Shown even when this host is offline or too old: the alerts still go to the owner.
    const info = await api('/api/v1/push', {}, act).catch(() => null);
    return { kind: 'elsewhere', info, sub, reg, owner };
  }
  const info = await api('/api/v1/push', {}, act);
  if (!info.enabled) return { kind: 'disabled', info, sub, reg };
  if (Notification.permission === 'denied') return { kind: 'denied', info, sub, reg };
  if (!sub || !owner) return { kind: 'off', info, sub, reg };
  return { ...(await pushSync(sub, act)), sub, reg };
}
async function renderPush() {
  const card = () => $('#pushCard');
  if (!card()) return;
  // A slower earlier render (e.g. an offline profile) must not overwrite a newer one.
  const seq = (renderPush.seq = (renderPush.seq || 0) + 1); const pid = activeProfile().id;
  let st;
  try { st = await pushState(); } catch (e) { st = { kind: 'error', error: e.status === 404 ? 'This host’s hostd is too old for alerts on the phone: update it.' : e.message }; }
  if (seq !== renderPush.seq || pid !== activeProfile().id || !card()) return;
  S.push = st;
  const btn = (act, label, cls = '') => `<button class="btn small ${cls}" data-act="${act}">${label}</button>`;
  const canMove = st.info && st.info.enabled;
  const lock = '<p class="meta">The lock screen shows the task title and its status (the agent’s reply only if the host enables it).</p>';
  const denied = isIOS()
    ? 'Notifications are blocked for this app. On iPhone: Settings → Notifications → Agents → Allow Notifications, then come back here.'
    : 'Notifications are blocked for this site: allow them in the browser’s site settings, then come back here.';
  const body = {
    install: '<p class="meta">Add this app to your Home Screen (Share → Add to Home Screen) and open it from there to get alerts while it is closed.</p>',
    unsupported: `<p class="meta">This browser cannot receive alerts while the app is closed (it needs HTTPS and Web Push support).${st.error ? ` ${esc(st.error)}` : ''}</p>`,
    disabled: '<p class="meta">Alerts are turned off on this host: set <code>notifications.web_push.enabled: true</code> in hostd’s config.</p>',
    denied: `<p class="meta bad">${denied}</p>`,
    elsewhere: `<p class="meta">Alerts on this phone go to <b>${esc(st.owner && st.owner.name)}</b>.</p>
      ${canMove ? `<div class="actions">${btn('pushon', 'Move alerts here')}</div>` : ''}`,
    orphan: `<p class="meta bad">Alerts on this phone still come from a profile that no longer exists.</p>
      <div class="actions">${canMove ? btn('pushon', 'Move alerts here') : ''}${btn('pushoff', 'Turn off', 'danger')}</div>`,
    off: `<p class="meta">Get alerts when an agent needs you or finishes, even with the app closed.</p>${lock}<div class="actions">${btn('pushon', 'Turn on', 'primary')}</div>`,
    stale: `<p class="meta bad">Alerts need to be turned on again: the host’s key changed.</p><div class="actions">${btn('pushon', 'Turn on', 'primary')}</div>`,
    on: `<p class="meta"><span class="good">On</span> · last delivery ${ago(st.status && st.status.last_success_at)}</p>
      ${st.status && st.status.last_error ? `<p class="meta bad">Last error: ${esc(st.status.last_error)}</p>` : ''}
      <div class="actions">${btn('pushtest', 'Send test')}${btn('pushoff', 'Turn off', 'danger')}</div>`,
    error: `<p class="meta bad">${esc(st.error)}</p>`,
  }[st.kind];
  card().innerHTML = `<b>Alerts on this phone</b>${body}`;
}
// pushOn runs from a tap. The permission prompt comes first and nothing reaches the host
// before subscribe (iOS refuses prompts outside a gesture); a declined prompt leaves the
// old subscription untouched. It also moves alerts from another or a deleted profile.
async function pushOn(btn) {
  const st = S.push; const act = activeProfile();
  if (!st || !st.reg || !st.info || !st.info.enabled || pushOn.busy) return;
  // The first subscription in a browser can take many seconds (push service registration).
  pushOn.busy = true; btn.disabled = true; btn.textContent = 'Turning on…';
  const key = st.info.public_key; const old = st.sub; const oldOwner = pushProfile() || act;
  try {
    if (await Notification.requestPermission() !== 'granted') return;
    if (old) {
      await old.unsubscribe().catch(() => {}); // a subscription is bound to one host key
      forgetPush();
      api('/api/v1/push/subscriptions/delete', { method: 'POST', body: { endpoint: old.endpoint } }, oldOwner).catch(() => {});
    }
    const sub = await st.reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: unb64url(key) });
    store.set('pushProfileId', act.id); store.set('pushServerKey', key);
    await api('/api/v1/push/subscriptions', { method: 'POST', body: subBody(sub, key) }, act);
    toast('Alerts are on for this phone');
  } catch (e) {
    toast(e.message || 'Could not turn alerts on', 'error');
  } finally {
    pushOn.busy = false; renderPush();
  }
}
// pushOff turns alerts off for this phone, on the profile they belong to. render is false
// while that profile is being deleted (the sheet is redrawn afterwards).
async function pushOff(owner = pushProfile() || activeProfile(), render = true) {
  const sub = pushSupported() ? await currentSub() : null;
  if (sub) {
    // The host forgets the device even if it is unreachable now: its next send gets 410.
    await api('/api/v1/push/subscriptions/delete', { method: 'POST', body: { endpoint: sub.endpoint } }, owner).catch(() => {});
    await sub.unsubscribe().catch(() => {});
  }
  forgetPush();
  if (sub) toast('Alerts are off for this phone');
  if (render) renderPush();
}
// pushTest keeps its button disabled until the host answers (up to its 15 s send limit).
async function pushTest(btn) {
  const sub = S.push && S.push.sub;
  if (!sub || btn.disabled) return;
  btn.disabled = true;
  try {
    const r = await api('/api/v1/push/test', { method: 'POST', body: { endpoint: sub.endpoint }, timeout: 20 });
    // iOS hides notifications from a Home Screen app while it is open.
    if (r.ok) toast(isIOS() ? 'Test sent: go to the Home Screen to see it' : 'Test sent: it should appear in a few seconds');
    else toast(`Push service refused it: ${r.error}`, 'error');
  } catch (e) { toast(e.message, 'error'); }
  renderPush();
}
// pushCheck runs at start: re-registers a subscription the host lost and warns when it
// was made with another host key.
async function pushCheck() {
  const owner = pushProfile();
  if (!owner) return;
  try {
    const sub = await currentSub(); if (!sub) return;
    const r = await pushSync(sub, owner);
    if (r.kind === 'stale') toast('Alerts need to be turned on again: open Connection profiles', 'warning');
  } catch { /* offline: try again next start */ }
}
// usePushProfile makes the profile alerts belong to the active one (a tapped alert points
// at that host's tasks). Returns whether it switched.
function usePushProfile() {
  const owner = pushProfile();
  if (!owner || owner.id === activeProfile().id) return false;
  store.set('activeProfile', owner.id); S.seen.clear();
  return true;
}
// openAlertLink shows what a tapped alert points at while the app is running.
function openAlertLink(url) {
  if (!isAlertLink(url)) return;
  if (usePushProfile()) connectEvents();
  closeSheet();
  if (url === '/') showTab('inbox');
  else location.hash = url.slice(1); // routed by the hashchange handler like any alert link
}
// takePendingLink reads and deletes the link the service worker stored on a tap; old
// entries (a tap whose message already arrived long ago) are ignored.
async function takePendingLink() {
  if (!pushSupported()) return null;
  try {
    const c = await caches.open('pending-link');
    const r = await c.match(PENDING_LINK); if (!r) return null;
    await c.delete(PENDING_LINK);
    const { url, at } = await r.json();
    return Date.now() - at < 5 * 60 * 1000 && isAlertLink(url) ? url : null;
  } catch { return null; }
}
function initPush() {
  if (!pushSupported()) return;
  registerWorker();
  navigator.serviceWorker.addEventListener('message', (e) => {
    if (e.data && typeof e.data.open === 'string') { takePendingLink(); openAlertLink(e.data.open); }
  });
  // iOS may bring the running app forward without delivering the worker's message.
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) takePendingLink().then((u) => { if (u) openAlertLink(u); });
  });
  pushCheck();
}

// ---------------------------------------------------------------- profile UI
function profilesSheet() {
  const ps = profiles(); const act = activeProfile();
  openSheet('Connection profiles', `
    <p class="meta">Profiles use your device's existing network: localhost, Wi-Fi/LAN, a corporate VPN such as FortiClient, Tailscale, or an SSH tunnel. This app never configures VPNs.</p>
    ${ps.map((p) => `<div class="card">
      <div class="row1 task"><b>${esc(p.name)}</b> ${p.id === act.id ? '<span class="pill live">active</span>' : ''}</div>
      <div class="meta">${esc(p.type)} · ${esc(baseURL(p) || 'this page’s host')} · SSH ${esc(p.sshUser || '(account user)')}@:${esc(p.sshPort)} · last success ${ago(p.lastSuccess)}</div>
      <div class="meta">Token: ${localStorage.getItem(tokenKey(p)) ? 'stored on this device' : '<span class="bad">missing</span>'}</div>
      <div class="actions">
        ${p.id !== act.id ? `<button class="btn small" data-act="useprofile" data-id="${p.id}">Use</button>` : ''}
        <button class="btn small" data-act="testprofile" data-id="${p.id}">Test connection</button>
        <button class="btn small" data-act="editprofile" data-id="${p.id}">Edit</button>
        ${ps.length > 1 ? `<button class="btn small danger" data-act="delprofile" data-id="${p.id}">Delete</button>` : ''}
      </div><ul class="diag" id="diag-${p.id}"></ul></div>`).join('')}
    <div class="actions"><button class="btn primary" data-act="editprofile" data-id="">+ New profile</button></div>
    <div class="card push" id="pushCard"><b>Alerts on this phone</b><p class="meta">Checking…</p></div>`);
  renderPush();
}
function editProfile(id) {
  const p = profiles().find((x) => x.id === id) || { id: '', name: '', host: '', type: 'LAN', protocol: 'https', port: '8080', sshPort: 22, sshUser: '', authRef: 'token', tls: 'system trust store', timeout: 8 };
  openSheet(id ? 'Edit profile' : 'New profile', `
    <form id="profileForm" data-id="${esc(p.id)}">
      <div class="field"><label>Display name</label><input name="name" required value="${esc(p.name)}" placeholder="Company FortiClient VPN"></div>
      <div class="field"><label>Connection type (label only)</label><select name="type">${CONN_TYPES.map((t) => `<option ${t === p.type ? 'selected' : ''}>${esc(t)}</option>`).join('')}</select></div>
      <div class="row">
        <div class="field"><label>Host / IP (blank = this page’s host)</label><input name="host" value="${esc(p.host)}" placeholder="10.20.30.40 or devbox.tailnet.ts.net"></div>
        <div class="field"><label>Protocol</label><select name="protocol"><option ${p.protocol === 'https' ? 'selected' : ''}>https</option><option ${p.protocol === 'http' ? 'selected' : ''}>http</option></select></div>
        <div class="field"><label>Backend port</label><input name="port" value="${esc(p.port)}" inputmode="numeric"></div>
      </div>
      <div class="row">
        <div class="field"><label>SSH port</label><input name="sshPort" value="${esc(p.sshPort)}" inputmode="numeric"></div>
        <div class="field"><label>SSH username</label><input name="sshUser" value="${esc(p.sshUser)}" autocapitalize="off"></div>
        <div class="field"><label>Timeout (s)</label><input name="timeout" value="${esc(p.timeout)}" inputmode="numeric"></div>
      </div>
      <div class="field"><label>Client token (from hostd token create)</label><input name="token" type="password" autocomplete="off" placeholder="${localStorage.getItem(tokenKey(p)) ? 'stored — leave blank to keep' : 'pat_…'}"></div>
      <p class="meta">TLS: certificates are verified by this device's trust store and never bypassed. Use http only for localhost or through an SSH tunnel.</p>
      <div class="actions"><button class="btn primary">Save</button></div>
    </form>`);
}
function saveProfile(form) {
  const f = Object.fromEntries(new FormData(form).entries());
  const ps = profiles(); let p = ps.find((x) => x.id === form.dataset.id);
  if (!p) { p = { id: crypto.randomUUID(), authRef: 'token', tls: 'system trust store', lastSuccess: null }; ps.push(p); }
  Object.assign(p, { name: f.name.trim(), type: f.type, host: f.host.trim(), protocol: f.protocol, port: f.port.trim(),
    sshPort: parseInt(f.sshPort, 10) || 22, sshUser: f.sshUser.trim(), timeout: Math.min(60, Math.max(2, parseInt(f.timeout, 10) || 8)) });
  if (f.token && f.token.trim()) localStorage.setItem(tokenKey(p), f.token.trim());
  store.set('profiles', ps);
  if (!store.get('activeProfile') || ps.length === 1) store.set('activeProfile', p.id);
  if (p.id === activeProfile().id) { connectEvents(); showTab(S.tab); }
  profilesSheet();
}
async function testProfile(id) {
  const p = profiles().find((x) => x.id === id); const ul = $(`#diag-${id}`);
  const line = (ok, name, detail) => { ul.insertAdjacentHTML('beforeend', `<li><span class="${ok === true ? 'ok' : ok === false ? 'bad' : 'na'}">${ok === true ? '✓' : ok === false ? '✗' : '–'}</span> <b>${esc(name)}</b> — ${esc(detail)}</li>`); };
  ul.innerHTML = '';
  const t0 = performance.now();
  try {
    const h = await fetch(baseURL(p) + '/health', { signal: AbortSignal.timeout((p.timeout || 8) * 1000) });
    line(true, 'Host reachable', `${Math.round(performance.now() - t0)} ms`);
    const hd = await h.json();
    line(hd.status === 'ok', 'Backend available', `hostd ${hd.version}`);
  } catch (e) {
    line(false, 'Host reachable', e.name === 'TimeoutError' ? `no answer in ${p.timeout}s — check the address, VPN/Tailscale connection, and whether corporate policy allows this port` : `network error — address wrong, hostd not listening there, CORS origin not allowed, or the TLS certificate is not trusted`);
    line(null, 'Backend / Auth / WebSocket / SSH', 'skipped'); return;
  }
  try { await api('/api/v1/auth/check', {}, p); line(true, 'Authentication', 'token accepted'); }
  catch (e) { line(false, 'Authentication', e.kind === 'auth' ? 'token rejected or missing' : e.message); }
  await new Promise((resolve) => {
    let ws; const done = (ok, d) => { line(ok, 'WebSocket', d); try { ws.close(); } catch { /* ignore */ } resolve(); };
    try { ws = new WebSocket(wsURL(p)); } catch (e) { done(false, e.message); return; }
    const t = setTimeout(() => done(false, 'no response (proxy or firewall may block WebSockets)'), (p.timeout || 8) * 1000);
    ws.onopen = () => ws.send(JSON.stringify({ type: 'auth', token: localStorage.getItem(tokenKey(p)) || '', since: 1e15 }));
    ws.onmessage = (m) => { clearTimeout(t); const d = JSON.parse(m.data); done(d.type === 'hello', d.type === 'hello' ? 'authenticated stream open' : d.error); };
    ws.onerror = () => { clearTimeout(t); done(false, 'connection failed'); };
  });
  try {
    const s = await api('/api/v1/host/ssh', {}, p);
    line(null, 'SSH', `browsers cannot open SSH; in your SSH app connect to port ${p.sshPort || s.port} and verify fingerprint ${(s.host_key_fingerprints || [])[0] || '(none readable)'}`);
  } catch (e) { line(false, 'SSH info', e.message); }
}

// ---------------------------------------------------------------- wiring
document.addEventListener('click', async (e) => {
  if (S.focusTask && e.target.closest('#inboxList')) S.focusTask = null; // the user took over
  const tab = e.target.closest('#tabbar button'); if (tab) { showTab(tab.dataset.tab); return; }
  const per = e.target.closest('#agentPeriod button, #agentCards [data-period]'); if (per) { setAgentPeriod(per.dataset.p || per.dataset.period); return; }
  const tog = e.target.closest('#agentCards .details-toggle');
  if (tog) {
    const p = tog.dataset.agent; if (!agentOpen.delete(p)) agentOpen.add(p);
    drawAgentCards(); $(`#agentCards .details-toggle[data-agent="${CSS.escape(p)}"]`)?.focus(); return;
  }
  const topTask = e.target.closest('#agentCards [data-open-task]'); if (topTask) { openTask(topTask.dataset.openTask); return; }
  const tf = e.target.closest('#taskFilter button');
  if (tf) { S.taskFilter = tf.dataset.f; $$('#taskFilter button').forEach((b) => b.classList.toggle('on', b === tf)); loadTasks(); return; }
  const inf = e.target.closest('#inboxFilter button');
  if (inf) { S.inboxFilter = inf.dataset.f; $$('#inboxFilter button').forEach((b) => b.classList.toggle('on', b === inf)); loadInbox(); return; }
  const taskCard = e.target.closest('[data-task].task'); if (taskCard && !e.target.closest('button')) { openTask(taskCard.dataset.task); return; }
  const keysMore = e.target.closest('#moreKeysBtn');
  if (keysMore) {
    const open = $('#moreKeys').classList.toggle('hidden') === false;
    keysMore.textContent = open ? 'Less ▴' : 'More ▾'; keysMore.setAttribute('aria-expanded', String(open));
    $('#view-terminal').classList.toggle('more-open', open);
    return;
  }
  if (e.target.closest('#switchBtn')) { $('#sessionPick').classList.toggle('hidden'); return; }
  const key = e.target.closest('#keys button[data-k]');
  if (key) {
    if (key.dataset.k === 'CTRL') { S.ctrl = !S.ctrl; key.classList.toggle('on', S.ctrl); $('#termInput').focus(); return; }
    sendTerm('', [key.dataset.k]); return;
  }
  const hint = e.target.closest('[data-hint]'); if (hint) { sendChat(hint.dataset.hint); return; }
  const nact = e.target.closest('[data-nact]');
  if (nact) {
    const d = nact.dataset;
    if (d.nact === 'complete' && !confirm(CONFIRM_COMPLETE)) return;
    readCard(nact.closest('.note'));
    if (d.nact === 'approve' || d.nact === 'reject') { await decide(d.approval, d.task, d.nact === 'approve'); afterInboxAction(); }
    if (d.nact === 'complete') {
      try { await api(`/api/v1/tasks/${d.task}/complete`, { method: 'POST' }); toast('Task marked done'); }
      catch (err) { toast(err.message, 'error'); }
      afterInboxAction(); loadTasks();
    }
    if (d.nact === 'open_task') { showTab('work'); openTask(d.task); }
    if (d.nact === 'open_terminal') { showTab('terminal'); loadSessions(d.session); }
    return;
  }
  const opt = e.target.closest('form[data-question] [data-opt]'); if (opt) { pickOption(opt); return; }
  const qrej = e.target.closest('form[data-question] [data-qreject]');
  if (qrej) { const f = qrej.closest('form'); await decide(f.dataset.question, f.dataset.task, false); delete S.qdrafts[f.dataset.question]; afterQuestion(f); return; }
  const more = e.target.closest('[data-more]');
  if (more) { const clamped = more.previousElementSibling.classList.toggle('clamp'); more.textContent = clamped ? 'Show all' : 'Show less'; return; }
  const earlier = e.target.closest('[data-earlier]');
  if (earlier) {
    const id = earlier.dataset.earlier;
    const open = !S.earlierOpen.has(id);
    if (open) S.earlierOpen.add(id); else S.earlierOpen.delete(id);
    earlier.nextElementSibling.classList.toggle('hidden', !open);
    earlier.textContent = `${open ? '▾' : '▸'} ${earlier.dataset.label}`;
    if (open) loadEarlier(id);
    return;
  }
  const note = e.target.closest('[data-note].note');
  if (note && !e.target.closest('button, .reply, .question')) { readCard(note); return; }
  const btn = e.target.closest('[data-act]'); if (!btn) return;
  const d = btn.dataset;
  switch (d.act) {
    case 'archive':
      if (d.wt) { worktreeSheet(d.id, 'archive'); break; }
      // falls through: a task without a worktree is archived at once
    case 'start': case 'cancel': case 'complete': case 'resume':
      if (d.act === 'cancel' && !confirm('Cancel this task and stop its agent?')) return;
      if (d.act === 'complete' && !confirm(CONFIRM_COMPLETE)) return;
      btn.disabled = true;
      try {
        const launch = d.act === 'start' || d.act === 'resume'; // may create a worktree first
        await api(`/api/v1/tasks/${d.id}/${d.act}`, { method: 'POST', timeout: launch ? LAUNCH_TIMEOUT : undefined });
        toast(`Task ${d.act} requested`); openTask(d.id); loadTasks();
      } catch (err) { toast(err.message, 'error'); btn.disabled = false; }
      break;
    case 'verify': runCheck(btn); break;
    case 'wtsheet': worktreeSheet(d.id, d.mode); break;
    case 'wtarchive': worktreeAction(d.id, 'archive', d.remove === '1' ? { remove_worktree: true, loss_hash: d.hash } : d.keep ? { keep_worktree: true } : {}, 'archive'); break;
    case 'wtremove': worktreeAction(d.id, 'worktree/remove', { loss_hash: d.hash }, 'remove'); break;
    case 'approve': case 'reject': await decide(d.id, d.task, d.act === 'approve'); openTask(d.task); break;
    case 'openterm': closeSheet(); showTab('terminal'); loadSessions(d.session); break;
    case 'difffile': toggleFileDiff(btn); break;
    case 'genfiles': showGenerated(btn.getAttribute('aria-expanded') !== 'true'); break;
    case 'nextfile': nextFile(btn); break;
    case 'checktail': btn.nextElementSibling.classList.toggle('hidden'); btn.classList.toggle('open'); break;
    case 'addrepo': addRepoForm(); break;
    case 'profiles': profilesSheet(); break;
    case 'useprofile': store.set('activeProfile', d.id); S.seen.clear(); connectEvents(); profilesSheet(); showTab(S.tab); break;
    case 'testprofile': testProfile(d.id); break;
    case 'editprofile': editProfile(d.id); break;
    case 'delprofile': {
      // Alerts from this profile's host are turned off first, while its token is still here.
      if (store.get('pushProfileId') === d.id) await pushOff(profiles().find((x) => x.id === d.id), false);
      const ps = profiles().filter((x) => x.id !== d.id); store.set('profiles', ps); localStorage.removeItem(`token:${d.id}`);
      if (store.get('activeProfile') === d.id) store.set('activeProfile', ps[0].id);
      profilesSheet(); break;
    }
    case 'pushon': pushOn(btn); break;
    case 'pushoff': pushOff(); break;
    case 'pushtest': pushTest(btn); break;
    case 'confirm': if (S.chatPending) { const p = S.chatPending; S.chatPending = null; btn.parentElement.remove(); runCommand(p); } break;
    case 'dismiss': S.chatPending = null; btn.parentElement.remove(); chatMsg('bot', 'Cancelled.'); break;
    case 'inbox': // the Work summary: show every item, as an alert link does
      S.inboxFilter = 'all'; $$('#inboxFilter button').forEach((b) => b.classList.toggle('on', b.dataset.f === 'all'));
      showTab('inbox'); break;
    case 'nav': showTab(d.tab); if (d.tab === 'work' && d.task) openTask(d.task); if (d.tab === 'terminal') loadSessions(d.session); break;
    case 'copytext': navigator.clipboard.writeText(d.text).then(() => toast('Copied')); break;
    default:
  }
});
document.addEventListener('submit', async (e) => {
  e.preventDefault();
  const f = e.target;
  if (f.id === 'taskForm') submitTask(f);
  if (f.dataset.reply) sendReply(f);
  if (f.dataset.question) sendAnswer(f);
  if (f.id === 'repoForm') {
    try { await api('/api/v1/repositories', { method: 'POST', body: Object.fromEntries(new FormData(f).entries()) }); toast('Repository registered'); newTaskForm(); }
    catch (err) { toast(err.message, 'error'); }
  }
  if (f.id === 'profileForm') saveProfile(f);
  if (f.id === 'thForm') {
    const v = Object.fromEntries([...new FormData(f).entries()].map(([k, x]) => [k, parseFloat(x) || 0]));
    try { await api('/api/v1/host/thresholds', { method: 'PUT', body: v }); toast('Thresholds saved'); } catch (err) { toast(err.message, 'error'); }
  }
  if (f.id === 'termForm') {
    const input = $('#termInput'); let text = input.value;
    if (S.ctrl && text.length) { sendTerm('', [`C-${text[0].toLowerCase()}`]); S.ctrl = false; $('#ctrlKey').classList.remove('on'); input.value = ''; return; }
    input.value = ''; sendTerm(text, ['Enter']);
  }
  if (f.id === 'chatForm') { const i = $('#chatInput'); const t = i.value.trim(); if (t) { i.value = ''; sendChat(t); } }
});
document.addEventListener('input', (e) => {
  const f = e.target.closest && e.target.closest('form[data-reply]');
  if (f) S.drafts[f.dataset.reply] = e.target.value;
  const qf = e.target.closest && e.target.closest('form[data-question]');
  if (qf && e.target.name === 'other') {
    const st = qState(qf.dataset.question, e.target.closest('fieldset').dataset.q);
    st.other = e.target.value;
    if (st.other.trim()) st.picks = []; // own text replaces the options
    paintQuestion(qf);
  }
});
document.addEventListener('focusout', (e) => {
  if (!(S.inboxStale || S.sheetStale) || !(e.target.closest && e.target.closest('form[data-reply], form[data-question]'))) return;
  setTimeout(() => {
    if (replyFocused()) return;
    if (S.inboxStale) { S.inboxStale = false; loadInbox(); }
    if (S.sheetStale) { const id = S.sheetStale; S.sheetStale = null; if (sheetShows(`task:${id}`)) openTask(id); }
  }, 300);
});
$('#termInput').addEventListener('input', (e) => {
  if (S.ctrl && e.target.value.length) { sendTerm('', [`C-${e.target.value[0].toLowerCase()}`]); e.target.value = ''; S.ctrl = false; $('#ctrlKey').classList.remove('on'); }
});
$('#term').addEventListener('scroll', () => { const t = $('#term'); S.follow = t.scrollHeight - t.scrollTop - t.clientHeight < 30; });
$('#sessionPick').addEventListener('change', (e) => { S.session = e.target.value; $('#sshInfo').classList.add('hidden'); $('#sessionPick').classList.add('hidden'); loadSessions(S.session); });
$('#copyBtn').addEventListener('click', () => {
  const sel = String(window.getSelection()); const text = sel || $('#term').textContent;
  navigator.clipboard.writeText(text).then(() => toast(sel ? 'Selection copied' : 'Terminal text copied')).catch(() => toast('Clipboard unavailable (needs HTTPS or localhost)', 'warning'));
});
$('#pasteBtn').addEventListener('click', async () => {
  try { const t = await navigator.clipboard.readText(); if (t) sendTerm(t, []); } catch { toast('Clipboard unavailable (needs HTTPS or localhost)', 'warning'); }
});
$('#fitBtn').addEventListener('click', () => fitTerm(false));
$('#sshBtn').addEventListener('click', () => S.session && showSSH());
$('#newTaskBtn').addEventListener('click', newTaskForm);
$('#readAllBtn').addEventListener('click', async () => { await api('/api/v1/notifications/read-all', { method: 'POST' }).catch(() => {}); loadInbox(); });
$('#profileBtn').addEventListener('click', profilesSheet);
$('#sheetClose').addEventListener('click', closeSheet);
$('#sheet').addEventListener('click', (e) => { if (e.target.id === 'sheet') closeSheet(); });

// Back swipe: a rightward drag that starts at the left edge follows the finger, like the
// iOS back gesture: the open sheet slides away over a fading backdrop, else the current tab
// slides away over the previous one. Released past 35% of the width (or flicked), it
// finishes; otherwise it springs back. The Home Screen app has no back gesture of its own.
const EDGE = 32; // px from the left edge where a back swipe may start
let swipe = null;
function swipeTarget() {
  if (!$('#sheet').classList.contains('hidden')) return { kind: 'sheet', el: $('#sheet .sheet-body') };
  const prev = tabHistory[tabHistory.length - 1];
  if (!prev) return null;
  return { kind: 'tab', prev, el: $(`#view-${S.tab}`), under: $(`#view-${prev}`) };
}
function swipeDraw(dx) {
  const p = Math.min(dx / window.innerWidth, 1);
  swipe.el.style.transform = `translateX(${dx}px)`;
  if (swipe.kind === 'sheet') $('#sheet').style.backgroundColor = `rgba(0,0,0,${(0.55 * (1 - p)).toFixed(3)})`;
  else {
    swipe.under.style.transform = `translateX(${((p - 1) * 30).toFixed(2)}%)`;
    swipe.under.style.opacity = (0.5 + 0.5 * p).toFixed(3); // dim underneath, brighter as it comes in
  }
}
function swipeBegin() {
  swipe.locked = true;
  document.body.classList.add('swiping');
  if (swipe.kind === 'tab') {
    const pad = parseFloat(getComputedStyle($('main')).paddingTop) || 0;
    swipe.under.style.top = `${window.scrollY + pad}px`; // its top shows at the top of the screen
    swipe.under.classList.add('peek');
    swipe.el.classList.add('dragged');
  }
}
function swipeEnd(commit) {
  const s = swipe; swipe = null;
  document.body.classList.remove('swiping');
  document.body.classList.add('swipe-settle');
  s.el.style.transform = `translateX(${commit ? window.innerWidth : 0}px)`;
  if (s.kind === 'sheet') $('#sheet').style.backgroundColor = commit ? 'rgba(0,0,0,0)' : '';
  else { s.under.style.transform = commit ? 'translateX(0)' : 'translateX(-30%)'; s.under.style.opacity = commit ? '1' : '0.5'; }
  setTimeout(() => { // a timer, not transitionend: reduced motion turns transitions off
    document.body.classList.remove('swipe-settle');
    s.el.style.transform = '';
    if (s.kind === 'sheet') {
      if (commit) closeSheet();
      $('#sheet').style.backgroundColor = '';
      return;
    }
    s.el.classList.remove('dragged');
    s.under.classList.remove('peek');
    s.under.style.transform = ''; s.under.style.top = ''; s.under.style.opacity = '';
    if (commit) {
      tabHistory.pop();
      s.under.classList.add('noanim'); // already on screen: no fade-in
      showTab(s.prev, { back: true });
      window.scrollTo(0, 0);
    }
  }, 230);
}
document.addEventListener('touchstart', (e) => {
  if (swipe || e.touches.length !== 1 || e.touches[0].clientX > EDGE || document.body.classList.contains('swipe-settle')) return;
  const target = swipeTarget();
  if (!target) return;
  const t = e.touches[0];
  swipe = { ...target, x: t.clientX, y: t.clientY, dx: 0, locked: false, lastX: t.clientX, lastAt: Date.now(), v: 0 };
}, { passive: true });
document.addEventListener('touchmove', (e) => {
  if (!swipe) return;
  const t = e.touches[0];
  const dx = Math.max(0, t.clientX - swipe.x), dy = Math.abs(t.clientY - swipe.y);
  if (!swipe.locked) {
    if (dy > 10 && dy > dx) { swipe = null; return; } // a vertical scroll, not a back swipe
    if (dx < 8) return;
    swipeBegin();
  }
  e.preventDefault(); // the page must not scroll while it follows the finger
  const now = Date.now();
  swipe.v = (t.clientX - swipe.lastX) / Math.max(now - swipe.lastAt, 1); // px per ms
  swipe.lastX = t.clientX; swipe.lastAt = now; swipe.dx = dx;
  swipeDraw(dx);
}, { passive: false });
document.addEventListener('touchend', () => {
  if (!swipe) return;
  if (!swipe.locked) { swipe = null; return; }
  swipeEnd(swipe.dx > window.innerWidth * 0.35 || (swipe.v > 0.5 && swipe.dx > 40));
}, { passive: true });
document.addEventListener('touchcancel', () => { if (swipe && swipe.locked) swipeEnd(false); else swipe = null; }, { passive: true });
document.addEventListener('visibilitychange', () => {
  if (!document.hidden && (!S.ws || S.ws.readyState > 1)) { S.wsBackoff = 1000; connectEvents(); }
  if (!document.hidden && S.tab === 'terminal' && S.session) startTerm();
  // Countdowns and stale windows are worked out from the clock: redraw, no request.
  if (!document.hidden && S.tab === 'resources') drawAgentCards();
});

// routeFromHash reads the URL fragment once and removes it: a one-time #token= link (e.g.
// from a pairing link) is stored, and an alert link #tab=inbox&task=<id> picks the tab and
// the task to show. Returns the tab to open, if any.
function routeFromHash() {
  const qs = new URLSearchParams(location.hash.slice(1));
  if (qs.get('token')) localStorage.setItem(tokenKey(activeProfile()), qs.get('token'));
  const tab = Object.prototype.hasOwnProperty.call(TITLES, qs.get('tab') || '') ? qs.get('tab') : null;
  if (tab === 'inbox' && qs.get('task')) {
    S.focusTask = qs.get('task'); S.focusScrolled = false;
    // A filter could hide the linked item: show everything.
    S.inboxFilter = 'all'; $$('#inboxFilter button').forEach((b) => b.classList.toggle('on', b.dataset.f === 'all'));
  }
  if (location.hash) history.replaceState(null, '', location.pathname);
  return tab;
}
// A link tapped while the app is already open only changes the fragment.
window.addEventListener('hashchange', () => {
  const newToken = new URLSearchParams(location.hash.slice(1)).has('token');
  const tab = routeFromHash();
  if (newToken) { S.wsBackoff = 1000; connectEvents(); }
  if (tab) showTab(tab);
});

(async function boot() {
  // A cold start from a tapped alert: the worker stored the link (iOS may open the app root
  // instead of it). Switch to the alerts' profile before anything loads, so one Inbox loads.
  const link = location.hash.includes('token=') ? null : await takePendingLink();
  if (link) { usePushProfile(); if (link !== '/') history.replaceState(null, '', link); }
  const tab = routeFromHash() || (link ? 'inbox' : null);
  connectEvents();
  showTab(tab || 'work');
  if (!localStorage.getItem(tokenKey(activeProfile()))) profilesSheet();
  initPush();
}());
