import { Spring, Engine } from './spring.js';

export const KIND_META = {
  0: { label: 'Knoten', icon: '◆', color: '#67e8f9' },
  1: { label: 'Lesezeichen', icon: '★', color: '#fcd34d' },
  2: { label: 'Markdown', icon: '¶', color: '#c4b5fd' },
  3: { label: 'PDF', icon: '▤', color: '#fb7185' },
  4: { label: 'Office-Dokument', icon: '▦', color: '#6ee7b7' },
};

const TIERS = {
  lite: { maxCards: 150, dpr: 1.0 },
  balanced: { maxCards: 300, dpr: 1.25 },
  cinematic: { maxCards: 600, dpr: 2.0 },
};
const CARD_W = 220;
const CARD_H = 104;
const MIN_SCALE = 0.14;
const MAX_SCALE = 2.6;

const ZERO_UUID = '00000000-0000-0000-0000-000000000000';
const clamp = (v, a, b) => Math.max(a, Math.min(b, v));

export class Scene {
  constructor({ container, world, canvas, minimap, app }) {
    this.container = container;
    this.world = world;
    this.canvas = canvas;
    this.ctx = canvas.getContext('2d');
    this.minimap = minimap;
    this.minimapCtx = minimap ? minimap.getContext('2d') : null;
    this.app = app;

    this.cam = {
      x: new Spring(0, 0.9, 700),
      y: new Spring(0, 0.9, 700),
      scale: new Spring(1, 0.9, 700),
      arc: new Spring(0, 0.9, 700),
    };
    this.arcDir = { x: 0, y: -1 };
    this.engine = new Engine(() => this.render(), (dt, active) => this.measureFrame(dt, active));
    for (const k of Object.keys(this.cam)) this.engine.add(this.cam[k]);

    this.layout = new Map();
    this.layoutDirty = true;
    this.cards = new Map();
    this.pops = new Map();
    this.rootOffsets = new Map();
    this.lastVisible = new Set();
    this.hoverId = null;
    this.dragging = null;
    this.pointers = new Map();
    this.pan = null;
    this.pinch = null;
    this.suppressClickUntil = 0;
    this.lastCamera = { x: 0, y: 0, scale: 1 };
    this.minimapBounds = null;
    this.tier = 'lite';
    this.autoTier = true;
    this.dpr = 1;
    this.frameTimes = [];
    this.frameWindowStart = 0;
    this.promoteCooldown = 0;
    this.lastMinimapDraw = 0;

    this.attachEvents();
    this.resize();
    window.addEventListener('resize', () => this.resize());
  }

  get state() { return this.app.state; }

  setQuality(tier, auto) {
    this.tier = TIERS[tier] ? tier : 'lite';
    this.autoTier = !!auto;
    this.dprCap = TIERS[this.tier].dpr;
    this.maxCards = TIERS[this.tier].maxCards;
    this.frameTimes = [];
    this.frameWindowStart = performance.now();
    this.resize();
    this.engine.kick();
  }

  measureFrame(dt, active) {
    if (!this.autoTier || this.engine.reduced || !active) return;
    const now = performance.now();
    const ms = dt * 1000;
    if (!this.frameWindowStart) this.frameWindowStart = now;
    this.frameTimes.push(ms);
    while (this.frameTimes.length && now - this.frameWindowStart > 2000) {
      this.frameTimes.shift();
    }
    if (this.tier === 'lite') {
      if (this.frameTimes.length >= 45 && now - this.frameWindowStart >= 1600 && now > this.promoteCooldown) {
        const sorted = [...this.frameTimes].sort((a, b) => a - b);
        const p95 = sorted[Math.floor(sorted.length * 0.95)] || 0;
        if (p95 <= 18) {
          this.promoteCooldown = now + 8000;
          this.app.onAutoTier('balanced');
        }
      }
    } else if (this.tier === 'balanced') {
      if (ms > 34) {
        this.frameTimes = [];
        this.frameWindowStart = now;
        this.app.onAutoTier('lite');
      }
    }
  }

  resize() {
    const dpr = Math.min(window.devicePixelRatio || 1, this.dprCap || 1);
    this.dpr = dpr;
    this.vw = window.innerWidth;
    this.vh = window.innerHeight;
    this.canvas.width = Math.round(this.vw * dpr);
    this.canvas.height = Math.round(this.vh * dpr);
    this.canvas.style.width = this.vw + 'px';
    this.canvas.style.height = this.vh + 'px';
    this.engine.kick();
  }

  update() {
    this.layoutDirty = true;
    this.engine.kick();
  }

