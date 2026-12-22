# mindstore — Implementation TODO

Status legend: `[ ]` planned · `[x]` done. Architecture source of truth: `ARCHITECTURE.md`.
Rules: `AGENTS.md`. Every phase ends with `make check`, `make build`, tests, commit, tag, push.

## Phase 0 — Project skeleton

- [x] **0.1 `.gitignore`** — ignore built binary `mindstore`, `*.db`, `*.db-*`, backup dirs, temp files, `.crush/`.
- [x] **0.2 `internal/version`** — `var Version = "dev"`; injected via `-X paepcke.de/mindstore/internal/version.Version`, logged at startup and exposed in `/healthz` and `/api/v1/config`.
- [x] **0.3 `internal/config`** — env-only configuration, exact names from `mindstore.nix`/`Makefile`:
  `BIND_ADDR` (default `127.0.0.1:7230`), `MINDSTORE_DB_DIR` (default `.`), `MINDSTORE_DB_BACKUP_DIR` (default `<DB_DIR>/backup`),
  `MINDSTORE_STORE_DIR` (default `<DB_DIR>/store`), `BRAND_NAME` (default `mindstore`), `BRAND_COMPANY_NAME`, `BRAND_LOGO_URL`,
  `BRAND_LOGO_DARK_URL`, `BRAND_VENDOR_URL`, `MINDSTORE_LOGIN_LINE1..3`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`,
  `OIDC_REDIRECT_URL`, `OIDC_ADMIN_GROUP`, `OIDC_PROVIDER_NAME` (default `Authelia`), `OPENAPI_AGENT_URL`, `OPENAPI_AGENT_TOKEN`,
  `OPENAPI_AGENT_MODEL` (default `latest`), `MINDSTORE_SESSION_KEY` (optional; fallback derived/persisted), `MINDSTORE_REPO`, `DEBUG`.
  Reject invalid addresses/URLs; derive `DBPath()`, `OIDCConfigured()`, `AgentConfigured()`. Tests: defaults, overrides, validation.
- [x] **0.4 `Makefile` targets** — keep existing; ensure `make check/test/test-full/test-race/build` use bounded timeouts and `CGO_ENABLED=0` build.
- [x] **0.5 `cmd/mindstore/main.go` bootstrap** — logger, config, dirs, store open, filestore, auth, hub, agent, server, maintenance scheduler, graceful shutdown on SIGINT/SIGTERM, listener error handling; startup line logs version, listen address, DB path, auth/agent state.
- [x] **0.6 `.gitignore` + initial commit/tag/push**.

## Phase 1 — Storage layer (`internal/store`)

- [x] **1.1 `schema.sql`** — embedded idempotent `CREATE TABLE IF NOT EXISTS` for `meta`, `blobs`, `spaces`, `nodes`, `bookmarks`, `trash`; all `STRICT`,
  constraints/checks/indexes from `ARCHITECTURE.md` §1.6 (`nodes_sibling_pos`, `nodes_roots`, `nodes_content`, `trash_space`).
- [x] **1.2 Connection setup** — writer pool `MaxOpenConns(1)`, reader pool `MaxOpenConns(4)`; `file:` DSN with per-connection pragmas:
  WAL, `synchronous(FULL)` writer, `foreign_keys(1)`, `busy_timeout(5000)`, cache sizes 128 MiB writer / 32 MiB reader,
  `mmap_size(256 MiB)`, `_txlock=immediate` writer. No in-memory DB shortcuts.
- [x] **1.3 Migrations** — `schema.sql` applied, `meta.schema_version` read/initialized, strictly ascending migration steps in one transaction each,
  fresh DB schema equals upgraded schema. Seed default space ID `000…0001` named `Start` created_by `system`.
- [x] **1.4 Types** — `Node`, `Space`, `Bookmark`, `TrashItem`, `Kind` (0 plain, 1 bookmark, 2 markdown, 3 pdf, 4 office),
  `sum` as `[64]byte` (alias or use filestore `Sum`), UUIDv4 IDs, Unix-ns UTC timestamps, email validation helper.
- [x] **1.5 RAM image** — `Image` per space: `map[uuid.UUID]*Node`, parent→sorted children index, immutable nodes,
  copy-on-write child slices, `sync.RWMutex`; operations children/roots/ancestors/subtree/search text; startup `SELECT` all nodes ordered by depth.
- [x] **1.6 Central write queue (`Writer`)** — bounded ingressive channel (65536), `Enqueue(op) *Future`, `Future.Wait(ctx)`,
  group commit loop (≤500 ops or 50 ms oldest wait), `BEGIN IMMEDIATE`/apply/`COMMIT`, then space image reload/swap, then publish events & resolve futures;
  failed batch rolls back and replays each op alone in its own tx so one invalid op fails only itself; `Flush(ctx)`, `Close()` drain; read-your-writes ack.
- [x] **1.7 Operations** — typed ops + SQL implementation and image reload:
  - create node (root or child; root cap 255 checked in tx; depth = parent.depth+1; child_count increment; sibling pos gap-free; blob refcount +1; optional bookmark row)
  - update node (title/subtitle/content hash/bookmark; blob refcounts adjusted; updated_at/by)
  - move node (cycle check, target depth + subtree height ≤255, sibling reindex source/target, child_count updates)
  - reorder (pos change among siblings, gap-free 1..n)
  - delete → trash (recursive CTE subtree + bookmarks, zstd JSON payload, `trash` row, delete root cascades, refcounts stay reserved)
  - restore trash (validate target parent exists/space, capacity, depth; reinsert IDs/positions; recompute depths; delete trash row)
  - purge trash (decrement payload blob hashes, delete blobs at refcount 0, delete trash row)
  - space create/rename (admin), trash list
  - errors: `ErrNotFound`, `ErrLimit`, `ErrConflict`, `ErrValidation`, `ErrCycle`.
- [x] **1.8 Blob reference accounting** — `blobs` insert/upsert/increment, decrement on update-away/purge, delete at 0; file stays in filestore.
- [x] **1.9 Queries** — snapshot reader, node getter from RAM, search over title/subtitle (+ markdown content via filestore callback) with kind/creator/date filters, space list, trash list.
- [x] **1.10 Store tests** — migrations fresh vs upgraded, CRUD limits (255 roots/children/depth enforced by schema), positions gapless,
  move/cycle/depth, delete/trash/restore/purge refcounts, failed op isolation in batch, read-your-writes, concurrent writers race-safe, image matches DB.

## Phase 2 — Content-addressed file store (`internal/filestore`)

- [x] **2.1 Store API** — BLAKE3-512 `Sum [64]byte`, hex helpers; root dir, `tmp/` staging, two-hex-char shard path `xx/<hex>`.
- [x] **2.2 Write protocol** — stream to `tmp/<uuid>`, hash while copying, fsync, chmod 0644, atomic rename; existing target = dedupe (discard temp);
  never overwrite/delete; `Put(r) (Sum, size, error)`, `Open(sum)`, `ReadAll(sum, max)`, `Stat`, `Verify`.
- [x] **2.3 Scrub** — bounded workers walk files, recompute BLAKE3 and compare to path; report damaged/missing/orphan; never repairs/deletes.
- [x] **2.4 Tests** — deterministic digest, dedupe, large file streaming, corrupt file detection, missing/orphan report, concurrent puts.

## Phase 3 — Realtime hub (`internal/realtime`)

- [x] **3.1 Event model** — JSON event `{seq,type,data,ts}`; types `hello`, `node.upsert`, `node.delete`, `space.rename`, `trash.delete`,
  `trash.restore`, `trash.purge`, `presence`, `presence.leave`, `reset`; serialized once as SSE frame with `id`, `event`, `data`.
- [x] **3.2 Hub per space** — goroutine-owned subscriber set via channels; ring of last 1024 events; publish broadcasts to bounded subscriber channels;
  full buffer evicts slow subscriber; `Subscribe(since, auth) (initial frames, ch, cancel)`; gap returns `reset`, exact replay otherwise; heartbeat support.
- [x] **3.3 Presence** — authenticated only; latest-wins coalescing/rate limit (20 Hz), never stored/replayed; leave on disconnect; hub tracks online users.
- [x] **3.4 Tests** — replay from seq, ring gap reset, slow subscriber eviction without blocking publisher, concurrent subscribe/publish, presence no replay, leave event.

## Phase 4 — Maintenance (`internal/store` maintenance + `internal/maintenance`)

- [x] **4.1 Round** — scheduled daily 00:00 UTC + manual trigger; steps with duration/result logs, failure continues to next step:
  quiesce writer → `PRAGMA integrity_check` → `wal_checkpoint(TRUNCATE)` + `VACUUM INTO` temp → verify copy `mode=ro&immutable=1` `quick_check` →
  zstd `SpeedUltraCompression` to `mindstore-YYYYMMDD.db.zst.tmp`, decode verify, rename 0600 → rotate keep 14 → trash purge >30d with blob refcounts →
  `ANALYZE`/`PRAGMA optimize` → filestore scrub → resume.
- [x] **4.2 Restore docs/helper** — documented stopped-service restore; helper verifies archive decodes.
- [x] **4.3 Tests** — snapshot created/valid/0600, rotation, trash expiry blob decrement, scrub orphan/damaged report, quiesce blocks writes until resume,
  failed step does not abort round; manual round via admin API later.

## Phase 5 — Auth (`internal/auth`)

- [x] **5.1 Session** — HMAC-SHA256 signed cookie `mindstore_session` (absolute 21 days, HttpOnly, SameSite=Lax, Secure based on redirect URL scheme/config),
  claims email/name/groups/exp/iat/sid; issue/verify/revoke; logout drops session; no silent renewal.
- [x] **5.2 OIDC flow** — `coreos/go-oidc/v3` + `oauth2` authorization code with PKCE S256, state + nonce in short-lived signed cookie,
  `/api/auth/login` start (honor safe `next`), `/api/auth/callback` burns state cookie on every callback, verifies ID token/nonce,
  extracts email/name/groups, userinfo fallback; graceful degradation when provider unreachable (503, app keeps serving public reads).
- [x] **5.3 Authorization** — anonymous read; session write; admin group from `OIDC_ADMIN_GROUP`; helper `IsAdmin`.
- [x] **5.4 Tests** — cookie sign/verify/expiry/tamper, revocation, state burn, safe next, admin gate, OIDC mock provider end-to-end (or httptest issuer).

## Phase 6 — HTTP server & API (`internal/server`)

- [x] **6.1 Server wiring** — embedded static assets (`embed.FS`), routes:
  `GET /`, `/s/{space}`, `/s/{space}/n/{node}` → SPA; `/assets/*`; `/healthz`; `/api/v1/config`; auth endpoints; API `/api/v1/...`; admin endpoints.
- [x] **6.2 Middleware** — security headers (CSP `default-src 'self'`, no external origins, frame-ancestors, nosniff, referrer-policy);
  request logging (DEBUG), panic recovery, method/content limits; JSON write helpers and error mapping (400/401/403/404/409/429/500).
- [x] **6.3 Write gate** — session required (401 JSON + `WWW-Authenticate`-free login hint), CSRF: same-origin + `X-Mindstore-CSRF: 1` header on mutations;
  admin gate; anonymous optimistic writes never accepted.
- [x] **6.4 Public reads** — list spaces; snapshot `GET /api/v1/s/{space}`:
  default gzip NDJSON (`503`?) header line `{type:"meta",space,seq,auth_hint,nodes_count}`, then depth-first nodes + bookmarks, else JSON with `Accept: application/json`;
  node detail; content download with safe `Content-Type`, inline/attachment disposition, PDF `Content-Security-Policy: sandbox`; search with filters.
- [x] **6.5 Writes** — create node (JSON), update node, move node (parent/pos), delete→trash, trash list/restore/purge/empty,
  upload multipart (file/url/text; kind detection `.md`→2, `.pdf`→3, office→4, url→1; content-addressed dedupe; size limits),
  space create/rename (admin); all return normalized node/space and go through writer.
- [x] **6.6 SSE** — `GET /api/v1/s/{space}/events?since={seq}` public; `text/event-stream`, `no-cache, no-transform`, `X-Accel-Buffering: no`, flush per event,
  hello frame, 15 s heartbeat, `Last-Event-ID` on reconnect, auth presence frames only for logged-in subscribers; slow client eviction.
- [x] **6.7 Presence endpoints** — `POST /api/v1/s/{space}/presence` authenticated, 20 Hz token bucket/429, relays view/selection/cursor/laser/reaction; `DELETE` leaves.
- [x] **6.8 AI agent (`internal/agent`)** — OpenAI-compatible chat-completions client (`OPENAPI_AGENT_URL/TOKEN/MODEL`); gather grounded context from space nodes;
  `POST /api/v1/s/{space}/ask` streams NDJSON chunks `{delta}`, ends `{done:true,citations:[ids],suggestions:[{parent_id,title,subtitle,kind,reason}]}`;
  no silent writes; graceful 503 if not configured. Tests with httptest mock upstream, citations only from real nodes, stream parsing.
- [x] **6.9 Admin API** — maintenance trigger + system status (space/node/blob counts, store size, last maintenance, version, uptime) admin-only.
- [x] **6.10 Server tests** — e2e httptest server: public read anonymous, write rejected 401, CSRF 403, full CRUD/move/trash/restore/upload/search,
  snapshot shape + gzip NDJSON + JSON negotiation, SSE hello/event/seq/reset/presence auth, deep-link HTML routes, CSP headers, admin gates, agent mock, graceful errors.

## Phase 7 — WebUI (`internal/webui`, embedded plain ES modules/CSS/SVG)

- [x] **7.1 Shell & layout** — `index.html` + `app.css`: deep-space true-black/indigo background, static pre-baked aurora radial gradients, faint grid,
  static data-URI grain, glass-lite HUD (no `backdrop-filter`), German UI text, embedded system font stack with tabular numerals, responsive 1366×768+.
- [x] **7.2 Mission Control HUD** — brand name/logo (light/dark), space switcher, breadcrumb trail, login control top-right (Anmelden → popover with brand dark logo,
  `MINDSTORE_LOGIN_LINE1..3`, provider button; logged-in avatar menu with Abmelden + admin), crew toggle, tier selector, Atlas button, search/unified `Ctrl+K`, Ask bar trigger.
- [x] **7.3 Scene engine (`scene.js`, `spring.js`)** — world transform camera with translate+scale only; spring engine fixed 120 Hz substeps (camera ζ0.9 k700,
  layout ζ0.8 k380, spawn ζ0.6 k800, opacity ζ1.0); rAF sleeps at rest, pauses hidden; camera flight arc without overshoot; push/impulses;
  reduced-motion replaces motion with dissolve; reduced-transparency opaque; render tiers Auto→Lite→Balanced promotion logic + manual Cinematic; DPR caps and card budgets
  (150/300/600); virtualized DOM cards; Canvas2D dirty edges; semantic zoom to dots <0.45; orbit child dots/count; empty ghost node + ORBIT hint.
- [x] **7.4 Interaction** — Pointer Events pan/pinch/wheel zoom; click card → flight + unlock children burst + push other roots + focus stage;
  Backspace/Esc/breadcrumb/trail zoom out; collapse toggle; drag move/reorder/drop-on-empty with ghost target; keyboard arrows focus, Enter open, Esc back, N create,
  Alt+←/→ reorder, Alt+↑ parent, Alt+↓ child; `+`/`-` zoom; paste/drop files/URL/text; create ghost card + inline title edit.
- [x] **7.5 URL state & deep links** — `/s/{space}/n/{node}` + `?open=<comma ids>` serialized open/collapsed trail: open nodes collapsed/expanded,
  auto-expand ancestors on deep link, pushState/popstate restore, copy deep link in inspector, static links to exact expand/collapse state.
- [x] **7.6 Content stage & editor** — card→stage morph (View Transitions API optional fallback); markdown renderer with allowlist sanitizer (escape raw HTML,
  safe links rel=noopener noreferrer, headings/lists/quotes/code/emphasis/links/images local), live preview editor with debounced save (writer), PDF sandboxed iframe/viewer,
  office download/open, bookmark preview/open + favicon/title refresh on save; inspector (creator/updated, blob size/hash, download, copy deep link, rename, move, delete with subtree count).
- [x] **7.7 Realtime client (`realtime.js`)** — one EventSource per browser via Web Locks leader + BroadcastChannel fan-out with per-tab fallback;
  initial `?since=seq`; reconnect/reset snapshot refetch; pending optimistic writes reconciliation; remote upsert/delete/space rename/trash events;
  live `aria-live` announcements; offline/reconnect indicator via NOVA.
- [x] **7.8 Presence & follow/presenter** — authenticated cursor world coords throttled 20 Hz, selection ring, avatar chips; 30 s silent expiry;
  click avatar follow mode with instant detach on local input + hint; presenter/tour mode broadcast with followers riding camera; laser/reaction overlay (ephemeral, not persisted).
- [x] **7.9 Search, palette, minimap, Atlas** — Ctrl+K palette search over API with kind/creator/date filters, recent nodes, actions
  (create, trash/restore, tier, crew on/off, login/logout); minimap of open tree with viewport frame; Atlas full-space overview with root constellations, search highlights,
  viewport frame, click-to-fly; zoom-to-fit preserves focus/selection.
- [x] **7.10 Trash, undo & error UX** — trash panel listing items with restore/purge/empty; delete confirmation with subtree count;
  undo toast for create/rename/move/delete sending inverse write; 401 opens login popover preserving draft/view; error toasts; pending states.
- [x] **7.11 Crew sidekicks** — compact SVG sprites NOVA/ORBIT/ATLAS total ≤30 KB (`assets/crew/*.svg`), ≤48 px, transform/opacity idle loops 6–12 s paused off-screen/static under
  reduced motion, click targets ≥44 px on active control, aria labels, toggle persisted; semantic states (empty, login, save/sync, ask, reconnect).
- [x] **7.12 AI Ask bar & ghost suggestions** — „Frag den Mindspace" bar, streamed answer render, citation chips fly camera to node, suggestion ghost cards accept/dismiss
  (accepted create goes through normal write queue, attributed), hidden/disabled when agent unconfigured; ATLAS activity state.
- [x] **7.13 Accessibility** — canvas region label/summary, visually hidden `role="tree"` semantic mirror following visible/filtered tree, keyboard complete,
  dialogs focus trap/return, visible focus, 44 px targets, contrast ≥4.5:1, icon+label+shape for kind, aria-live, reduced-motion/transparency.
- [x] **7.14 WebUI tests** — Go tests for embedded asset presence/sizes/budgets, index references, CSP compatibility (no external URLs/CDNs), URL-state helpers if shared,
  markdown sanitizer test via JS? (sanitizer in JS; provide Go-side mirror test? better expose a tiny JS unit check or Go test for allowed tokens and manually verify);
  server tests for deep links/assets. Optional headless browser not assumed.

## Phase 8 — Documentation & polish

- [x] **8.1 `README.md`** — GitHub-style modern README modeled in structure/tone of `../go-mirror/README.md` (not content): hero SVG, badges, one-line pitch,
  TOC chips, highlights, screenshots/hero, quickstart, env table, tour, architecture mermaid, feature matrix, security, testing commands, honest limits, license.
- [x] **8.2 `assets/hero.svg`** — hand-authored dark aurora gradient hero with mindstore tree/node constellation motif, title/tagline, chips/labels, no external refs.
- [x] **8.3 Update `ARCHITECTURE.md` status markers** — `[plan]` → `[set]` for built sections; document any concrete API decisions in §4/§6 if behavior added.
- [x] **8.4 `TODO.md`** — mark completed tasks, keep remaining ideas clearly optional.
- [x] **8.5 Final gates** — `make check`, `make build`, `make test`, `make test-full`, `make test-race`; `gofmt`/`nixfmt`/`shfmt` if applicable; manual smoke run with env from Makefile.
- [x] **8.6 Commit, semver patch tag, push branch + tags** — commit message German User Impact + English technical analysis.

## Optional future ideas (not implemented)

- [ ] SQLite FTS5 index for very large spaces (current search scans the RAM image and reads Markdown files).
- [ ] Bookmark favicon fetch/upload pipeline and favicon rendering on cards.
- [ ] Native theming/font subset embedding for offline-only font rendering.
- [ ] Server-side snapshot streaming load test with >10k nodes in CI.
- [ ] SFTP/object-store backup export alongside the local zstd snapshots.
