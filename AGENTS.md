# AGENTS.md

`paepcke.de/mindstore` — one static Go binary, no CGO, all assets embedded: a deep-space
canvas with a tree of nodes (≤255 roots, ≤255 children per node, depth ≤255). Default
roots are publicly readable and barrier-free; OIDC login unlocks writes. Per-root ACLs
(`view`, `modify`, `admin`) grant rights to `public`, `authenticated`, specific users or
public user lists; only roots carry ACLs and all descendants inherit them.
`ARCHITECTURE.md` is the design source of truth; keep it, this file and `README.md` in
sync with every change that alters behavior.

## Workflow — every task, no exceptions

1. **Format + check**: `make check` (gofmt, go vet, `go mod tidy -diff`); `nixfmt` on
   `*.nix`, `shfmt` on `*.sh`.
2. **Build**: `make build`.
3. **Test**: `make test` (short, parallel, bounded by two timeouts); `make test-full`
   when a change touches a `testing.Short()`-guarded test; `make test-race` after
   sweeping commits and before a release. Tests run in parallel and must be
   `t.Parallel()`-safe; no test or build may run unbounded. WebUI release checks include
   the baseline-hardware / Firefox ESR / LibreWolf / software-rendering matrix in
   `ARCHITECTURE.md` §2.13.
4. **Commit message**: „User Impact" (German, what changes for the WebUI user), then
   the exact technical analysis of the change (English).
5. **Tag**: bump the patch segment only, never reuse, move or delete a tag.
6. **Push**: `make push` (pull, push, tags).
7. **Bug-hunt** (on request): separate verified bugs from suspicions, fix only
   reproduced or code-path-proven defects, each with a test that fails before and
   passes after; report the rest.

## Cornerstones — never traded away

- Single binary, `CGO_ENABLED=0`, every asset embedded (`embed.FS`), SQLite via
  `modernc.org/sqlite` only; dependencies must be pure Go. No external fonts, CDNs,
  telemetry or runtime network calls beyond same-origin application/API/OIDC routes.
- **Public read by default, auth-gated write, root ACLs**: roots with a `public=view`
  grant (the default: `public=view`, `authenticated=modify`, creator `admin`, global
  `OIDC_ADMIN_GROUP` `admin`) are readable without authentication and without a login
  wall. Rights levels are `view`, `modify` (add/edit/move/upload) and `admin` (change
  ACLs, delete/restore/purge). Principals are `public`, `authenticated`,
  `user:<email>` and `list:<uuid>` (publicly visible user lists any authenticated user
  may create). Only root nodes store ACLs; every descendant inherits its root's ACL.
  Login is a small top-right HUD control (`Anmelden` / avatar menu); provider label
  comes from `OIDC_PROVIDER_NAME`, never hardcoded.
- Target baseline business hardware first: Firefox ESR 128+ and LibreWolf on Windows
  and Linux, integrated graphics or software rendering. No WebGL, no mandatory
  `backdrop-filter`, no Chromium-only requirement; feature-detect enhancements.
- Everything an agent needs to know about the storage design, its rules and its
  gotchas is in `ARCHITECTURE.md` §1 — read it before touching `internal/store` or
  `internal/filestore`.

## Frontend and realtime invariants

The design and its reasons are in `ARCHITECTURE.md` §2–§3; these rules hold on their own:

- Plain ES modules and CSS, embedded, no framework and no build step. Text stays
  crisp only when nodes are moved with `translate` + `scale`; never apply
  perspective, rotation or `translateZ` to a node card, and never keep
  `will-change` in a stylesheet.
- Only `transform` and `opacity` animate on canvas elements. No runtime blur/filter,
  animated grain, animated full-screen blend modes or large shadows on moving cards.
  The rAF/spring loop sleeps completely at rest and pauses on hidden tabs; edges redraw
  dirty only, fade to a thread during fast flight; `will-change` is transient.
- All motion runs through the one spring engine. Camera flights never overshoot,
  and `prefers-reduced-motion` replaces flights, impulses and parallax with a
  dissolve; `prefers-reduced-transparency` makes glass-lite surfaces opaque.
- Node cards are mounted only while visible. Render tiers cap cards and DPR: Lite
  ≤150/1.0, Balanced ≤300/1.25, Cinematic ≤600/2.0; default Auto starts Lite and
  promotes only on measured frame time. Do not render a whole subtree into the DOM.
- Crew sidekicks (NOVA, ORBIT, ATLAS) are compact compressed sprites (≤30 KB total),
  transform/opacity idle only, paused off-screen, static under reduced motion; ≤48 px,
  labelled/keyboard-equivalent when clickable, toggleable in the HUD, never the sole
  carrier of meaning, never blocking content.