  computeLayout(allOpen = false) {
    const placed = new Map();
    const nodes = this.state.nodes;
    const roots = this.state.roots;
    const childrenMap = this.state.children;
    const open = this.state.open;
    const rootPositions = new Map();
    const n = roots.length;
    roots.forEach((r, i) => {
      if (n === 1) {
        rootPositions.set(r.id, { x: 0, y: 0 });
      } else {
        const angle = (i / n) * Math.PI * 2 - Math.PI / 2;
        const radius = 420 + Math.min(300, n * 5);
        rootPositions.set(r.id, { x: Math.cos(angle) * radius, y: Math.sin(angle) * radius * 0.62 });
      }
    });
    const childrenOf = (node) => {
      const list = childrenMap.get(node.id);
      if (list) return list;
      const fallback = [];
      for (const n2 of nodes.values()) if (n2.parent_id === node.id) fallback.push(n2);
      fallback.sort((a, b) => a.pos - b.pos);
      return fallback;
    };
    const place = (node, x, y, depth) => {
      placed.set(node.id, { node, x, y, depth });
      const kids = childrenOf(node);
      if (!kids.length) return;
      const expanded = allOpen || open.has(node.id);
      if (!expanded) return;
      const count = kids.length;
      const baseAngle = Math.hypot(x, y) > 36 ? Math.atan2(y, x) : -Math.PI / 2;
      const full = count > 6;
      const spread = full ? Math.PI * 2 : Math.min(Math.PI * 1.5, Math.max(0.65, count * 0.58));
      const radius = 248 + Math.min(depth, 5) * 30 + Math.max(0, count - 4) * 10;
      kids.forEach((k, i) => {
        let a;
        if (full) a = baseAngle + (i / count) * Math.PI * 2;
        else if (count === 1) a = baseAngle;
        else a = baseAngle - spread / 2 + (i / (count - 1)) * spread;
        const kx = x + Math.cos(a) * radius;
        const ky = y + Math.sin(a) * radius * 0.86;
        place(k, kx, ky, depth + 1);
      });
    };
    for (const r of roots) {
      const p = rootPositions.get(r.id);
      place(r, p.x, p.y, 1);
    }
    return placed;
  }

  rebuildLayout() {
    this.layout = this.computeLayout(false);
    const bounds = { minX: 0, maxX: 0, minY: 0, maxY: 0 };
    for (const p of this.layout.values()) {
      if (p.x < bounds.minX) bounds.minX = p.x;
      if (p.x > bounds.maxX) bounds.maxX = p.x;
      if (p.y < bounds.minY) bounds.minY = p.y;
      if (p.y > bounds.maxY) bounds.maxY = p.y;
    }
    this.bounds = bounds;
    this.layoutDirty = false;
  }

  fullLayout() {
    return this.computeLayout(true);
  }

  worldToScreen(x, y) {
    const cx = this.lastCamera.x;
    const cy = this.lastCamera.y;
    const s = this.lastCamera.scale;
    return { x: (x - cx) * s + this.vw / 2, y: (y - cy) * s + this.vh / 2 };
  }

  screenToWorld(sx, sy) {
    const cx = this.lastCamera.x;
    const cy = this.lastCamera.y;
    const s = this.lastCamera.scale;
    return { x: cx + (sx - this.vw / 2) / s, y: cy + (sy - this.vh / 2) / s };
  }

  cameraCenter() {
    return {
      x: this.cam.x.value + this.arcDir.x * this.cam.arc.value,
      y: this.cam.y.value + this.arcDir.y * this.cam.arc.value,
      scale: this.cam.scale.value,
    };
  }

  snapCamera(x, y, scale) {
    this.cam.x.snap(x);
    this.cam.y.snap(y);
    this.cam.scale.snap(scale);
    this.cam.arc.snap(0);
    this.engine.kick();
  }

  flyToNode(id, opts = {}) {
    if (this.layoutDirty) this.rebuildLayout();
    const p = this.layout.get(id);
    if (!p) return;
    const zoom = clamp(opts.zoom || 1, MIN_SCALE, MAX_SCALE);
    const snap = this.engine.reduced;
    const fromX = this.cam.x.value;
    const fromY = this.cam.y.value;
    if (!snap && opts.arc !== false) {
      const dx = p.x - fromX;
      const dy = p.y - fromY;
      const len = Math.hypot(dx, dy);
      if (len > 10) {
        this.arcDir = { x: -dy / len, y: dx / len };
        this.cam.arc.snap(clamp(len * 0.035, 18, 90));
        this.cam.arc.setTarget(0);
      }
    }
    let targetX = p.x;
    if (opts.stage && this.vw > 860) {
      targetX += Math.min(460, this.vw * 0.34) / 2 / zoom;
    }
    this.cam.x.setTarget(targetX, snap);
    this.cam.y.setTarget(p.y, snap);
    this.cam.scale.setTarget(zoom, snap);
    if (opts.push !== false) this.pushOtherRoots(id);
    this.engine.kick();
  }

