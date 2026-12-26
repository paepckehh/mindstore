package webui

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedAssetsPresentAndLocal(t *testing.T) {
	t.Parallel()
	required := []string{
		"static/index.html",
		"static/assets/app.css",
		"static/assets/app.js",
		"static/assets/scene.js",
		"static/assets/spring.js",
		"static/assets/realtime.js",
		"static/assets/markdown.js",
		"static/assets/favicon.svg",
		"static/assets/crew/nova.svg",
		"static/assets/crew/orbit.svg",
		"static/assets/crew/atlas.svg",
	}
	for _, name := range required {
		if _, err := fs.Stat(FS, name); err != nil {
			t.Errorf("missing embedded asset %s: %v", name, err)
		}
	}
	index, _ := fs.ReadFile(FS, "static/index.html")
	html := string(index)
	for _, want := range []string{`id="scene"`, `id="stage"`, `id="palette"`, `id="find-bar"`, `id="find-input"`, `id="checkin-panel"`, `id="checkin-steps"`, `id="atlas"`, `id="trash-panel"`, `id="ask-panel"`, `id="semantic-tree"`, `id="login-popover"`, `id="rights-panel"`, `id="lists-panel"`, `id="rights-save"`, `id="lists-new"`, `role="tree"`, `aria-live`, `/assets/app.js`, `/assets/app.css`} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %s", want)
		}
	}
	if strings.Contains(html, "http://") || strings.Contains(html, "https://") {
		t.Error("index.html must not reference external URLs")
	}
	_ = fs.WalkDir(FS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(FS, path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".woff2") {
			return nil
		}
		s := string(b)
		// xmlns namespace declarations in embedded SVG/data-URI are not network calls.
		clean := strings.ReplaceAll(s, "http://www.w3.org/2000/svg", "")
		if strings.Contains(clean, "http://") || strings.Contains(clean, "https://") {
			t.Errorf("%s references an external URL", path)
		}
		return nil
	})
}

func TestAssetBudgets(t *testing.T) {
	t.Parallel()
	var jsRaw, cssRaw bytes.Buffer
	fs.WalkDir(FS, "static/assets", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".js") {
			return nil
		}
		b, _ := fs.ReadFile(FS, path)
		jsRaw.Write(b)
		return nil
	})
	for _, p := range []string{"static/assets/app.css"} {
		b, _ := fs.ReadFile(FS, p)
		cssRaw.Write(b)
	}
	gz := func(b []byte) int {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(b)
		_ = w.Close()
		return buf.Len()
	}
	if n := gz(jsRaw.Bytes()); n > 60*1024 {
		t.Errorf("JS gzip budget exceeded: %d > %d", n, 60*1024)
	}
	index, _ := fs.ReadFile(FS, "static/index.html")
	shell := append(append(append([]byte{}, index...), cssRaw.Bytes()...), jsRaw.Bytes()...)
	if n := gz(shell); n > 250*1024 {
		t.Errorf("shell gzip budget exceeded: %d > %d", n, 250*1024)
	}
	var crew int
	fs.WalkDir(FS, "static/assets/crew", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := fs.ReadFile(FS, path)
		crew += len(b)
		return nil
	})
	if crew > 30*1024 {
		t.Errorf("crew sprite budget exceeded: %d > 30KB", crew)
	}
	var fonts int
	fs.WalkDir(FS, "static/assets/fonts", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := fs.ReadFile(FS, path)
		fonts += len(b)
		return nil
	})
	if fonts == 0 || fonts > 120*1024 {
		t.Errorf("font subset budget invalid: %d bytes (max 120KB)", fonts)
	}
}