- All mutating actions require a session; on 401 or anonymous attempt open the login
  popover without losing the view or draft. The UI gates create/edit/move/upload on
  root `modify` and delete/ACL editing on root `admin`, keeping read-only controls
  visible for `view`. Logout drops presence and write rights; reading continues. OIDC
  redirect URL is `/api/auth/callback`; brand/auth env names follow
  `ARCHITECTURE.md` §2.3 and must match across `Makefile` and `nixos/module.nix`.
- Content security: sanitize markdown with an allowlist (no raw HTML), sandbox PDF
  embeds, open bookmarks with `noopener noreferrer`, CSP self-only, CSRF/origin checks
  on writes. Uploads and edits are authenticated only.
- Change events are published only after the commit and the RAM image swap, and
  carry the space's `seq`. Anonymous readers receive the filtered read stream: snapshot,
  search, content, trash and SSE events are scoped to roots the requester may `view`,
  including ring replay; `acl.changed`/`list.changed` trigger a snapshot reload. The
  browser uses one shared EventSource (leader tab via Web Locks + BroadcastChannel),
  initial cursor via `?since={seq}` because EventSource cannot set initial
  `Last-Event-ID`/headers. Presence and live cursors are authenticated only,
  ephemeral, latest-wins, rate-limited, never stored and never replayed. A slow
  subscriber is evicted, never waited for.
- The server orders every change; there is no CRDT and no operational transform.
  Client-side optimistic changes are marked pending and reconciled on the server's
  acknowledgement; rejects hydrate authoritative state; anonymous writes are never
  optimistically applied.
- The view lives in the URL (`/s/{space}/n/{node}` plus open trail); a reload or a
  returning session must land on the same view.
- Accessibility is part of the UI model: a visually hidden semantic tree mirror follows
  the canvas tree; every drag move/reorder has a keyboard/single-pointer alternative;
  focus is visible, targets are ≥44 px, contrast ≥4.5:1, remote changes announce via
  `aria-live`.
- AI never mutates silently: answers carry citations, suggestions are ghost cards until
  accepted, and accepted/agent writes go through the central write queue with visible
  attribution and pending state.
- UI text is German. Fonts are embedded (Open Sans WOFF2), theming follows
  system/dark/light tokens, and search runs live against FTS5 with safe DOM highlighting
  (never innerHTML for excerpts).

## Storage invariants

- Writes go through the central write queue only. No handler, job or test helper
  writes SQLite on its own; reads of nodes come from the RAM image.
- The RAM image is updated only after the SQLite commit of the batch. Code that
  publishes before committing breaks crash consistency.
- Node IDs are random UUIDv4 only. No counters, no sortable or stateful IDs.
- Fan-out and depth limits (255 roots, 255 children, 255 levels) are enforced by the
  schema (`CHECK` constraints on `child_count` and `depth`, the root count per space
  by the writer). Do not add a second application-side limit.
- Delete is soft by default: the subtree snapshot moves to `trash`, blob refcounts stay
  reserved until purge; restore is validated by the writer; purging is maintenance or
  explicit. No file is ever modified in place or deleted automatically.
- Schema changes are migration steps in strictly ascending order, each one
  transaction that bumps `meta.schema_version`. `schema.sql` stays idempotent
  (`CREATE … IF NOT EXISTS`), and a fresh database must end up with the same schema
  as a step-by-step upgraded one.
- File-store paths are derived from the content digest. Files are written
  through `tmp/` plus rename, never modified in place, never deleted automatically;
  the scrub reports, it does not repair.
- Backups are database-only zstd snapshots; neither the file store nor the idx store
  is part of a backup.
- Supplemental search text lives zstd-compressed in
  `idx/<first 2 hex>/<node-uuid>.idx` files (same two-hex sharding as `store`); the
  database stores only the `nodes.has_index_text` boolean flag. Markdown text content
  may be zstd-compressed via `blobs.encoding` and is decoded transparently on reads.
  FTS5 is maintained only by `internal/search` through the write queue.
- Check-in processing (PDF sanitize/optimize, image recompression, OCR, bookmark crawler)
  is pure Go except optional tesseract; outbound bookmark fetches must stay SSRF-safe
  (resolved-IP allowlist, no proxy, redirect validation, size/time caps).
- ACLs live only on root nodes (`node_acl`, enforced by schema trigger and writer) and
  are inherited by the whole subtree; the RAM image carries them and the writer checks
  every permission in the same transaction as the mutation. User lists are global,
  publicly readable, created by any authenticated user, and deleting a list removes
  ACL grants that referenced it. Trash payloads retain a snapshot of the governing root
  ACL so restore/purge/list stay permission-checked. Writes that move a subtree across
  roots require `admin` on the source root, `modify` on the destination root; promoting
  a child to a root copies the source ACL, demoting a root drops its ACL.