  flyToWorld(x, y, scale = 1) {
    const snap = this.engine.reduced;
    this.cam.x.setTarget(x, snap);
    this.cam.y.setTarget(y, snap);
    this.cam.scale.setTarget(clamp(scale, MIN_SCALE, MAX_SCALE), snap);
    this.engine.kick();
  }

  pushOtherRoots(focusId) {
    if (this.engine.reduced) return;
    if (this.layoutDirty) this.rebuildLayout();
    let rootId = focusId;
    let guard = 0;
    while (guard++ < 300) {
      const n = this.state.nodes.get(rootId);
      if (!n || !n.parent_id || n.parent_id === '00000000-0000-0000-0000-000000000000') break;
      rootId = n.parent_id;
    }
    for (const r of this.state.roots) {
      if (r.id === rootId) continue;
      const p = this.layout.get(r.id);
      if (!p) continue;
      const dist = Math.hypot(p.x, p.y) || 1;
      const strength = clamp(5500 / (dist + 500), 1.2, 8) * 14;
      let off = this.rootOffsets.get(r.id);
      if (!off) {
        off = { x: new Spring(0, 0.8, 380), y: new Spring(0, 0.8, 380) };
        this.rootOffsets.set(r.id, off);
        this.engine.add(off.x);
        this.engine.add(off.y);
      }
      const ux = p.x / dist;
      const uy = p.y / dist;
      off.x.setTarget(0);
      off.y.setTarget(0);
      off.x.impulse(ux * strength);
      off.y.impulse(uy * strength);
    }
  }

  zoomBy(factor, clientX = this.vw / 2, clientY = this.vh / 2) {
    const cam = this.cameraCenter();
    const newScale = clamp(cam.scale * factor, MIN_SCALE, MAX_SCALE);
    const wx = cam.x + (clientX - this.vw / 2) / cam.scale;
    const wy = cam.y + (clientY - this.vh / 2) / cam.scale;
    const nx = wx - (clientX - this.vw / 2) / newScale;
    const ny = wy - (clientY - this.vh / 2) / newScale;
    this.flyToWorld(nx, ny, newScale);
  }

  fitOverview() {
    if (this.layoutDirty) this.rebuildLayout();
    const b = this.bounds;
    if (!b || this.layout.size === 0) {
      this.flyToWorld(0, 0, 1);
      return;
    }
    const padX = 420;
    const padY = 360;
    const w = Math.max(600, b.maxX - b.minX + padX);
    const h = Math.max(400, b.maxY - b.minY + padY);
    const scale = clamp(Math.min(this.vw / w, this.vh / h), MIN_SCALE, 1.0);
    const cx = (b.minX + b.maxX) / 2;
    const cy = (b.minY + b.maxY) / 2;
    this.flyToWorld(cx, cy, scale);
  }

  createCard(node) {
    const el = document.createElement('div');
    el.className = 'node-card';
    el.dataset.id = node.id;
    el.tabIndex = -1;
    el.setAttribute('role', 'button');
    const head = document.createElement('div');
    head.className = 'card-head';
    const icon = document.createElement('span');
    icon.className = 'kind-icon';
    icon.textContent = (KIND_META[node.kind] || KIND_META[0]).icon;
    const fav = document.createElement('img');
    fav.className = 'card-favicon';
    fav.alt = '';
    fav.loading = 'lazy';
    fav.decoding = 'async';
    fav.hidden = true;
    fav.addEventListener('error', () => {
      fav.hidden = true;
      el.classList.remove('has-favicon');
    });
    const title = document.createElement('div');
    title.className = 'card-title';
    head.append(icon, fav, title);
    const sub = document.createElement('div');
    sub.className = 'card-sub';
    const foot = document.createElement('div');
    foot.className = 'card-foot';
    const time = document.createElement('span');
    time.className = 'card-time';
    const pend = document.createElement('span');
    pend.className = 'card-pending';
    pend.hidden = true;
    foot.append(time, pend);
    const orbit = document.createElement('div');
    orbit.className = 'orbit';
    const expand = document.createElement('button');
    expand.type = 'button';
    expand.className = 'expand-btn';
    expand.setAttribute('aria-label', 'Kinder ein- oder ausklappen');
    el.append(head, sub, foot, orbit, expand);
    return el;
  }

