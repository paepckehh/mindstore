import { Scene, KIND_META, formatShortTime } from './scene.js';
import { renderMarkdown, escapeHtml } from './markdown.js';
import { connectRealtime } from './realtime.js';

const ZERO = '00000000-0000-0000-0000-000000000000';
const $ = (id) => document.getElementById(id);
const ZERO_UUID = ZERO;

const state = {
  cfg: null,
  spaces: [],
  spaceId: null,
  spaceName: '',
  seq: 0,
  nodes: new Map(),
  roots: [],
  children: new Map(),
  open: new Set(),
  focusId: null,
  selectedId: null,
  stageOpen: false,
  stageTab: 'content',
  editingMarkdown: false,
  mdTexts: new Map(),
  auth: { authenticated: false, session: null, admin: false, provider: 'Authelia', login_available: false },
  permissions: new Map(),
  lists: [],
  agentEnabled: false,
  pendingNodes: new Set(),
  trash: [],
  trashCount: 0,
  presences: new Map(),
  online: [],
  follow: null,
  presenting: false,
  showCrew: true,
  qualityPref: 'auto',
  effectiveTier: 'lite',
  rt: null,
  status: 'connecting',
  paletteOpen: false,
  paletteIndex: 0,
  paletteItems: [],
  paletteResults: [],
  paletteTerms: [],
  paletteTookMs: 0,
  find: { query: '', terms: [], results: [], index: 0 },
  atlasOpen: false,
  atlasHits: new Set(),
  draft: null,
  dragGhost: null,
  dropping: false,
  followDetachAt: 0,
  mdSaveTimers: new Map(),
  localCursor: null,
  lastLaserAt: 0,
  lastReaction: new Map(),
};

let scene = null;
let presenceEls = new Map();
let lastFocusBeforeModal = null;
let searchTimer = 0;
let paletteAbort = null;
let findTimer = 0;
let findSeq = 0;
let findAbort = null;
let presenceTimer = 0;
let presenceTrailing = false;
let lastPresenceSent = 0;
let themeMode = 'auto';

const THEME_MODES = ['auto', 'dark', 'light'];
function themeLabel(mode = themeMode) {
  return mode === 'light' ? 'Hell' : mode === 'dark' ? 'Dunkel' : 'System';
}
function applyTheme(mode) {
  themeMode = THEME_MODES.includes(mode) ? mode : 'auto';
  const root = document.documentElement;
  if (themeMode === 'auto') root.removeAttribute('data-theme');
  else root.dataset.theme = themeMode;
  const btn = $('btn-theme');
  if (btn) {
    const icon = themeMode === 'light' ? '☀' : themeMode === 'dark' ? '☾' : '◐';
    btn.textContent = icon;
    btn.title = `Design: ${themeLabel()} (wechseln)`;
    btn.setAttribute('aria-label', `Design: ${themeLabel()} — umschalten`);
  }
  const resolvedLight = themeMode === 'light' || (themeMode === 'auto' && window.matchMedia?.('(prefers-color-scheme: light)').matches);
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute('content', resolvedLight ? '#f4f6fb' : '#04050c');
}
function cycleTheme() {
  const next = THEME_MODES[(THEME_MODES.indexOf(themeMode) + 1) % THEME_MODES.length];
  storeSet('mindstore.theme', next);
  applyTheme(next);
  toast(`Design: ${themeLabel(next)}`);
}
function initTheme() {
  applyTheme(storeGet('mindstore.theme', 'auto'));
  const mq = window.matchMedia?.('(prefers-color-scheme: light)');
  if (mq?.addEventListener) mq.addEventListener('change', () => applyTheme(themeMode));
}

function storeGet(key, fallback = null) {
  try {
    const v = localStorage.getItem(key);
    return v === null ? fallback : v;
  } catch { return fallback; }
}
function storeSet(key, val) {
  try { localStorage.setItem(key, val); } catch { /* ignore */ }
}
function sessionGet(key) {
  try { return sessionStorage.getItem(key); } catch { return null; }
}
function sessionSet(key, val) {
  try {
    if (val === null) sessionStorage.removeItem(key);
    else sessionStorage.setItem(key, val);
  } catch { /* ignore */ }
}

function makeEl(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === 'class') el.className = v;
    else if (k === 'dataset') Object.assign(el.dataset, v);
    else if (k === 'text') el.textContent = v;
    else if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
    else if (v === true) el.setAttribute(k, '');
    else if (v !== false && v !== null && v !== undefined) el.setAttribute(k, String(v));
  }
  for (const c of children.flat()) {
    if (c === null || c === undefined) continue;
    if (typeof c === 'string') el.append(document.createTextNode(c));
    else el.append(c);
  }
  return el;
}

class AuthError extends Error {
  constructor(message = 'Anmeldung erforderlich') { super(message); this.name = 'AuthError'; }
}
class APIError extends Error {
  constructor(message, status) { super(message); this.name = 'APIError'; this.status = status; }
}

async function api(path, opts = {}) {
  const init = { method: opts.method || 'GET', credentials: 'same-origin', headers: { ...(opts.headers || {}) } };
  if (opts.signal) init.signal = opts.signal;
  if (init.method !== 'GET' && init.method !== 'HEAD') init.headers['X-Mindstore-CSRF'] = '1';
  if (opts.json !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(opts.json);
  } else if (opts.body !== undefined) {
    init.body = opts.body;
  }
  let resp;
  try {
    resp = await fetch(path, init);
  } catch (e) {
    if (e && e.name === 'AbortError') throw e;
    throw new APIError('Netzwerk nicht erreichbar', 0);
  }
  if (resp.status === 401) {
    let payload = {};
    try { payload = await resp.json(); } catch { /* ignore */ }
    if (payload.error === 'login_required') throw new AuthError(payload.message || 'Anmeldung erforderlich');
    throw new APIError(payload.message || 'Anmeldung abgelaufen', 401);
  }
  if (!resp.ok) {
    let payload = {};
    try { payload = await resp.json(); } catch { /* ignore */ }
    throw new APIError(payload.error || `Fehler ${resp.status}`, resp.status);
  }
  if (resp.status === 204) return null;
  const ct = resp.headers.get('content-type') || '';
  if (ct.includes('application/json')) return resp.json();
  return resp;
}

function announce(msg) {
  const live = $('aria-live');
  if (!live) return;
  live.textContent = '';
  setTimeout(() => { live.textContent = msg; }, 30);
}

function toast(msg, opts = {}) {
  const wrap = $('toasts');
  const el = makeEl('div', { class: 'toast ' + (opts.type || ''), role: 'status' });
  el.append(makeEl('span', { text: msg }));
  let timer = null;
  const close = () => {
    if (timer) clearTimeout(timer);
    el.remove();
  };
  if (opts.actionLabel && opts.onAction) {
    const btn = makeEl('button', { type: 'button', text: opts.actionLabel });
    btn.addEventListener('click', () => {
      close();
      Promise.resolve(opts.onAction()).catch((e) => toast(e.message || String(e), { type: 'error' }));
    });
    el.append(btn);
  }
  wrap.append(el);
  timer = setTimeout(close, opts.timeout || (opts.actionLabel ? 9000 : 4200));
  if (wrap.children.length > 4) wrap.firstElementChild?.remove();
}

function formatDate(v) {
  if (!v) return '—';
  const d = new Date(v);
  if (isNaN(d)) return '—';
  return d.toLocaleString('de-DE', { dateStyle: 'medium', timeStyle: 'short' });
}

function uuidOf(v) { return !v || v === ZERO_UUID ? '' : v; }
function isAuthed() { return !!state.auth.authenticated; }

const LEVEL_RANK = { view: 1, modify: 2, admin: 3 };
function nodeRootId(id) {
  let cur = state.nodes.get(id);
  let guard = 0;
  while (cur && guard++ < 300) {
    if (!cur.parent_id || cur.parent_id === ZERO_UUID || !state.nodes.has(cur.parent_id)) return cur.id;
    cur = state.nodes.get(cur.parent_id);
  }
  return null;
}
function rootPerm(rootId) {
  if (!rootId) return state.auth.admin ? 'admin' : 'view';
  const known = state.permissions.get(rootId);
  if (known) return known;
  if (state.auth.admin) return 'admin';
  const root = state.nodes.get(rootId);
  if (isAuthed() && root && state.auth.session?.email && root.created_by === state.auth.session.email) return 'admin';
  return isAuthed() ? 'modify' : 'view';
}
function nodePerm(id) {
  const root = nodeRootId(id);
  return root ? rootPerm(root) : (isAuthed() ? 'modify' : 'view');
}
function canModifyNode(id) { return isAuthed() && LEVEL_RANK[nodePerm(id)] >= LEVEL_RANK.modify; }
function canAdminNode(id) { return isAuthed() && LEVEL_RANK[nodePerm(id)] >= LEVEL_RANK.admin; }
function canCreateUnder(parentId) {
  if (!isAuthed()) return false;
  if (!parentId) return true;
  return canModifyNode(parentId);
}

function totalNodes() { return state.nodes.size; }

function rebuildIndex() {
  state.roots = [];
  const children = new Map();
  for (const n of state.nodes.values()) {
    if (n.parent_id && n.parent_id !== ZERO_UUID && state.nodes.has(n.parent_id)) {
      if (!children.has(n.parent_id)) children.set(n.parent_id, []);
      children.get(n.parent_id).push(n);
    } else {
      state.roots.push(n);
    }
  }
  state.roots.sort((a, b) => a.pos - b.pos || (a.created_at || '').localeCompare(b.created_at || ''));
  for (const list of children.values()) {
    list.sort((a, b) => a.pos - b.pos || (a.created_at || '').localeCompare(b.created_at || ''));
  }
  state.children = children;
}

function getChildren(id) { return state.children.get(id) || []; }

function applyNode(node) {
  if (!node || !node.id) return;
  if (node.space_id && state.spaceId && node.space_id !== state.spaceId) return;
  state.nodes.set(node.id, node);
  rebuildIndex();
  clearNodePending(node.id);
  if (scene) scene.update();
  renderTrail();
  renderSpacesSelect();
  updateStageNode(node);
  renderSemanticTree();
  updateEmptyState();
  if (state.atlasOpen) drawAtlas();
}

function clearNodePending(id) {
  state.pendingNodes.delete(id);
  const card = scene?.cards.get(id);
  if (card) card.classList.remove('pending');
}

function removeSubtreeLocal(id) {
  const rootNode = state.nodes.get(id);
  const parentId = rootNode && rootNode.parent_id && rootNode.parent_id !== ZERO_UUID && state.nodes.has(rootNode.parent_id) ? rootNode.parent_id : null;
  const toRemove = [];
  const walk = (cur) => {
    toRemove.push(cur);
    for (const c of getChildren(cur)) walk(c.id);
  };
  walk(id);
  for (const rid of toRemove) {
    state.nodes.delete(rid);
    state.open.delete(rid);
    state.pendingNodes.delete(rid);
    clearNodePending(rid);
  }
  rebuildIndex();
  if (toRemove.includes(state.focusId)) {
    state.focusId = parentId;
    state.selectedId = parentId;
    state.stageOpen = false;
    renderStage();
  }
  if (scene) scene.update();
  renderTrail();
  renderSemanticTree();
  updateEmptyState();
  updateURL(true);
}

function setOpen(id, open) {
  if (open) state.open.add(id);
  else state.open.delete(id);
  if (scene) scene.update();
  renderSemanticTree();
  updateURL(true);
}

function toggleOpen(id) {
  setOpen(id, !state.open.has(id));
  const node = state.nodes.get(id);
  if (node) announce(state.open.has(id) ? `Knoten ${node.title} ausgeklappt` : `Knoten ${node.title} eingeklappt`);
}

function addAncestorsToOpen(id) {
  let cur = state.nodes.get(id);
  let guard = 0;
  while (cur && guard++ < 300) {
    if (cur.parent_id && cur.parent_id !== ZERO_UUID) state.open.add(cur.parent_id);
    cur = state.nodes.get(cur.parent_id);
  }
}

function parseURLState() {
  const m = /^\/s\/([0-9a-fA-F-]{36})(?:\/n\/([0-9a-fA-F-]{36}))?\/?$/.exec(location.pathname);
  if (!m) return null;
  const params = new URLSearchParams(location.search);
  const openRaw = params.get('open');
  let open = null;
  if (openRaw !== null) {
    open = new Set();
    for (const part of openRaw.split(',')) {
      if (/^[0-9a-fA-F-]{36}$/.test(part)) open.add(part);
    }
  }
  return { spaceId: m[1], focusId: m[2] || null, open };
}

function updateURL(replace = false) {
  if (!state.spaceId) return;
  let path = `/s/${state.spaceId}`;
  if (state.focusId && state.nodes.has(state.focusId)) path += `/n/${state.focusId}`;
  const params = new URLSearchParams();
  const openIds = [...state.open].filter((id) => state.nodes.has(id));
  if (openIds.length) params.set('open', openIds.join(','));
  const search = params.toString();
  const url = path + (search ? '?' + search : '');
  if (url === location.pathname + location.search) return;
  if (replace) history.replaceState({}, '', url);
  else history.pushState({}, '', url);
}

function setAuthFromConfig(auth) {
  state.auth = {
    authenticated: !!(auth && auth.authenticated),
    session: auth?.session || null,
    admin: !!(auth && auth.admin),
    provider: auth?.provider || state.cfg?.login?.provider || 'Authelia',
    login_available: !!(auth && auth.login_available),
  };
  renderAuthCorner();
  renderSpacesSelect();
  updatePresenceVisibility();
}

async function refreshAuth() {
  try {
    const me = await api('/api/auth/me');
    setAuthFromConfig(me);
  } catch { /* ignore */ }
}

async function loadConfig() {
  const cfg = await api('/api/v1/config');
  state.cfg = cfg;
  state.agentEnabled = !!cfg.agent_enabled;
  document.title = `${cfg.brand?.name || 'mindstore'} — Mission Control`;
  $('brand-name').textContent = cfg.brand?.name || 'mindstore';
  $('brand-company').textContent = cfg.brand?.company || '';
  const ver = $('version-label');
  if (ver) ver.textContent = cfg.version || '';
  $('login-brand').textContent = cfg.brand?.name || 'mindstore';
  if (cfg.brand?.logo_url) {
    const img = $('brand-logo');
    img.src = cfg.brand.logo_url;
    img.alt = cfg.brand.name || 'Logo';
    img.hidden = false;
    $('brand-fallback').hidden = true;
  }
  const loginLogo = cfg.login?.line1 ? $('login-logo') : null;
  const logoSrc = cfg.brand?.logo_dark_url || cfg.brand?.logo_url;
  if (logoSrc) {
    loginLogo.src = logoSrc;
    loginLogo.alt = cfg.brand.name || 'Logo';
    loginLogo.hidden = false;
  }
  $('login-line1').textContent = cfg.login?.line1 || '';
  $('login-line2').textContent = cfg.login?.line2 || '';
  $('login-line3').textContent = cfg.login?.line3 || '';
  $('login-btn').textContent = `Mit ${cfg.login?.provider || 'Authelia'} anmelden`;
  const avail = !!cfg.login?.login_available;
  $('login-unavailable').hidden = avail;
  $('login-btn').classList.toggle('disabled', !avail);
  if (!avail) {
    $('login-btn').setAttribute('aria-disabled', 'true');
    $('login-btn').removeAttribute('href');
  } else {
    $('login-btn').setAttribute('href', '/api/auth/login?next=' + encodeURIComponent(location.pathname + location.search));
    $('login-btn').removeAttribute('aria-disabled');
  }
  $('btn-ask').hidden = !state.agentEnabled;
  $('crew-atlas').hidden = !state.agentEnabled || !state.showCrew;
  setAuthFromConfig(cfg.auth);
}

async function loadSpaces() {
  const data = await api('/api/v1/spaces');
  state.spaces = data.spaces || [];
  renderSpacesSelect();
  updateTrashCount();
}

function renderSpacesSelect() {
  const sel = $('space-select');
  if (!sel) return;
  sel.replaceChildren();
  for (const sp of state.spaces) {
    const opt = makeEl('option', { value: sp.id, text: sp.name });
    if (sp.id === state.spaceId) opt.selected = true;
    sel.append(opt);
  }
  const cur = state.spaces.find((s) => s.id === state.spaceId);
  if (cur) state.spaceName = cur.name;
  updateTrashCount();
}

function updateTrashCount() {
  const cur = state.spaces.find((s) => s.id === state.spaceId);
  state.trashCount = cur?.trash_count || 0;
  const badge = $('trash-count');
  badge.hidden = state.trashCount === 0;
  badge.textContent = String(state.trashCount);
}

async function loadSnapshot(spaceId) {
  const resp = await fetch(`/api/v1/s/${spaceId}`, { credentials: 'same-origin' });
  if (!resp.ok) throw new APIError('Mindspace konnte nicht geladen werden', resp.status);
  const nodes = new Map();
  let meta = null;
  const ct = resp.headers.get('content-type') || '';
  if (ct.includes('application/json')) {
    const obj = await resp.json();
    meta = { space: obj.space, seq: obj.seq, auth: obj.auth, permissions: obj.permissions || {} };
    for (const n of obj.nodes || []) nodes.set(n.id, n);
  } else {
    const reader = resp.body.getReader();
    const decoder = new TextDecoder();
    let buf = '';
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += decoder.decode(value, { stream: true });
      let idx;
      while ((idx = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, idx).trim();
        buf = buf.slice(idx + 1);
        if (!line) continue;
        let obj;
        try { obj = JSON.parse(line); } catch { continue; }
        if (obj.type === 'meta') meta = obj;
        else if (obj.type === 'node' && obj.node) nodes.set(obj.node.id, obj.node);
      }
    }
    if (buf.trim()) {
      try {
        const obj = JSON.parse(buf);
        if (obj.type === 'meta') meta = obj;
        else if (obj.type === 'node' && obj.node) nodes.set(obj.node.id, obj.node);
      } catch { /* ignore */ }
    }
  }
  state.spaceId = spaceId;
  state.spaceName = meta?.space?.name || spaceId;
  state.seq = Number(meta?.seq) || 0;
  state.permissions = new Map(Object.entries(meta?.permissions || {}));
  const pendingKeep = new Map();
  for (const id of state.pendingNodes) {
    const n = state.nodes.get(id);
    if (n && n.space_id === spaceId && !nodes.has(id)) pendingKeep.set(id, n);
  }
  state.nodes = nodes;
  for (const [id, n] of pendingKeep) state.nodes.set(id, n);
  state.mdTexts.clear();
  if (meta?.auth) setAuthFromConfig(meta.auth);
  rebuildIndex();
  if (state.focusId && !state.nodes.has(state.focusId)) state.focusId = null;
  for (const id of [...state.open]) if (!state.nodes.has(id)) state.open.delete(id);
  updateEmptyState();
  renderTrail();
  renderSemanticTree();
  if (scene) scene.update();
  if (state.stageOpen) renderStage();
  if (state.atlasOpen) drawAtlas();
}

