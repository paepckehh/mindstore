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
	for _, want := range []string{`id="scene"`, `id="stage"`, `id="palette"`, `id="find-bar"`, `id="find-input"`, `id="checkin-panel"`, `id="checkin-steps"`, `id="atlas"`, `id="trash-panel"`, `id="ask-panel"`, `id="semantic-tree"`, `id="login-popover"`, `role="tree"`, `aria-live`, `/assets/app.js`, `/assets/app.css`} {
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
	for _, want := range []string{"connectRealtime", "renderMarkdown", "X-Mindstore-CSRF", "prefers-reduced-motion", "open", "aria-live", "appendHighlighted", "stepFind", "btn-theme", "uploadFileWithProgress", "updateCheckinStep"} {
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
const checks = [
  !html.includes('<script>'),
  html.includes('&lt;script&gt;'),
  !html.includes('javascript:'),
  html.includes('<strong>fett</strong>'),
  html.includes('<code>code</code>'),
  html.includes('rel="noopener noreferrer"'),
  html.includes('target="_blank"'),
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