  updateCard(el, node) {
    const sig = `${node.updated_at}|${node.title}|${node.subtitle}|${node.kind}|${node.pos}|${node.child_count}|${node.bookmark?.url || ''}|${node.bookmark?.favicon_hash || ''}`;
    if (el._sig === sig) return;
    el._sig = sig;
    el.dataset.kind = String(node.kind);
    const meta = KIND_META[node.kind] || KIND_META[0];
    el.querySelector('.kind-icon').textContent = meta.icon;
    const favHash = node.bookmark?.favicon_hash && !/^0+$/.test(node.bookmark.favicon_hash) ? node.bookmark.favicon_hash : '';
    const favEl = el.querySelector('.card-favicon');
    if (favEl) {
      if (favHash) {
        const favSrc = `/api/v1/s/${this.state.spaceId}/nodes/${node.id}/favicon?v=${favHash.slice(0, 12)}`;
        if (favEl.dataset.src !== favSrc) { favEl.dataset.src = favSrc; favEl.src = favSrc; }
        favEl.hidden = false;
      } else {
        favEl.hidden = true;
        favEl.removeAttribute('src');
        delete favEl.dataset.src;
      }
    }
    el.classList.toggle('has-favicon', !!favHash);
    el.querySelector('.card-title').textContent = node.title || 'Unbenannt';
    const sub = el.querySelector('.card-sub');
    sub.textContent = node.subtitle || (node.bookmark?.url ? node.bookmark.url : '');
    sub.hidden = !sub.textContent;
    const t = node.updated_at ? new Date(node.updated_at) : null;
    el.querySelector('.card-time').textContent = t && !isNaN(t) ? meta.label + ' · ' + formatShortTime(t) : meta.label;
    el.setAttribute('aria-label', `${meta.label}: ${node.title}`);
  }

  updateOrbit(el, node, open) {
    const orbit = el.querySelector('.orbit');
    const expand = el.querySelector('.expand-btn');
    const count = node.child_count || 0;
    expand.hidden = count === 0;
    expand.textContent = open ? '−' : '+';
    expand.setAttribute('aria-expanded', open ? 'true' : 'false');
    const sig = `${count}|${open}`;
    if (orbit._sig === sig) return;
    orbit._sig = sig;
    orbit.replaceChildren();
    if (!count || open) return;
    const shown = Math.min(count, 12);
    const radius = 74 + (node.kind === 0 ? 6 : 4);
    for (let i = 0; i < shown; i++) {
      const a = (i / Math.max(shown, 1)) * Math.PI * 2 - Math.PI / 2;
      const dot = document.createElement('span');
      dot.className = 'orbit-dot';
      dot.style.transform = `translate(${Math.cos(a) * radius}px, ${Math.sin(a) * radius}px)`;
      orbit.append(dot);
    }
    if (count > 12) {
      const badge = document.createElement('span');
      badge.className = 'orbit-count';
      badge.textContent = '+' + (count - 12);
      orbit.append(badge);
    }
  }

  render() {
    if (!this.vw) this.resize();
    if (this.layoutDirty) this.rebuildLayout();
    const cam = this.cameraCenter();
    this.lastCamera = cam;
    const vw = this.vw;
    const vh = this.vh;
    const s = cam.scale;
    const cx = cam.x;
    const cy = cam.y;
    this.world.style.transform = `translate(${vw / 2 - cx * s}px, ${vh / 2 - cy * s}px) scale(${s})`;
    const dotMode = s < 0.45;
    const focusId = this.state.focusId;
    const selectedId = this.state.selectedId;
    const pending = this.state.pendingNodes;

    const candidates = [];
    const visibleNow = new Set();
    for (const p of this.layout.values()) {
      visibleNow.add(p.node.id);
      const sx = (p.x - cx) * s + vw / 2;
      const sy = (p.y - cy) * s + vh / 2;
      if (sx < -vw * 0.35 || sx > vw * 1.35 || sy < -vh * 0.35 || sy > vh * 1.35) continue;
      let priority = 2;
      if (p.node.id === focusId) priority = 0;
      else if (p.node.id === selectedId) priority = 1;
      candidates.push({ p, sx, sy, priority, dist: Math.hypot(sx - vw / 2, sy - vh / 2) });
    }
    candidates.sort((a, b) => a.priority - b.priority || a.dist - b.dist);
    const maxCards = this.maxCards || 150;
    const chosen = candidates.slice(0, maxCards);
    const chosenIds = new Set(chosen.map((c) => c.p.node.id));

    for (const [id, el] of this.cards) {
      if (!chosenIds.has(id)) {
        el.remove();
        const pop = this.pops.get(id);
        if (pop) {
          pop.snap(1);
          this.engine.springs.delete(pop);
          this.pops.delete(id);
        }
        this.cards.delete(id);
      }
    }
    for (const c of chosen) {
      const node = c.p.node;
      let el = this.cards.get(node.id);
      if (!el) {
        el = this.createCard(node);
        this.cards.set(node.id, el);
        this.world.append(el);
      }
      this.updateCard(el, node);
      const open = this.state.open.has(node.id);
      this.updateOrbit(el, node, open);
      let pop = this.pops.get(node.id);
      if (!this.lastVisible.has(node.id)) {
        pop = new Spring(0.62, 0.6, 800);
        this.pops.set(node.id, pop);
        this.engine.add(pop);
      }
      if (!pop) pop = this.pops.get(node.id);
      if (pop) {
        pop.setTarget(1);
      }
      const popScale = this.engine.reduced ? 1 : (pop ? pop.value : 1);
      const off = this.rootOffsets.get(node.id);
      let wx = c.p.x + (off ? off.x.value : 0);
      let wy = c.p.y + (off ? off.y.value : 0);
      const hover = this.hoverId === node.id ? 1.03 : 1;
      el.style.transform = `translate(${wx - CARD_W / 2}px, ${wy - CARD_H / 2}px) scale(${popScale * hover})`;
      el.classList.toggle('dot', dotMode);
      el.classList.toggle('focused', node.id === focusId);
      el.classList.toggle('selected', node.id === selectedId);
      el.classList.toggle('pending', pending.has(node.id));
      const pendEl = el.querySelector('.card-pending');
      pendEl.hidden = !pending.has(node.id);
      pendEl.textContent = pending.has(node.id) ? 'speichert …' : '';
      el.style.display = '';
    }
    // Clean up settled root impulses.
    for (const [id, off] of this.rootOffsets) {
      if (!off.x.active && !off.y.active) {
        off.x.snap(0);
        off.y.snap(0);
        this.engine.springs.delete(off.x);
        this.engine.springs.delete(off.y);
        this.rootOffsets.delete(id);
      }
    }
    this.lastVisible = visibleNow;

    this.drawEdges(cam, dotMode, chosenIds);
    this.drawMinimap(cam);
    this.updateVignette(cam);
    this.app.onSceneRender(cam);
  }