func TestNoForbiddenPatterns(t *testing.T) {
	t.Parallel()
	js, _ := fs.ReadFile(FS, "static/assets/app.js")
	s := string(js)
	for _, want := range []string{"connectRealtime", "renderMarkdown", "X-Mindstore-CSRF", "prefers-reduced-motion", "open", "aria-live", "appendHighlighted", "stepFind", "btn-theme", "uploadFileWithProgress", "updateCheckinStep", "openRightsPanel", "openListsPanel", "canModifyNode", "canAdminNode", "permissions"} {
		if !strings.Contains(s, want) {
			t.Errorf("app.js missing %s", want)
		}
	}
	for _, bad := range []string{"eval(", "new Function(", "innerHTML = escape", "localStorage.setItem('token'"} {
		if strings.Contains(s, bad) {
			t.Errorf("app.js contains forbidden pattern %s", bad)
		}
	}
	scene, _ := fs.ReadFile(FS, "static/assets/scene.js")
	sc := string(scene)
	for _, bad := range []string{"perspective", "translateZ", "rotateY", "rotateX"} {
		if strings.Contains(sc, bad) {
			t.Errorf("scene.js contains forbidden 3D transform %s", bad)
		}
	}
	if strings.Contains(sc, "will-change:") {
		t.Error("will-change must not live in a stylesheet; only transient JS style writes")
	}
}

