# AGENTS.md

`paepcke.de/mindstore` — one static Go binary, no CGO, all assets embedded: a deep-space
canvas with a tree of nodes (≤255 roots, ≤255 children per node, depth ≤255).
`ARCHITECTURE.md` is the design source of truth; keep it, this file and `README.md` in
sync with every change that alters behavior.

## Workflow — every task, no exceptions

1. **Format + check**: `make check` (gofmt, go vet, `go mod tidy -diff`); `nixfmt` on
   `*.nix`, `shfmt` on `*.sh`.
2. **Build**: `make build`.
3. **Test**: `make test` (short, parallel, bounded by two timeouts); `make test-full`
   when a change touches a `testing.Short()`-guarded test; `make test-race` after
   sweeping commits and before a release. Tests run in parallel and must be
   `t.Parallel()`-safe; no test or build may run unbounded.
4. **Commit message**: „User Impact" (German, what changes for the WebUI user), then
   the exact technical analysis of the change (English).
5. **Tag**: bump the patch segment only, never reuse, move or delete a tag.
6. **Push**: `make push` (pull, push, tags).
7. **Bug-hunt** (on request): separate verified bugs from suspicions, fix only
   reproduced or code-path-proven defects, each with a test that fails before and
   passes after; report the rest.

## Cornerstones — never traded away

- Single binary, `CGO_ENABLED=0`, every asset embedded (`embed.FS`), SQLite via
  `modernc.org/sqlite` only; dependencies must be pure Go.
- Everything an agent needs to know about the storage design, its rules and its
  gotchas is in `ARCHITECTURE.md` §1 — read it before touching `internal/store` or
  `internal/filestore`.

## Frontend and realtime invariants

The design and its reasons are in `ARCHITECTURE.md` §2–§3; these rules hold on their own:

- Plain ES modules and CSS, embedded, no framework and no build step. Text stays
  crisp only when nodes are moved with `translate` + `scale`; never apply
  perspective, rotation or `translateZ` to a node card, and never keep
  `will-change` in a stylesheet.
- All motion runs through the one spring engine. Camera flights never overshoot,
  and `prefers-reduced-motion` replaces flights, impulses and parallax with a
  dissolve.
- Node cards are mounted only while visible. Do not render a whole subtree into the
  DOM.
- Change events are published only after the commit and the RAM image swap, and
  carry the space's `seq`. Presence is never stored and never replayed. A slow
  subscriber is evicted, never waited for.
- The server orders every change; there is no CRDT and no operational transform.
  Client-side optimistic changes are marked pending and reconciled on the server's
  acknowledgement.
- The view lives in the URL (`/s/{space}/n/{node}`); a reload or a returning session
  must land on the same view.
- UI text is German.

## Storage invariants

- Writes go through the central write queue only. No handler, job or test helper
  writes SQLite on its own; reads of nodes come from the RAM image.
- The RAM image is updated only after the SQLite commit of the batch. Code that
  publishes before committing breaks crash consistency.
- Node IDs are random UUIDv4 only. No counters, no sortable or stateful IDs.
- Fan-out and depth limits (255 roots, 255 children, 255 levels) are enforced by the
  schema (`CHECK` constraints on `child_count` and `depth`, the root count per space
  by the writer). Do not add a second application-side limit.
- Schema changes are migration steps in strictly ascending order, each one
  transaction that bumps `meta.schema_version`. `schema.sql` stays idempotent
  (`CREATE … IF NOT EXISTS`), and a fresh database must end up with the same schema
  as a step-by-step upgraded one.
- File-store paths are derived from the content digest. Files are written
  through `tmp/` plus rename, never modified in place, never deleted automatically;
  the scrub reports, it does not repair.
- Backups are database-only zstd snapshots; the file store is never part of a backup.