  updateVignette(cam) {
    const v = document.getElementById('scene-vignette');
    if (!v) return;
    const speed = Math.hypot(this.cam.x.velocity, this.cam.y.velocity) + Math.abs(this.cam.scale.velocity) * 200;
    const op = clamp(speed / 5000, 0, 0.45);
    v.style.opacity = this.engine.reduced ? '0' : op.toFixed(3);
  }

  drawEdges(cam, dotMode, chosenIds) {
    const ctx = this.ctx;
    const dpr = this.dpr;
    const vw = this.vw;
    const vh = this.vh;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, vw, vh);
    const speed = Math.hypot(this.cam.x.velocity, this.cam.y.velocity);
    const fast = speed > 1800;
    const s = cam.scale;
    const alphaBase = fast ? 0.2 : (dotMode ? 0.24 : 0.5);
    ctx.lineWidth = fast ? 0.6 : Math.max(0.8, Math.min(2, 1.15 / s));
    const open = this.state.open;
    ctx.lineCap = 'round';
    for (const p of this.layout.values()) {
      const node = p.node;
      if (!node.parent_id || node.parent_id === '00000000-0000-0000-0000-000000000000') continue;
      const parent = this.layout.get(node.parent_id);
      if (!parent || !open.has(node.parent_id)) continue;
      const a = this.worldToScreenWith(p.x, p.y, cam);
      const b = this.worldToScreenWith(parent.x, parent.y, cam);
      if ((a.x < -100 && b.x < -100) || (a.x > vw + 100 && b.x > vw + 100) || (a.y < -100 && b.y < -100) || (a.y > vh + 100 && b.y > vh + 100)) continue;
      const meta = KIND_META[node.kind] || KIND_META[0];
      ctx.strokeStyle = hexAlpha(meta.color, alphaBase);
      ctx.beginPath();
      ctx.moveTo(a.x, a.y);
      ctx.lineTo(b.x, b.y);
      ctx.stroke();
    }
    for (const p of this.layout.values()) {
      const id = p.node.id;
      if (chosenIds.has(id)) continue;
      const pt = this.worldToScreenWith(p.x, p.y, cam);
      if (pt.x < -20 || pt.x > vw + 20 || pt.y < -20 || pt.y > vh + 20) continue;
      const meta = KIND_META[p.node.kind] || KIND_META[0];
      ctx.fillStyle = hexAlpha(meta.color, 0.85);
      const r = clamp(6 * s + 2, 2.5, 9);
      ctx.beginPath();
      ctx.arc(pt.x, pt.y, r, 0, Math.PI * 2);
      ctx.fill();
    }
  }

  worldToScreenWith(x, y, cam) {
    return { x: (x - cam.x) * cam.scale + this.vw / 2, y: (y - cam.y) * cam.scale + this.vh / 2 };
  }

  drawMinimap(cam) {
    if (!this.minimapCtx || !this.bounds) return;
    const now = performance.now();
    if (now - this.lastMinimapDraw < 70) return;
    this.lastMinimapDraw = now;
    const ctx = this.minimapCtx;
    const w = this.minimap.width;
    const h = this.minimap.height;
    ctx.clearRect(0, 0, w, h);
    const b = this.bounds;
    const pad = 80;
    const minX = b.minX - pad, maxX = b.maxX + pad;
    const minY = b.minY - pad, maxY = b.maxY + pad;
    const bw = Math.max(1, maxX - minX), bh = Math.max(1, maxY - minY);
    this.minimapBounds = { minX, minY, maxX, maxY };
    const sx = (x) => ((x - minX) / bw) * w;
    const sy = (y) => ((y - minY) / bh) * h;
    ctx.fillStyle = 'rgba(8,10,24,.6)';
    ctx.fillRect(0, 0, w, h);
    for (const p of this.layout.values()) {
      const meta = KIND_META[p.node.kind] || KIND_META[0];
      ctx.fillStyle = hexAlpha(meta.color, 0.7);
      ctx.beginPath();
      ctx.arc(sx(p.x), sy(p.y), 1.8, 0, Math.PI * 2);
      ctx.fill();
    }
    if (cam) {
      const tl = { x: cam.x - (this.vw / 2) / cam.scale, y: cam.y - (this.vh / 2) / cam.scale };
      const br = { x: cam.x + (this.vw / 2) / cam.scale, y: cam.y + (this.vh / 2) / cam.scale };
      ctx.strokeStyle = 'rgba(240,171,252,.75)';
      ctx.lineWidth = 1;
      ctx.strokeRect(sx(tl.x), sy(tl.y), Math.max(2, sx(br.x) - sx(tl.x)), Math.max(2, sy(br.y) - sy(tl.y)));
    }
  }

  attachEvents() {
    const c = this.container;
    c.addEventListener('pointerdown', (e) => this.onPointerDown(e));
    c.addEventListener('pointermove', (e) => this.onPointerMove(e));
    c.addEventListener('pointerup', (e) => this.onPointerUp(e));
    c.addEventListener('pointercancel', (e) => this.onPointerUp(e));
    c.addEventListener('click', (e) => this.onClick(e));
    c.addEventListener('dblclick', (e) => this.onDblClick(e));
    c.addEventListener('wheel', (e) => this.onWheel(e), { passive: false });
    c.addEventListener('contextmenu', (e) => e.preventDefault());
    if (this.minimap) {
      this.minimap.addEventListener('click', (e) => {
        const rect = this.minimap.getBoundingClientRect();
        const px = (e.clientX - rect.left) / rect.width;
        const py = (e.clientY - rect.top) / rect.height;
        const b = this.minimapBounds;
        if (!b) return;
        const wx = b.minX + px * (b.maxX - b.minX);
        const wy = b.minY + py * (b.maxY - b.minY);
        this.app.userInput();
        this.flyToWorld(wx, wy, this.cam.scale.value);
      });
    }
  }

  onPointerDown(e) {
    if (e.button !== 0 && e.pointerType === 'mouse') return;
    if (e.target.closest('input, textarea, select, a, button, .draft-card')) return;
    this.app.userInput();
    this.clickCandidate = null;
    this.pointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (this.pointers.size === 2) {
      this.pan = null;
      this.dragging = null;
      const pts = [...this.pointers.values()];
      this.pinch = {
        dist: Math.hypot(pts[0].x - pts[1].x, pts[0].y - pts[1].y) || 1,
        midX: (pts[0].x + pts[1].x) / 2,
        midY: (pts[0].y + pts[1].y) / 2,
        scale: this.cam.scale.value,
        camX: this.cam.x.value,
        camY: this.cam.y.value,
      };
      return;
    }
    const card = e.target.closest('.node-card');
    if (card) {
      this.clickCandidate = { id: card.dataset.id, time: performance.now() };
      const drag = {
        id: card.dataset.id,
        startX: e.clientX,
        startY: e.clientY,
        moved: false,
        pointerId: e.pointerId,
      };
      this.dragging = drag;
      const dn = this.state.nodes.get(card.dataset.id);
      if (dn) {
        const sibs = dn.parent_id && dn.parent_id !== ZERO_UUID ? this.app.getChildren(dn.parent_id) : this.state.roots;
        let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity, have = false;
        for (const sib of sibs) {
          const lp = this.layout.get(sib.id);
          if (!lp) continue;
          have = true;
          minX = Math.min(minX, lp.x); maxX = Math.max(maxX, lp.x);
          minY = Math.min(minY, lp.y); maxY = Math.max(maxY, lp.y);
        }
        if (have) {
          drag.axis = (maxX - minX) > 1 ? 'x' : 'y';
          if (drag.axis === 'x') {
            const a = this.layout.get(sibs[0].id), b = this.layout.get(sibs[sibs.length - 1].id);
            if (a && b) {
              const midX = (a.x + b.x) / 2;
              const p1 = this.worldToScreen(a.x, a.y), p2 = this.worldToScreen(b.x, b.y);
              drag.gsx = p1.x + (p2.x - p1.x) * ((midX - a.x) / (b.x - a.x || 1));
              drag.gsy = p1.y;
            }
          } else {
            const a = this.layout.get(sibs[0].id), b = this.layout.get(sibs[sibs.length - 1].id);
            if (a && b) {
              const midY = (a.y + b.y) / 2;
              const p1 = this.worldToScreen(a.x, a.y), p2 = this.worldToScreen(b.x, b.y);
              drag.gsy = p1.y + (p2.y - p1.y) * ((midY - a.y) / (b.y - a.y || 1));
              drag.gsx = p1.x;
            }
          }
        }
      }
      return;
    }
    try { this.container.setPointerCapture(e.pointerId); } catch { /* ignore */ }
    this.pan = {
      startX: e.clientX,
      startY: e.clientY,
      camX: this.cam.x.value,
      camY: this.cam.y.value,
      lastX: e.clientX,
      lastY: e.clientY,
      lastT: performance.now(),
      vx: 0,
      vy: 0,
    };
  }

  onPointerMove(e) {
    if (this.pointers.has(e.pointerId)) {
      this.pointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
    }
    if (!this.pointers.has(e.pointerId)) {
      // Hover tracking only.
      const card = e.target.closest ? e.target.closest('.node-card') : null;
      const id = card ? card.dataset.id : null;
      if (id !== this.hoverId) {
        this.hoverId = id;
        this.engine.kick();
      }
      return;
    }
    if (this.pinch && this.pointers.size >= 2) {
      const pts = [...this.pointers.values()];
      const dist = Math.hypot(pts[0].x - pts[1].x, pts[0].y - pts[1].y) || 1;
      const midX = (pts[0].x + pts[1].x) / 2;
      const midY = (pts[0].y + pts[1].y) / 2;
      const newScale = clamp(this.pinch.scale * (dist / this.pinch.dist), MIN_SCALE, MAX_SCALE);
      const wx = this.pinch.camX + (this.pinch.midX - this.vw / 2) / this.pinch.scale;
      const wy = this.pinch.camY + (this.pinch.midY - this.vh / 2) / this.pinch.scale;
      const nx = wx - (midX - this.vw / 2) / newScale;
      const ny = wy - (midY - this.vh / 2) / newScale;
      this.cam.x.snap(nx);
      this.cam.y.snap(ny);
      this.cam.scale.snap(newScale);
      this.engine.kick();
      return;
    }
    const drag = this.dragging;
    if (drag && drag.pointerId === e.pointerId) {
      if (!drag.moved && Math.hypot(e.clientX - drag.startX, e.clientY - drag.startY) > 6) {
        drag.moved = true;
        this.clickCandidate = null;
        try { this.container.setPointerCapture(e.pointerId); } catch { /* ignore */ }
        this.container.classList.add('dragging');
        if (!this.app.state.auth.authenticated) {
          this.app.openLogin('Zum Verschieben anmelden');
          drag.moved = false;
          this.dragging = null;
          return;
        }
        const el = this.cards.get(drag.id);
        if (el) el.classList.add('pending');
        const wp = this.layout.get(drag.id);
        if (wp) {
          this.app.createDragGhost(wp.node.title, e.clientX, e.clientY);
        }
      }
      if (drag.moved) {
        this.app.moveDragGhost(e.clientX, e.clientY);
        const target = document.elementFromPoint(e.clientX, e.clientY);
        const card = target && target.closest ? target.closest('.node-card') : null;
        const tid = card ? card.dataset.id : null;
        for (const [id, el] of this.cards) {
          el.classList.toggle('drop-target', !!tid && id === tid && id !== drag.id);
        }
        this.app.setDropHint(tid && tid !== drag.id ? 'Als Ziel: ' + (this.state.nodes.get(tid)?.title || '') : 'In die Wurzel');
      }
      return;
    }
    const pan = this.pan;
    if (pan) {
      const now = performance.now();
      const dt = Math.max(1, now - pan.lastT);
      const dx = e.clientX - pan.startX;
      const dy = e.clientY - pan.startY;
      pan.vx = ((e.clientX - pan.lastX) / dt) * 1000;
      pan.vy = ((e.clientY - pan.lastY) / dt) * 1000;
      pan.lastX = e.clientX;
      pan.lastY = e.clientY;
      pan.lastT = now;
      const s = this.cam.scale.value;
      this.cam.x.snap(pan.camX - dx / s);
      this.cam.y.snap(pan.camY - dy / s);
      this.engine.kick();
    }
  }

  onPointerUp(e) {
    this.pointers.delete(e.pointerId);
    if (this.pointers.size < 2) this.pinch = null;
    const drag = this.dragging;
    if (drag && drag.pointerId === e.pointerId) {
      this.dragging = null;
      this.container.classList.remove('dragging');
      for (const el of this.cards.values()) el.classList.remove('drop-target');
      this.app.removeDragGhost();
      if (drag.moved) {
        this.suppressClickUntil = performance.now() + 260;
        const target = document.elementFromPoint(e.clientX, e.clientY);
        const card = target && target.closest ? target.closest('.node-card') : null;
        const tid = card ? card.dataset.id : null;
        const node = this.state.nodes.get(drag.id);
        if (!node) return;
        if (tid && tid !== drag.id) {
          const tnode = this.state.nodes.get(tid);
          if (tnode && tnode.parent_id === node.parent_id) {
            const tp = this.layout.get(tid);
            let before;
            if (drag.gsx != null && drag.gsy != null) {
              before = drag.axis === 'y' ? e.clientY < drag.gsy : e.clientX < drag.gsx;
            } else {
              const sp2 = tp ? this.worldToScreen(tp.x, tp.y) : { x: e.clientX, y: e.clientY };
              before = e.clientX < sp2.x || e.clientY < sp2.y;
            }
            this.app.moveNode(drag.id, tnode.parent_id, before ? tnode.pos : tnode.pos + 1);
          } else {
            this.app.moveNode(drag.id, tid, 0);
          }
        } else {
          this.app.moveNode(drag.id, '', 0);
        }
      }
      return;
    }
    const pan = this.pan;
    if (pan && this.pointers.size === 0) {
      this.pan = null;
      if (!this.engine.reduced) {
        this.cam.x.setTarget(this.cam.x.value);
        this.cam.y.setTarget(this.cam.y.value);
        this.cam.x.impulse(clamp(pan.vx, -2400, 2400) * 0.55);
        this.cam.y.impulse(clamp(pan.vy, -2400, 2400) * 0.55);
        this.engine.kick();
      }
    }
  }

  onClick(e) {
    if (performance.now() < this.suppressClickUntil) return;
    const expand = e.target.closest('.expand-btn');
    if (expand) {
      e.stopPropagation();
      const card = expand.closest('.node-card');
      if (card) this.app.toggleOpen(card.dataset.id);
      return;
    }
    const card = e.target.closest('.node-card');
    if (card) {
      this.app.focusNode(card.dataset.id, { openStage: true });
      return;
    }
    const cc = this.clickCandidate;
    this.clickCandidate = null;
    if (cc && performance.now() - cc.time < 500) {
      if (this.state.nodes.has(cc.id)) this.app.focusNode(cc.id, { openStage: true });
      return;
    }
    if (!e.target.closest('.empty-state')) {
      this.app.onBlankClick();
    }
  }

  onDblClick(e) {
    if (e.target.closest('.node-card, .empty-state button')) return;
    const world = this.screenToWorld(e.clientX, e.clientY);
    this.app.startDraft(world.x, world.y);
  }

  onWheel(e) {
    e.preventDefault();
    this.app.userInput();
    if (e.ctrlKey || e.metaKey) {
      const factor = Math.exp(-e.deltaY * 0.0025);
      this.zoomBy(factor, e.clientX, e.clientY);
    } else {
      const s = this.cam.scale.value;
      const nx = this.cam.x.value + (e.deltaX || 0) / s;
      const ny = this.cam.y.value + (e.deltaY || 0) / s;
      this.cam.x.snap(nx);
      this.cam.y.snap(ny);
      this.engine.kick();
    }
  }
}

export function formatShortTime(t) {
  const d = t instanceof Date ? t : new Date(t);
  if (isNaN(d)) return '';
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  if (sameDay) return d.toLocaleTimeString('de-DE', { hour: '2-digit', minute: '2-digit' });
  return d.toLocaleDateString('de-DE', { day: '2-digit', month: '2-digit', year: '2-digit' });
}

export function hexAlpha(hex, alpha) {
  const h = hex.replace('#', '');
  const r = parseInt(h.slice(0, 2), 16);
  const g = parseInt(h.slice(2, 4), 16);
  const b = parseInt(h.slice(4, 6), 16);
  return `rgba(${r},${g},${b},${alpha})`;
}
