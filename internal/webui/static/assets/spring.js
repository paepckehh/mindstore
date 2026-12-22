// One spring engine drives all motion. Fixed 120 Hz substeps; sleeps at rest.
const SUBSTEP = 1 / 120;
const EPS_VAL = 0.0008;
const EPS_VEL = 0.0015;

export class Spring {
  constructor(value = 0, zeta = 0.8, k = 380) {
    this.value = value;
    this.target = value;
    this.velocity = 0;
    this.zeta = zeta;
    this.k = k;
  }
  setTarget(v, snap = false) {
    this.target = v;
    if (snap) this.snap(v);
  }
  snap(v = this.target) {
    this.value = v;
    this.target = v;
    this.velocity = 0;
  }
  impulse(v) {
    this.velocity += v;
  }
  step(dt) {
    const c = 2 * this.zeta * Math.sqrt(this.k);
    const a = -this.k * (this.value - this.target) - c * this.velocity;
    this.velocity += a * dt;
    this.value += this.velocity * dt;
  }
  get active() {
    return Math.abs(this.value - this.target) > EPS_VAL || Math.abs(this.velocity) > EPS_VEL;
  }
}

export class Engine {
  constructor(render, frameHook = null) {
    this.render = render;
    this.frameHook = frameHook;
    this.springs = new Set();
    this.running = false;
    this.raf = 0;
    this.last = 0;
    this.needRender = true;
    this.reduced = false;
    this.mq = window.matchMedia ? window.matchMedia('(prefers-reduced-motion: reduce)') : null;
    if (this.mq) {
      this.reduced = this.mq.matches;
      const onChange = (ev) => {
        this.reduced = ev.matches;
        if (this.reduced) {
          for (const s of this.springs) s.snap();
          this.kick();
        }
      };
      if (this.mq.addEventListener) this.mq.addEventListener('change', onChange);
    }
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'hidden') {
        if (this.raf) cancelAnimationFrame(this.raf);
        this.raf = 0;
        this.running = false;
      } else if (this.springsActive() || this.needRender) {
        this.kick();
      }
    });
  }
  add(s) {
    this.springs.add(s);
    this.kick();
    return s;
  }
  springsActive() {
    for (const s of this.springs) if (s.active) return true;
    return false;
  }
  kick() {
    this.needRender = true;
    if (this.reduced) {
      for (const s of this.springs) s.snap();
      if (this.running) return;
      this.render(0);
      this.needRender = false;
      return;
    }
    if (document.visibilityState === 'hidden') return;
    if (this.running) return;
    this.running = true;
    this.last = performance.now();
    this.raf = requestAnimationFrame((t) => this.tick(t));
  }
  tick(now) {
    if (!this.running) return;
    let dt = Math.min((now - this.last) / 1000, 0.05);
    this.last = now;
    let steps = Math.max(1, Math.floor(dt / SUBSTEP));
    if (steps > 12) steps = 12;
    const h = dt / steps;
    for (const s of this.springs) {
      if (!s.active) continue;
      for (let i = 0; i < steps; i++) s.step(h);
      if (!s.active) s.snap();
    }
    const anyActive = this.springsActive();
    this.render(dt);
    this.needRender = false;
    if (this.frameHook) this.frameHook(dt, anyActive);
    if (anyActive && document.visibilityState !== 'hidden') {
      this.raf = requestAnimationFrame((t) => this.tick(t));
    } else {
      this.running = false;
      this.raf = 0;
    }
  }
}