func TestMarkdownSanitizerViaNode(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	mdPath := filepath.ToSlash(filepath.Join(wd, "static/assets/markdown.js"))
	script := `
import { renderMarkdown } from 'file://` + mdPath + `';
const html = renderMarkdown('# Hi <script>alert(1)</script>\n\n[x](javascript:alert(1)) **fett** ' + String.fromCharCode(96) + 'code' + String.fromCharCode(96) + '\n\n[ok](https://example.com)');
const backslash = renderMarkdown('[boom](/' + String.fromCharCode(92) + 'evil.example)');
const checks = [
  !html.includes('<script>'),
  html.includes('&lt;script&gt;'),
  !html.includes('javascript:'),
  html.includes('<strong>fett</strong>'),
  html.includes('<code>code</code>'),
  html.includes('rel="noopener noreferrer"'),
  html.includes('target="_blank"'),
  !backslash.includes('<a '),
  !backslash.includes('href='),
  backslash.includes('boom'),
];
if (!checks.every(Boolean)) { console.error(html); process.exit(1); }
console.log('ok');
`
	cmd := exec.Command(node, "--input-type=module", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("markdown sanitizer check failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("unexpected node output: %s", out)
	}
}

func TestScenePointerDownComputesDragAxisViaNode(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	scenePath := filepath.ToSlash(filepath.Join(wd, "static/assets/scene.js"))
	script := `
import { Scene } from 'file://` + scenePath + `';
const ZERO = '00000000-0000-0000-0000-000000000000';
const state = {
  nodes: new Map([
    ['n1', { id: 'n1', parent_id: ZERO }],
    ['n2', { id: 'n2', parent_id: ZERO }],
  ]),
  roots: [{ id: 'n1' }, { id: 'n2' }],
};
const s = Object.create(Scene.prototype);
Object.assign(s, {
  pointers: new Map(), cards: new Map(), pan: null, pinch: null,
  clickCandidate: null, dragging: null,
  layout: new Map([['n1', { x: 0, y: 0 }], ['n2', { x: 100, y: 0 }]]),
  worldToScreen(x, y) { return { x, y }; },
  app: { state, userInput() {}, getChildren() { return state.roots; } },
});
const card = { dataset: { id: 'n1' } };
const target = { closest(sel) { return sel === '.node-card' ? card : null; } };
s.onPointerDown({ button: 0, pointerType: 'mouse', clientX: 10, clientY: 20, pointerId: 1, target });
const d = s.dragging;
if (!d || d.axis !== 'x' || d.gsx !== 50 || d.gsy !== 0) {
  console.error('unexpected drag state', d);
  process.exit(1);
}
console.log('ok');
`
	cmd := exec.Command(node, "--input-type=module", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("scene pointerdown check failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("unexpected node output: %s", out)
	}
}

func TestSceneRootOffsetCleanupViaNode(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	scenePath := filepath.ToSlash(filepath.Join(wd, "static/assets/scene.js"))
	springPath := filepath.ToSlash(filepath.Join(wd, "static/assets/spring.js"))
	script := `
import { Scene } from 'file://` + scenePath + `';
import { Spring } from 'file://` + springPath + `';
globalThis.document = { getElementById: () => null };
const cam = { x: new Spring(0), y: new Spring(0), scale: new Spring(1), arc: new Spring(0) };
const off = { x: new Spring(0), y: new Spring(0) };
const ctx = { setTransform() {}, clearRect() {}, beginPath() {}, moveTo() {}, lineTo() {}, stroke() {}, arc() {}, fill() {}, fillText() {}, strokeRect() {} };
const state = { focusId: null, selectedId: null, pendingNodes: new Set(), nodes: new Map(), roots: [], children: new Map(), open: new Set(), spaceId: 's' };
const s = Object.create(Scene.prototype);
Object.assign(s, {
  vw: 800, vh: 600, dpr: 1, cam,
  arcDir: { x: 0, y: -1 },
  lastCamera: { x: 0, y: 0, scale: 1 },
  layout: new Map(), layoutDirty: false,
  cards: new Map(), pops: new Map(),
  rootOffsets: new Map([['r1', off]]),
  lastVisible: new Set(),
  engine: { reduced: false, springs: new Set([cam.x, cam.y, cam.scale, cam.arc, off.x, off.y]) },
  world: { style: {} }, ctx, minimapCtx: null,
  app: { state, onSceneRender() {} },
});
s.render();
if (s.rootOffsets.size !== 0 || s.engine.springs.size !== 4 || s.engine.springs.has(off.x) || s.engine.springs.has(off.y)) {
  console.error('springs leaked', s.engine.springs.size, s.rootOffsets.size);
  process.exit(1);
}
console.log('ok');
`
	cmd := exec.Command(node, "--input-type=module", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("scene root offset cleanup check failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("unexpected node output: %s", out)
	}
}

func TestAppUIStateInvariantsViaNode(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	assets := filepath.ToSlash(filepath.Join(wd, "static/assets"))
	appPath := assets + "/app.js"
	sceneURL := "file://" + assets + "/scene.js"
	markdownURL := "file://" + assets + "/markdown.js"
	realtimeURL := "file://" + assets + "/realtime.js"
	script := `
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

function mkEl(tag) {
  const st = {
    tagName: String(tag).toUpperCase(), id: '', hidden: false, value: '', textContent: '', innerHTML: '',
    style: {}, dataset: {}, children: [], width: 800, height: 600,
    classList: { toggle() {}, add() {}, remove() {}, contains() { return false; } },
    append(...c) { this.children.push(...c); }, prepend() {}, replaceChildren(...c) { this.children = c; },
    remove() {}, setAttribute() {}, removeAttribute() {}, getAttribute() { return null; },
    addEventListener() {}, removeEventListener() {}, querySelector() { return null; }, querySelectorAll() { return []; },
    closest() { return null; }, focus() {}, blur() {}, click() {}, scrollIntoView() {},
    getContext() { return { setTransform() {}, clearRect() {}, beginPath() {}, moveTo() {}, lineTo() {}, stroke() {}, arc() {}, fill() {}, fillText() {}, strokeRect() {} }; },
    getBoundingClientRect() { return { left: 0, top: 0, width: 800, height: 600 }; },
    setPointerCapture() {}, releasePointerCapture() {},
    get firstElementChild() { return null; }, get childElementCount() { return this.children.length; },
  };
  return st;
}
const els = new Map();
const doc = {
  getElementById(id) { if (!els.has(id)) els.set(id, mkEl(id)); return els.get(id); },
  createElement(tag) { return mkEl(tag); },
  createTextNode(t) { return { textContent: String(t), remove() {} }; },
  addEventListener() {}, removeEventListener() {},
  documentElement: mkEl('html'), body: mkEl('body'), activeElement: null, visibilityState: 'visible',
  querySelector() { return mkEl('meta'); },
};
globalThis.document = doc;
globalThis.window = globalThis;
globalThis.innerWidth = 1280;
globalThis.innerHeight = 800;
globalThis.devicePixelRatio = 1;
globalThis.location = { pathname: '/s/s1', search: '', origin: 'https://example.test', href: 'https://example.test/s/s1' };
globalThis.history = { pushState() {}, replaceState() {} };
const mem = new Map();
globalThis.localStorage = { getItem: (k) => mem.has(k) ? mem.get(k) : null, setItem: (k, v) => mem.set(k, String(v)), removeItem: (k) => mem.delete(k) };
globalThis.sessionStorage = { getItem: (k) => mem.has(k) ? mem.get(k) : null, setItem: (k, v) => mem.set(k, String(v)), removeItem: (k) => mem.delete(k) };
globalThis.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
globalThis.EventSource = class { constructor(url) { this.url = url; } addEventListener() {} close() {} };
Object.defineProperty(globalThis, 'BroadcastChannel', { value: class { postMessage() {} close() {} }, configurable: true, writable: true });
Object.defineProperty(globalThis, 'navigator', { value: { locks: undefined }, configurable: true, writable: true });
globalThis.fetch = async (url) => {
  if (String(url).includes('/api/v1/s/s2')) {
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => ({
      space: { id: 's2', name: 'Space 2' }, seq: 1, auth: { authenticated: false },
      nodes: [{ id: 'n2', space_id: 's2', parent_id: '00000000-0000-0000-0000-000000000000', pos: 1, depth: 1, child_count: 0, kind: 0, title: 'N2' }],
    }) };
  }
  return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => ({ items: [], spaces: [] }) };
};

let src = fs.readFileSync('` + appPath + `', 'utf8');
src = src.replace("from './scene.js'", "from '` + sceneURL + `'");
src = src.replace("from './markdown.js'", "from '` + markdownURL + `'");
src = src.replace("from './realtime.js'", "from '` + realtimeURL + `'");
src = src.replace(/boot\(\);\s*$/, 'globalThis.__appTest = { state, rebuildIndex, removeSubtreeLocal, switchSpace };\n');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'ms-app-'));
const appFile = path.join(tmp, 'app.mjs');
fs.writeFileSync(appFile, src);
await import(pathToFileURL(appFile).href);
const app = globalThis.__appTest;
const ZERO = '00000000-0000-0000-0000-000000000000';

app.state.spaceId = 's1';
app.state.auth = { authenticated: false };
app.state.nodes = new Map([
  ['p', { id: 'p', space_id: 's1', parent_id: ZERO, pos: 1, title: 'P', child_count: 1 }],
  ['c', { id: 'c', space_id: 's1', parent_id: 'p', pos: 1, title: 'C', child_count: 0 }],
]);
app.state.open = new Set();
app.state.pendingNodes = new Set();
app.state.focusId = 'c';
app.state.selectedId = 'c';
app.state.stageOpen = true;
app.rebuildIndex();
app.removeSubtreeLocal('c');
if (app.state.focusId !== 'p' || app.state.selectedId !== 'p' || app.state.nodes.has('c')) {
  console.error('focus after delete wrong', app.state.focusId, app.state.selectedId);
  process.exit(1);
}

const oldPending = { id: 'oldp', space_id: 's1', parent_id: ZERO, pos: 1, depth: 1, child_count: 0, kind: 0, title: 'Old' };
app.state.nodes = new Map([['oldp', oldPending]]);
app.state.pendingNodes = new Set(['oldp']);
app.state.focusId = 'oldp';
app.state.open = new Set();
app.state.spaces = [];
app.state.trash = [];
app.rebuildIndex();
globalThis.location.pathname = '/s/s2';
await app.switchSpace('s2');
if (app.state.rt) app.state.rt.close();
if (app.state.spaceId !== 's2' || app.state.nodes.has('oldp') || app.state.pendingNodes.size !== 0 || !app.state.nodes.has('n2')) {
  console.error('space switch state leaked', app.state.spaceId, [...app.state.nodes.keys()], app.state.pendingNodes.size);
  process.exit(1);
}
console.log('ok');
`
	cmd := exec.Command(node, "--input-type=module", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("app UI state check failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("unexpected node output: %s", out)
	}
}

func TestJSSyntaxValid(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	wd, _ := os.Getwd()
	for _, f := range []string{"app.js", "scene.js", "spring.js", "realtime.js", "markdown.js"} {
		cmd := exec.Command(node, "--check", filepath.Join(wd, "static/assets", f))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s syntax error: %v\n%s", f, err, out)
		}
	}
}
