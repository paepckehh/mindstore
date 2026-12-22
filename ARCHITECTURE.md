# mindstore — Architecture

`paepcke.de/mindstore` — one static Go binary, no CGO, all assets embedded: a deep-space
canvas where users grow a tree of nodes (≤255 roots, ≤255 children per node, depth ≤255).
This document is the single source of truth for the design; `AGENTS.md` holds the
working rules. Status per section: **[set]** fixed, **[plan]** designed, not yet built.

Planned sections, added in this order as each is designed: 1 Storage, 2 WebUI,
3 Mind-spaces and realtime push, 4 Node API, 5 Auth (OIDC), 6 AI agent integration.
§1 is designed, §2–§3 are designed as a vision and drive §4–§5; none is built yet.

## 1. Storage layer

### 1.1 Engine [plan]

SQLite through `modernc.org/sqlite` (pure Go, SQLite 3.54.1), `database/sql` only — no ORM.

**In-memory + WAL on disk — what SQLite can do.** A `:memory:` database cannot use WAL:
`journal_mode=WAL` on it silently stays `memory` (WAL needs a `-wal` and an `-shm` file
next to a real database file). The durable-in-memory variants found in prior art:

| Variant | Verdict |
|---|---|
| A. On-disk DB, WAL, large page cache + `mmap_size`, plus our own RAM image (1.3) | **chosen** — reads never touch SQLite, WAL on disk, crash-safe |
| B. `:memory:` main DB, periodic backup API snapshots to disk | rejected — loses every write since the last snapshot, no WAL at all |

So "in memory" is realized twice: SQLite keeps its pages in RAM (page cache + mmap), and
every node is additionally held in the process-wide RAM image that serves reads.

