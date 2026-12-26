<p align="center">
  <img src="assets/hero.svg" alt="mindstore — Mission Control. Public read by default. Root ACLs. OIDC write. One mind-space tree." width="100%">
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.27">
  <img src="https://img.shields.io/badge/CGO-free-10B981?style=for-the-badge&logo=go&logoColor=white" alt="CGO-free">
  <img src="https://img.shields.io/badge/static-one_binary-7C3AED?style=for-the-badge&logo=linux&logoColor=white" alt="one static binary">
  <img src="https://img.shields.io/badge/SQLite-WAL+RAM_image-06B6D4?style=for-the-badge&logo=sqlite&logoColor=white" alt="SQLite WAL + RAM image">
  <img src="https://img.shields.io/badge/realtime-SSE_shared-EC4899?style=for-the-badge&logo=rss&logoColor=white" alt="SSE shared stream">
  <img src="https://img.shields.io/badge/auth-OIDC_%2F_Authelia-F59E0B?style=for-the-badge&logo=keycloak&logoColor=white" alt="OIDC / Authelia">
  <img src="https://img.shields.io/badge/files-BLAKE3--512_content_addressed-BRIGHTGREEN?style=for-the-badge&logo=files&logoColor=white" alt="BLAKE3-512 content addressed">
  <img src="https://img.shields.io/badge/tests-race--clean-BRIGHTGREEN?style=for-the-badge&logo=go&logoColor=white" alt="race-clean tests">
</p>

<h1 align="center">mindstore</h1>
<p align="center"><strong>A living tree of ideas for your team — without the login wall.</strong><br>
Public read by default. Per-root ACLs. OIDC-gated writes. One static Go binary. Zero CDN. Zero framework.</p>

<p align="center">
  <a href="#-the-tour"><kbd>The tour</kbd></a> ·
  <a href="#-quickstart"><kbd>Quickstart</kbd></a> ·
  <a href="#-whats-inside"><kbd>What's inside</kbd></a> ·
  <a href="#-api"><kbd>API</kbd></a> ·
  <a href="#-storage-under-the-hood"><kbd>Storage</kbd></a> ·
  <a href="#-testing"><kbd>Testing</kbd></a> ·
  <a href="ARCHITECTURE.md"><kbd>ARCHITECTURE.md</kbd></a>
</p>

---

> [!IMPORTANT]
> **Public read by default, per-root rights, OIDC-gated writes. Self-hosted, single-binary, zero external dependencies.**

> [!TIP]
> **TL;DR** — `make run` → open `http://127.0.0.1:7230` → read everything immediately, no login.
> Double-click empty space to grow your first node. Log in only when you want to write.
> Every change appears live for everyone; every state has a shareable deep link.

## 🚀 What is this?

**mindstore** is a single-binary, CGO-free Go application that stores a shared mind-space as
a strict tree — up to **255 roots**, **255 children per node**, **255 levels deep** — and
renders it as a spatial **Mission Control observatory** in the browser.

- **Reading is public by default and barrier-free.** Scene, snapshot, search, downloads,
  Atlas, live updates and the read-only content stage all work without an account on
  default roots (`public=view`).
- **Rights per root node.** Each root carries an ACL with three levels: `view`, `modify`
  (incl. add/edit/move/upload) and `admin` (change rights, delete/restore/purge). Grants
  go to `public` (anyone, even anonymous), `authenticated` (any session), a specific
  user or a public user list. Only roots have ACLs; all descendants inherit the root's
  requirement. New roots default to `public=view`, `authenticated=modify`, creator
  `admin`; `OIDC_ADMIN_GROUP` is admin everywhere.
- **Lists everyone can share.** Any authenticated user can create publicly visible user
  lists (name + member emails); list names/members are readable without login and can be
  attached to root ACLs. Creators/global admins edit or delete a list.
- **Writing needs a session and the right level.** OIDC (Authelia) login unlocks create,
  edit, move, upload and presence according to the root ACL; delete/ACL changes need
  `admin`. Anonymous or unauthorized writes never mutate optimistically; unauthorized
  reads return 404 and SSE/snapshot/search are filtered per requester.
- **Everything is embedded.** HTML, CSS, plain ES modules, SVG crew sprites and the
  runtime are inside one binary. No npm, no build step, no CDN, no telemetry.