function updateEmptyState() {
  const empty = state.nodes.size === 0;
  $('empty-state').hidden = !empty;
  $('empty-readonly').hidden = isAuthed();
  $('empty-orbit').hidden = !state.showCrew;
}

let snapshotReloadTimer = 0;
function scheduleSnapshotReload() {
  if (snapshotReloadTimer) return;
  snapshotReloadTimer = setTimeout(async () => {
    snapshotReloadTimer = 0;
    try {
      await loadSnapshot(state.spaceId);
      connectEvents();
      renderAllUI();
    } catch { /* ignore */ }
  }, 120);
}

function connectEvents() {
  if (state.rt) state.rt.close();
  if (!state.spaceId) return;
  state.rt = connectRealtime({
    space: state.spaceId,
    since: state.seq,
    onEvent: handleEvent,
    onStatus: (st) => {
      const prev = state.status;
      state.status = st;
      const cap = $('nova-status');
      if (cap) cap.textContent = st === 'open' ? 'Verbunden' : st === 'offline' ? 'Offline – versuche neu' : 'Verbinde …';
      if (st === 'offline' && prev === 'open') toast('Verbindung unterbrochen – NOVA verbindet neu.', { type: 'error' });
      if (st === 'open' && prev === 'offline') toast('Verbindung wiederhergestellt.', { type: 'success' });
    },
  });
}

function handleEvent(ev) {
  if (!ev || !ev.type) return;
  if (ev.seq && ev.seq > state.seq) state.seq = ev.seq;
  switch (ev.type) {
    case 'hello': {
      state.online = ev.data?.users || [];
      renderOnline();
      break;
    }
    case 'reset': {
      toast('Ansicht wird neu geladen.', { type: 'info' });
      loadSnapshot(state.spaceId).then(() => {
        connectEvents();
        renderAllUI();
      }).catch((e) => toast(e.message, { type: 'error' }));
      break;
    }
    case 'node.upsert': {
      const node = ev.data;
      if (!node || !node.id) break;
      if (node.space_id && node.space_id !== state.spaceId) break;
      if (state.pendingNodes.has(node.id)) break;
      const existed = state.nodes.has(node.id);
      state.nodes.set(node.id, node);
      rebuildIndex();
      if (scene) scene.update();
      renderTrail();
      renderSpacesSelect();
      updateStageNode(node);
      renderSemanticTree();
      updateEmptyState();
      if (state.atlasOpen) drawAtlas();
      if (!existed) announce(`Neuer Knoten: ${node.title}`);
      const root = nodeRootId(node.id);
      if (root && !state.permissions.has(root)) scheduleSnapshotReload();
      break;
    }
    case 'acl.changed':
    case 'list.changed': {
      if (ev.type === 'list.changed' && !$('lists-panel').hidden) loadListsPanel();
      scheduleSnapshotReload();
      break;
    }
    case 'node.delete': {
      const id = ev.data?.id;
      if (!id) break;
      const title = state.nodes.get(id)?.title || 'Knoten';
      removeSubtreeLocal(id);
      announce(`${title} wurde in den Papierkorb verschoben.`);
      refreshSpaces();
      break;
    }
    case 'space.rename': {
      const sp = ev.data;
      if (sp && sp.id) {
        state.spaces = state.spaces.map((x) => x.id === sp.id ? { ...x, ...sp } : x);
        renderSpacesSelect();
      }
      break;
    }
    case 'trash.restore': {
      refreshSpaces();
      if ($('trash-panel').hidden === false) openTrash();
      break;
    }
    case 'trash.purge': {
      refreshSpaces();
      if ($('trash-panel').hidden === false) openTrash();
      break;
    }
    case 'presence': {
      handlePresenceData(ev.data);
      break;
    }
    case 'presence.leave': {
      const email = ev.data?.user?.email;
      if (!email) break;
      state.presences.delete(email);
      if (state.follow === email) detachFollow();
      renderPresence();
      renderOnline();
      break;
    }
    default: break;
  }
}

async function refreshSpaces() {
  try {
    const data = await api('/api/v1/spaces');
    state.spaces = data.spaces || [];
    renderSpacesSelect();
  } catch { /* ignore */ }
}

function handlePresenceData(data) {
  const user = data?.user;
  if (!user || !user.email) return;
  if (state.auth.session?.email === user.email) return;
  const p = data.presence || {};
  const prev = state.presences.get(user.email);
  state.presences.set(user.email, { user, presence: p, lastSeen: Date.now() });
  if (p.reaction && (!prev || prev.presence?.reaction !== p.reaction)) {
    showReaction(user, p);
  }
  if (state.follow === user.email) {
    if (p.cursor) {
      scene.flyToWorld(p.cursor.x, p.cursor.y, Math.max(0.7, state.effectiveTier === 'lite' ? 0.85 : 0.95));
    }
    if (p.view && state.nodes.has(p.view) && state.focusId !== p.view) {
      focusNode(p.view, { openStage: false, push: false, fromPresence: true });
    }
  }
  renderPresence();
  renderOnline();
}

function showReaction(user, p) {
  const layer = $('reaction-layer');
  if (!layer) return;
  const emoji = p.reaction;
  const last = state.lastReaction.get(user.email);
  if (last === emoji && p._seen) return;
  state.lastReaction.set(user.email, emoji);
  let x = window.innerWidth / 2;
  let y = window.innerHeight / 2;
  if (p.cursor) {
    const sp = scene.worldToScreen(p.cursor.x, p.cursor.y);
    x = sp.x; y = sp.y;
  }
  const el = makeEl('div', { class: 'reaction-pop', text: emoji });
  el.style.left = Math.min(window.innerWidth - 40, Math.max(10, x)) + 'px';
  el.style.top = Math.min(window.innerHeight - 40, Math.max(10, y)) + 'px';
  layer.append(el);
  setTimeout(() => el.remove(), 1700);
}

function expirePresences() {
  const now = Date.now();
  let changed = false;
  for (const [email, entry] of state.presences) {
    if (now - entry.lastSeen > 30000) {
      state.presences.delete(email);
      if (state.follow === email) detachFollow();
      changed = true;
    }
  }
  if (changed) { renderPresence(); renderOnline(); }
}

function onlineUsers() {
  const list = [];
  if (isAuthed() && state.auth.session) {
    list.push({ email: state.auth.session.email, name: state.auth.session.name || state.auth.session.email, self: true });
  }
  for (const entry of state.presences.values()) {
    if (!list.some((u) => u.email === entry.user.email)) list.push({ ...entry.user, self: false });
  }
  return list;
}

function renderOnline() {
  const wrap = $('online');
  if (!wrap) return;
  wrap.replaceChildren();
  if (!isAuthed()) return;
  for (const u of onlineUsers()) {
    const name = u.name || u.email;
    const chip = makeEl('button', { class: 'presence-chip' + (state.follow === u.email ? ' following' : ''), type: 'button', title: name + (u.self ? ' (du)' : ' — Kamera folgen') });
    chip.append(makeEl('span', { class: 'avatar', text: (name[0] || '?').toUpperCase() }));
    chip.append(makeEl('span', { text: name.split('@')[0] }));
    if (u.self) {
      chip.addEventListener('click', () => { state.follow = null; renderOnline(); });
      chip.title = 'Du';
    } else {
      chip.addEventListener('click', () => {
        if (state.follow === u.email) detachFollow();
        else {
          state.follow = u.email;
          const e = state.presences.get(u.email);
          if (e?.presence?.cursor) scene.flyToWorld(e.presence.cursor.x, e.presence.cursor.y, 0.9);
          announce(`Folgen: ${name}`);
          toast(`Folgt ${name} — eigene Eingabe beendet das Folgen.`, { actionLabel: 'Beenden', onAction: detachFollow });
          renderOnline();
          renderPresence();
        }
      });
    }
    wrap.append(chip);
  }
}

function detachFollow() {
  if (!state.follow) return;
  state.follow = null;
  if (performance.now() - state.followDetachAt > 400) {
    state.followDetachAt = performance.now();
    toast('Folgen beendet', { type: 'info', timeout: 2500 });
  }
  renderOnline();
  renderPresence();
}

function renderPresence() {
  const layer = $('presence-layer');
  if (!layer) return;
  if (!isAuthed()) {
    layer.replaceChildren();
    presenceEls.clear();
    return;
  }
  const seen = new Set();
  for (const [email, entry] of state.presences) {
    seen.add(email);
    const p = entry.presence || {};
    if (p.cursor && scene) {
      let el = presenceEls.get(email);
      if (!el) {
        el = makeEl('div', { class: 'cursor' });
        el.innerHTML = '<svg width="18" height="22" viewBox="0 0 18 22" aria-hidden="true"><path d="M2 2l13 8-6 1.5L6 18z" fill="#f0abfc" stroke="#1b0a23" stroke-width="1.5"/></svg>';
        el.append(makeEl('span', { class: 'cursor-label', text: entry.user.name || email }));
        layer.append(el);
        presenceEls.set(email, el);
      }
      const sp = scene.worldToScreen(p.cursor.x, p.cursor.y);
      el.style.transform = `translate(${sp.x}px,${sp.y}px)`;
      el.style.opacity = '1';
    }
    if (p.laser && scene) {
      let lz = presenceEls.get(email + ':laser');
      if (!lz) {
        lz = makeEl('div', { class: 'cursor cursor-laser' });
        lz.innerHTML = '<svg width="28" height="28" viewBox="0 0 28 28" aria-hidden="true"><circle cx="14" cy="14" r="5" fill="#fb7185"/><circle cx="14" cy="14" r="11" fill="none" stroke="#fb7185" stroke-width="1.5" opacity=".65"/></svg>';
        layer.append(lz);
        presenceEls.set(email + ':laser', lz);
      }
      const sp = scene.worldToScreen(p.laser.x, p.laser.y);
      lz.style.transform = `translate(${sp.x - 14}px,${sp.y - 14}px)`;
    }
    if (p.selection && state.nodes.has(p.selection) && scene) {
      let ring = presenceEls.get(email + ':ring');
      if (!ring) {
        ring = makeEl('div', { class: 'presence-ring' });
        layer.append(ring);
        presenceEls.set(email + ':ring', ring);
      }
      const lp = scene.layout.get(p.selection);
      if (lp) {
        const sp = scene.worldToScreen(lp.x, lp.y);
        const sc = scene.lastCamera.scale;
        ring.style.transform = `translate(${sp.x - 110 * sc}px,${sp.y - 52 * sc}px) scale(${sc})`;
        ring.style.display = '';
      }
    }
  }
  for (const [key, el] of presenceEls) {
    const base = key.includes(':') ? key.split(':')[0] : key;
    if (!state.presences.has(base)) {
      el.remove();
      presenceEls.delete(key);
    } else if (key !== base && !seen.has(base)) {
      el.remove();
      presenceEls.delete(key);
    }
  }
}

function updatePresenceVisibility() {
  const layer = $('presence-layer');
  if (!layer) return;
  if (!isAuthed()) {
    layer.replaceChildren();
    presenceEls.clear();
    state.presences.clear();
    state.online = [];
    state.follow = null;
  }
  renderPresence();
  renderOnline();
}

function schedulePresenceSend(force = false) {
  if (!isAuthed() || !state.spaceId) return;
  const now = performance.now();
  const minGap = 50;
  const send = () => {
    lastPresenceSent = performance.now();
    presenceTrailing = false;
    const p = {
      view: state.focusId || '',
      selection: state.focusId || '',
      cursor: state.localCursor || undefined,
      laser: state.presenting && state.localCursor ? state.localCursor : undefined,
    };
    api(`/api/v1/s/${state.spaceId}/presence`, { method: 'POST', json: p }).catch((e) => {
      if (e instanceof AuthError) handleAuthError();
    });
  };
  if (force || now - lastPresenceSent >= minGap) {
    send();
  } else if (!presenceTrailing) {
    presenceTrailing = true;
    setTimeout(send, minGap - (now - lastPresenceSent) + 5);
  }
}

function sendReaction(emoji) {
  if (!isAuthed()) { openLogin(); return; }
  const p = {
    view: state.focusId || '',
    selection: state.focusId || '',
    cursor: state.localCursor || undefined,
    reaction: emoji,
  };
  api(`/api/v1/s/${state.spaceId}/presence`, { method: 'POST', json: p }).catch(() => {});
  toast(`${emoji} Reaktion gesendet`, { timeout: 1800 });
}

function detachPresenting() {
  state.presenting = false;
  renderAuthCorner();
  schedulePresenceSend(true);
}

function handleAuthError() {
  openLogin();
}

function renderAuthCorner() {
  const wrap = $('auth-corner');
  if (!wrap) return;
  wrap.replaceChildren();
  if (isAuthed()) {
    const s = state.auth.session;
    const name = s?.name || s?.email || 'Konto';
    const btn = makeEl('button', { class: 'avatar-btn', type: 'button', 'aria-haspopup': 'menu', 'aria-expanded': 'false', title: name });
    btn.append(makeEl('span', { class: 'avatar', text: (name[0] || '?').toUpperCase() }));
    btn.append(makeEl('span', { text: name.split('@')[0] }));
    btn.addEventListener('click', (e) => { e.stopPropagation(); toggleUserMenu(); });
    wrap.append(btn);
  } else {
    const btn = makeEl('button', { class: 'btn primary', type: 'button', text: 'Anmelden', title: 'Anmelden' });
    btn.addEventListener('click', (e) => { e.stopPropagation(); toggleLoginPopover(); });
    wrap.append(btn);
  }
  $('crew-atlas').hidden = !state.agentEnabled || !state.showCrew;
}

function userMenuHTML() {
  const s = state.auth.session;
  const menu = $('user-menu');
  menu.replaceChildren();
  const user = makeEl('div', { class: 'menu-user' });
  user.append(makeEl('strong', { text: s?.name || s?.email || '' }));
  user.append(makeEl('small', { text: s?.email || '' }));
  menu.append(user);
  const addItem = (label, fn) => {
    const b = makeEl('button', { class: 'menu-item', type: 'button', role: 'menuitem', text: label });
    b.addEventListener('click', () => { hideUserMenu(); fn(); });
    menu.append(b);
  };
  addItem(state.presenting ? 'Präsentation beenden' : 'Präsentieren', () => {
    if (!isAuthed()) { openLogin(); return; }
    state.presenting = !state.presenting;
    toast(state.presenting ? 'Präsentation aktiv – andere können deiner Kamera folgen.' : 'Präsentation beendet.', { type: 'info' });
    renderAuthCorner();
    schedulePresenceSend(true);
  });
  addItem('Listen verwalten', () => openListsPanel());
  addItem('Systemstatus', () => openSystemStatus());
  if (state.auth.admin) addItem('Admin & Wartung', () => openAdminPanel());
  addItem('Abmelden', () => logout());
  return menu;
}

function toggleUserMenu() {
  const menu = $('user-menu');
  if (!menu.hidden) { menu.hidden = true; return; }
  $('login-popover').hidden = true;
  $('system-popover').hidden = true;
  userMenuHTML();
  menu.hidden = false;
  const btn = $('auth-corner').querySelector('.avatar-btn');
  if (btn) btn.setAttribute('aria-expanded', 'true');
}
function hideUserMenu() {
  $('user-menu').hidden = true;
  const btn = $('auth-corner').querySelector('.avatar-btn');
  if (btn) btn.setAttribute('aria-expanded', 'false');
}

async function logout() {
  try {
    await fetch('/api/auth/logout', { method: 'POST', credentials: 'same-origin', headers: { 'X-Mindstore-CSRF': '1' } });
  } catch { /* ignore */ }
  state.presenting = false;
  state.follow = null;
  setAuthFromConfig({ authenticated: false, login_available: state.cfg?.login?.login_available, provider: state.auth.provider });
  state.presences.clear();
  renderPresence();
  renderOnline();
  try { await loadSnapshot(state.spaceId); } catch { /* ignore */ }
  connectEvents();
  renderAllUI();
  toast('Abgemeldet. Lesen bleibt offen.', { type: 'info' });
  announce('Abgemeldet. Du kannst weiterhin lesen.');
}

function openLogin(reason = '') {
  hideUserMenu();
  $('system-popover').hidden = true;
  const pop = $('login-popover');
  pop.hidden = false;
  if (reason) {
    const hint = $('login-readonly');
    if (hint) hint.textContent = reason + ' – Anmelden schaltet Bearbeiten frei.';
  }
  if (state.cfg?.login?.login_available) {
    const btn = $('login-btn');
    btn.setAttribute('href', '/api/auth/login?next=' + encodeURIComponent(location.pathname + location.search));
    btn.focus();
  } else {
    $('login-close').focus();
  }
}
function toggleLoginPopover() {
  const pop = $('login-popover');
  if (!pop.hidden) { pop.hidden = true; return; }
  openLogin();
}

function renderTrail() {
  const trail = $('trail');
  if (!trail) return;
  trail.replaceChildren();
  const home = makeEl('button', { type: 'button', text: 'Übersicht', title: 'Zur Übersicht' });
  home.addEventListener('click', () => { clearFocus(); });
  trail.append(home);
  if (!state.spaceId) return;
  trail.append(makeEl('span', { class: 'sep', text: '/' }));
  const nameBtn = makeEl('button', { type: 'button', text: state.spaceName || 'Mindspace' });
  nameBtn.addEventListener('click', () => { closeStage(); });
  trail.append(nameBtn);
  if (!state.focusId) return;
  const focus = state.nodes.get(state.focusId);
  if (!focus) return;
  const chain = [];
  let cur = focus;
  let guard = 0;
  while (cur && guard++ < 300) {
    chain.unshift(cur);
    if (!cur.parent_id || cur.parent_id === ZERO_UUID) break;
    cur = state.nodes.get(cur.parent_id);
  }
  for (const n of chain) {
    trail.append(makeEl('span', { class: 'sep', text: '›' }));
    const b = makeEl('button', { type: 'button', class: n.id === state.focusId ? 'current' : '', text: n.title || 'Unbenannt', title: n.title || '' });
    b.addEventListener('click', () => { focusNode(n.id, { openStage: true, push: true }); });
    trail.append(b);
  }
}

function focusNode(id, opts = {}) {
  const node = state.nodes.get(id);
  if (!node) return;
  if (!opts.fromPresence) localInput();
  state.focusId = id;
  state.selectedId = id;
  addAncestorsToOpen(id);
  state.open.add(id);
  if (scene) {
    scene.update();
    scene.flyToNode(id, { zoom: opts.zoom || 1, stage: opts.openStage !== false });
  }
  if (opts.push !== false && !opts.fromPresence) updateURL(false);
  else updateURL(true);
  renderTrail();
  renderSemanticTree();
  if (opts.openStage !== false) {
    withViewTransition(() => { state.stageOpen = true; renderStage(); });
  }
  schedulePresenceSend(true);
  announce(`${node.title} fokussiert`);
  if (state.focusId === id) {
    // Highlight is applied by scene render.
    scene?.update();
  }
}

function clearFocus() {
  state.focusId = null;
  state.selectedId = null;
  state.stageOpen = false;
  state.editingMarkdown = false;
  renderStage();
  renderTrail();
  renderSemanticTree();
  scene?.fitOverview();
  updateURL(true);
  schedulePresenceSend(true);
}