Connection setup — two pools on the same file, pragmas in the DSN so every connection
of a pool gets them (`_pragma=` values run per connection; pass a `file:` URI or
SQLite's own parameters are dropped):

| Pragma | Writer | Readers | Why |
|---|---|---|---|
| `journal_mode(WAL)` | WAL | WAL | readers never block the writer |
| `synchronous(FULL)` | FULL | — | one fsync per committed batch; the queue (1.2) amortizes it. `NORMAL` = up to one checkpoint of commits lost on power failure |
| `foreign_keys(1)` | on | on | cascades, hash references |
| `busy_timeout(5000)` | 5000 | 5000 | BUSY waits instead of failing |
| `cache_size(-131072)` | 128 MiB | 32 MiB | per-connection page cache, negative = KiB |
| `mmap_size(268435456)` | 256 MiB | 256 MiB | reads without a read() copy |
| `wal_autocheckpoint(1000)` | default | — | ~4 MB WAL, small WAL = fast readers |
| `_txlock=immediate` | immediate | — | writer takes the write lock at `BEGIN` |

Writer pool: `SetMaxOpenConns(1)` — one connection, one goroutine (1.2). Reader pool:
bounded (`SetMaxOpenConns(4)`); each connection has its own page cache and libc thread
state, an unbounded pool piles up under load. `page_size` stays at SQLite's default: it
cannot change after entering WAL and no measured gain justifies pinning it.

`sqlite.Fdatasync(true)` after the first successful commit-only measurement — it is
a process-wide switch and seccomp filters must allow `fdatasync` (left off until the
systemd filter is written). Keep `modernc.org/libc` at the version `modernc.org/sqlite`
pins in its `go.mod`.

### 1.2 Central write queue [plan]

All writes — node create/update/move/delete, bookmark side data, blob refcounts — go
through `store.Writer`; nothing else writes. SQLite serializes writers anyway, and the
commit fsync (not the statement) dominates cost, so queued operations are committed in
groups (group commit, as bbolt `Batch`/Badger `WriteBatch` do).

```
caller → Enqueue(ops...) → *Future ──▶ ring channel (bounded)
                                             │
        writer goroutine ◀───────────────────┘
        take ≤ 500 ops, or all queued once the oldest has waited 50 ms
        BEGIN IMMEDIATE · apply · COMMIT · update RAM image · resolve futures
```

- `Future.Wait(ctx) error` gives read-your-writes: the ack arrives only after the
  batch is committed and published to the RAM image.
- Flush triggers: 500 queued operations, oldest waiting 50 ms, an explicit `Flush`,
  `Close` (drain everything first).
- The channel is bounded (65536 operations); producers block — backpressure, never an
  unbounded queue.
- A failed batch rolls back as a whole and is replayed operation by operation, each in
  its own transaction, so one invalid operation fails alone with its own error. The
  replay is safe because the batch transaction left nothing behind.
- Rule checks that need the committed state (parent exists, root count) are executed by
  the writer inside its transaction; the single connection makes them race-free.
- The RAM image is updated strictly after `COMMIT` returned — it is a projection of
  committed state and can never be ahead of the WAL. The image swap is followed by the
  push of the batch's change events (3.3), so subscribers never see an event the image
  does not already hold.

### 1.3 RAM image [plan]

`store.Image` holds every node, one image per space: a map `id → *Node` and per node
the children as a `[]*Node` sorted by position. Nodes are immutable values: an edit
allocates a new `Node` and replaces the pointer; appending a child copies the parent's
children slice. A `sync.RWMutex` per space guards the maps — the writer holds the write
lock only for the pointer swap after a commit, readers take the read lock to pick
pointers and then read lock-free. Tree reads (children, ancestors, subtree) resolve
pointers in memory. SQLite is read only where SQL is the right tool: integrity
check, maintenance, later full-text search.

Startup: open, migrate, `SELECT` all nodes ordered by depth, build the images, then serve.

### 1.4 Identity and time [set]

- **Node ID**: UUIDv4, 16 bytes from `crypto/rand` (`github.com/google/uuid`,
  `uuid.NewRandom`), no counter, no state. Stored as `BLOB(16)`, shown as the canonical
  36-character text. 122 random bits: at 10^12 nodes the collision probability is about
  5·10^-14; the primary key would reject a collision anyway.
- **Timestamps**: Unix nanoseconds since the epoch, UTC, `INTEGER` (int64) in SQLite,
  `time.Time` (UTC) in Go. Never driver time strings.
- **Creator / last modifier**: email address as given by the IdP, `TEXT`, validated
  with `net/mail.ParseAddress` at the API boundary.

### 1.5 File store (content-addressed) [plan]

`internal/filestore` — one directory, no database needed to resolve a path. Every
stored object (document, favicon) is addressed by its BLAKE3-512 digest
(`github.com/zeebo/blake3`, pure Go with generated SIMD assembly): 64 bytes, shown as
64 lowercase hex characters.

```
store/ab/abcdef…64 hex chars…   ← 2 hex characters (first byte) = directory
```

The directory prefix keeps the per-directory file count low (git's loose-object
layout; 1 million objects = ~3900 files per directory). `Sum` in Go is `[64]byte`.

Write protocol: stream into `store/tmp/<uuid>`, hashing while copying, `fsync`, then
`rename` to the final path — a file at its content-address path is always complete. An
existing target means deduplication: the new temporary file is discarded, the existing
one kept. Files are never modified in place and never deleted automatically.

The database stores only the checksum: `blobs` has one row per digest with a reference
count, nodes reference the digest. One PDF attached to 50 nodes is stored once.

### 1.6 Schema [plan]

Base schema (`schema.sql`, idempotent `CREATE … IF NOT EXISTS`) plus versioned
migration steps, as in chrony: `store.migrate` applies `schema.sql`, reads
`meta.schema_version`, then runs every step above that version, each in one
transaction that bumps the version; steps must be strictly ascending. Tables are
`STRICT` so a wrong storage class is rejected instead of coerced.

```sql
CREATE TABLE meta (                 -- schema_version (INTEGER), key material
  key   TEXT PRIMARY KEY,
  value ANY
) STRICT;

CREATE TABLE blobs (                -- one row per stored object, see 1.5
  hash       BLOB PRIMARY KEY CHECK (length(hash) = 64),
  size       INTEGER NOT NULL CHECK (size >= 0),
  media_type TEXT NOT NULL,
  refcount   INTEGER NOT NULL CHECK (refcount > 0),
  created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE spaces (               -- one mind-space, see §3
  id         BLOB PRIMARY KEY CHECK (length(id) = 16),  -- the seeded default space is all-zero bytes ending in 0x01
  name       TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 128),
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL
) STRICT;

CREATE TABLE nodes (
  id           BLOB PRIMARY KEY CHECK (length(id) = 16),
  space_id     BLOB NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  parent_id    BLOB REFERENCES nodes(id) ON DELETE CASCADE,
  pos          INTEGER NOT NULL CHECK (pos BETWEEN 1 AND 255),
  depth        INTEGER NOT NULL CHECK (depth BETWEEN 1 AND 255),
  child_count  INTEGER NOT NULL DEFAULT 0 CHECK (child_count BETWEEN 0 AND 255),
  kind         INTEGER NOT NULL CHECK (kind BETWEEN 0 AND 4),
  title        TEXT NOT NULL CHECK (length(title) BETWEEN 1 AND 256),
  subtitle     TEXT NOT NULL DEFAULT '' CHECK (length(subtitle) <= 1024),
  content_hash BLOB REFERENCES blobs(hash),
  created_at   INTEGER NOT NULL,
  created_by   TEXT NOT NULL,
  updated_at   INTEGER NOT NULL,
  updated_by   TEXT NOT NULL,
  CHECK ((depth = 1) = (parent_id IS NULL))
) STRICT;
CREATE UNIQUE INDEX nodes_sibling_pos ON nodes(space_id, parent_id, pos);
CREATE INDEX nodes_roots ON nodes(space_id) WHERE parent_id IS NULL;
CREATE INDEX nodes_content ON nodes(content_hash) WHERE content_hash IS NOT NULL;

CREATE TABLE bookmarks (            -- side table of kind 1
  node_id      BLOB PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
  url          TEXT NOT NULL,
  checked_at   INTEGER NOT NULL,
  favicon_hash BLOB REFERENCES blobs(hash)
) STRICT;
```

Go types (`internal/store`):

```go
const MaxRoots, MaxChildren, MaxDepth = 255, 255, 255

type Kind uint8 // 0 plain node, 1 bookmark, 2 markdown, 3 pdf, 4 office document
type Sum [64]byte

type Space struct {
    ID         uuid.UUID
    Name       string
    CreatedAt  time.Time
    CreatedBy  string
}

type Node struct {
    ID                                  uuid.UUID
    Space                               uuid.UUID
    Parent                              uuid.UUID // uuid.Nil = root
    Pos, Depth, ChildCount              uint16
    Kind                                Kind
    Title, Subtitle                     string
    Content                             Sum // zero = no document
    CreatedAt, UpdatedAt                time.Time
    CreatedBy, UpdatedBy                string
}
type Bookmark struct{ URL string; CheckedAt time.Time; Favicon Sum }
```

Rules the schema enforces by itself:

- **Fan-out cap**: adding a child runs `UPDATE nodes SET child_count = child_count + 1`,
  the `CHECK (child_count <= 255)` makes the 256th child fail inside SQLite — no
  count query, no application-side check can drift.
- **Depth cap**: the writer writes `parent.depth + 1`; `CHECK (depth <= 255)` rejects
  a 256th level.
- **Sibling positions** are unique within a space (`nodes_sibling_pos`); NULL
  parents are distinct in a unique index, so several roots coexist. Deleting a child
  shifts the younger siblings left, positions stay gapless 1..child_count.
- **Root cap** (≤255 roots per space): counted by the writer inside its transaction —
  at most 255 rows, no extra column.
- **Delete**: collect the subtree with a recursive CTE, decrement the refcount of
  every referenced blob (delete `blobs` rows reaching 0), then delete the node — the
  foreign key cascades the descendants.
- **Spaces**: every node belongs to exactly one space. `blobs` and the file store are
  global: the same document in two spaces is stored once.

### 1.7 Maintenance round [plan]

`store.Maintenance` runs daily at 00:00:00 UTC, in this order; each step logs its
result and duration; a failed step is logged and the round continues.

| Step | Action |
|---|---|
| 1 Quiesce | drain the write queue, hold it: no write is in flight |
| 2 Integrity | `PRAGMA integrity_check` on the live database; anything but `ok` is logged as an error with the full report |
| 3 Snapshot | `wal_checkpoint(TRUNCATE)`, then `VACUUM INTO` a temporary file — a consistent, defragmented copy, no free pages, readers stay served |
| 4 Verify | open the copy with `mode=ro&immutable=1`, `PRAGMA quick_check` must be `ok` |
| 5 Compress | zstd (`github.com/klauspost/compress/zstd`, pure Go) at `SpeedUltraCompression` — the binary-tree optimal parser of zstd level 19, the highest level the library offers — into `mindstore-YYYYMMDD.db.zst.tmp`, decode it once against the copy, then rename |
| 6 Rotate | delete snapshots beyond the newest 14 |
| 7 Optimize | `ANALYZE`, `PRAGMA optimize` — fresh planner statistics |
| 8 Scrub | file store integrity, below |
| 9 Resume | release the write queue |

Snapshots contain the database only; the file store is not backed up. Restoring:
stop the service, decompress a snapshot to the database path, delete stale
`-wal`/`-shm` sidecars, start. Snapshots are written with mode 0600.

The database is not closed for the round: `VACUUM INTO` and `integrity_check` run on
the open connection, and closing would only drop the warm page cache.

**Scrub** walks the file store with a bounded number of workers, recomputes BLAKE3-512
of every file and compares it with its path name, and logs:

- damaged: file whose digest differs from its name;
- missing: `blobs` row whose file does not exist;
- orphan: file no `blobs` row references.

Damaged files are listed with the nodes referencing them; nothing is repaired,
modified or deleted automatically.

### 1.8 Dependencies [plan]

| Module | Use |
|---|---|
| `modernc.org/sqlite` v1.64.0 | SQLite, no CGO |
| `github.com/zeebo/blake3` v0.3.0 | content digests |
| `github.com/klauspost/compress` v1.21.0 | zstd snapshots |
| `github.com/google/uuid` | UUIDv4 |

## 2. WebUI — the mind-space [plan: vision]

### 2.1 One idea

The tree is a galaxy, the camera is a spaceship. Nodes are real, crisp surfaces —
not blurred sprites — floating in depth; every state change is a physical event: a
focus jump flies the camera in, children burst out of their parent, the other roots are
shoved aside ballistically and settle. Prior art splits in two camps, and neither has
both halves: graph and whiteboard tools (TheBrain, Cosmograph, Miro, Obsidian Canvas)
are fast but flat and unstructured, or slow at scale; presentation ZUIs (Prezi) fly but
are linear and disorienting. mindstore binds the two: free spatial flight over a strict,
collapsible 255/255/255 tree whose structure is visible at every zoom level.

### 2.2 Stack

- No framework, no npm, no build step: plain ES modules and CSS, embedded in the
  binary like every other asset. A tiny spring engine (~30 lines) replaces an
  animation library.
- **No WebGL, no 3D rotation on content.** Nodes are DOM cards moved with
  `translate` + `scale` only. Scale keeps text pixel-crisp; perspective or
  `translateZ` resamples text into a blurry bitmap. Depth comes from scale, fog
  (opacity by distance), shadow, and a parallax backdrop — not from tilt.
- Layers, back to front: backdrop canvas (starfield dust, slow parallax with the
  camera), edge canvas (curves from parent to child, redrawn per frame), node layer
  (DOM cards), HUD (path, palette, presence, minimap).
- Virtualisation: a node card exists in the DOM only while it is inside 1.5× the
  viewport and larger than the dot level-of-detail. Budget: ≤ ~600 mounted cards,
  style writes batched once per animation frame. Below scale 0.45 a node degrades to
  a dot with its kind color (semantic zoom).
- `will-change` is set on gesture start and removed at rest; it never lives in a
  stylesheet.

### 2.3 Login

The scene loads first: an empty dark space with slow drifting dust. Over it, one glass
card — brand logo, one line, one button „Anmelden mit Authelia". Nothing else.
After login the card dissolves and the first mind-space flies in.

The session is an absolute 21 days from login: HttpOnly, Secure, SameSite=Lax, a
signed value (chrony's scheme). No silent renewal — at expiry the login card fades in
over the untouched scene, the view (focus node, space) is kept in the URL
(`/s/{space}/n/{node}`), and one click on the button returns to it. Authelia's own
"remember me" session defaults to one month, longer than ours, so the second click
normally needs no password.

### 2.4 The scene

- **Empty** (no roots): one ghost node at the center, a dim ring and the hint
  „Doppelklick, um den ersten Knoten zu schaffen".
- **Roots**: up to 255 root cards in a loose ring around the center, all closed, scaled
  to fit, kind-colored icon, title, subtitle. A closed node shows its children as an
  **orbit** of small dots around it — one dot per child up to 12, then dots plus a
  count. The orbit is the collapsed state made visible.
- **Card**: frosted dark glass with a fine rim light, icon by kind (plain, bookmark
  with its favicon, markdown, PDF, office document), title, one-line subtitle,
  updated time. Hover: scale 1.03, rim brightens. Drag: follows the pointer with
  inertia. Drop on another card: moves under it (target gets a soft ring).
- **Create**: double-click empty space or `N` spawns a card at the pointer; it pops
  in from scale 0.6 with a slight overshoot and takes focus for typing the title.

### 2.5 Focus — the signature move

Click a card:

1. **Flight**: the camera flies to the clicked node (damped spring, no overshoot on
   the camera — overshoot on the camera is what makes zoom interfaces nauseating).
2. **Unlock**: the clicked node settles at the center at full scale; its children
   burst out of it radially in a staggered wave (inner ones first), each with an
   outward velocity kick so it overshoots and swings back.
3. **Push**: every other root is shoved outward along its direction from the center
   with an impulse falling with distance — near ones fly far, far ones barely move.
4. **Context**: ancestors stay visible as a dim trail behind (smaller, toward the top),
   siblings of the focus shrink into an outer ring, deeper open branches scale
   down ring by ring. Fog and scale tell the depth.

Click a child to dive again; `Backspace`, the trail or a breadcrumb chip zooms out with
the same flight in reverse. Collapse folds the children back into the orbit.

### 2.6 Motion language

| Motion | Spring (damping ratio ζ / stiffness) | Why |
|---|---|---|
| camera flight | ζ 0.9, k 700 | calm, never overshoots |
| layout shift, push, collapse | ζ 0.8, k 380 + impulse | physical, a touch of bounce |
| spawn, pop-in | ζ 0.6, k 800 | playful accent, short |
| color, opacity | ζ 1.0 | never overshoots |

One integrator (semi-implicit Euler, fixed 120 Hz substeps) drives everything.
`prefers-reduced-motion`: no flights, no parallax drift, no impulses — targets are
reached with a short dissolve; direct manipulation (drag, pinch, wheel) stays.

### 2.7 Orientation and company

- **Trail + minimap**: the ancestor trail and a small live schematic of the open tree
  with the viewport frame (a zoomable interface without an overview loses its users).
- **Command palette** `Ctrl/⌘ K`: instant search over titles of the whole space, jump
  to any node with a flight.
- **Presence**: other users appear as small avatar chips on the card they look at, a
  count in the HUD; click a chip to fly to their view.
- Keyboard-first: arrows move focus between parent, children and siblings, `Enter`
  opens, `Esc` steps back, `N` creates.

Style: true-black deep space, one accent color per node kind (low saturation), a single
embedded sans font with tabular numerals, tabular time, no gradients, no glow —
restraint is the style. Dark only; an OLED skin uses pure black.

## 3. Mind-spaces and realtime push [plan]

### 3.1 Mind-spaces

A mind-space is one tree with up to 255 roots, shared by many users at once. The
application holds any number of spaces in one database (1.6); each space has its own
RAM image, its own change-event sequence and its own subscribers. URLs carry the space:
`/s/{space}`. Creating and naming spaces is an admin action (5).

### 3.2 Server push: SSE

Clients write with ordinary `POST`/`PATCH`/`DELETE` requests and read changes over one
`EventSource` per tab at `GET /api/v1/s/{space}/events`. Push is one-directional,
which is exactly what SSE is built for (auto-reconnect, `Last-Event-ID`, plain HTTP
through proxies); the bidirectional traffic of Figma or Google Docs is what WebSockets
are for, and the writes here are a few per minute per user.

Per space a **hub** goroutine owns the subscriber set (no locks, register / unregister /
publish through channels):

- The event is serialized once; every subscriber gets the same byte slice.
- Each subscriber has a small buffered channel; a full buffer evicts that subscriber
  (the hub closes its channel, the browser reconnects) — one slow client never stalls
  the others or the writer.
- Every event carries the space's sequence number `seq`; a ring of the last 1024
  events per space answers `Last-Event-ID`. A gap older than the ring gets a `reset`
  event instead of silence: the client refetches the snapshot.
- A comment heartbeat every 15 s keeps proxies and NATs open; headers:
  `Content-Type: text/event-stream`, `Cache-Control: no-cache, no-transform`,
  `X-Accel-Buffering: no`, flushed after every event.

Events: `hello` (you, users online, current `seq`), `node.upsert` (the whole node after
the server normalized it), `node.delete`, `space.rename`, `presence`,
`presence.leave`, `reset`. **Presence is ephemeral**: view and selection of a user,
  sent by the client at most 10 times per second, relayed latest-wins, never stored,
  never replayed; a client silent for 30 s is shown as gone.

The reverse proxy must not buffer the stream (Caddy flushes `text/event-stream` by
itself, `flush_interval -1` forces it; nginx needs `proxy_buffering off`, HTTP/1.1 to
the upstream and a raised read timeout). Serving over HTTP/2 matters: HTTP/1.1
allows a browser only six connections per host, across all tabs.

### 3.3 Writes and consistency

1. The client applies its own change immediately and marks it pending.
2. The write queue commits the batch, the RAM image is swapped.
3. The hub publishes `node.upsert` with the server's result (final position, depth,
   timestamps); the client reconciles and clears `pending`.
4. Incoming events that touch one of the client's own pending changes are dropped
   until its own acknowledgement arrives — the local change is the better guess.

The server is the only authority and orders every change, so conflicting edits resolve
per field, last write wins; a move under a full parent, a cycle or a 256th level is
rejected with an error for that node. No CRDT, no operational transform: both exist
for editing without a central authority, and there is one here.

Snapshot on load: `GET /api/v1/s/{space}` returns every node of the space with the
`seq` at that moment; the client opens the stream with that `seq` as `Last-Event-ID`, so
no change is lost and none is applied twice.

## 4–6. Node API, auth, agent

Not yet designed. §2 and §3 fix what the API must provide: node CRUD and move, content
upload and download, snapshot, events, presence, search, spaces.