- **Every change is ordered by the server.** A central write queue commits batches in
  SQLite, swaps a RAM image strictly after commit, then publishes an SSE event with a
  monotonic sequence number (structural writes also push updated parent and shifted
  sibling nodes). No CRDT, no OT, no silent data loss.

## 🖼️ The tour

<p align="center">
  <img src="assets/screenshots/portal-desktop.jpg" alt="mindstore Mission Control — spatial node canvas, stage, HUD and minimap" width="100%">
</p>

<p align="center"><sub><em>Mission Control: orbit of roots, orbit dots for collapsed children, content stage, trail, minimap, NOVA and live connection status.</em></sub></p>

## ⚡ Quickstart

```bash
git clone <repo-url> mindstore && cd mindstore
make run
# → http://127.0.0.1:7230 — default space „Start“, public read is live.
```

Production flavour:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X paepcke.de/mindstore/internal/version.Version=v0.0.101" -o mindstore ./cmd/mindstore

BIND_ADDR=0.0.0.0:7230 \
MINDSTORE_DB_DIR=/var/lib/mindstore/db \
MINDSTORE_DB_BACKUP_DIR=/var/lib/mindstore/backup \
MINDSTORE_STORE_DIR=/var/lib/mindstore/store \
MINDSTORE_IDX_DIR=/var/lib/mindstore/idx \
OIDC_ISSUER=https://sso.example.com \
OIDC_CLIENT_ID=mindstore \
OIDC_CLIENT_SECRET=… \
OIDC_REDIRECT_URL=https://mindstore.example.com/api/auth/callback \
OIDC_ADMIN_GROUP=admin-mindstore \
OIDC_PROVIDER_NAME=Authelia \
BRAND_NAME='Mindstore' \
BRAND_COMPANY_NAME='Example GmbH' \
BRAND_LOGO_URL='https://cdn.example.com/branding/logo.png' \
BRAND_LOGO_DARK_URL='https://cdn.example.com/branding/logo-dark.svg' \
MINDSTORE_LOGIN_LINE1='Willkommen im Mindstore.' \
./mindstore
```

Generic NixOS integration (standard NixOS):

- `nixos/module.nix` exposes `services.mindstore.*`, builds `nixos/package.nix` by default and runs a hardened `DynamicUser` systemd service with state under `/var/lib/mindstore`.
- `nixos/example.nix` is a complete plain-NixOS configuration with a Caddy reverse proxy and secrets in `/run/secrets/mindstore.env`.
- Secrets (`OIDC_CLIENT_SECRET`, `OPENAPI_AGENT_TOKEN`, `OPENAI_OCR_TOKEN`, optional `MINDSTORE_SESSION_KEY`) stay out of the Nix store; the OIDC redirect URL defaults to `<publicUrl>/api/auth/callback`. Override `services.mindstore.package` to use a prebuilt binary instead.

<details>
<summary><strong>⚙️ All environment variables (UPPERCASE only, no config files, no secrets in git)</strong></summary>

| Variable | Default | What it does |
| --- | --- | --- |
| `BIND_ADDR` | `127.0.0.1:7230` | HTTP listen address |
| `MINDSTORE_DB_DIR` | `.` | Database directory (`mindstore.db`) and default key/storage base |
| `MINDSTORE_DB_BACKUP_DIR` | `<DB_DIR>/backup` | Daily zstd database snapshots |
| `MINDSTORE_STORE_DIR` | `<DB_DIR>/store` | Content-addressed BLAKE3-512 file store |
| `MINDSTORE_IDX_DIR` | `<DB_DIR>/idx` | Per-node search index text files (two-hex UUID shards) |
| `MINDSTORE_SESSION_KEY` | derived or persisted `session.key` | HMAC-SHA256 session cookie key (≥32 chars) |
| `MINDSTORE_REPO` | – | Shown in config metadata for deployments |
| `MINDSTORE_TRASH_TTL` | `720h` (30d) | Trash auto-purge age; a negative value disables automatic purging |
| `BRAND_NAME` | `mindstore` | Product/brand name in HUD and login popover |
| `BRAND_COMPANY_NAME` | – | Company line under the brand |
| `BRAND_LOGO_URL` | – | Light brand logo URL (origin added to CSP `img-src`) |
| `BRAND_LOGO_DARK_URL` | – | Dark brand logo for the login popover |
| `BRAND_VENDOR_URL` | – | Optional vendor link metadata |
| `MINDSTORE_LOGIN_LINE1..3` | short defaults | Three login-popover greeting lines |
| `OIDC_ISSUER` | – | OIDC issuer URL (Authelia) |
| `OIDC_CLIENT_ID` | – | OIDC client ID |
| `OIDC_CLIENT_SECRET` | – | OIDC client secret |
| `OIDC_REDIRECT_URL` | – | Must end in `/api/auth/callback`; HTTPS enables Secure cookies |
| `OIDC_ADMIN_GROUP` | – | Group claim granting space admin + maintenance |
| `OIDC_PROVIDER_NAME` | `Authelia` | Provider label shown in UI — never hardcoded |
| `OPENAPI_AGENT_URL` | – | OpenAI-compatible base URL for ATLAS (ask bar) |
| `OPENAPI_AGENT_TOKEN` | – | Bearer token for the agent endpoint |
| `OPENAPI_AGENT_MODEL` | `latest` | Model name sent to the agent |
| `OPENAI_OCR_URL` | – | OpenAI-compatible base URL for LLM OCR (alias `OPENAI_OCR_BASE_URL`); preferred when set |
| `OPENAI_OCR_TOKEN` | – | Bearer token for LLM OCR (alias `OPENAI_OCR_API_KEY`) |
| `OPENAI_OCR_MODEL` | `latest` | Model name sent to LLM OCR |
| `MINDSTORE_OCR_LANG` | – | Optional tesseract language parameter (`-l`) |
| `DEBUG` | `false` | `true` / `1` enables request debug logs |

</details>

## 🔥 Why it slaps

<table>
<tr><th align="left">✨ Feature</th><th align="left">What it actually does</th></tr>
<tr><td>🌌 <b>Mission Control canvas</b></td><td>Roots orbit the centre, children burst radially from open nodes, collapsed nodes show up to 12 orbit dots plus a count. Pan, pinch/ctrl-wheel zoom, momentum, curved camera flights, push impulses — all through one 120 Hz spring engine that sleeps completely at rest.</td></tr>
<tr><td>🔗 <b>Static links to exact expand/collapse state</b></td><td>The URL is the view: <code>/s/{space}/n/{node}?open={id1,id2}</code>. Deep links auto-expand ancestors, the inspector copies the exact link, reload and back/forward restore the same open trail, focus and stage — including toggled roots.</td></tr>
<tr><td>🔓 <b>Public read by default, root ACLs, auth-gated write</b></td><td>No login wall on default roots. Anonymous visitors pan, zoom, search, open Markdown/PDF/bookmarks, download files, use Atlas and watch live changes. Each root carries ACLs for <code>view</code>, <code>modify</code> (add/edit/move/upload) and <code>admin</code> (rights/delete) granted to <code>public</code>, <code>authenticated</code>, specific users or public user lists; descendants inherit the root ACL. OIDC login is a compact top-right control; snapshot, search, trash and SSE are filtered per requester.</td></tr>
<tr><td>🧠 <b>Grounded AI — never silent</b></td><td>Optional ATLAS ask bar streams answers grounded in node titles/content. Citations are validated against real node IDs, clicking a chip flies the camera to the source, and suggestions arrive as ghost cards until you accept them through the normal write queue.</td></tr>
<tr><td>🛰️ <b>Shared realtime stream</b></td><td>One <code>EventSource</code> per browser via Web Locks leader tab + <code>BroadcastChannel</code> fan-out. Snapshot <code>seq</code> seeds <code>?since=</code>, a 1024-event ring replays gaps, older gaps send <code>reset</code>, slow subscribers are evicted, and heartbeats keep proxies open. Structural writes also publish the affected parent/sibling nodes so counts and order stay consistent.</td></tr>
<tr><td>👥 <b>Presence, follow &amp; presenter</b></td><td>Authenticated users get live world-space cursors, selection rings, laser pointer and emoji reactions — throttled at 20 Hz, latest-wins, never stored or replayed. Click an avatar to follow someone; any local input detaches with a hint. Presenter mode shares your camera with followers.</td></tr>
<tr><td>📝 <b>Content stage</b></td><td>Markdown editor with live preview and an allowlist sanitizer (raw HTML escaped, dangerous URLs dropped), debounced saves + local draft recovery, sandboxed PDF viewer, office/file downloads, bookmark URL editing, inspector with metadata and deep-link copy.</td></tr>
<tr><td>🗑️ <b>Recoverable trash &amp; undo</b></td><td>Delete moves the whole subtree snapshot (zstd JSON) to <code>trash</code>; blob refcounts stay reserved. Restore validates capacity/depth (with „In Wurzel“ fallback), purge releases refs after 30 days or manually. Undo toasts cover create, rename, move, delete and content.</td></tr>
<tr><td>🗄️ <b>SQLite WAL + RAM image + group commit</b></td><td>All writes go through one bounded queue and group-commit transaction; reads never touch SQLite — they resolve pointers in a per-space RAM image swapped only after <code>COMMIT</code>. Limits are enforced by schema <code>CHECK</code> constraints, not drift-prone counters.</td></tr>
<tr><td>🔎 <b>FTS5 Volltextindex</b></td><td>A maintained SQLite FTS5 service indexes title, subtitle, Markdown body, bookmark URLs and the per-node zstd-compressed <code>idx/&lt;hex&gt;/&lt;uuid&gt;.idx</code> file (referenced by a boolean DB flag) across all node kinds; prefix-aware searches, bm25 ranking, safe highlighting, live palette results and a dedicated find bar (F3) step through all matches and fly the camera.</td></tr>
<tr><td>🖼️ <b>Check-in, OCR &amp; Crawler</b></td><td>PDFs are sanitized (JavaScript, actions, forms, attachments, metadata removed) and optimized with pure-Go pdfcpu; bitmaps recompress to sane JPEG/PNG; Markdown uses zstd at rest. OCR prefers LLM (<code>OPENAI_OCR_*</code>), then tesseract, then a native Go template fallback; PDF/office text is extracted. Bookmarks fetch SVG-first favicons, <code>llms.txt</code>, sitemap and depth-1 index pages into the index field. Progress streams step-by-step with checkmarks and reasons.</td></tr>
<tr><td>🎨 <b>Offline typography &amp; theming</b></td><td>Embedded 88 KB Open Sans WOFF2 regular/semibold, native system/dark/light color scheme with persisted HUD toggle and token-based surfaces — zero external fonts or CDNs.</td></tr>
<tr><td>🧬 <b>Content-addressed files</b></td><td>BLAKE3-512 digest, two-hex shard layout, stream-to-<code>tmp/</code> + fsync + atomic rename, deduplication by digest. Files are never modified in place and never auto-deleted; scrub only reports damaged/missing/orphans.</td></tr>
<tr><td>🛡️ <b>Maintenance built in</b></td><td>Daily 00:00 UTC round (or admin button): quiesce writes, integrity check, <code>VACUUM INTO</code> verified copy, zstd snapshot with verify + 0600, rotation (keep 14), expired trash purge, ANALYZE/optimize, file-store scrub.</td></tr>
<tr><td>♿ <b>Accessible by design</b></td><td>Visually hidden semantic <code>role="tree"</code> mirror, full keyboard navigation and move/reorder alternatives (no drag-only actions), focus traps, <code>aria-live</code> announcements, ≥44 px controls, reduced-motion/reduced-transparency support, German UI.</td></tr>
<tr><td>🎭 <b>Crew sidekicks</b></td><td>NOVA (connection/save/system), ORBIT (empty state/minimap → Atlas) and ATLAS (ask bar) are tiny embedded SVG sprites — ≤48 px, transform/opacity idle only, static under reduced motion, toggleable in the HUD.</td></tr>
<tr><td>🎚️ <b>Rendering tiers</b></td><td>Auto starts in Lite and promotes to Balanced only after sustained p95 frame ≤18 ms; downgrades immediately on slow frames; Cinematic is explicit opt-in. Card budgets 150/300/600, DPR caps 1.0/1.25/2.0, semantic zoom to dots under 0.45 scale.</td></tr>
</table>

## 🧭 How a write flows

```mermaid
graph LR
    A[Browser action<br/>or keyboard] --> B{Session, CSRF,<br/>root permission?}
    B -- no/anonymous --> L[Login popover<br/>view + draft kept]
    B -- forbidden --> T[403 error toast<br/>view kept]
    B -- yes --> Q[Optimistic pending node<br/>central write queue]
    Q --> W[Writer goroutine<br/>group commit ≤500 / 50ms]
    W --> DB[(SQLite WAL<br/>BEGIN IMMEDIATE · CHECKs)]
    DB --> IMG[RAM image swap<br/>after COMMIT]
    IMG --> HUB[Per-space SSE hub<br/>seq + 1024 ring]
    HUB --> T1[EventSource leader tab]
    T1 --> BC[BroadcastChannel fan-out]
    BC --> T2[All tabs reconcile]