function closeStage() {
  state.stageOpen = false;
  state.editingMarkdown = false;
  renderStage();
  schedulePresenceSend(true);
}

function stepBack() {
  if (!$('login-popover').hidden) { $('login-popover').hidden = true; return; }
  if (!$('user-menu').hidden) { hideUserMenu(); return; }
  if (state.editingMarkdown) { state.editingMarkdown = false; renderStage(); return; }
  if (state.stageOpen) {
    const node = state.nodes.get(state.focusId);
    if (node && node.parent_id && node.parent_id !== ZERO_UUID && state.nodes.has(node.parent_id)) {
      focusNode(node.parent_id, { openStage: false, push: true });
    } else {
      closeStage();
    }
    return;
  }
  if (state.focusId) {
    const node = state.nodes.get(state.focusId);
    if (node && node.parent_id && node.parent_id !== ZERO_UUID && state.nodes.has(node.parent_id)) {
      focusNode(node.parent_id, { openStage: false, push: true });
    } else {
      clearFocus();
    }
  }
}

function onBlankClick() {
  localInput();
  state.selectedId = null;
  state.stageOpen = false;
  state.editingMarkdown = false;
  state.focusId = null;
  renderStage();
  renderTrail();
  renderSemanticTree();
  updateURL(true);
  schedulePresenceSend(true);
  scene?.update();
}

function localInput() {
  if (state.follow && performance.now() - state.followDetachAt > 200) detachFollow();
}

// ---------- stage / inspector ----------

function getNodeMarkdown(node) {
  const cached = state.mdTexts.get(node.id);
  if (cached && cached.hash === node.content_hash) return cached.text;
  return null;
}

async function loadMarkdown(node) {
  if (!node.content_hash) {
    state.mdTexts.set(node.id, { hash: '', text: '' });
    return '';
  }
  const cached = state.mdTexts.get(node.id);
  if (cached && cached.hash === node.content_hash) return cached.text;
  try {
    const resp = await fetch(`/api/v1/s/${state.spaceId}/nodes/${node.id}/content`, { credentials: 'same-origin' });
    if (!resp.ok) throw new Error('Inhalt konnte nicht geladen werden');
    const text = await resp.text();
    state.mdTexts.set(node.id, { hash: node.content_hash, text });
    return text;
  } catch (e) {
    toast(e.message || 'Inhalt konnte nicht geladen werden', { type: 'error' });
    return '';
  }
}

function withViewTransition(fn) {
  if (document.startViewTransition && !window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
    try { document.startViewTransition(fn); return; } catch { /* ignore */ }
  }
  fn();
}

function renderStage() {
  const stage = $('stage');
  const node = state.focusId ? state.nodes.get(state.focusId) : null;
  if (!state.stageOpen || !node) {
    stage.hidden = true;
    return;
  }
  stage.hidden = false;
  const meta = KIND_META[node.kind] || KIND_META[0];
  $('stage-kind').textContent = meta.icon;
  $('stage-kind').title = meta.label;
  const titleInput = $('stage-title');
  const subInput = $('stage-subtitle');
  if (document.activeElement !== titleInput) titleInput.value = node.title || '';
  if (document.activeElement !== subInput) subInput.value = node.subtitle || '';
  const editable = isAuthed() && canModifyNode(node.id);
  titleInput.readOnly = !editable;
  subInput.readOnly = !editable;
  $('stage-delete').textContent = 'Löschen';
  $('stage-delete').hidden = !canAdminNode(node.id);
  renderStageTabs();
  const body = $('stage-body');
  body.replaceChildren();
  if (state.stageTab === 'inspector') {
    renderInspector(body, node);
    renderStageChildren(node);
    return;
  }
  switch (node.kind) {
    case 2: renderMarkdownStage(body, node); break;
    case 3: renderPDFStage(body, node); break;
    case 1: renderBookmarkStage(body, node); break;
    case 4: renderFileStage(body, node, 'Office-Dokument'); break;
    default: renderPlainStage(body, node); break;
  }
  renderStageChildren(node);
}

function renderStageTabs() {
  const c = $('tab-content');
  const i = $('tab-inspector');
  c.classList.toggle('active', state.stageTab === 'content');
  i.classList.toggle('active', state.stageTab === 'inspector');
  c.setAttribute('aria-selected', state.stageTab === 'content' ? 'true' : 'false');
  i.setAttribute('aria-selected', state.stageTab === 'inspector' ? 'true' : 'false');
}

function renderStageChildren(node) {
  const wrap = $('stage-children');
  wrap.replaceChildren();
  const kids = getChildren(node.id);
  for (const k of kids) {
    const meta = KIND_META[k.kind] || KIND_META[0];
    const b = makeEl('button', { class: 'child-chip', type: 'button', text: `${meta.icon} ${k.title}` });
    b.addEventListener('click', () => focusNode(k.id, { openStage: true, push: true }));
    wrap.append(b);
  }
}

function renderInspector(body, node) {
  const dl = makeEl('dl', { class: 'inspector-grid' });
  const add = (k, v, cls = '') => {
    dl.append(makeEl('dt', { text: k }));
    dl.append(makeEl('dd', { class: cls, text: v ?? '—' }));
  };
  const parent = node.parent_id && node.parent_id !== ZERO_UUID ? state.nodes.get(node.parent_id) : null;
  add('Titel', node.title);
  add('Untertitel', node.subtitle || '—');
  add('Typ', (KIND_META[node.kind] || KIND_META[0]).label);
  add('ID', node.id, 'mono');
  add('Elternteil', parent ? parent.title : 'Wurzel');
  add('Position', `${node.pos} · Ebene ${node.depth}`);
  add('Kinder', String(node.child_count || 0));
  add('Erstellt', `${formatDate(node.created_at)} von ${node.created_by || '—'}`);
  add('Geändert', `${formatDate(node.updated_at)} von ${node.updated_by || '—'}`);
  add('Deine Rechte', nodePerm(node.id));
  if (node.content_hash) add('Inhalt', node.content_hash, 'mono');
  if (node.bookmark?.url) add('URL', node.bookmark.url, 'mono');
  if (node.bookmark?.checked_at) add('Geprüft', formatDate(node.bookmark.checked_at));
  body.append(dl);
  if (node.content_hash) {
    const dlBtn = makeEl('a', { class: 'btn ghost', href: `/api/v1/s/${state.spaceId}/nodes/${node.id}/content?download=1`, text: 'Herunterladen' });
    dlBtn.style.marginTop = '12px';
    body.append(dlBtn);
  }
  const isRoot = !node.parent_id || node.parent_id === ZERO_UUID;
  if (isRoot && canAdminNode(node.id)) {
    const rightsBtn = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Rechte verwalten' });
    rightsBtn.style.marginTop = '12px';
    rightsBtn.addEventListener('click', () => openRightsPanel(node.id));
    body.append(rightsBtn);
  }
  if (isAuthed()) {
    const react = makeEl('div', { class: 'md-tools' });
    react.style.marginTop = '14px';
    react.append(makeEl('span', { class: 'kind-label', text: 'Reaktion senden:' }));
    for (const emoji of ['👍', '🎉', '❤️', '👀']) {
      const b = makeEl('button', { class: 'btn ghost', type: 'button', text: emoji, 'aria-label': `Reaktion ${emoji} senden` });
      b.addEventListener('click', () => sendReaction(emoji));
      react.append(b);
    }
    body.append(react);
  }
}

function renderMarkdownStage(body, node) {
  const editable = isAuthed() && canModifyNode(node.id);
  if (state.editingMarkdown && editable) {
    const wrap = makeEl('div', { class: 'md-editor' });
    const tools = makeEl('div', { class: 'md-tools' });
    const preview = makeEl('div', { class: 'md-preview md-view' });
    const ta = makeEl('textarea', { class: 'md-textarea', 'aria-label': 'Markdown bearbeiten', placeholder: '# Überschrift\nText …' });
    ta.value = sessionGet('mindstore.draft.' + node.id) ?? getNodeMarkdown(node) ?? '';
    const status = makeEl('span', { class: 'editor-actions', text: '' });
    const save = makeEl('button', { class: 'btn primary', type: 'button', text: 'Speichern' });
    const done = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Fertig' });
    tools.append(done, save, status);
    preview.innerHTML = renderMarkdown(ta.value);
    const updatePreview = () => {
      preview.innerHTML = renderMarkdown(ta.value);
      sessionSet('mindstore.draft.' + node.id, ta.value);
      updateSaveStatus(status, 'Entwurf gespeichert (lokal)');
      scheduleMarkdownSave(node.id, ta.value, status);
    };
    ta.addEventListener('input', updatePreview);
    ta.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); saveMarkdownNow(node.id, ta.value, status); }
      if (e.key === 'Tab') {
        e.preventDefault();
        const start = ta.selectionStart;
        ta.value = ta.value.slice(0, start) + '  ' + ta.value.slice(ta.selectionEnd);
        ta.selectionStart = ta.selectionEnd = start + 2;
        updatePreview();
      }
    });
    save.addEventListener('click', () => saveMarkdownNow(node.id, ta.value, status));
    done.addEventListener('click', () => { flushMarkdownSave(node.id, ta.value, node); state.editingMarkdown = false; state.mdTexts.delete(node.id); renderStage(); });
    wrap.append(tools, ta, preview);
    body.append(wrap);
    setTimeout(() => ta.focus(), 30);
    if (getNodeMarkdown(node) === null && !sessionGet('mindstore.draft.' + node.id)) {
      loadMarkdown(node).then((text) => {
        if (!ta.value && document.activeElement === ta) {
          ta.value = text;
          preview.innerHTML = renderMarkdown(ta.value);
        }
      });
    }
    return;
  }
  const view = makeEl('div', { class: 'md-view' });
  const text = getNodeMarkdown(node);
  if (text === null) {
    view.textContent = 'Lade Inhalt …';
    body.append(view);
    loadMarkdown(node).then(() => { if (state.focusId === node.id && state.stageTab === 'content') renderStage(); });
  } else {
    view.innerHTML = renderMarkdown(text);
    body.append(view);
  }
  if (editable) {
    const tools = makeEl('div', { class: 'md-tools' });
    tools.style.marginTop = '14px';
    const edit = makeEl('button', { class: 'btn primary', type: 'button', text: 'Bearbeiten' });
    edit.addEventListener('click', async () => {
      if (getNodeMarkdown(node) === null) {
        await loadMarkdown(node);
      }
      state.editingMarkdown = true;
      renderStage();
    });
    tools.append(edit);
    body.append(tools);
  } else {
    const hint = makeEl('p', { class: 'stage-empty', text: isAuthed() ? 'Nur Leserechte in diesem Bereich.' : 'Nur lesend – zum Bearbeiten anmelden.' });
    hint.style.marginTop = '14px';
    body.append(hint);
  }
}

function updateSaveStatus(el, text) {
  if (el) el.textContent = text;
}

function scheduleMarkdownSave(nodeId, text, status) {
  const old = state.mdSaveTimers.get(nodeId);
  if (old) clearTimeout(old);
  const timer = setTimeout(() => {
    state.mdSaveTimers.delete(nodeId);
    saveMarkdownNow(nodeId, text, status, { silent: true });
  }, 900);
  state.mdSaveTimers.set(nodeId, timer);
}

function flushMarkdownSave(nodeId, text, node) {
  const timer = state.mdSaveTimers.get(nodeId);
  if (timer) { clearTimeout(timer); state.mdSaveTimers.delete(nodeId); }
  if (text !== (getNodeMarkdown(node) ?? '')) {
    saveMarkdownNow(nodeId, text, null, { silent: true }).catch(() => {});
  }
}

async function saveMarkdownNow(nodeId, text, status, opts = {}) {
  const timer = state.mdSaveTimers.get(nodeId);
  if (timer) { clearTimeout(timer); state.mdSaveTimers.delete(nodeId); }
  if (!isAuthed()) { openLogin('Zum Speichern anmelden'); return; }
  if (!canModifyNode(nodeId)) { updateSaveStatus(status, 'Nur Leserechte in diesem Bereich'); toast('Nur Leserechte in diesem Bereich.', { type: 'error' }); return; }
  const node = state.nodes.get(nodeId);
  if (!node) return;
  const prevText = getNodeMarkdown(node);
  updateSaveStatus(status, 'Speichert …');
  const nova = $('nova-status');
  if (nova) nova.textContent = 'Speichert …';
  try {
    const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${nodeId}`, { method: 'PATCH', json: { markdown: text } });
    if (updated) {
      applyNode(updated);
      state.mdTexts.set(nodeId, { hash: updated.content_hash || '', text });
      if ((sessionGet('mindstore.draft.' + nodeId) ?? '') === text) sessionSet('mindstore.draft.' + nodeId, null);
      updateSaveStatus(status, 'Gespeichert');
      if (nova) nova.textContent = state.status === 'open' ? 'Verbunden' : nova.textContent;
      if (!opts.silent) toast('Gespeichert', { type: 'success', timeout: 1800 });
      pushUndo('Inhalt geändert', async () => {
        const rest = await api(`/api/v1/s/${state.spaceId}/nodes/${nodeId}`, { method: 'PATCH', json: { markdown: prevText ?? '' } });
        if (rest) { applyNode(rest); state.mdTexts.set(nodeId, { hash: rest.content_hash || '', text: prevText ?? '' }); renderStage(); }
      });
    }
  } catch (e) {
    updateSaveStatus(status, 'Nicht gespeichert – Entwurf bleibt erhalten');
    if (e instanceof AuthError) { openLogin('Zum Speichern anmelden'); return; }
    toast(e.message || 'Speichern fehlgeschlagen', { type: 'error' });
    throw e;
  }
}

function renderPDFStage(body, node) {
  if (!node.content_hash) { body.append(makeEl('p', { class: 'stage-empty', text: 'Kein PDF-Inhalt vorhanden.' })); return; }
  const frame = makeEl('iframe', { class: 'pdf-frame', sandbox: 'allow-same-origin', title: node.title || 'PDF', loading: 'lazy' });
  frame.src = `/api/v1/s/${state.spaceId}/nodes/${node.id}/content?inline=1`;
  body.append(frame);
  const tools = makeEl('div', { class: 'md-tools' });
  tools.style.marginTop = '10px';
  const open = makeEl('a', { class: 'btn ghost', href: frame.src, target: '_blank', rel: 'noopener noreferrer', text: 'In neuem Tab öffnen' });
  const dl = makeEl('a', { class: 'btn ghost', href: `/api/v1/s/${state.spaceId}/nodes/${node.id}/content?download=1`, text: 'Herunterladen' });
  tools.append(open, dl);
  body.append(tools);
}

function renderFileStage(body, node, label) {
  if (!node.content_hash) { body.append(makeEl('p', { class: 'stage-empty', text: `Kein ${label}-Inhalt vorhanden.` })); return; }
  const p = makeEl('p', { class: 'stage-empty', text: `${label} · ${node.subtitle || node.title}` });
  body.append(p);
  const tools = makeEl('div', { class: 'md-tools' });
  tools.append(makeEl('a', { class: 'btn primary', href: `/api/v1/s/${state.spaceId}/nodes/${node.id}/content?download=1`, text: 'Herunterladen' }));
  tools.append(makeEl('a', { class: 'btn ghost', href: `/api/v1/s/${state.spaceId}/nodes/${node.id}/content?inline=1`, target: '_blank', rel: 'noopener noreferrer', text: 'Öffnen' }));
  if (isAuthed() && canModifyNode(node.id)) {
    const upload = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Datei ersetzen' });
    const input = makeEl('input', { type: 'file', hidden: true });
    input.addEventListener('change', async () => {
      if (!input.files?.length) return;
      const fd = new FormData();
      fd.append('file', input.files[0]);
      try {
        const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${node.id}/content`, { method: 'PUT', body: fd });
        applyNode(updated);
        renderStage();
        toast('Datei ersetzt', { type: 'success' });
      } catch (e) { handleActionError(e, 'Ersetzen fehlgeschlagen'); }
    });
    upload.addEventListener('click', () => input.click());
    tools.append(upload, input);
  }
  body.append(tools);
}

function renderPlainStage(body, node) {
  if (node.content_hash) {
    renderFileStage(body, node, 'Inhalt');
    return;
  }
  const p = makeEl('p', { class: 'stage-empty', text: 'Dieser Knoten hat noch keinen Inhalt.' });
  body.append(p);
  if (isAuthed() && canModifyNode(node.id)) {
    const tools = makeEl('div', { class: 'md-tools' });
    tools.style.marginTop = '12px';
    const note = makeEl('button', { class: 'btn primary', type: 'button', text: 'Notiz schreiben' });
    note.addEventListener('click', async () => {
      try {
        const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${node.id}`, { method: 'PATCH', json: { markdown: '' } });
        applyNode(updated);
        renderStage();
      } catch (e) { handleActionError(e, 'Fehler'); }
    });
    tools.append(note);
    body.append(tools);
  }
}

function renderBookmarkStage(body, node) {
  const wrap = makeEl('div', { class: 'bookmark-card' });
  const bm = node.bookmark || { url: '' };
  const urlText = makeEl('div', { class: 'bookmark-url', text: bm.url || 'Keine URL' });
  const favHash = bm.favicon_hash && !/^0+$/.test(bm.favicon_hash) ? bm.favicon_hash : '';
  const head = makeEl('div', { class: 'bookmark-head' });
  if (favHash) {
    const img = makeEl('img', {
      class: 'bookmark-favicon', alt: '', loading: 'lazy',
      src: `/api/v1/s/${state.spaceId}/nodes/${node.id}/favicon?v=${favHash.slice(0, 12)}`,
    });
    head.append(img);
  }
  const meta = makeEl('div', { class: 'bookmark-meta' });
  meta.append(makeEl('strong', { text: node.title || 'Lesezeichen' }), urlText);
  head.append(meta);
  wrap.append(head);
  if (bm.url) {
    const open = makeEl('a', { class: 'btn primary', href: bm.url, target: '_blank', rel: 'noopener noreferrer', text: 'Lesezeichen öffnen' });
    open.style.alignSelf = 'flex-start';
    wrap.append(open);
  }
  if (isAuthed() && canModifyNode(node.id)) {
    const favRow = makeEl('div', { class: 'md-tools' });
    const fileInput = makeEl('input', { type: 'file', accept: 'image/png,image/jpeg,image/gif,image/webp,image/svg+xml,image/x-icon', hidden: true });
    const uploadBtn = makeEl('button', { class: 'btn ghost', type: 'button', text: favHash ? 'Favicon ersetzen' : 'Favicon hochladen' });
    uploadBtn.addEventListener('click', () => fileInput.click());
    fileInput.addEventListener('change', async () => {
      const file = fileInput.files?.[0];
      if (!file) return;
      const fd = new FormData();
      fd.append('favicon', file);
      try {
        markPending(node.id);
        const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${node.id}/favicon`, { method: 'POST', body: fd });
        applyNode(updated);
        toast('Favicon gespeichert', { type: 'success', timeout: 2000 });
        renderStage();
      } catch (e) {
        clearNodePending(node.id);
        handleActionError(e, 'Favicon-Upload fehlgeschlagen');
      } finally {
        fileInput.value = '';
      }
    });
    const fetchBtn = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Favicon vom Server holen' });
    fetchBtn.addEventListener('click', async () => {
      try {
        markPending(node.id);
        fetchBtn.disabled = true;
        const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${node.id}/favicon/fetch`, { method: 'POST' });
        applyNode(updated);
        toast('Favicon aktualisiert', { type: 'success', timeout: 2000 });
        renderStage();
      } catch (e) {
        clearNodePending(node.id);
        handleActionError(e, 'Favicon-Abruf fehlgeschlagen');
      }
    });
    favRow.append(uploadBtn, fetchBtn, fileInput);
    wrap.append(favRow);
    const label = makeEl('label', { class: 'kind-label', text: 'URL bearbeiten' });
    const input = makeEl('input', { class: 'input', type: 'url', value: bm.url || '', placeholder: 'URL eingeben …', 'aria-label': 'Lesezeichen-URL' });
    const save = makeEl('button', { class: 'btn primary', type: 'button', text: 'Lesezeichen speichern' });
    const saveUrl = async () => {
      const url = input.value.trim();
      if (!url) { toast('URL erforderlich', { type: 'error' }); return; }
      try {
        const before = state.nodes.get(node.id);
        markPending(node.id);
        const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${node.id}`, { method: 'PATCH', json: { url } });
        applyNode(updated);
        pushUndo('Lesezeichen geändert', async () => {
          const rest = await api(`/api/v1/s/${state.spaceId}/nodes/${node.id}`, { method: 'PATCH', json: { url: before?.bookmark?.url || url } });
          if (rest) applyNode(rest);
        });
        toast('Lesezeichen gespeichert', { type: 'success', timeout: 2000 });
        renderStage();
      } catch (e) { clearNodePending(node.id); handleActionError(e, 'Speichern fehlgeschlagen'); }
    };
    save.addEventListener('click', saveUrl);
    input.addEventListener('keydown', (e) => { if (e.key === 'Enter') saveUrl(); });
    wrap.append(label, input, save);
  } else {
    wrap.append(makeEl('p', { class: 'stage-empty', text: isAuthed() ? 'Nur Leserechte in diesem Bereich.' : 'Nur lesend – zum Bearbeiten anmelden.' }));
  }
  body.append(wrap);
}