```

## 🗂️ What's inside

```
cmd/mindstore/       entry point: env config → store → auth → hubs → HTTP → graceful shutdown
internal/store/      CGO-free SQLite WAL, migrations, RAM images, write queue, ops, trash, maintenance
internal/filestore/  BLAKE3-512 content-addressed object store + scrub
internal/idxstore/   per-node UUID-named search index text files (two-hex shards)
internal/search/     FTS5 index rebuild/listener service + deterministic freshness
internal/ocr/        LLM/tesseract/native OCR, PDF text+image, office extraction
internal/checkin/    PDF sanitize/optimize, image/text recompression, step progress
internal/enrich/     SSRF-safe favicon + llms.txt/sitemap/index crawler
internal/realtime/   per-space seq/ring/hub, SSE frames, presence, slow-subscriber eviction
internal/auth/       OIDC auth-code + PKCE, single-use state, 21-day signed cookie sessions
internal/agent/      OpenAI-compatible client, citation validation, ghost suggestion parsing
internal/server/     REST API, SSE handler, CSRF/origin gate, CSP, admin, embedded assets
internal/webui/      embedded HTML/CSS/ES modules + crew sprites + asset/sanitizer tests
assets/              hero.svg and portal screenshot for this README
```

### 🗺️ API

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| `GET` | `/healthz`, `/api/v1/config` | – | Liveness/version, public brand/login/agent config + auth hint |
| `GET` | `/api/auth/login`, `/api/auth/callback`, `/api/auth/me` | – | OIDC flow, session probe |
| `POST` | `/api/auth/logout` | session + CSRF | Revoke session, drop presence |
| `GET` | `/api/v1/spaces` | – | List spaces with visible counts |
| `POST`/`PATCH` | `/api/v1/spaces`, `/api/v1/spaces/{space}` | admin + CSRF | Create / rename space |
| `GET` | `/api/v1/lists`, `/api/v1/lists/{list}` | – | Public user lists (name, members, creator) |
| `POST` | `/api/v1/lists` | session + CSRF | Create public user list (any authenticated) |
| `PATCH`/`DELETE` | `/api/v1/lists/{list}` | creator/admin + CSRF | Update / delete list (deleting drops ACL grants) |
| `GET` | `/api/v1/s/{space}` | view (public default) | Filtered snapshot: gzip NDJSON stream (default) or JSON with `Accept: application/json`; meta includes `permissions` |
| `GET` | `/api/v1/s/{space}/events?since={seq}` | view (public default; presence authed) | SSE hot stream with `Last-Event-ID`, filtered per subscriber root view |
| `GET` | `/api/v1/s/{space}/search?q=&kind=&creator=&from=&to=` | view | Title/subtitle/content/URL search filtered to visible roots |
| `GET` | `/api/v1/s/{space}/nodes/{node}` | view | Node + ancestor trail (404 if hidden) |
| `GET` | `/api/v1/s/{space}/nodes/{node}/content` | view | Decoded content download/inline (PDF sandboxed) |
| `GET` | `/api/v1/s/{space}/nodes/{node}/favicon` | view | Cached bookmark favicon |
| `POST` | `/api/v1/s/{space}/nodes/{node}/favicon` | modify + CSRF | Upload/replace bookmark favicon |
| `POST` | `/api/v1/s/{space}/nodes/{node}/favicon/fetch` | modify + CSRF | Fetch favicon + site metadata synchronously |
| `POST` | `/api/v1/s/{space}/nodes` | modify (root: session) + CSRF | Create node (plain, bookmark URL, markdown/text) |
| `PATCH` | `/api/v1/s/{space}/nodes/{node}` | modify + CSRF | Update title/subtitle/bookmark URL/markdown |
| `PUT` | `/api/v1/s/{space}/nodes/{node}/content` | modify + CSRF | Replace content (JSON markdown, raw text, multipart file) |
| `POST` | `/api/v1/s/{space}/nodes/{node}/move` | modify; cross-root needs admin+modify + CSRF | Move/reorder node, cycle/depth/capacity checked |
| `DELETE` | `/api/v1/s/{space}/nodes/{node}` | admin + CSRF | Soft delete subtree to trash |
| `GET` | `/api/v1/s/{space}/nodes/{node}/acl` | admin | Root ACL entries |
| `PUT` | `/api/v1/s/{space}/nodes/{node}/acl` | admin + CSRF | Replace root ACL `{entries:[{principal,permission}]}` |
| `POST` | `/api/v1/s/{space}/upload` | modify (root: session) + CSRF | Multipart check-in (compress/OCR/crawl), dedupe; `?progress=ndjson` streams steps |
| `GET`/`DELETE` | `/api/v1/s/{space}/trash` | view / admin | List visible trash, empty trash |
| `POST`/`DELETE` | `/api/v1/s/{space}/trash/{trash}/restore`, `/trash/{trash}` | admin + CSRF | Restore (optional target parent) / purge |
| `POST`/`DELETE` | `/api/v1/s/{space}/presence` | session + CSRF | Ephemeral cursor/selection/laser/reaction, 20 Hz limit |
| `POST` | `/api/v1/s/{space}/ask` | – | Streamed ATLAS answer (NDJSON chunks + citations + suggestions) |
| `GET`/`POST` | `/api/v1/admin/status`, `/api/v1/admin/maintenance` | admin | System statistics, manual maintenance round |

Mutating requests require the session cookie **and** header `X-Mindstore-CSRF: 1` (plus same-origin
`Origin`/`Referer` when present) **and** the root permission (`modify` or `admin`). Anonymous or
expired writes return `401 {"error":"login_required"}`; authenticated sessions without the needed
root level return `403`. Hidden-root reads return `404` and never appear in snapshot, search, trash
or SSE.

### 🔐 Rights model

- **Levels** (monotonic): `view` < `modify` (add/edit/move/upload) < `admin` (change rights, delete,
  restore, purge).
- **Principals**: `public` (anyone, including anonymous), `authenticated` (any session),
  `user:<email>` (specific user), `list:<uuid>` (member of a public user list).
- **Root-only ACLs**: only root nodes (`depth = 1`) hold ACL entries; every descendant inherits
  its root's requirement. Editing/moving within a root needs `modify`; moving across roots needs
  `admin` on the source and `modify` on the destination; promoting a child to a root copies the
  source ACL, demoting a root drops its ACL.
- **Default ACL**: new roots get `public=view`, `authenticated=modify`, creator `admin`. Existing
  roots receive the same in migration v5. `OIDC_ADMIN_GROUP` is implicit `admin` everywhere; an
  explicit empty ACL leaves only global admins with access.
- **Lists**: publicly visible (readable without login), created by any authenticated user; creator
  or global admin edits/deletes. Deleting a list removes ACL grants that referenced it and
  triggers a snapshot reload via `acl.changed`.

### ⌨️ Keyboard & deep links

| Key | Action |
| --- | --- |
| `Ctrl/⌘ K` | Command palette: instant search + filters (kind/creator/date) + actions |
| Arrows | Move focus between siblings/children/parent; `→` expands a closed node |
| `Enter` / `Esc` / `Backspace` | Open stage / step back / zoom out |
| `N` or double-click empty space | Spawn draft card, type title, `Enter` saves, `Esc` cancels |
| `+` / `-` / `0` | Zoom in / out / fit overview |
| `Alt+←/→` | Reorder focused node among siblings |
| `Alt+↑` | Move focused node up one level |
| `Alt+↓` | Move focused node under next sibling |
| `?` | Open palette |

URL shape: `/s/{space}/n/{node}?open=<comma-separated node ids>`. The `open` parameter is the
exact expand/collapse state — copy it from the inspector to share a static view of collapsed
or expanded roots.

## 🧰 Storage, under the hood

```
reader RAM image (per space)  ◀── swapped only after COMMIT ──┐
       ▲                                                       │
       │ lock-free pointer reads                               │
   HTTP / SSE                                          Writer goroutine
                                                             │
  enqueue(Op) ──▶ bounded channel (65536) ──▶ BEGIN IMMEDIATE · apply ≤500 · COMMIT
                                                             │
                                                   SQLite WAL (synchronous=FULL)