function updateStageNode(node) {
  if (!state.stageOpen || state.focusId !== node.id) return;
  const titleInput = $('stage-title');
  const subInput = $('stage-subtitle');
  if (document.activeElement !== titleInput) titleInput.value = node.title || '';
  if (document.activeElement !== subInput) subInput.value = node.subtitle || '';
  if (state.stageTab === 'content') {
    if (node.kind === 2 && state.editingMarkdown) return;
    if (node.kind === 3) return;
    renderStage();
  } else {
    renderStage();
  }
}

function markPending(id) {
  state.pendingNodes.add(id);
  scene?.update();
}

async function updateNodeField(nodeId, field, value) {
  const node = state.nodes.get(nodeId);
  if (!node) return;
  const oldVal = node[field] || '';
  if (oldVal === value) return;
  if (!isAuthed()) { openLogin('Zum Bearbeiten anmelden'); renderStage(); return; }
  if (!canModifyNode(nodeId)) { toast('Nur Leserechte in diesem Bereich.', { type: 'error' }); renderStage(); return; }
  const body = field === 'title' ? { title: value } : field === 'subtitle' ? { subtitle: value } : {};
  markPending(nodeId);
  node[field] = value;
  scene?.update();
  try {
    const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${nodeId}`, { method: 'PATCH', json: body });
    applyNode(updated);
    pushUndo(field === 'title' ? 'Titel geändert' : 'Untertitel geändert', async () => {
      const rest = await api(`/api/v1/s/${state.spaceId}/nodes/${nodeId}`, { method: 'PATCH', json: field === 'title' ? { title: oldVal } : { subtitle: oldVal } });
      if (rest) applyNode(rest);
      renderStage();
    });
  } catch (e) {
    clearNodePending(nodeId);
    handleActionError(e, 'Speichern fehlgeschlagen', () => {
      const cur = state.nodes.get(nodeId);
      if (cur) { cur[field] = oldVal; scene?.update(); renderStage(); }
    });
  }
}

function handleActionError(e, fallback, revert) {
  if (revert) revert();
  if (e instanceof AuthError) { openLogin(); return; }
  if (e instanceof APIError && e.status === 403) { toast('Keine Berechtigung für diese Aktion.', { type: 'error' }); return; }
  if (e instanceof APIError && e.status === 429) { toast('Zu viele Anfragen – bitte kurz warten.', { type: 'error' }); return; }
  toast(e.message || fallback, { type: 'error' });
}

async function deleteNode(nodeId) {
  if (!isAuthed()) { openLogin('Zum Löschen anmelden'); return; }
  if (!canAdminNode(nodeId)) { toast('Zum Löschen sind Admin-Rechte erforderlich.', { type: 'error' }); return; }
  const node = state.nodes.get(nodeId);
  if (!node) return;
  let count = 1;
  const walk = (id) => { for (const c of getChildren(id)) { count++; walk(c.id); } };
  walk(nodeId);
  const ok = await confirmDialog('Knoten löschen?', `„${node.title}“ und ${count - 1} untergeordnete Knoten wandern in den Papierkorb.`, 'In Papierkorb verschieben');
  if (!ok) return;
  const backup = [...state.nodes.values()].filter((n) => {
    let cur = n;
    let guard = 0;
    while (cur && guard++ < 300) {
      if (cur.id === nodeId) return true;
      if (!cur.parent_id || cur.parent_id === ZERO_UUID) break;
      cur = state.nodes.get(cur.parent_id);
    }
    return false;
  }).map((n) => ({ ...n }));
  try {
    markPending(nodeId);
    const res = await api(`/api/v1/s/${state.spaceId}/nodes/${nodeId}`, { method: 'DELETE' });
    const parentId = node.parent_id && node.parent_id !== ZERO_UUID ? node.parent_id : null;
    removeSubtreeLocal(nodeId);
    if (parentId && state.nodes.has(parentId)) state.focusId = parentId;
    state.stageOpen = false;
    renderStage(); renderTrail(); updateURL(true); refreshSpaces();
    pushUndo(`„${node.title}“ gelöscht`, async () => {
      try {
        const r = await api(`/api/v1/s/${state.spaceId}/trash/${res.trash_id}/restore`, { method: 'POST', json: {} });
        if (r?.node) { applyNode(r.node); focusNode(r.node.id, { openStage: true }); }
        toast('Wiederhergestellt', { type: 'success' });
        refreshSpaces();
      } catch (err2) {
        if (err2 instanceof APIError && (err2.status === 404 || err2.status === 409)) {
          const retry = await api(`/api/v1/s/${state.spaceId}/trash/${res.trash_id}/restore`, { method: 'POST', json: { parent_id: '' } });
          if (retry?.node) { applyNode(retry.node); focusNode(retry.node.id, { openStage: true }); }
          refreshSpaces();
        } else throw err2;
      }
    });
    toast(`In Papierkorb verschoben (${res.subtree_count} Knoten)`, { type: 'info' });
    announce(`${node.title} wurde in den Papierkorb verschoben.`);
  } catch (e) {
    clearNodePending(nodeId);
    if (e instanceof AuthError) {
      for (const n of backup) applyNode(n);
      openLogin();
      return;
    }
    // Rehydrate authoritative state after a rejected optimistic change.
    try { await loadSnapshot(state.spaceId); } catch { /* ignore */ }
    handleActionError(e, 'Löschen fehlgeschlagen');
  }
}

async function moveNode(nodeId, parentId, pos) {
  const node = state.nodes.get(nodeId);
  if (!node) return;
  if (!isAuthed()) { openLogin('Zum Verschieben anmelden'); return; }
  const oldParent = node.parent_id === ZERO_UUID ? '' : node.parent_id;
  if (oldParent === (parentId || '') && !pos) return;
  const oldRoot = nodeRootId(nodeId);
  const newRoot = parentId ? nodeRootId(parentId) : null;
  let allowed = false;
  if (!node.parent_id || node.parent_id === ZERO_UUID) {
    if (!parentId) allowed = canModifyNode(nodeId);
    else allowed = canAdminNode(nodeId) && !!newRoot && canModifyNode(parentId);
  } else if (!parentId) {
    allowed = canAdminNode(nodeId);
  } else if (newRoot === oldRoot) {
    allowed = canModifyNode(nodeId);
  } else {
    allowed = canAdminNode(nodeId) && canModifyNode(parentId);
  }
  if (!allowed) { toast('Keine Berechtigung für diese Verschiebung.', { type: 'error' }); return; }
  const backup = { parent: oldParent, pos: node.pos };
  markPending(nodeId);
  node.parent_id = parentId || ZERO_UUID;
  if (pos) node.pos = pos;
  rebuildIndex();
  scene?.update();
  renderSemanticTree();
  try {
    const updated = await api(`/api/v1/s/${state.spaceId}/nodes/${nodeId}/move`, { method: 'POST', json: { parent_id: parentId || '', pos: pos || 0 } });
    applyNode(updated);
    addAncestorsToOpen(nodeId);
    if (updated.parent_id && updated.parent_id !== ZERO_UUID) state.open.add(updated.parent_id);
    scene?.update();
    updateURL(true);
    pushUndo('Knoten verschoben', async () => {
      const rest = await api(`/api/v1/s/${state.spaceId}/nodes/${nodeId}/move`, { method: 'POST', json: { parent_id: backup.parent, pos: backup.pos } });
      if (rest) applyNode(rest);
    });
    announce(`${updated.title} verschoben`);
  } catch (e) {
    clearNodePending(nodeId);
    if (e instanceof AuthError) { await loadSnapshot(state.spaceId); openLogin(); return; }
    await loadSnapshot(state.spaceId);
    renderStage(); renderTrail(); renderSemanticTree();
    handleActionError(e, 'Verschieben fehlgeschlagen');
  }
}

async function reorderNode(nodeId, delta) {
  const node = state.nodes.get(nodeId);
  if (!node) return;
  const siblings = node.parent_id && node.parent_id !== ZERO_UUID ? getChildren(node.parent_id) : state.roots;
  const idx = siblings.findIndex((s) => s.id === nodeId);
  const targetIdx = idx + delta;
  if (idx < 0 || targetIdx < 0 || targetIdx >= siblings.length) return;
  const parentId = node.parent_id === ZERO_UUID ? '' : node.parent_id;
  const newPos = targetIdx < idx ? siblings[targetIdx].pos : siblings[targetIdx].pos + 1;
  await moveNode(nodeId, parentId, newPos);
}

async function moveUpLevel(nodeId) {
  const node = state.nodes.get(nodeId);
  if (!node) return;
  if (!node.parent_id || node.parent_id === ZERO_UUID) {
    toast('Knoten ist bereits auf der obersten Ebene.', { type: 'info' });
    return;
  }
  const parent = state.nodes.get(node.parent_id);
  if (!parent) return;
  const newParent = parent.parent_id && parent.parent_id !== ZERO_UUID ? parent.parent_id : '';
  await moveNode(nodeId, newParent, 0);
}

async function moveUnderNextSibling(nodeId) {
  const node = state.nodes.get(nodeId);
  if (!node) return;
  const siblings = node.parent_id && node.parent_id !== ZERO_UUID ? getChildren(node.parent_id) : state.roots;
  const idx = siblings.findIndex((s) => s.id === nodeId);
  const next = siblings[idx + 1] || siblings[idx - 1];
  if (!next) { toast('Kein Geschwisterknoten als Ziel vorhanden.', { type: 'info' }); return; }
  await moveNode(nodeId, next.id, 0);
  if (next.id) state.open.add(next.id);
  scene?.update();
}

// ---------- create / draft / upload ----------

function startDraft(worldX = 0, worldY = 0, opts = {}) {
  localInput();
  if (!isAuthed()) {
    openLogin('Zum Erstellen anmelden');
    return;
  }
  let parentId = opts.parentId !== undefined ? opts.parentId : (state.focusId || '');
  if (!canCreateUnder(parentId)) {
    if (opts.parentId === undefined) parentId = '';
    else { toast('Nur Leserechte in diesem Bereich.', { type: 'error' }); return; }
  }
  cancelDraft();
  const layer = $('draft-layer');
  let screen;
  if (opts.clientX !== undefined) screen = { x: opts.clientX, y: opts.clientY };
  else if (opts.clientY !== undefined) screen = { x: opts.clientX, y: opts.clientY };
  else screen = scene.worldToScreen(worldX, worldY);
  const x = Math.min(window.innerWidth - 250, Math.max(12, screen.x - 100));
  const y = Math.min(window.innerHeight - 130, Math.max(90, screen.y - 40));
  const box = makeEl('div', { class: 'draft-card' });
  box.style.left = x + 'px';
  box.style.top = y + 'px';
  const input = makeEl('input', { type: 'text', maxlength: '256', placeholder: 'Titel des neuen Knotens', 'aria-label': 'Titel des neuen Knotens' });
  const hint = makeEl('small', { text: 'Enter speichert · Esc bricht ab' });
  box.append(input, hint);
  layer.append(box);
  state.draft = { box, input, parentId };
  input.focus();
  input.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (e.key === 'Enter') {
      e.preventDefault();
      commitDraft();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      cancelDraft();
    }
  });
  input.addEventListener('blur', () => {
    if (state.draft && state.draft.input === input && !input.value.trim()) return;
  });
}

function cancelDraft() {
  if (state.draft) {
    state.draft.box.remove();
    state.draft = null;
  }
}

async function commitDraft() {
  const draft = state.draft;
  if (!draft) return;
  const title = draft.input.value.trim() || 'Neuer Knoten';
  cancelDraft();
  await createNode({ parentId: draft.parentId, title, kind: 2, pos: 0 });
}

async function createNode({ parentId = '', title, subtitle = '', kind = 2, pos = 0, url = '', markdown = undefined, text = undefined }, opts = {}) {
  if (!isAuthed()) { openLogin('Zum Erstellen anmelden'); return null; }
  if (!canCreateUnder(parentId)) { toast('Nur Leserechte in diesem Bereich.', { type: 'error' }); return null; }
  if (!title || !title.trim()) title = 'Neuer Knoten';
  const reqSpace = state.spaceId;
  const tempId = crypto.randomUUID();
  const parentNode = parentId ? state.nodes.get(parentId) : null;
  const siblings = parentId ? getChildren(parentId) : state.roots;
  const optimistic = {
    id: tempId,
    space_id: state.spaceId,
    parent_id: parentId || ZERO_UUID,
    pos: pos || siblings.length + 1,
    depth: parentNode ? parentNode.depth + 1 : 1,
    child_count: 0,
    kind,
    title,
    subtitle,
    content_hash: '',
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
    created_by: state.auth.session?.email || '',
    updated_by: state.auth.session?.email || '',
  };
  state.nodes.set(tempId, optimistic);
  state.pendingNodes.add(tempId);
  rebuildIndex();
  state.focusId = tempId;
  state.selectedId = tempId;
  if (parentId) state.open.add(parentId);
  addAncestorsToOpen(tempId);
  scene?.update();
  renderSemanticTree();
  const payload = { parent_id: parentId || '', pos, kind, title, subtitle };
  if (url) payload.url = url;
  if (markdown !== undefined) payload.markdown = markdown;
  if (text !== undefined) payload.text = text;
  try {
    const created = await api(`/api/v1/s/${reqSpace}/nodes`, { method: 'POST', json: payload });
    if (state.spaceId !== reqSpace) return null;
    state.nodes.delete(tempId);
    state.pendingNodes.delete(tempId);
    applyNode(created);
    state.focusId = created.id;
    state.selectedId = created.id;
    addAncestorsToOpen(created.id);
    state.open.add(created.id);
    scene?.update();
    scene?.flyToNode(created.id);
    updateURL(true);
    renderTrail();
    renderStage();
    schedulePresenceSend(true);
    refreshSpaces();
    return created;
  } catch (e) {
    if (state.spaceId !== reqSpace) return null;
    state.nodes.delete(tempId);
    state.pendingNodes.delete(tempId);
    rebuildIndex();
    if (state.focusId === tempId) state.focusId = parentId || null;
    if (state.selectedId === tempId) state.selectedId = state.focusId || null;
    updateURL(true);
    scene?.update();
    renderTrail();
    renderSemanticTree();
    handleActionError(e, 'Erstellen fehlgeschlagen');
    return null;
  }
}

async function createNodeWithUndo(payload) {
  const node = await createNode(payload);
  if (!node) return null;
  if (!canAdminNode(node.id)) return node;
  pushUndo(`„${node.title}“ erstellt`, async () => {
    const res = await api(`/api/v1/s/${state.spaceId}/nodes/${node.id}`, { method: 'DELETE' });
    removeSubtreeLocal(node.id);
    toast(`Erstellung rückgängig (${res.subtree_count} Knoten im Papierkorb)`, { type: 'info' });
    refreshSpaces();
  });
  return node;
}

function pushUndo(label, fn) {
  let busy = false;
  toast(label, {
    actionLabel: 'Rückgängig',
    type: 'success',
    timeout: 9000,
    onAction: async () => {
      if (busy) return;
      busy = true;
      await fn();
      toast('Rückgängig gemacht', { type: 'info', timeout: 2200 });
    },
  });
}

// ---------- checkin progress ----------

const checkinState = { steps: new Map(), order: [], title: '', timer: 0 };

function renderCheckin() {
  const list = $('checkin-steps');
  list.replaceChildren();
  let done = 0;
  let failed = false;
  let running = false;
  for (const id of checkinState.order) {
    const st = checkinState.steps.get(id);
    if (st.status === 'done') done++;
    else if (st.status === 'error') failed = true;
    else running = true;
    const li = makeEl('li', { class: `checkin-step ${st.status || 'running'}` });
    const icon = st.status === 'done' ? '✓' : st.status === 'error' ? '✕' : '◌';
    li.append(makeEl('span', { class: 'st-icon', text: icon, 'aria-hidden': 'true' }));
    const main = makeEl('span', { class: 'st-main' });
    main.append(makeEl('div', { class: 'st-label', text: st.label || id }));
    if (st.detail) main.append(makeEl('div', { class: 'st-detail', text: st.detail }));
    if (st.why) main.append(makeEl('div', { class: 'st-why', text: st.why }));
    li.append(main);
    list.append(li);
  }
  const total = checkinState.order.length || 1;
  const pct = Math.round((done / total) * 100);
  $('checkin-bar-fill').style.width = `${failed ? 100 : pct}%`;
  $('checkin-progress').textContent = failed ? 'Fehler' : `${done}/${checkinState.order.length || 0}`;
  const icon = $('checkin-icon');
  icon.className = 'checkin-icon ' + (failed ? 'error' : running ? 'running' : 'done');
  icon.textContent = failed ? '✕' : running ? '◌' : '✓';
  list.scrollTop = list.scrollHeight;
}

function openCheckin(title) {
  clearTimeout(checkinState.timer);
  checkinState.steps.clear();
  checkinState.order = [];
  checkinState.title = title || 'Datei wird geprüft';
  $('checkin-title').textContent = checkinState.title;
  $('checkin-panel').hidden = false;
  renderCheckin();
}

function updateCheckinStep(step) {
  const id = step.id || step.step || 'step';
  if (!checkinState.steps.has(id)) checkinState.order.push(id);
  checkinState.steps.set(id, { ...step, id });
  renderCheckin();
}

function failCheckin(message) {
  const id = 'error';
  if (!checkinState.steps.has(id)) checkinState.order.push(id);
  checkinState.steps.set(id, { id, label: 'Prüfung fehlgeschlagen', status: 'error', detail: message || 'Unbekannter Fehler' });
  renderCheckin();
}

function finishCheckin() {
  clearTimeout(checkinState.timer);
  checkinState.timer = setTimeout(() => { $('checkin-panel').hidden = true; }, 1800);
}

async function uploadFileWithProgress(file, parentId) {
  const fd = new FormData();
  fd.append('file', file);
  fd.append('parent_id', parentId || '');
  const resp = await fetch(`/api/v1/s/${state.spaceId}/upload?progress=ndjson`, {
    method: 'POST', credentials: 'same-origin',
    headers: { 'X-Mindstore-CSRF': '1', Accept: 'application/x-ndjson' },
    body: fd,
  });
  if (resp.status === 401) throw new AuthError();
  if (!resp.ok || !resp.body) throw new APIError('Upload fehlgeschlagen', resp.status);
  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buf = '';
  let node = null;
  let errMsg = '';
  let errStatus = resp.status;
  const consume = (line) => {
    if (!line.trim()) return;
    let ev;
    try { ev = JSON.parse(line); } catch { return; }
    if (ev.type === 'step') updateCheckinStep(ev);
    else if (ev.type === 'node' && ev.node) node = ev.node;
    else if (ev.type === 'error') { errMsg = ev.error || 'Upload fehlgeschlagen'; errStatus = ev.status || 500; }
  };
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    let idx;
    while ((idx = buf.indexOf('\n')) >= 0) {
      consume(buf.slice(0, idx));
      buf = buf.slice(idx + 1);
    }
  }
  if (buf.trim()) consume(buf);
  if (errMsg) throw new APIError(errMsg, errStatus);
  if (!node) throw new APIError('Upload ohne Ergebnis beendet', 500);
  return node;
}

async function uploadFiles(files, parentId = '') {
  if (!isAuthed()) { openLogin('Zum Hochladen anmelden'); return; }
  if (!canCreateUnder(parentId)) { toast('Nur Leserechte in diesem Bereich.', { type: 'error' }); return; }
  let ok = 0;
  for (let i = 0; i < files.length; i++) {
    const f = files[i];
    const nova = $('nova-status');
    if (nova) nova.textContent = `Lädt hoch ${i + 1}/${files.length}`;
    openCheckin(files.length > 1 ? `Datei ${i + 1}/${files.length}: ${f.name}` : f.name);
    try {
      const node = await uploadFileWithProgress(f, parentId);
      applyNode(node);
      ok++;
      if (i === files.length - 1) focusNode(node.id, { openStage: true, push: true });
      finishCheckin();
    } catch (e) {
      failCheckin(e.message || 'Upload fehlgeschlagen');
      handleActionError(e, `Upload ${f.name} fehlgeschlagen`);
      await new Promise((r) => setTimeout(r, 1600));
      $('checkin-panel').hidden = true;
    }
  }
  const nova = $('nova-status');
  if (nova) nova.textContent = state.status === 'open' ? 'Verbunden' : 'Bereit';
  if (ok) { toast(`${ok} Datei${ok === 1 ? '' : 'en'} hochgeladen`, { type: 'success' }); refreshSpaces(); }
  else if (files.length) toast('Upload fehlgeschlagen', { type: 'error' });
}

async function createFromURL(url, parentId = '') {
  if (!isAuthed()) { openLogin('Zum Speichern von Lesezeichen anmelden'); return; }
  await createNodeWithUndo({ parentId, title: '', url, kind: 1 });
}

async function createFromText(text, parentId = '') {
  if (!isAuthed()) { openLogin('Zum Erstellen anmelden'); return; }
  await createNodeWithUndo({ parentId, title: '', text, kind: 2 });
}

// ---------- trash ----------

async function openTrash() {
  const panel = $('trash-panel');
  panel.hidden = false;
  showModal(panel, $('trash-close'));
  await loadTrash();
}

async function loadTrash() {
  const list = $('trash-list');
  list.replaceChildren();
  list.append(makeEl('p', { class: 'stage-empty', text: 'Lade Papierkorb …' }));
  try {
    const data = await api(`/api/v1/s/${state.spaceId}/trash`);
    state.trash = data.items || [];
    renderTrashList();
  } catch (e) { handleActionError(e, 'Papierkorb konnte nicht geladen werden'); }
}

function renderTrashList() {
  const list = $('trash-list');
  list.replaceChildren();
  if (!state.trash.length) {
    list.append(makeEl('p', { class: 'stage-empty', text: 'Der Papierkorb ist leer.' }));
    $('trash-empty').disabled = true;
    return;
  }
  $('trash-empty').disabled = !isAuthed();
  for (const item of state.trash) {
    const meta = KIND_META[item.root_kind] || KIND_META[0];
    const row = makeEl('div', { class: 'trash-item' });
    const main = makeEl('div', { class: 'item-main' });
    main.append(makeEl('div', { class: 'item-title', text: `${meta.icon} ${item.root_title || 'Unbenannter Knoten'}` }));
    main.append(makeEl('div', { class: 'item-sub', text: `${item.subtree_count} Knoten · gelöscht ${formatDate(item.deleted_at)} von ${item.deleted_by}` }));
    const actions = makeEl('div', { class: 'trash-actions' });
    const restore = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Wiederherstellen' });
    restore.addEventListener('click', () => restoreTrash(item.id, null));
    const restoreRoot = makeEl('button', { class: 'btn ghost', type: 'button', text: 'In Wurzel' });
    restoreRoot.addEventListener('click', () => restoreTrash(item.id, ''));
    const purge = makeEl('button', { class: 'btn danger', type: 'button', text: 'Endgültig löschen' });
    purge.addEventListener('click', () => purgeTrash(item.id));
    actions.append(restore, restoreRoot, purge);
    row.append(main, actions);
    list.append(row);
  }
}

async function restoreTrash(trashId, parentId) {
  if (!isAuthed()) { openLogin('Zum Wiederherstellen anmelden'); return; }
  const body = parentId === null ? {} : { parent_id: parentId };
  try {
    const res = await api(`/api/v1/s/${state.spaceId}/trash/${trashId}/restore`, { method: 'POST', json: body });
    if (res?.node) { applyNode(res.node); focusNode(res.node.id, { openStage: true, push: true }); }
    toast('Wiederhergestellt', { type: 'success' });
    await refreshSpaces();
    await loadTrash();
    return true;
  } catch (e) {
    if (e instanceof APIError && (e.status === 404 || e.status === 409) && parentId !== '') {
      toast('Ursprünglicher Platz nicht frei – Wiederherstellen in der Wurzel?', {
        actionLabel: 'In Wurzel wiederherstellen',
        timeout: 9000,
        onAction: () => restoreTrash(trashId, ''),
      });
      return false;
    }
    handleActionError(e, 'Wiederherstellen fehlgeschlagen');
    return false;
  }
}

async function purgeTrash(trashId) {
  if (!isAuthed()) { openLogin(); return; }
  const ok = await confirmDialog('Endgültig löschen?', 'Der Eintrag und reservierte Inhalte werden endgültig entfernt.', 'Endgültig löschen');
  if (!ok) return;
  try {
    await api(`/api/v1/s/${state.spaceId}/trash/${trashId}`, { method: 'DELETE' });
    toast('Endgültig gelöscht', { type: 'info' });
    await refreshSpaces();
    await loadTrash();
  } catch (e) { handleActionError(e, 'Löschen fehlgeschlagen'); }
}

async function emptyTrash() {
  if (!isAuthed()) { openLogin(); return; }
  const ok = await confirmDialog('Papierkorb leeren?', 'Alle Einträge im Papierkorb werden endgültig gelöscht.', 'Papierkorb leeren');
  if (!ok) return;
  try {
    await api(`/api/v1/s/${state.spaceId}/trash`, { method: 'DELETE' });
    toast('Papierkorb geleert', { type: 'info' });
    await refreshSpaces();
    await loadTrash();
  } catch (e) { handleActionError(e, 'Leeren fehlgeschlagen'); }
}

// ---------- palette / fulltext search ----------

const MATCH_LABELS = { title: 'Titel', subtitle: 'Untertitel', content: 'Inhalt', index: 'Index', bookmark: 'URL', all: 'Alle' };
function matchLabel(m) { return MATCH_LABELS[m] || m || ''; }
function escapeRegex(v) { return String(v).replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); }
function appendHighlighted(el, text, terms) {
  const src = text == null ? '' : String(text);
  const clean = [...new Set((terms || []).map((t) => String(t).trim()).filter(Boolean))].sort((a, b) => b.length - a.length);
  if (!clean.length || !src) { el.append(document.createTextNode(src)); return; }
  const re = new RegExp('(' + clean.map(escapeRegex).join('|') + ')', 'gi');
  let last = 0;
  for (const m of src.matchAll(re)) {
    if (!m[0]) continue;
    if (m.index > last) el.append(document.createTextNode(src.slice(last, m.index)));
    el.append(makeEl('mark', { class: 'hit-mark', text: m[0] }));
    last = m.index + m[0].length;
  }
  if (last < src.length) el.append(document.createTextNode(src.slice(last)));
}

function previewNodeSelection(id) {
  const node = state.nodes.get(id);
  if (!node) return;
  addAncestorsToOpen(id);
  state.selectedId = id;
  scene?.update();
}

function openPalette() {
  const p = $('palette');
  p.hidden = false;
  state.paletteOpen = true;
  showModal(p, $('palette-input'));
  $('palette-input').value = '';
  $('palette-kind').value = '';
  $('palette-creator').value = '';
  $('palette-from').value = '';
  $('palette-to').value = '';
  state.paletteTerms = [];
  state.paletteTookMs = 0;
  doPaletteSearch();
}

function closePalette() {
  if (paletteAbort) { paletteAbort.abort(); paletteAbort = null; }
  clearTimeout(searchTimer);
  $('palette').hidden = true;
  state.paletteOpen = false;
  restoreModalFocus();
}

function paletteActions() {
  const actions = [];
  actions.push({ icon: '＋', title: 'Neuen Knoten erstellen', sub: 'N', run: () => startDraft(0, 0) });
  actions.push({ icon: '⌕', title: 'Volltextsuche öffnen', sub: '/ oder F3', run: () => openFind($('palette-input').value.trim()) });
  actions.push({ icon: '◎', title: 'Atlas öffnen', sub: 'Alle Knoten', run: () => openAtlas() });
  actions.push({ icon: '🗑', title: 'Papierkorb öffnen', sub: `${state.trashCount} Einträge`, run: () => openTrash() });
  actions.push({ icon: '✦', title: state.showCrew ? 'Crew ausblenden' : 'Crew einblenden', sub: 'NOVA, ORBIT, ATLAS', run: () => toggleCrew() });
  actions.push({ icon: '◐', title: 'Render-Qualität wechseln', sub: tierLabel(), run: () => cycleTier() });
  actions.push({ icon: '◐', title: `Design wechseln (${themeLabel()})`, sub: 'System, Dunkel, Hell', run: () => cycleTheme() });
  actions.push({ icon: '☰', title: 'Listen verwalten', sub: 'Öffentliche Benutzerlisten', run: () => openListsPanel() });
  if (state.agentEnabled) actions.push({ icon: '?', title: 'Mindspace fragen', sub: 'ATLAS', run: () => openAsk() });
  if (state.follow) actions.push({ icon: '⏹', title: 'Folgen beenden', sub: state.follow, run: () => detachFollow() });
  if (isAuthed()) {
    actions.push({ icon: '🎥', title: state.presenting ? 'Präsentation beenden' : 'Präsentieren', sub: 'Kamera teilen', run: () => { state.presenting = !state.presenting; renderAuthCorner(); schedulePresenceSend(true); toast(state.presenting ? 'Präsentation aktiv' : 'Präsentation beendet'); } });
    actions.push({ icon: '⏻', title: 'Abmelden', sub: state.auth.session?.email || '', run: () => logout() });
  } else {
    actions.push({ icon: '→', title: 'Anmelden', sub: state.auth.provider, run: () => openLogin() });
  }
  if (state.auth.admin) actions.push({ icon: '⚙', title: 'Admin & Wartung', sub: 'Systemstatus', run: () => openAdminPanel() });
  actions.push({ icon: '⌂', title: 'Zur Übersicht', sub: 'Ansicht zentrieren', run: () => clearFocus() });
  return actions;
}

function doPaletteSearch() {
  const q = $('palette-input').value.trim();
  const kind = $('palette-kind').value;
  const creator = $('palette-creator').value.trim();
  const from = $('palette-from').value;
  const to = $('palette-to').value;
  clearTimeout(searchTimer);
  if (paletteAbort) { paletteAbort.abort(); paletteAbort = null; }
  const filtered = !!(q || kind || creator || from || to);
  searchTimer = setTimeout(async () => {
    const ac = new AbortController();
    paletteAbort = ac;
    const params = new URLSearchParams();
    if (q) params.set('q', q);
    if (kind) params.set('kind', kind);
    if (creator) params.set('creator', creator);
    if (from) params.set('from', from);
    if (to) params.set('to', to);
    try {
      const data = await api(`/api/v1/s/${state.spaceId}/search?${params.toString()}`, { signal: ac.signal });
      if (ac.signal.aborted) return;
      state.paletteResults = data.results || [];
      state.paletteTerms = data.terms || [];
      state.paletteTookMs = data.took_ms || 0;
      for (const r of state.paletteResults) { if (r.node && !state.nodes.has(r.node.id)) state.nodes.set(r.node.id, r.node); }
      renderPaletteResults(q);
    } catch (e) {
      if (e?.name === 'AbortError') return;
      if (!(e instanceof AuthError)) toast(e.message || 'Suche fehlgeschlagen', { type: 'error' });
    }
  }, filtered ? 110 : 0);
}

function renderPaletteResults(q) {
  const wrap = $('palette-results');
  wrap.replaceChildren();
  state.paletteItems = [];
  state.paletteIndex = 0;
  let itemIndex = 0;
  const addItem = (btn, run, nodeId = null) => {
    const idx = itemIndex++;
    btn.dataset.index = String(idx);
    btn.addEventListener('click', () => { run(); });
    btn.addEventListener('mouseenter', () => { state.paletteIndex = idx; highlightPalette(); });
    wrap.append(btn);
    state.paletteItems.push({ el: btn, run, nodeId });
  };
  if (q) {
    const meta = makeEl('div', { class: 'palette-meta-line' });
    meta.append(makeEl('strong', { text: `${state.paletteResults.length} Treffer` }));
    meta.append(makeEl('span', { text: `Volltextindex · ${state.paletteTookMs} ms · Präfix aktiv` }));
    wrap.append(meta);
  }
  if (!q && state.paletteResults.length === 0) {
    const recentIds = (storeGet('mindstore.recent', '') || '').split(',').filter(Boolean);
    const recents = recentIds.map((id) => state.nodes.get(id)).filter(Boolean).slice(0, 6);
    if (recents.length) {
      wrap.append(makeEl('div', { class: 'palette-section', text: 'Zuletzt geöffnet' }));
      for (const n of recents) addNodeItem(n, null, addItem, { terms: [] });
    }
  }
  if (state.paletteResults.length) {
    wrap.append(makeEl('div', { class: 'palette-section', text: q ? 'Volltext-Treffer' : 'Knoten' }));
    state.paletteResults.forEach((r, i) => addNodeItem(r.node, r, addItem, {
      terms: state.paletteTerms, findIndex: i, session: !!q,
    }));
  } else if (q) {
    wrap.append(makeEl('p', { class: 'stage-empty', text: 'Keine Treffer im Volltextindex. Andere Schreibweise oder weniger Begriffe versuchen.' }));
  }
  const actions = paletteActions().filter((a) => !q || (a.title + ' ' + a.sub).toLowerCase().includes(q.toLowerCase()));
  if (actions.length) {
    wrap.append(makeEl('div', { class: 'palette-section', text: 'Befehle' }));
    for (const a of actions) {
      const btn = makeEl('button', { class: 'palette-item', type: 'button', role: 'option' });
      btn.append(makeEl('span', { class: 'kind-icon', text: a.icon }));
      const main = makeEl('span', { class: 'item-main' });
      const title = makeEl('div', { class: 'item-title' });
      appendHighlighted(title, a.title, q ? state.paletteTerms : []);
      main.append(title);
      if (a.sub) main.append(makeEl('div', { class: 'item-sub', text: a.sub }));
      btn.append(main);
      addItem(btn, () => { closePalette(); a.run(); });
    }
  }
  if (!state.paletteItems.length) {
    wrap.append(makeEl('p', { class: 'stage-empty', text: 'Keine Treffer.' }));
  }
  highlightPalette();
}

function addNodeItem(n, result, addItem, opts = {}) {
  const meta = KIND_META[n.kind] || KIND_META[0];
  const terms = opts.terms || [];
  const btn = makeEl('button', { class: 'palette-item', type: 'button', role: 'option' });
  btn.append(makeEl('span', { class: 'kind-icon', text: meta.icon }));
  const main = makeEl('span', { class: 'item-main' });
  const title = makeEl('div', { class: 'item-title' });
  appendHighlighted(title, n.title || 'Unbenannt', terms);
  if (result?.match) title.append(makeEl('span', { class: 'match-chip', text: matchLabel(result.match) }));
  main.append(title);
  const sub = makeEl('div', { class: 'item-sub', text: `${meta.label} · ${n.created_by || '—'} · ${formatShortTime(n.updated_at)}` });
  main.append(sub);
  if (result?.excerpt) {
    const ex = makeEl('div', { class: 'item-excerpt' });
    appendHighlighted(ex, result.excerpt, terms);
    main.append(ex);
  }
  btn.append(main);
  addItem(btn, () => {
    const q = $('palette-input').value.trim();
    closePalette();
    rememberRecent(n.id);
    if (opts.session && state.paletteResults.length) {
      setFindSession(q, state.paletteTerms, state.paletteResults, opts.findIndex || 0, true);
    }
    focusNode(n.id, { openStage: true, push: true });
  }, n.id);
}

function highlightPalette() {
  state.paletteItems.forEach((it, i) => {
    it.el.classList.toggle('active', i === state.paletteIndex);
    if (i === state.paletteIndex) {
      it.el.scrollIntoView({ block: 'nearest' });
      if (it.nodeId) previewNodeSelection(it.nodeId);
    }
  });
}

function paletteKey(e) {
  if (!state.paletteOpen) return;
  if (e.key === 'ArrowDown') {
    e.preventDefault();
    if (state.paletteItems.length) { state.paletteIndex = (state.paletteIndex + 1) % state.paletteItems.length; highlightPalette(); }
  } else if (e.key === 'ArrowUp') {
    e.preventDefault();
    if (state.paletteItems.length) { state.paletteIndex = (state.paletteIndex - 1 + state.paletteItems.length) % state.paletteItems.length; highlightPalette(); }
  } else if (e.key === 'Enter') {
    e.preventDefault();
    state.paletteItems[state.paletteIndex]?.run();
  }
}

// ---------- interactive find bar ----------

function emptyFind() { return { query: '', terms: [], results: [], index: 0 }; }

function setFindSession(query, terms, results, index = 0, show = true) {
  const list = (results || []).map((r) => {
    if (r && r.node) return { node: r.node, excerpt: r.excerpt || '', match: r.match || '', fields: r.fields || [] };
    if (r && r.id) return { node: r, excerpt: '', match: '', fields: [] };
    return null;
  }).filter(Boolean);
  const safeIndex = list.length ? Math.max(0, Math.min(index, list.length - 1)) : 0;
  state.find = { query: query || '', terms: terms || [], results: list, index: safeIndex };
  if (show) {
    $('find-bar').hidden = false;
    const input = $('find-input');
    if (input.value !== state.find.query) input.value = state.find.query;
  }
  renderFindBar();
}

function openFind(initial = '') {
  $('find-bar').hidden = false;
  const input = $('find-input');
  if (initial) input.value = initial;
  else if (input.value !== state.find.query) input.value = state.find.query || '';
  input.focus();
  if (input.value) input.select();
  if (input.value.trim()) runFindQuery(input.value.trim());
  else { state.find = emptyFind(); renderFindBar(); }
}

function closeFind() {
  clearTimeout(findTimer);
  if (findAbort) { findAbort.abort(); findAbort = null; }
  $('find-bar').hidden = true;
  state.find = emptyFind();
}

function runFindQuery(q, immediate = false) {
  clearTimeout(findTimer);
  if (findAbort) { findAbort.abort(); findAbort = null; }
  if (!q) { state.find = emptyFind(); renderFindBar(); return; }
  const exec = async () => {
    const seq = ++findSeq;
    const ac = new AbortController();
    findAbort = ac;
    try {
      const params = new URLSearchParams();
      params.set('q', q);
      const data = await api(`/api/v1/s/${state.spaceId}/search?${params.toString()}`, { signal: ac.signal });
      if (seq !== findSeq || ac.signal.aborted) return;
      const results = (data.results || []).map((r) => {
        if (r.node && !state.nodes.has(r.node.id)) state.nodes.set(r.node.id, r.node);
        return { node: r.node, excerpt: r.excerpt || '', match: r.match || '', fields: r.fields || [] };
      }).filter((r) => r.node);
      state.find = { query: q, terms: data.terms || [], results, index: 0 };
      if (results[0]) previewNodeSelection(results[0].node.id);
      renderFindBar();
    } catch (e) {
      if (e?.name === 'AbortError') return;
      if (!(e instanceof AuthError)) toast(e.message || 'Suche fehlgeschlagen', { type: 'error' });
    }
  };
  if (immediate) exec(); else findTimer = setTimeout(exec, 110);
}

function renderFindBar() {
  const bar = $('find-bar');
  if (bar.hidden) return;
  const { query, terms, results, index } = state.find;
  const count = $('find-count');
  count.textContent = results.length ? `${index + 1} / ${results.length}` : (query ? '0 Treffer' : '');
  $('find-prev').disabled = !results.length;
  $('find-next').disabled = !results.length;
  const ex = $('find-excerpt');
  ex.replaceChildren();
  const list = $('find-results');
  list.replaceChildren();
  if (!results.length) {
    list.hidden = true;
    if (query) ex.append(document.createTextNode('Keine Treffer im Volltextindex.'));
    return;
  }
  const cur = results[index];
  if (cur) {
    if (cur.match) ex.append(makeEl('span', { class: 'match-chip', text: matchLabel(cur.match) }));
    ex.append(document.createTextNode(cur.excerpt || cur.node.subtitle || cur.node.title || ''));
    if (cur.excerpt) {
      ex.replaceChildren();
      if (cur.match) ex.append(makeEl('span', { class: 'match-chip', text: matchLabel(cur.match) }));
      appendHighlighted(ex, cur.excerpt, terms);
    }
  }
  list.hidden = false;
  const shown = results.slice(0, 80);
  shown.forEach((r, i) => {
    const meta = KIND_META[r.node.kind] || KIND_META[0];
    const btn = makeEl('button', { class: 'find-item' + (i === index ? ' active' : ''), type: 'button', role: 'option', 'aria-selected': i === index ? 'true' : 'false' });
    btn.append(makeEl('span', { class: 'kind-icon', text: meta.icon }));
    const main = makeEl('span', { class: 'item-main' });
    const title = makeEl('div', { class: 'item-title' });
    appendHighlighted(title, r.node.title || 'Unbenannt', terms);
    main.append(title);
    const subText = `${meta.label} · ${formatShortTime(r.node.updated_at)}${r.match ? ' · ' + matchLabel(r.match) : ''}`;
    main.append(makeEl('div', { class: 'item-sub', text: subText }));
    if (r.excerpt) {
      const exEl = makeEl('div', { class: 'item-excerpt' });
      appendHighlighted(exEl, r.excerpt, terms);
      main.append(exEl);
    }
    btn.append(main);
    btn.addEventListener('click', () => jumpFindResult(i, true));
    list.append(btn);
  });
  if (results.length > shown.length) {
    list.append(makeEl('div', { class: 'palette-section', text: `… ${results.length - shown.length} weitere Treffer — Suche weiter eingrenzen` }));
  }
  const active = list.querySelector('.find-item.active');
  if (active) active.scrollIntoView({ block: 'nearest' });
}

function jumpFindResult(i, openStage = true) {
  const results = state.find.results;
  if (!results.length) return;
  const n = results.length;
  const idx = ((i % n) + n) % n;
  state.find.index = idx;
  const r = results[idx];
  if (!state.nodes.has(r.node.id)) state.nodes.set(r.node.id, r.node);
  rememberRecent(r.node.id);
  focusNode(r.node.id, { openStage, push: true });
  renderFindBar();
  announce(`Treffer ${idx + 1} von ${n}: ${r.node.title}`);
}

function stepFind(delta) {
  if (!state.find.results.length) {
    const input = $('find-input');
    openFind(input?.value || state.find.query || '');
    return;
  }
  jumpFindResult(state.find.index + delta, true);
}

function rememberRecent(id) {
  const list = (storeGet('mindstore.recent', '') || '').split(',').filter(Boolean);
  const next = [id, ...list.filter((x) => x !== id)].slice(0, 8);
  storeSet('mindstore.recent', next.join(','));
}

// ---------- atlas ----------

function openAtlas() {
  const overlay = $('atlas');
  overlay.hidden = false;
  state.atlasOpen = true;
  showModal(overlay, $('atlas-search'));
  $('atlas-search').value = '';
  state.atlasHits.clear();
  renderAtlasList();
  requestAnimationFrame(drawAtlas);
}

function closeAtlas() {
  $('atlas').hidden = true;
  state.atlasOpen = false;
  restoreModalFocus();
}

function renderAtlasList() {
  const list = $('atlas-list');
  list.replaceChildren();
  const q = $('atlas-search').value.trim().toLowerCase();
  const ordered = [];
  const walk = (n, depth) => {
    ordered.push({ n, depth });
    for (const c of getChildren(n.id)) walk(c, depth + 1);
  };
  for (const r of state.roots) walk(r, 0);
  for (const { n, depth } of ordered) {
    const hit = q && (n.title.toLowerCase().includes(q) || (n.subtitle || '').toLowerCase().includes(q));
    if (hit) state.atlasHits.add(n.id);
    const meta = KIND_META[n.kind] || KIND_META[0];
    const b = makeEl('button', { class: hit ? 'hit' : '', type: 'button' });
    b.append(makeEl('span', { text: `${'· '.repeat(Math.min(depth, 6))}${meta.icon} ${n.title}` }));
    b.append(makeEl('div', { class: 'depth', text: `${meta.label} · Ebene ${n.depth} · ${n.child_count} Kinder` }));
    b.addEventListener('click', () => { closeAtlas(); focusNode(n.id, { openStage: true, push: true }); });
    list.append(b);
  }
}

function drawAtlas() {
  const overlay = $('atlas');
  if (overlay.hidden) return;
  const canvas = $('atlas-canvas');
  const rect = canvas.getBoundingClientRect();
  if (rect.width < 10 || rect.height < 10) return;
  const dpr = Math.min(window.devicePixelRatio || 1, 2);
  canvas.width = Math.round(rect.width * dpr);
  canvas.height = Math.round(rect.height * dpr);
  const ctx = canvas.getContext('2d');
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, rect.width, rect.height);
  const layout = scene.fullLayout();
  const nodes = [...layout.values()];
  if (!nodes.length) {
    ctx.fillStyle = '#9aa0c4';
    ctx.font = '14px system-ui';
    ctx.fillText('Noch keine Knoten im Mindspace.', 24, 40);
    return;
  }
  let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
  for (const p of nodes) {
    minX = Math.min(minX, p.x); maxX = Math.max(maxX, p.x);
    minY = Math.min(minY, p.y); maxY = Math.max(maxY, p.y);
  }
  const pad = 260;
  minX -= pad; maxX += pad; minY -= pad; maxY += pad;
  const bw = Math.max(1, maxX - minX), bh = Math.max(1, maxY - minY);
  const scale = Math.min((rect.width - 30) / bw, (rect.height - 30) / bh);
  const ox = (rect.width - bw * scale) / 2;
  const oy = (rect.height - bh * scale) / 2;
  const proj = (p) => ({ x: ox + (p.x - minX) * scale, y: oy + (p.y - minY) * scale });
  const coords = new Map();
  ctx.lineWidth = 1;
  for (const p of nodes) {
    if (p.node.parent_id && p.node.parent_id !== ZERO_UUID) {
      const parent = layout.get(p.node.parent_id);
      if (!parent) continue;
      const a = proj(parent), b = proj(p);
      ctx.strokeStyle = 'rgba(150,160,220,.22)';
      ctx.beginPath(); ctx.moveTo(a.x, a.y); ctx.lineTo(b.x, b.y); ctx.stroke();
    }
  }
  for (const p of nodes) {
    const pt = proj(p);
    coords.set(p.node.id, pt);
    const meta = KIND_META[p.node.kind] || KIND_META[0];
    const hit = state.atlasHits.has(p.node.id);
    const focused = p.node.id === state.focusId;
    ctx.fillStyle = hit ? '#f0abfc' : meta.color;
    ctx.globalAlpha = hit || focused ? 1 : 0.78;
    ctx.beginPath();
    ctx.arc(pt.x, pt.y, focused ? 6 : hit ? 5 : (p.node.depth === 1 ? 4 : 2.6), 0, Math.PI * 2);
    ctx.fill();
    ctx.globalAlpha = 1;
    if (p.node.depth === 1) {
      ctx.fillStyle = '#d7daff';
      ctx.font = '11px system-ui';
      ctx.fillText(p.node.title.slice(0, 26), pt.x + 8, pt.y + 4);
    }
  }
  // viewport frame
  const cam = scene.cameraCenter();
  const tl = scene.worldToScreenWith ? scene.worldToScreenWith(cam.x - (window.innerWidth / 2) / cam.scale, cam.y - (window.innerHeight / 2) / cam.scale, cam) : null;
  if (tl) {
    const wx1 = cam.x - (window.innerWidth / 2) / cam.scale;
    const wy1 = cam.y - (window.innerHeight / 2) / cam.scale;
    const wx2 = cam.x + (window.innerWidth / 2) / cam.scale;
    const wy2 = cam.y + (window.innerHeight / 2) / cam.scale;
    const p1 = { x: ox + (wx1 - minX) * scale, y: oy + (wy1 - minY) * scale };
    const p2 = { x: ox + (wx2 - minX) * scale, y: oy + (wy2 - minY) * scale };
    ctx.strokeStyle = 'rgba(240,171,252,.7)';
    ctx.lineWidth = 1.5;
    ctx.strokeRect(p1.x, p1.y, Math.max(8, p2.x - p1.x), Math.max(8, p2.y - p1.y));
  }
  canvas._coords = coords;
  canvas._layout = layout;
  canvas._proj = proj;
}

function atlasClick(e) {
  const canvas = $('atlas-canvas');
  if (!canvas._coords) return;
  const rect = canvas.getBoundingClientRect();
  const x = e.clientX - rect.left;
  const y = e.clientY - rect.top;
  let best = null;
  let bestDist = 26;
  for (const [id, pt] of canvas._coords) {
    const d = Math.hypot(pt.x - x, pt.y - y);
    if (d < bestDist) { bestDist = d; best = id; }
  }
  if (best) {
    closeAtlas();
    focusNode(best, { openStage: true, push: true });
  }
}

// ---------- ask ----------

function openAsk() {
  if (!state.agentEnabled) { toast('Der Agent ist nicht konfiguriert.', { type: 'info' }); return; }
  const overlay = $('ask-panel');
  overlay.hidden = false;
  showModal(overlay, $('ask-input'));
}

function closeAsk() {
  $('ask-panel').hidden = true;
  restoreModalFocus();
}

async function submitAsk(question) {
  const log = $('ask-log');
  const entry = makeEl('div', { class: 'ask-entry' });
  entry.append(makeEl('div', { class: 'ask-q', text: 'Du: ' + question }));
  const answer = makeEl('div', { class: 'ask-a md-view', text: '' });
  const cites = makeEl('div', { class: 'ask-cites' });
  entry.append(answer, cites);
  log.append(entry);
  log.scrollTop = log.scrollHeight;
  const atlasBtn = $('crew-atlas');
  atlasBtn?.classList.add('thinking');
  let full = '';
  try {
    const resp = await fetch(`/api/v1/s/${state.spaceId}/ask`, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ question }),
    });
    if (!resp.ok) {
      let msg = 'Frage fehlgeschlagen';
      try { const j = await resp.json(); msg = j.error || msg; } catch { /* ignore */ }
      throw new Error(msg);
    }
    const reader = resp.body.getReader();
    const decoder = new TextDecoder();
    let buf = '';
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += decoder.decode(value, { stream: true });
      let idx;
      while ((idx = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, idx).trim();
        buf = buf.slice(idx + 1);
        if (!line) continue;
        let chunk;
        try { chunk = JSON.parse(line); } catch { continue; }
        if (chunk.error) throw new Error(chunk.error);
        if (chunk.delta) {
          full += chunk.delta;
          answer.innerHTML = renderMarkdown(full);
          log.scrollTop = log.scrollHeight;
        }
        if (chunk.done) {
          renderAskDone(entry, answer, cites, full, chunk);
        }
      }
    }
    if (!cites.childElementCount && full && !answer.innerHTML) answer.innerHTML = renderMarkdown(full);
  } catch (e) {
    const errEl = makeEl('div', { class: 'stage-empty', text: e.message || 'Frage fehlgeschlagen' });
    entry.append(errEl);
    toast(e.message || 'Frage fehlgeschlagen', { type: 'error' });
  } finally {
    atlasBtn?.classList.remove('thinking');
  }
}

function renderAskDone(entry, answer, cites, full, chunk) {
  if (full) answer.innerHTML = renderMarkdown(full);
  cites.replaceChildren();
  for (const c of chunk.citations || []) {
    const b = makeEl('button', { class: 'cite-chip', type: 'button', text: '↗ ' + (c.title || c.node_id) });
    b.addEventListener('click', () => {
      closeAsk();
      if (state.nodes.has(c.node_id)) focusNode(c.node_id, { openStage: true, push: true });
      else toast('Quelle nicht mehr vorhanden', { type: 'error' });
    });
    cites.append(b);
  }
  const suggestions = chunk.suggestions || [];
  if (suggestions.length) {
    const wrap = $('ask-suggestions');
    wrap.replaceChildren();
    for (const s of suggestions) {
      const meta = KIND_META[s.kind] || KIND_META[0];
      const card = makeEl('div', { class: 'ghost-suggestion' });
      card.append(makeEl('span', { text: `${meta.icon} ${s.title}` }));
      card.append(makeEl('span', { class: 'item-sub', text: s.reason || '' }));
      const accept = makeEl('button', { class: 'btn primary', type: 'button', text: 'Übernehmen' });
      accept.addEventListener('click', async () => {
        if (!isAuthed()) { openLogin('Zum Übernehmen anmelden'); return; }
        const parentId = s.parent_id && state.nodes.has(s.parent_id) ? s.parent_id : (state.focusId || '');
        const node = await createNodeWithUndo({ parentId, title: s.title, subtitle: s.subtitle || '', kind: s.kind || 2 });
        if (node) { card.remove(); toast('Vorschlag übernommen', { type: 'success' }); }
      });
      const dismiss = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Verwerfen' });
      dismiss.addEventListener('click', () => card.remove());
      card.append(accept, dismiss);
      wrap.append(card);
    }
  }
}


// ---------- rights / public lists ----------

async function fetchLists() {
  const data = await api('/api/v1/lists');
  state.lists = data.lists || [];
  return state.lists;
}

function parsePrincipal(p) {
  if (p === 'authenticated') return { type: 'authenticated', value: '' };
  if (typeof p === 'string' && p.startsWith('user:')) return { type: 'user', value: p.slice(5) };
  if (typeof p === 'string' && p.startsWith('list:')) return { type: 'list', value: p.slice(5) };
  return { type: 'public', value: '' };
}

function aclRowElement(principal, permission) {
  const parsed = parsePrincipal(principal);
  const row = makeEl('div', { class: 'acl-row' });
  const typeSel = makeEl('select', { class: 'input', 'aria-label': 'Berechtigungsart' });
  for (const [v, l] of [['public', 'Öffentlich (alle)'], ['authenticated', 'Angemeldet (alle)'], ['user', 'Benutzer'], ['list', 'Liste']]) {
    typeSel.append(makeEl('option', { value: v, text: l }));
  }
  const valueWrap = makeEl('span', { class: 'acl-value' });
  let emailInput = null;
  let listPicker = null;
  const buildValue = (type) => {
    valueWrap.replaceChildren();
    emailInput = null;
    listPicker = null;
    if (type === 'user') {
      emailInput = makeEl('input', { class: 'input', type: 'email', placeholder: 'name@example.com', 'aria-label': 'E-Mail' });
      emailInput.value = parsed.value || '';
      valueWrap.append(emailInput);
    } else if (type === 'list') {
      listPicker = makeEl('select', { class: 'input', 'aria-label': 'Liste' });
      let found = false;
      const current = parsed.value || '';
      for (const l of state.lists) {
        const opt = makeEl('option', { value: l.id, text: `${l.name} (${(l.members || []).length})` });
        if (current && l.id === current) { opt.selected = true; found = true; }
        listPicker.append(opt);
      }
      if (current && !found) {
        const opt = makeEl('option', { value: current, text: `Gelöschte Liste ${current.slice(0, 8)}…` });
        opt.selected = true;
        listPicker.append(opt);
      }
      if (!listPicker.children.length) listPicker.append(makeEl('option', { value: '', text: 'Keine Listen vorhanden' }));
      valueWrap.append(listPicker);
    } else {
      valueWrap.append(makeEl('span', { class: 'kind-label', text: type === 'public' ? 'gilt für alle, auch anonym' : 'gilt für jede Anmeldung' }));
    }
  };
  typeSel.value = parsed.type;
  typeSel.addEventListener('change', () => { parsed.value = ''; buildValue(typeSel.value); });
  buildValue(parsed.type);
  const permSel = makeEl('select', { class: 'input', 'aria-label': 'Stufe' });
  for (const [v, l] of [['view', 'Lesen (view)'], ['modify', 'Bearbeiten (modify)'], ['admin', 'Admin (admin)']]) {
    permSel.append(makeEl('option', { value: v, text: l }));
  }
  permSel.value = permission || 'view';
  const rm = makeEl('button', { class: 'icon-btn', type: 'button', 'aria-label': 'Berechtigung entfernen', text: '✕' });
  rm.addEventListener('click', () => row.remove());
  row.append(typeSel, valueWrap, permSel, rm);
  row._collect = () => {
    const type = typeSel.value;
    let p = type;
    if (type === 'user') {
      const email = (emailInput?.value || '').trim().toLowerCase();
      if (!email) return null;
      p = 'user:' + email;
    } else if (type === 'list') {
      const id = (listPicker?.value || '').trim();
      if (!id) return null;
      p = 'list:' + id;
    }
    return { principal: p, permission: permSel.value };
  };
  return row;
}

async function openRightsPanel(rootId) {
  if (!isAuthed()) { openLogin('Zum Verwalten der Rechte anmelden'); return; }
  const overlay = $('rights-panel');
  overlay.hidden = false;
  showModal(overlay, $('rights-close'));
  const body = $('rights-body');
  const node = state.nodes.get(rootId);
  $('rights-root-name').textContent = node?.title || '';
  body.replaceChildren(makeEl('p', { class: 'stage-empty', text: 'Lade Rechte …' }));
  try {
    const [acl] = await Promise.all([
      api(`/api/v1/s/${state.spaceId}/nodes/${rootId}/acl`),
      fetchLists().catch(() => state.lists),
    ]);
    body.replaceChildren();
    body.dataset.rootId = rootId;
    const hint = makeEl('p', { class: 'stage-empty', text: 'Nur Wurzeln tragen Rechte. Alle Nachfahren erben diese Regeln. Leere Liste bedeutet: nur globale Admins.' });
    const rows = makeEl('div', { class: 'acl-rows' });
    for (const e of acl.entries || []) rows.append(aclRowElement(e.principal, e.permission));
    body.append(hint, rows);
    body._rows = rows;
  } catch (e) {
    body.replaceChildren(makeEl('p', { class: 'stage-error', text: blockedMessage(e) }));
  }
}

function addRightsRow() {
  const body = $('rights-body');
  if (!body._rows) return;
  body._rows.append(aclRowElement('public', 'view'));
}

async function saveACL() {
  const body = $('rights-body');
  const rootId = body.dataset.rootId;
  if (!rootId || !body._rows) return;
  const entries = [];
  for (const row of body._rows.querySelectorAll('.acl-row')) {
    const e = row._collect ? row._collect() : null;
    if (!e) { toast('Bitte alle Felder ausfüllen.', { type: 'error' }); return; }
    entries.push(e);
  }
  try {
    await api(`/api/v1/s/${state.spaceId}/nodes/${rootId}/acl`, { method: 'PUT', json: { entries } });
    toast('Rechte gespeichert', { type: 'success' });
    $('rights-panel').hidden = true;
    restoreModalFocus();
    scheduleSnapshotReload();
  } catch (e) { handleActionError(e, 'Rechte konnten nicht gespeichert werden'); }
}

function blockedMessage(e) {
  if (e instanceof AuthError) { openLogin(); return 'Anmeldung erforderlich.'; }
  if (e instanceof APIError && e.status === 403) return 'Keine Berechtigung.';
  if (e instanceof APIError && e.status === 404) return 'Nicht gefunden oder nicht sichtbar.';
  return e.message || String(e);
}

async function openListsPanel() {
  const overlay = $('lists-panel');
  overlay.hidden = false;
  showModal(overlay, $('lists-close'));
  await loadListsPanel();
}

async function loadListsPanel() {
  const body = $('lists-body');
  body.replaceChildren(makeEl('p', { class: 'stage-empty', text: 'Lade Listen …' }));
  try {
    await fetchLists();
    renderListsPanel();
  } catch (e) {
    body.replaceChildren(makeEl('p', { class: 'stage-error', text: blockedMessage(e) }));
  }
}

function renderListsPanel() {
  const body = $('lists-body');
  body.replaceChildren();
  if (!state.lists.length) {
    body.append(makeEl('p', { class: 'stage-empty', text: 'Noch keine öffentlichen Listen.' }));
  }
  for (const list of state.lists) {
    const row = makeEl('div', { class: 'list-item' });
    const main = makeEl('div', { class: 'item-main' });
    main.append(makeEl('div', { class: 'item-title', text: list.name }));
    main.append(makeEl('div', { class: 'item-sub', text: `${(list.members || []).length} Mitglieder · erstellt von ${list.created_by || '—'}` }));
    if (list.members?.length) {
      main.append(makeEl('div', { class: 'list-members', text: list.members.join(', ') }));
    }
    row.append(main);
    const own = isAuthed() && (state.auth.admin || state.auth.session?.email === list.created_by);
    if (own) {
      const actions = makeEl('div', { class: 'trash-actions' });
      const edit = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Bearbeiten' });
      edit.addEventListener('click', () => openListEditor(list));
      const del = makeEl('button', { class: 'btn danger', type: 'button', text: 'Löschen' });
      del.addEventListener('click', () => deleteList(list));
      actions.append(edit, del);
      row.append(actions);
    }
    body.append(row);
  }
  const newBtn = $('lists-new');
  newBtn.disabled = !isAuthed();
  if (!isAuthed()) body.append(makeEl('p', { class: 'stage-empty', text: 'Anmelden, um öffentliche Listen zu erstellen oder zu ändern.' }));
}

function openListEditor(existing = null) {
  if (!isAuthed()) { openLogin('Zum Bearbeiten von Listen anmelden'); return; }
  const body = $('lists-body');
  body.replaceChildren();
  const form = makeEl('div', { class: 'list-editor' });
  const name = makeEl('input', { class: 'input', type: 'text', maxlength: '128', placeholder: 'Listenname', 'aria-label': 'Listenname' });
  name.value = existing?.name || '';
  const members = makeEl('textarea', { class: 'input', rows: '4', placeholder: 'E-Mails, kommagetrennt oder eine pro Zeile', 'aria-label': 'Mitglieder' });
  members.value = (existing?.members || []).join('\n');
  const actions = makeEl('div', { class: 'md-tools' });
  const save = makeEl('button', { class: 'btn primary', type: 'button', text: existing ? 'Speichern' : 'Erstellen' });
  const cancel = makeEl('button', { class: 'btn ghost', type: 'button', text: 'Abbrechen' });
  save.addEventListener('click', async () => {
    const payload = { name: name.value.trim(), members: members.value.split(/[\s,;]+/).map((v) => v.trim()).filter(Boolean) };
    try {
      if (existing) await api(`/api/v1/lists/${existing.id}`, { method: 'PATCH', json: payload });
      else await api('/api/v1/lists', { method: 'POST', json: payload });
      toast('Liste gespeichert', { type: 'success' });
      await loadListsPanel();
    } catch (e) { handleActionError(e, 'Liste konnte nicht gespeichert werden'); }
  });
  cancel.addEventListener('click', () => loadListsPanel());
  actions.append(save, cancel);
  form.append(name, members, actions);
  body.append(form);
}

async function deleteList(list) {
  if (!isAuthed()) { openLogin(); return; }
  const ok = await confirmDialog('Liste löschen?', `„${list.name}“ wird entfernt; ACL-Regeln, die diese Liste nutzen, verlieren ihre Wirkung.`, 'Liste löschen');
  if (!ok) return;
  try {
    await api(`/api/v1/lists/${list.id}`, { method: 'DELETE' });
    toast('Liste gelöscht', { type: 'info' });
    await loadListsPanel();
  } catch (e) { handleActionError(e, 'Liste konnte nicht gelöscht werden'); }
}

// ---------- admin / system ----------

function openSystemStatus() {
  const pop = $('system-popover');
  pop.replaceChildren();
  pop.append(makeEl('h2', { text: 'Systemstatus' }));
  const add = (k, v) => {
    const row = makeEl('div', { class: 'sys-line' });
    row.append(makeEl('span', { text: k }));
    row.append(makeEl('strong', { text: String(v) }));
    pop.append(row);
  };
  add('Version', state.cfg?.version || '—');
  add('Brand', state.cfg?.brand?.name || '—');
  add('Mandant', state.cfg?.brand?.company || '—');
  add('Mindspace', state.spaceName || '—');
  add('Knoten', totalNodes());
  add('Verbindung', state.status === 'open' ? 'Live' : state.status);
  add('Agent', state.agentEnabled ? 'ATLAS aktiv' : 'nicht konfiguriert');
  add('Anmeldung', isAuthed() ? (state.auth.session?.email || 'angemeldet') : 'anonym (nur lesen)');
  pop.hidden = false;
}

async function openAdminPanel() {
  if (!state.auth.admin) { openLogin(); return; }
  const overlay = $('admin-panel');
  overlay.hidden = false;
  showModal(overlay, $('admin-close'));
  const body = $('admin-body');
  body.replaceChildren(makeEl('p', { class: 'stage-empty', text: 'Lade Systemstatus …' }));
  try {
    const st = await api('/api/v1/admin/status');
    body.replaceChildren();
    const pre = makeEl('pre', { class: 'admin-pre', text: JSON.stringify(st, null, 2) });
    body.append(pre);
  } catch (e) { handleActionError(e, 'Status konnte nicht geladen werden'); }
}

async function runMaintenance() {
  if (!state.auth.admin) { openLogin(); return; }
  const btn = $('admin-maintenance');
  btn.disabled = true;
  btn.textContent = 'Wartung läuft …';
  try {
    const rep = await api('/api/v1/admin/maintenance', { method: 'POST' });
    toast(`Wartung abgeschlossen${rep.snapshot ? ' · Snapshot erstellt' : ''}`, { type: 'success' });
    const body = $('admin-body');
    body.replaceChildren(makeEl('pre', { class: 'admin-pre', text: JSON.stringify(rep, null, 2) }));
  } catch (e) { handleActionError(e, 'Wartung fehlgeschlagen'); }
  finally { btn.disabled = false; btn.textContent = 'Wartung jetzt starten'; }
}

// ---------- modal helpers / confirm ----------

const modalStack = [];
function showModal(el, focusEl) {
  if (!modalStack.some((m) => m.el === el)) {
    modalStack.push({ el, prev: document.activeElement });
  }
  if (focusEl) setTimeout(() => focusEl.focus(), 30);
}
function restoreModalFocus() {
  const entry = modalStack.pop();
  const target = entry?.prev;
  if (target && target.focus) {
    try { target.focus(); } catch { /* ignore */ }
  }
}

let confirmResolver = null;
function confirmDialog(title, text, okLabel = 'OK') {
  const overlay = $('confirm-dialog');
  $('confirm-title').textContent = title;
  $('confirm-text').textContent = text;
  $('confirm-ok').textContent = okLabel;
  overlay.hidden = false;
  showModal(overlay, $('confirm-cancel'));
  return new Promise((resolve) => {
    confirmResolver = resolve;
  });
}
function closeConfirm(result) {
  $('confirm-dialog').hidden = true;
  if (confirmResolver) {
    const r = confirmResolver;
    confirmResolver = null;
    restoreModalFocus();
    r(result);
  }
}

function topOpenOverlay() {
  for (const id of ['confirm-dialog', 'admin-panel', 'rights-panel', 'lists-panel', 'ask-panel', 'trash-panel', 'atlas', 'palette']) {
    const el = $(id);
    if (el && !el.hidden) return el;
  }
  return null;
}

function closeOverlayEl(el) {
  if (!el) return;
  if (el.id === 'confirm-dialog') { closeConfirm(false); return; }
  if (el.id === 'palette') { closePalette(); return; }
  if (el.id === 'atlas') { closeAtlas(); return; }
  if (el.id === 'trash-panel') { el.hidden = true; restoreModalFocus(); return; }
  if (el.id === 'ask-panel') { closeAsk(); return; }
  if (el.id === 'admin-panel') { el.hidden = true; restoreModalFocus(); return; }
  if (el.id === 'rights-panel') { el.hidden = true; restoreModalFocus(); return; }
  if (el.id === 'lists-panel') { el.hidden = true; restoreModalFocus(); return; }
}

function trapFocus(e) {
  const el = topOpenOverlay();
  if (!el) return;
  if (e.key !== 'Tab') return;
  const focusables = [...el.querySelectorAll('button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"])')]
    .filter((x) => !x.disabled && x.offsetParent !== null);
  if (!focusables.length) return;
  const first = focusables[0];
  const last = focusables[focusables.length - 1];
  if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
  else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
}

// ---------- semantic tree ----------

function renderSemanticTree() {
  const nav = $('semantic-tree');
  if (!nav) return;
  nav.replaceChildren();
  const build = (parentId, level) => {
    const list = makeEl('ul', { role: 'group' });
    const nodes = parentId ? getChildren(parentId) : state.roots;
    for (const n of nodes) {
      const li = makeEl('li', { role: 'treeitem', tabindex: '0', 'aria-level': String(level), 'aria-label': `${(KIND_META[n.kind] || KIND_META[0]).label}: ${n.title}` });
      const hasKids = (n.child_count || 0) > 0;
      const isOpen = state.open.has(n.id);
      if (hasKids) li.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
      if (n.id === state.focusId) li.setAttribute('aria-selected', 'true');
      li.append(makeEl('span', { text: n.title }));
      li.addEventListener('click', () => focusNode(n.id, { openStage: true, push: true }));
      li.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') { e.preventDefault(); focusNode(n.id, { openStage: true, push: true }); }
        else if (e.key === ' ') { e.preventDefault(); if (hasKids) toggleOpen(n.id); }
        else if (e.key === 'ArrowRight') { e.preventDefault(); if (hasKids) { if (isOpen) { const c = getChildren(n.id)[0]; if (c) focusNode(c.id, { openStage: false, push: true }); } else toggleOpen(n.id); } }
        else if (e.key === 'ArrowLeft') { e.preventDefault(); if (n.parent_id && n.parent_id !== ZERO_UUID && state.nodes.has(n.parent_id)) focusNode(n.parent_id, { openStage: false, push: true }); }
      });
      if (hasKids && isOpen) li.append(build(n.id, level + 1));
      list.append(li);
    }
    return list;
  };
  nav.append(build(null, 1));
}

// ---------- drag ghost / drop handling ----------

function createDragGhost(title, x, y) {
  removeDragGhost();
  const ghost = makeEl('div', { class: 'drag-ghost', text: title || 'Knoten' });
  ghost.style.left = x + 14 + 'px';
  ghost.style.top = y + 14 + 'px';
  document.body.append(ghost);
  state.dragGhost = ghost;
}
function moveDragGhost(x, y) {
  if (state.dragGhost) {
    state.dragGhost.style.left = x + 14 + 'px';
    state.dragGhost.style.top = y + 14 + 'px';
  }
}
function removeDragGhost() {
  if (state.dragGhost) { state.dragGhost.remove(); state.dragGhost = null; }
}
function setDropHint(text) {
  const nova = $('nova-status');
  if (nova) nova.textContent = text;
}

function parentForDrop(clientX, clientY) {
  const target = document.elementFromPoint(clientX, clientY);
  const card = target && target.closest ? target.closest('.node-card') : null;
  if (card && card.dataset.id && state.nodes.has(card.dataset.id)) return card.dataset.id;
  const world = scene.screenToWorld(clientX, clientY);
  let best = null;
  let bestD = 220;
  for (const p of scene.layout.values()) {
    const d = Math.hypot(p.x - world.x, p.y - world.y);
    if (d < bestD) { bestD = d; best = p.node.id; }
  }
  return best || state.focusId || '';
}

async function handleDroppedFiles(fileList, parentId) {
  const files = [...fileList];
  if (!files.length) return;
  await uploadFiles(files, parentId);
}

function handlePaste(e) {
  if (e.target.closest && e.target.closest('input, textarea')) return;
  const cd = e.clipboardData;
  if (!cd) return;
  const files = cd.files ? [...cd.files] : [];
  if (files.length) {
    e.preventDefault();
    const parentId = state.focusId || '';
    uploadFiles(files, parentId);
    return;
  }
  const text = (cd.getData('text/plain') || '').trim();
  if (!text) return;
  if (!isAuthed()) {
    // Reading users can still paste? paste creates content => login gate.
    openLogin('Zum Einfügen anmelden');
    return;
  }
  e.preventDefault();
  if (/^https?:\/\/\S+$/i.test(text)) createFromURL(text, state.focusId || '');
  else createFromText(text, state.focusId || '');
}

// ---------- keyboard ----------

function onKeyDown(e) {
  if (e.key === 'Tab') { trapFocus(e); return; }
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    e.preventDefault();
    if (state.paletteOpen) closePalette(); else openPalette();
    return;
  }
  if (state.paletteOpen) {
    if (e.key === 'Escape') { e.preventDefault(); closePalette(); return; }
    paletteKey(e);
    return;
  }
  if (e.key === 'F3') {
    e.preventDefault();
    stepFind(e.shiftKey ? -1 : 1);
    return;
  }
  const inFind = !!(e.target?.closest && e.target.closest('#find-bar'));
  if (inFind && !$('find-bar').hidden) {
    if (e.key === 'Escape') { e.preventDefault(); closeFind(); return; }
    if (e.key === 'Enter') {
      e.preventDefault();
      const q = $('find-input').value.trim();
      if (state.find.results.length && state.find.query === q) jumpFindResult(state.find.index, true);
      else if (q) runFindQuery(q, true);
      return;
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (state.find.results.length) stepFind(1);
      else if ($('find-input').value.trim()) runFindQuery($('find-input').value.trim(), true);
      return;
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (state.find.results.length) stepFind(-1);
      return;
    }
  }
  if (e.key === 'Escape' && !$('find-bar').hidden) { e.preventDefault(); closeFind(); return; }
  const overlay = topOpenOverlay();
  if (overlay) {
    if (e.key === 'Escape') { e.preventDefault(); closeOverlayEl(overlay); return; }
    if (overlay.id === 'confirm-dialog') return;
  }
  const tag = (e.target?.tagName || '').toLowerCase();
  const inField = tag === 'input' || tag === 'textarea' || tag === 'select' || e.target?.isContentEditable;
  if (inField) return;
  if (e.key === 'Escape') {
    if (state.draft) { cancelDraft(); return; }
    if (!$('login-popover').hidden) { $('login-popover').hidden = true; return; }
    if (!$('user-menu').hidden) { hideUserMenu(); return; }
    if (!$('system-popover').hidden) { $('system-popover').hidden = true; return; }
    if (state.editingMarkdown) { state.editingMarkdown = false; renderStage(); return; }
    stepBack();
    return;
  }
  if (e.key === 'n' || e.key === 'N') {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    e.preventDefault();
    startDraft(0, 0);
    return;
  }
  if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey) {
    e.preventDefault();
    openFind();
    return;
  }
  if (e.key === '+' || e.key === '=') { e.preventDefault(); scene.zoomBy(1.25); schedulePresenceSend(); return; }
  if (e.key === '-' || e.key === '_') { e.preventDefault(); scene.zoomBy(0.8); schedulePresenceSend(); return; }
  if (e.key === '0') { e.preventDefault(); scene.fitOverview(); return; }
  if (['ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight'].includes(e.key)) {
    e.preventDefault();
    handleArrowKeys(e);
  } else if (e.key === 'Enter') {
    if (state.focusId) { e.preventDefault(); state.stageOpen = true; renderStage(); }
  } else if (e.key === 'Backspace') {
    e.preventDefault();
    stepBack();
  } else if (e.key === '?') {
    e.preventDefault();
    openPalette();
  }
}

function handleArrowKeys(e) {
  localInput();
  let id = state.focusId || state.selectedId;
  if (!id || !state.nodes.has(id)) {
    if (state.roots.length) {
      focusNode(state.roots[0].id, { openStage: false, push: true });
      return;
    }
    return;
  }
  const node = state.nodes.get(id);
  const siblings = node.parent_id && node.parent_id !== ZERO_UUID ? getChildren(node.parent_id) : state.roots;
  const idx = siblings.findIndex((s) => s.id === id);
  if (e.altKey) {
    if (e.key === 'ArrowLeft') reorderNode(id, -1);
    else if (e.key === 'ArrowRight') reorderNode(id, 1);
    else if (e.key === 'ArrowUp') moveUpLevel(id);
    else if (e.key === 'ArrowDown') moveUnderNextSibling(id);
    return;
  }
  if (e.key === 'ArrowRight') {
    const kids = getChildren(id);
    if (kids.length) {
      if (!state.open.has(id)) { toggleOpen(id); return; }
      focusNode(kids[0].id, { openStage: false, push: true });
    }
  } else if (e.key === 'ArrowLeft') {
    if (node.parent_id && node.parent_id !== ZERO_UUID && state.nodes.has(node.parent_id)) focusNode(node.parent_id, { openStage: false, push: true });
    else clearFocus();
  } else if (e.key === 'ArrowDown') {
    if (idx >= 0 && idx + 1 < siblings.length) focusNode(siblings[idx + 1].id, { openStage: false, push: true });
  } else if (e.key === 'ArrowUp') {
    if (idx > 0) focusNode(siblings[idx - 1].id, { openStage: false, push: true });
    else if (node.parent_id && node.parent_id !== ZERO_UUID && state.nodes.has(node.parent_id)) focusNode(node.parent_id, { openStage: false, push: true });
  }
}

// ---------- crew / tier ----------

function tierLabel() {
  if (state.qualityPref === 'auto') {
    return `Auto (${state.effectiveTier === 'balanced' ? 'Balanced' : state.effectiveTier === 'cinematic' ? 'Cinematic' : 'Lite'})`;
  }
  return state.qualityPref.charAt(0).toUpperCase() + state.qualityPref.slice(1);
}

function applyQuality() {
  let effective = state.qualityPref;
  let auto = false;
  if (state.qualityPref === 'auto') {
    effective = 'lite';
    auto = true;
  }
  state.effectiveTier = effective;
  scene.setQuality(effective, auto);
  const btn = $('btn-tier');
  if (btn) btn.textContent = tierLabel();
}

function cycleTier() {
  const order = ['auto', 'lite', 'balanced', 'cinematic'];
  const idx = order.indexOf(state.qualityPref);
  state.qualityPref = order[(idx + 1) % order.length];
  storeSet('mindstore.tier', state.qualityPref);
  applyQuality();
  toast('Qualität: ' + tierLabel(), { type: 'info', timeout: 2000 });
}

function onAutoTier(tier) {
  state.effectiveTier = tier;
  scene.setQuality(tier, true);
  const btn = $('btn-tier');
  if (btn) btn.textContent = tierLabel();
}

function toggleCrew() {
  state.showCrew = !state.showCrew;
  storeSet('mindstore.crew', state.showCrew ? '1' : '0');
  applyCrew();
}

function applyCrew() {
  $('crew-layer').classList.toggle('off', !state.showCrew);
  $('btn-crew').setAttribute('aria-pressed', state.showCrew ? 'true' : 'false');
  $('crew-atlas').hidden = !state.agentEnabled || !state.showCrew;
  $('empty-orbit').hidden = !state.showCrew;
  const miniOrbit = $('minimap-orbit');
  if (miniOrbit) miniOrbit.hidden = !state.showCrew;
  $('empty-state').classList.toggle('crew-off', !state.showCrew);
}

// ---------- bind events / boot ----------

function bindEvents() {
  $('space-select').addEventListener('change', async (e) => {
    const sp = e.target.value;
    if (!sp || sp === state.spaceId) return;
    await switchSpace(sp);
  });
  $('btn-search').addEventListener('click', openPalette);
  $('btn-atlas').addEventListener('click', openAtlas);
  $('btn-ask').addEventListener('click', openAsk);
  $('btn-trash').addEventListener('click', openTrash);
  $('btn-crew').addEventListener('click', toggleCrew);
  $('btn-tier').addEventListener('click', cycleTier);
  $('btn-theme').addEventListener('click', cycleTheme);
  $('login-close').addEventListener('click', () => { $('login-popover').hidden = true; });
  $('login-btn').addEventListener('click', (e) => {
    if ($('login-btn').getAttribute('aria-disabled') === 'true') e.preventDefault();
  });
  document.addEventListener('click', (e) => {
    if (!e.target.closest('.popover') && !e.target.closest('.auth-corner')) {
      $('login-popover').hidden = true;
      $('user-menu').hidden = true;
      $('system-popover').hidden = true;
    }
  });
  $('stage-close').addEventListener('click', closeStage);
  $('stage-back').addEventListener('click', stepBack);
  $('stage-delete').addEventListener('click', () => { if (state.focusId) deleteNode(state.focusId); });
  $('stage-copy').addEventListener('click', async () => {
    if (!state.focusId) return;
    const ids = [...state.open].filter((id) => state.nodes.has(id));
    const url = `${location.origin}/s/${state.spaceId}/n/${state.focusId}` + (ids.length ? '?open=' + ids.join(',') : '');
    try {
      await navigator.clipboard.writeText(url);
      toast('Tieflink kopiert', { type: 'success', timeout: 2200 });
    } catch {
      toast(url, { type: 'info', timeout: 6000 });
    }
  });
  $('stage-title').addEventListener('change', (e) => { if (state.focusId) updateNodeField(state.focusId, 'title', e.target.value.trim()); });
  $('stage-subtitle').addEventListener('change', (e) => { if (state.focusId) updateNodeField(state.focusId, 'subtitle', e.target.value); });
  $('stage-title').addEventListener('keydown', (e) => { if (e.key === 'Enter') e.target.blur(); });
  $('stage-subtitle').addEventListener('keydown', (e) => { if (e.key === 'Enter') e.target.blur(); });
  $('tab-content').addEventListener('click', () => { state.stageTab = 'content'; renderStage(); });
  $('tab-inspector').addEventListener('click', () => { state.stageTab = 'inspector'; renderStage(); });

  $('find-input').addEventListener('input', (e) => runFindQuery(e.target.value.trim()));
  $('find-prev').addEventListener('click', () => stepFind(-1));
  $('find-next').addEventListener('click', () => stepFind(1));
  $('find-close').addEventListener('click', closeFind);

  $('palette-input').addEventListener('input', doPaletteSearch);
  $('palette-kind').addEventListener('change', doPaletteSearch);
  $('palette-creator').addEventListener('input', doPaletteSearch);
  $('palette-from').addEventListener('change', doPaletteSearch);
  $('palette-to').addEventListener('change', doPaletteSearch);
  $('palette').addEventListener('mousedown', (e) => { if (e.target === $('palette')) closePalette(); });

  $('atlas-close').addEventListener('click', closeAtlas);
  $('atlas').addEventListener('mousedown', (e) => { if (e.target === $('atlas')) closeAtlas(); });
  $('atlas-search').addEventListener('input', () => { state.atlasHits.clear(); renderAtlasList(); drawAtlas(); });
  $('atlas-canvas').addEventListener('click', atlasClick);

  $('trash-close').addEventListener('click', () => { $('trash-panel').hidden = true; restoreModalFocus(); });
  $('trash-panel').addEventListener('mousedown', (e) => { if (e.target === $('trash-panel')) { $('trash-panel').hidden = true; restoreModalFocus(); } });
  $('trash-empty').addEventListener('click', emptyTrash);

  $('ask-close').addEventListener('click', closeAsk);
  $('ask-panel').addEventListener('mousedown', (e) => { if (e.target === $('ask-panel')) closeAsk(); });
  $('ask-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const input = $('ask-input');
    const q = input.value.trim();
    if (!q) return;
    input.value = '';
    submitAsk(q);
  });

  $('rights-close').addEventListener('click', () => { $('rights-panel').hidden = true; restoreModalFocus(); });
  $('rights-panel').addEventListener('mousedown', (e) => { if (e.target === $('rights-panel')) { $('rights-panel').hidden = true; restoreModalFocus(); } });
  $('rights-add').addEventListener('click', addRightsRow);
  $('rights-save').addEventListener('click', saveACL);
  $('lists-close').addEventListener('click', () => { $('lists-panel').hidden = true; restoreModalFocus(); });
  $('lists-panel').addEventListener('mousedown', (e) => { if (e.target === $('lists-panel')) { $('lists-panel').hidden = true; restoreModalFocus(); } });
  $('lists-new').addEventListener('click', () => openListEditor(null));

  $('admin-close').addEventListener('click', () => { $('admin-panel').hidden = true; restoreModalFocus(); });
  $('admin-panel').addEventListener('mousedown', (e) => { if (e.target === $('admin-panel')) { $('admin-panel').hidden = true; restoreModalFocus(); } });
  $('admin-maintenance').addEventListener('click', runMaintenance);

  $('confirm-cancel').addEventListener('click', () => closeConfirm(false));
  $('confirm-ok').addEventListener('click', () => closeConfirm(true));
  $('confirm-dialog').addEventListener('mousedown', (e) => { if (e.target === $('confirm-dialog')) closeConfirm(false); });

  $('crew-nova').addEventListener('click', () => { if (state.auth.admin) openAdminPanel(); else openSystemStatus(); });
  $('crew-atlas').addEventListener('click', openAsk);
  $('empty-orbit').addEventListener('click', openAtlas);
  $('minimap-orbit')?.addEventListener('click', openAtlas);

  window.addEventListener('keydown', onKeyDown);
  window.addEventListener('popstate', () => {
    const url = parseURLState();
    if (!url) return;
    if (url.spaceId !== state.spaceId) {
      switchSpace(url.spaceId, url).catch(() => {});
      return;
    }
    applyURLState(url);
  });

  const sceneEl = $('scene');
  sceneEl.addEventListener('pointermove', (e) => {
    if (!isAuthed()) return;
    const w = scene.screenToWorld(e.clientX, e.clientY);
    state.localCursor = w;
    schedulePresenceSend();
  });

  sceneEl.addEventListener('dragover', (e) => {
    if (!e.dataTransfer) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'copy';
    const parent = parentForDrop(e.clientX, e.clientY);
    for (const [id, el] of scene.cards) el.classList.toggle('drop-target', id === parent);
    if (e.dataTransfer.types && (e.dataTransfer.types.includes('Files') || e.dataTransfer.types.includes('text/uri-list') || e.dataTransfer.types.includes('text/plain'))) {
      setDropHint(state.focusId ? 'Ablegen zum Hinzufügen' : 'Ablegen in der Wurzel');
    }
  });
  sceneEl.addEventListener('dragleave', (e) => {
    if (e.target === sceneEl) {
      for (const el of scene.cards.values()) el.classList.remove('drop-target');
      setDropHint(state.status === 'open' ? 'Verbunden' : 'Bereit');
    }
  });
  sceneEl.addEventListener('drop', async (e) => {
    e.preventDefault();
    for (const el of scene.cards.values()) el.classList.remove('drop-target');
    setDropHint(state.status === 'open' ? 'Verbunden' : 'Bereit');
    if (!e.dataTransfer) return;
    const parent = parentForDrop(e.clientX, e.clientY);
    const files = [...(e.dataTransfer.files || [])];
    if (files.length) {
      if (!isAuthed()) { openLogin('Zum Hochladen anmelden'); return; }
      await uploadFiles(files, parent);
      return;
    }
    const uri = (e.dataTransfer.getData('text/uri-list') || '').split('\n').find((l) => l && !l.startsWith('#'));
    if (uri) {
      if (!isAuthed()) { openLogin('Zum Speichern von Lesezeichen anmelden'); return; }
      await createFromURL(uri.trim(), parent);
      return;
    }
    const text = e.dataTransfer.getData('text/plain');
    if (text && text.trim()) {
      if (!isAuthed()) { openLogin('Zum Erstellen anmelden'); return; }
      await createFromText(text.trim(), parent);
    }
  });
  document.addEventListener('paste', handlePaste);
  document.addEventListener('dragover', (e) => { if (e.dataTransfer?.types?.includes('Files')) e.preventDefault(); });
  document.addEventListener('drop', (e) => { if (e.dataTransfer?.types?.includes('Files')) e.preventDefault(); });
}

function applyURLState(url) {
  if (!url) return;
  state.focusId = url.focusId && state.nodes.has(url.focusId) ? url.focusId : null;
  state.selectedId = state.focusId;
  if (url.open) {
    state.open = new Set([...url.open].filter((id) => state.nodes.has(id)));
  } else {
    state.open = new Set();
  }
  if (state.focusId) {
    addAncestorsToOpen(state.focusId);
    if (!url.open) state.open.add(state.focusId);
  }
  state.stageOpen = !!state.focusId;
  state.editingMarkdown = false;
  if (scene) {
    scene.update();
    if (scene.layoutDirty) scene.rebuildLayout();
    if (state.focusId) scene.flyToNode(state.focusId);
    else scene.fitOverview();
  }
  renderTrail();
  renderSemanticTree();
  renderStage();
  updateEmptyState();
}

async function switchSpace(spaceId, urlState = null) {
  if (!spaceId) return;
  closeFind();
  closeStage();
  if (state.rt) { state.rt.close(); state.rt = null; }
  state.editingMarkdown = false;
  state.focusId = null;
  state.open = new Set();
  state.pendingNodes.clear();
  state.mdTexts.clear();
  state.presences.clear();
  state.follow = null;
  try {
    await loadSnapshot(spaceId);
    if (urlState) applyURLState(urlState);
    else {
      const fallback = parseURLState();
      if (fallback && fallback.spaceId === spaceId) applyURLState(fallback);
      else { updateURL(true); scene?.fitOverview(); renderStage(); }
    }
    connectEvents();
    renderAllUI();
  } catch (e) {
    toast(e.message || 'Mindspace konnte nicht geladen werden', { type: 'error' });
  }
}

function renderAllUI() {
  renderSpacesSelect();
  renderTrail();
  renderSemanticTree();
  renderAuthCorner();
  renderPresence();
  renderOnline();
  renderStage();
  updateEmptyState();
  updateTrashCount();
}

function onSceneRender(cam) {
  renderPresenceForCamera();
}

function renderPresenceForCamera() {
  if (!isAuthed()) return;
  for (const [email, entry] of state.presences) {
    const p = entry.presence || {};
    const cur = presenceEls.get(email);
    if (cur && p.cursor) {
      const sp = scene.worldToScreen(p.cursor.x, p.cursor.y);
      cur.style.transform = `translate(${sp.x}px,${sp.y}px)`;
    }
    const lz = presenceEls.get(email + ':laser');
    if (lz && p.laser) {
      const sp = scene.worldToScreen(p.laser.x, p.laser.y);
      lz.style.transform = `translate(${sp.x - 14}px,${sp.y - 14}px)`;
    }
    const ring = presenceEls.get(email + ':ring');
    if (ring && p.selection && scene.layout.has(p.selection)) {
      const lp = scene.layout.get(p.selection);
      const sp = scene.worldToScreen(lp.x, lp.y);
      const sc = scene.lastCamera.scale;
      ring.style.transform = `translate(${sp.x - 110 * sc}px,${sp.y - 52 * sc}px) scale(${sc})`;
    }
  }
}

async function boot() {
  initTheme();
  state.showCrew = storeGet('mindstore.crew', '1') !== '0';
  state.qualityPref = storeGet('mindstore.tier', 'auto');
  if (!['auto', 'lite', 'balanced', 'cinematic'].includes(state.qualityPref)) state.qualityPref = 'auto';

  scene = new Scene({
    container: $('scene'),
    world: $('world'),
    canvas: $('edges'),
    minimap: $('minimap'),
    app: {
      state,
      getChildren,
      onSceneRender,
      focusNode,
      toggleOpen,
      moveNode,
      onBlankClick,
      startDraft,
      userInput: localInput,
      openLogin,
      createDragGhost,
      moveDragGhost,
      removeDragGhost,
      setDropHint,
      onAutoTier,
    },
  });
  bindEvents();
  applyCrew();
  applyQuality();

  try {
    await loadConfig();
    await loadSpaces();
    const url = parseURLState();
    let spaceId = url?.spaceId || state.cfg.default_space;
    if (!state.spaces.some((s) => s.id === spaceId)) spaceId = state.cfg.default_space;
    await loadSnapshot(spaceId);
    if (url && url.spaceId === spaceId) applyURLState(url);
    else {
      const startSpace = state.cfg.default_space;
      if (spaceId !== startSpace) { /* keep */ }
      history.replaceState({}, '', `/s/${spaceId}`);
      scene.rebuildLayout();
      if (state.nodes.size) scene.fitOverview(); else scene.snapCamera(0, 0, 1);
      renderStage();
    }
    connectEvents();
    renderAllUI();
    presenceTimer = setInterval(expirePresences, 4000);
    window.addEventListener('beforeunload', () => {
      if (state.rt) state.rt.close();
    });
    if (!isAuthed()) {
      // keep view; auth checked already in snapshot/config
    }
  } catch (e) {
    console.error(e);
    const app = $('app');
    app.prepend(makeEl('div', { class: 'glass-lite boot-error' }, makeEl('strong', { text: 'mindstore konnte nicht gestartet werden' }), makeEl('p', { text: e.message || String(e) })));
  }
}

boot();