```

- **Limits in the schema**: `child_count CHECK (0..255)`, `depth CHECK (1..255)`, root count
  checked inside the writer transaction, unique sibling positions per space. Position `0` is a
  writer-internal parking slot used while shifting siblings; committed state is always gapless `1..n`.
- **Batch failure isolation**: a failed batch rolls back as a whole, then each op replays in its
  own transaction so one invalid operation fails alone with its own error.
- **Trash payloads** are zstd-compressed JSON snapshots of the subtree + bookmarks; blob refs stay
  reserved until purge. **Backups** are database-only zstd snapshots (restore: stop service,
  decompress over `mindstore.db`, delete `-wal`/`-shm`, start).
- **Security**: strict self-only CSP (configured brand logo origins only), sanitized Markdown,
  sandboxed PDFs/iframes, `noopener noreferrer` bookmarks, auth-gated uploads, CSRF/origin checks,
  single-use OIDC state + nonce/PKCE, HMAC-signed HttpOnly SameSite=Lax cookies.

## 🧪 Testing

```bash
make check       # gofmt -l · go vet · go mod tidy -diff
make build       # CGO_ENABLED=0 static binary with version ldflags
make test        # short parallel suite, bounded by Go + outer timeout
make test-full   # full suite
make test-race   # whole suite under the race detector
```

Coverage includes: schema/migrations, RAM image coherence, group commit + failed-batch replay,
255/255/255 limits, move/reorder/cycle/depth, trash/restore/purge refcounts, extension/maintenance
backup+rotation+scrub, filestore dedupe/corruption, idx store sharding/roundtrip, SSE ring/gap/eviction/presence replay, OIDC
mock IdP end-to-end, signed cookie tamper/expiry/revocation, full HTTP API lifecycle (CSRF, 401/403,
snapshot NDJSON/JSON negotiation, uploads, search, trash), agent streaming with validated citations,
and embedded WebUI asset budgets + Markdown sanitizer via Node.

## ⚠️ Honest limits

- **Single writer goroutine.** Writes serialize by design; the fsync/group-commit amortization keeps
  it fast for collaborative editing, not bulk ingestion.
- **OIDC is required to write.** Without a reachable provider the app still serves all public reads
  (roots with `public=view`) and shows a clear „Anmelden derzeit nicht verfügbar“ state; there is
  no local password store. Hidden roots require a session with a matching ACL grant.
- **Lists are public by design.** Names and member emails of user lists are readable without
  login so ACLs can reference a shared directory of lists.
- **Presence is ephemeral.** Cursors, lasers and reactions are never persisted or replayed and need
  an authenticated SSE connection.
- **AI is optional.** Without `OPENAPI_AGENT_URL` the Ask bar and ATLAS hide gracefully; without
  `OPENAI_OCR_URL` OCR falls back to tesseract (if installed) or the native template fallback.
  Full-text search still works over titles, subtitles, Markdown, index fields and bookmark URLs.
- **Files are never garbage-collected automatically.** Purging trash releases blob rows; orphaned
  files remain on disk and are reported by the maintenance scrub.

## 📄 License

Self-hosted software. Bundled dependencies keep their licenses:
`modernc.org/sqlite` (BSD-3-Clause), `github.com/zeebo/blake3` (Apache-2.0),
`github.com/klauspost/compress` (BSD-3-Clause), `github.com/google/uuid` (BSD-3-Clause),
`github.com/coreos/go-oidc/v3` (Apache-2.0), `golang.org/x/oauth2` (BSD-3-Clause),
`github.com/pdfcpu/pdfcpu` (Apache-2.0), `golang.org/x/net`/`golang.org/x/image` (BSD-3-Clause),
embedded Open Sans WOFF2 (Apache-2.0, notice in `assets/fonts/`) — all CGO-free, all static-binary friendly.

---

<p align="center"><sub>Built with ☕, a 120 Hz spring engine and zero JavaScript dependencies.</sub></p>
