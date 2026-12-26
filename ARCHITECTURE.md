# mindstore — Architecture

`paepcke.de/mindstore` — one static Go binary, no CGO, all assets embedded: a deep-space
canvas where users grow a tree of nodes (≤255 roots, ≤255 children per node, depth ≤255).
This document is the single source of truth for the design; `AGENTS.md` holds the
working rules. Status per section: **[set]** fixed, **[set]** designed, not yet built.

Sections, added in this order as each was designed and built: 1 Storage, 2 WebUI,
3 Mind-spaces and realtime push, 4 Node API, 5 Auth (OIDC), 6 AI agent integration.
All sections are built and marked **[set]** below; concrete endpoint and AI details
are summarized in §4 and §6 and in `README.md`.

Reading is public and barrier-free by default (every root is seeded with
`public=view`, `authenticated=modify`, creator `admin`). OIDC / Authelia login is
needed to create or modify; per-root ACLs can restrict `view`, `modify` or `admin` to
`public`, `authenticated`, a specific user or a public user list. Only root nodes hold
ACLs; every descendant inherits the root's requirement. The login entry is a small
control in the top-right HUD corner.

## 1. Storage layer

### 1.1 Engine [set]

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

### 1.2 Central write queue [set]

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

### 1.3 RAM image [set]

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

### 1.5 File store (content-addressed) [set]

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

Supplemental search text (OCR results, bookmark metadata/keywords, manual index terms)
lives beside the file store in `idx/`, one zstd-compressed file per node:

```
idx/ab/ab123456-7890-4abc-8def-1234567890ab.idx   ← first 2 hex chars of node UUID = directory
```

The layout mirrors `store/` (same two-hex sharding); files are written through
`idx/tmp/<uuid>` + fsync + atomic rename and keyed by node UUID instead of content
digest. `nodes.has_index_text` is a boolean flag recording whether the node's idx file
exists.

### 1.6 Schema [set]

Base schema (`schema.sql`, idempotent `CREATE … IF NOT EXISTS`) plus versioned
migration steps: `store.migrate` applies `schema.sql`, reads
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
  encoding   TEXT NOT NULL DEFAULT '', -- v3: '' or zstd (transparent content compression)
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
  pos          INTEGER NOT NULL CHECK (pos BETWEEN 0 AND 255), -- 0 is a writer-internal parking slot, never committed
  depth        INTEGER NOT NULL CHECK (depth BETWEEN 1 AND 255),
  child_count  INTEGER NOT NULL DEFAULT 0 CHECK (child_count BETWEEN 0 AND 255),
  kind         INTEGER NOT NULL CHECK (kind BETWEEN 0 AND 4),
  title        TEXT NOT NULL CHECK (length(title) BETWEEN 1 AND 256),
  subtitle     TEXT NOT NULL DEFAULT '' CHECK (length(subtitle) <= 1024),
  content_hash BLOB REFERENCES blobs(hash),
  has_index_text INTEGER NOT NULL DEFAULT 0 CHECK (has_index_text IN (0, 1)), -- v4: idx file exists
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

CREATE TABLE trash (                -- deleted subtree snapshot, see 1.9
  id         BLOB PRIMARY KEY CHECK (length(id) = 16),
  space_id   BLOB NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  parent_id  BLOB,
  pos        INTEGER NOT NULL,
  deleted_at INTEGER NOT NULL,
  deleted_by TEXT NOT NULL,
  payload    BLOB NOT NULL          -- zstd-compressed JSON subtree, bookmarks and governing root ACL
) STRICT;
CREATE INDEX trash_space ON trash(space_id, deleted_at);

CREATE TABLE user_lists (           -- public visible user lists, see 1.12
  id         BLOB PRIMARY KEY CHECK (length(id) = 16),
  name       TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 128),
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL
) STRICT;
CREATE UNIQUE INDEX user_lists_name ON user_lists(name COLLATE NOCASE);

CREATE TABLE user_list_members (
  list_id BLOB NOT NULL REFERENCES user_lists(id) ON DELETE CASCADE,
  email   TEXT NOT NULL CHECK (length(email) BETWEEN 3 AND 320),
  PRIMARY KEY (list_id, email)
) STRICT;

CREATE TABLE node_acl (             -- only root nodes, see 1.12
  node_id    BLOB NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  principal  TEXT NOT NULL,         -- public | authenticated | user:<email> | list:<uuid>
  permission INTEGER NOT NULL CHECK (permission BETWEEN 1 AND 3), -- 1 view, 2 modify, 3 admin
  granted_by TEXT NOT NULL,
  granted_at INTEGER NOT NULL,
  PRIMARY KEY (node_id, principal)
) STRICT;
```

Triggers reject `node_acl` rows on missing or non-root nodes; the writer also enforces
the root-only invariant when a node is promoted or demoted.

Migration v4 replaces the former `nodes.index_text` BLOB with the `has_index_text`
flag; existing text is not migrated into idx files (no backward-compatible file
migration, old databases start fresh). Migration v5 backfills the default ACL on
existing roots (`public=view`, `authenticated=modify`, creator `admin` when the
creator is a user email) and writes the equivalent ACL snapshot into legacy trash
payloads that predate the `acl` field.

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

type Permission uint8 // 0 none, 1 view, 2 modify, 3 admin
type ACLEntry struct {
    Principal  string // public | authenticated | user:<email> | list:<uuid>
    Permission Permission
    GrantedBy  string
    GrantedAt  time.Time
}
type UserList struct {
    ID        uuid.UUID
    Name      string
    Members   []string
    CreatedAt, UpdatedAt time.Time
    CreatedBy, UpdatedBy string
}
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
- **Delete**: collect the subtree and its bookmarks with a recursive CTE, compress
  them into one `trash` row, then delete the node — the foreign key cascades the
  descendants. Blob refcounts stay reserved while the subtree is in trash; the purge
  in 1.9 decrements them and deletes `blobs` rows reaching 0.
- **Spaces**: every node belongs to exactly one space. `blobs` and the file store are
  global: the same document in two spaces is stored once.

### 1.7 Maintenance round [set]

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
| 7 Trash purge | delete trash rows older than 30 days, decrement their blob refcounts and delete `blobs` rows reaching 0 (files stay; scrub reports orphans) |
| 8 Optimize | `ANALYZE`, `PRAGMA optimize` — fresh planner statistics |
| 9 Scrub | file store integrity, below |
| 10 Resume | release the write queue |

Snapshots contain the database only; the file store and idx store are not backed up. Restoring:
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

### 1.8 Dependencies [set]

| Module | Use |
|---|---|
| `modernc.org/sqlite` v1.64.0 | SQLite, no CGO |
| `github.com/zeebo/blake3` v0.3.0 | content digests |
| `github.com/klauspost/compress` v1.21.0 | zstd snapshots, trash, idx text and content compression |
| `github.com/google/uuid` | UUIDv4 |
| `github.com/pdfcpu/pdfcpu` v0.16.4 | pure-Go PDF validation, sanitization and optimization |
| `golang.org/x/net` v0.65.0 | HTML tokenizer for bookmark metadata/favicon discovery |
| `golang.org/x/image` v0.47.0 | image recompression formats, WebP/BMP decode, basicfont OCR templates |

### 1.9 Trash, restore and undo [set]

Delete is recoverable by default:

- **Trash**: a delete moves the subtree snapshot into `trash` in the same writer
  transaction as the node removal. Blob refcounts remain reserved; content stays
  readable for restore and is purged after 30 days by maintenance (1.7).
- **Restore**: the writer validates the original parent still exists and the place is
  free (capacity, depth after re-parent changes); it re-inserts the nodes and bookmarks
  with their IDs and positions, recomputes depth, and deletes the trash row. If the
  parent is gone or full the restore fails with a clear error; the UI offers a target.
- **Purge**: explicit "Papierkorb leeren" or maintenance expiry deletes the trash row,
  decrements refcounts for the payload's blob hashes and removes `blobs` rows reaching
  0; files stay in the file store and are reported by scrub if orphaned.
- **Undo**: the UI offers an undo toast for the user's recent rename, move, create and
  delete actions (an inverse write; delete undo restores from trash). The server does
  not keep a separate operation-history table beyond trash and the SSE ring.

### 1.10 Full-text search index (FTS5) [set]

- Supplemental search text is stored outside the database in zstd-compressed idx files
  under `idx/` (encoding level adapts to size: BestCompression normally,
  UltraCompression above 256 KiB): OCR results, bookmark metadata/keywords and manual
  index terms. The API accepts `index_text` on create/patch; the store writes the file
  after the commit and toggles `nodes.has_index_text`. Snapshots contain only the flag,
  not the text.
- `internal/search` maintains the `node_fts` FTS5 virtual table (`unicode61`,
  `remove_diacritics 2`) over title, subtitle, Markdown body, bookmark URL and
  decompressed idx text. At startup it rebuilds the index from RAM images/file store/idx files and then
  follows committed store change listeners; updates/deletes are batched through the
  central write queue (`OpIndexNode`/`OpDeleteIndex`/`OpResetIndex`, which skip image
  reload and event publication). `WaitIdle` makes searches deterministic after writes.
- Search queries are converted to safe prefix-AND FTS expressions (`"term"*`), filtered
  in SQL by kind/creator/date, ranked by bm25 and returned with per-field snippets and
  transparent zstd decoding of Markdown content. The legacy RAM scan remains as fallback.

### 1.11 Content check-in, OCR, compression and bookmark enrichment [set]

- **Check-in pipeline** (`internal/checkin`) runs on file uploads/content replacement and
  emits structured progress steps (`id`, `status`, `detail`, `why`) for the WebUI dialog:
  - PDF: pdfcpu validates, removes active content (`OpenAction`, `AA`, `AcroForm`,
    JavaScript/EmbeddedFiles name trees, annotations, metadata/info, outlines, etc.)
    and re-serializes with object/xref streams and optimization; text layer + embedded
    Flate/DCT images are extracted for OCR; failures keep the original bytes.
  - Bitmap images: decode, strip metadata, re-encode to the smallest sane JPEG Q82 /
    PNG BestCompression (GIF animations preserved), then OCR.
  - Markdown/text: zstd Best/Ultra compression at rest (`blobs.encoding = zstd`,
    transparently decoded by content/search/ask paths).
  - Office documents: OOXML/ODF XML text extraction (legacy binary run fallback).
  - Upload endpoint supports `?progress=ndjson` / `Accept: application/x-ndjson` streaming
    `{type:"step"}`, final `{type:"node",node}` or `{type:"error"}`.
- **OCR backend** (`internal/ocr`) is universal: images, PDFs (text layer + embedded
  raster OCR), and office documents. Engine preference: configured OpenAI-compatible
  LLM OCR (`OPENAI_OCR_URL`, `OPENAI_OCR_TOKEN` / `OPENAI_OCR_API_KEY`,
  `OPENAI_OCR_MODEL`, plus `OPENAI_OCR_BASE_URL` alias) → `tesseract` CLI discovered at
  startup (`MINDSTORE_OCR_LANG` optional) → pure-Go native template OCR fallback
  (Otsu threshold, line/glyph segmentation, embedded basicfont templates).
- **Bookmark enrichment** (`internal/enrich`): SSRF-safe fetcher (direct IP dial after
  DNS allowlist, private/link-local/CGNAT/multicast blocking, redirect revalidation,
  size caps, timeouts, no proxy), HTML metadata/heading/link extraction, SVG-preferred
  favicon fetch with active-SVG rejection and `/favicon.ico` fallback, `llms.txt`,
  `sitemap.xml` (including sitemap index depth 1) and depth-1 same-origin entry/index
  pages. Results produce the favicon blob/media and an aggregated zstd idx file.
  Favicon endpoints: public `GET /nodes/{node}/favicon`, authenticated `POST` upload and
  `POST .../favicon/fetch`.

### 1.12 Rights, ACLs and user lists [set]

Three monotonic levels: `view` (read the subtree: snapshot, node, content, favicon,
search, Atlas context, SSE), `modify` (add children, edit fields/content, upload,
favicon, move within a root) and `admin` (replace the root ACL, delete, restore, purge,
change root boundaries). Roles/principals: `public` (everyone, including anonymous),
`authenticated` (any valid session), `user:<email>` (normalized lowercase address) and
`list:<uuid>` (member of a user list). Effective permission is the maximum matching
grant; the `OIDC_ADMIN_GROUP` session is implicitly `admin` everywhere. `system` is an
internal actor for background enrichment and bypasses user checks.

- **Root-only inheritance**: ACL rows exist only for root nodes (`parent_id IS NULL`).
  Every descendant's effective permission is evaluated against its root; leaf nodes
  never carry separate rows. `store.Image` loads ACL rows with the nodes; permission
  evaluation also uses the store's in-memory list snapshot.
- **Default ACL**: a new root is created with `public=view`, `authenticated=modify` and
  `user:<creator>=admin` (skipped for `system`). Migration v5 applies the same to
  existing roots. An explicit empty ACL grants nothing (only the global admin group);
  there is no implicit public fallback once rows were written.
- **User lists**: globally visible (public `GET /api/v1/lists[ /{list}]`, members and
  creator included); any authenticated user can create one; only its creator or a
  global admin may update/delete it. Names are unique case-insensitively; members are
  validated, lowercased and deduped. Deleting a list removes ACL rows that referenced
  it and publishes `acl.changed` for the affected roots. Lists are stored in SQLite,
  cached in an immutable in-memory snapshot swapped after commit (like §1.3).
- **Mutations** (server pre-check for clean errors + writer check inside the same
  transaction as the change):
  - create/add child: `modify` on the parent's root; creating a root only needs a
    session and seeds the default ACL;
  - update/content/favicon/upload: `modify` on the node's root;
  - move within one root / reorder roots: `modify` on that root; cross-root move:
    `admin` on the source root and `modify` on the destination root; promoting a child
    to a root requires `admin` on the source root and copies the source ACL; demoting a
    root under another node requires `admin` on both involved roots and drops its ACL;
  - delete: `admin`; trash payload stores the governing root ACL snapshot;
  - restore/purge/empty trash: `admin` on the stored ACL (plus `admin` on the target
    root when restoring under a parent); restoring as a root restores the saved ACL;
  - replace ACL: `admin` on that root; entries are validated (known permissions/
    principals, existing list for `list:`) and replaced atomically.
- **Read filtering**: snapshot, node/content/favicon, search, Atlas context, space
  counts and trash list only expose roots with `view`; unauthorized node reads return
  404. The snapshot meta carries `permissions` for the requester's visible roots so the
  UI can gate controls. SSE events carry their root internally and are filtered for
  every live subscriber and every ring replay; global `acl.changed` / `list.changed`
  events make clients refetch the filtered snapshot.
- **Events**: ACL replacement and list deletion emit `acl.changed` (`root_id`); list
  create/update/delete emit `list.changed` across spaces. Both are published after the
  commit and image/list swap.

## 2. WebUI — Mission Control // Crew-Assisted Observatory [set]

### 2.1 One idea

The tree is a galaxy, the camera is a spaceship, and the identity is Mission Control:
a deep-space observatory with a focused, crew-assisted interface. A strict
255/255/255 tree is flown as a spatial
canvas with ballistic focus choreography; three small functional crew sidekicks —
NOVA (Systems Engineer), ORBIT (Navigator) and ATLAS (Crew Agent) — give empty,
system and AI states a recognizable personality without heavy
graphics. Reading is public and barrier-free; login only unlocks writing (2.3). The
design targets baseline business laptops with Firefox/LibreWolf first: energy comes
from choreography and timing, not from GPU effects (2.7). Prior art splits in two
camps: graph/whiteboard tools are flat, or presentation ZUIs fly but are linear and
disorienting; mindstore binds free spatial flight with a strict collapsible tree and
adds live presence, grounded AI and a recoverable trash.

### 2.2 Stack, assets and rendering discipline

- No framework, no npm, no build step: plain ES modules and CSS, embedded in the
  binary like every other asset. A tiny spring engine (~30 lines) replaces an
  animation library; no dependency is loaded at runtime from the network.
- **No WebGL, no 3D rotation on content.** Nodes are DOM cards moved with
  `translate` + `scale` only. Depth comes from scale, opacity fog and a pre-baked
  backdrop — not from tilt; perspective or `translateZ` resamples text into a blurry
  bitmap.
- Layers back to front: static pre-baked backdrop (aurora gradients + fine grain on a
  fixed element), edge Canvas2D (dirty-redrawn, viewport-sized), node layer (DOM
  cards), HUD/palette/popover, crew sprite layer.
- Virtualisation: a node card exists in the DOM only while it is inside 1.5× the
  viewport and larger than the dot level-of-detail. Mounted-card and DPR budgets are
  tiered in 2.7: ≤150 Lite, ≤300 Balanced, ≤600 Cinematic; style writes batched once
  per animation frame. Below scale 0.45 a node degrades to a dot with its kind icon
  and colour (semantic zoom).
- `will-change` is set on gesture start and removed at rest; it never lives in a
  stylesheet.
- **Baseline-first platform use**: self-contained assets, embedded Open Sans WOFF2
  regular/semibold (88 KB total, German glyphs, tabular numerals), no external fonts or
  telemetry. Optional
  APIs are feature-detected enhancements only: View Transitions API (card → stage
  morph), Popover API (palette/menus), `content-visibility`; all have plain-DOM
  fallbacks and none is required in Firefox ESR/LibreWolf.
- **Ship budget** for the shell (excluding snapshot data): HTML+CSS+JS ≤ ~250 KB gzip,
  JS ≤ ~60 KB gzip, crew sprites ≤ ~30 KB total, font subset ≤ ~120 KB; no
  Chromium-only or GPU-only feature is required for full read/write use.

### 2.3 Access, login and session

**Public read by default, barrier-free.** Every root with the default `public=view`
grant keeps every read path open without authentication and without a login wall:
scene load, space snapshot, SSE change stream, node content, search, Atlas and
downloads. Roots whose ACL removes `public=view` are hidden from unauthorized
snapshots, search, content and SSE (1.12). The scene renders immediately for anonymous
visitors; `/api/auth/me` is checked asynchronously only to update the HUD corner.
Anonymous visitors can pan, zoom, focus, read content, search and follow the live view.

**Corner login.** A small control sits in the top-right HUD corner:

- Anonymous: a compact „Anmelden" button with the provider label (`OIDC_PROVIDER_NAME`,
  default „Authelia"). Clicking opens a small glass-lite popover/card — brand logo
  (dark variant), the configured `MINDSTORE_LOGIN_LINE1..3` lines, a short read-only
  hint, and one primary button „Mit Authelia anmelden" which starts OIDC login; a
  button can also navigate directly to `/api/auth/login`.
- Creating, modifying, moving, uploading, restoring, deleting or sending presence
  requires login. If an anonymous user attempts a write, the action is not optimistically
  applied; the login popover opens and the intended target/draft is preserved.
- Rights are per root (1.12): `modify` unlocks add/edit/move/upload controls; `admin`
  unlocks delete/restore and the root ACL editor; `view` keeps content read-only. The UI
  derives controls from the snapshot's `permissions` map and the inspector offers
  „Rechte" on roots for admins.
- Authenticated: the corner control becomes the avatar/name chip with a menu
  („Listen verwalten", „Abmelden", admin actions for `OIDC_ADMIN_GROUP`). Lists are
  publicly readable and any authenticated user can create one; the ACL editor assigns
  `public`, `authenticated`, specific users or lists to `view`/`modify`/`admin`. Logout
  drops write rights and presence; public reading continues seamlessly.

The session is an absolute 21 days from login: HttpOnly, Secure, SameSite=Lax signed
cookie (HMAC-signed), OIDC callback `/api/auth/callback`, state/nonce validated
and writes protected against CSRF (same-origin + header/origin check). No silent
renewal: at expiry reading continues, the corner shows „Anmelden" again, the next
write returns 401 and opens the login popover while keeping the view
(`/s/{space}/n/{node}`) and unsaved text in place. Authelia's own "remember me"
session is typically longer, so the second click normally needs no password.

Provider label is configurable; do not hardcode the IdP name in UI or docs. Canonical
brand/auth environment names: `BRAND_NAME`, `BRAND_COMPANY_NAME`, `BRAND_LOGO_URL`,
`BRAND_LOGO_DARK_URL`, `BRAND_VENDOR_URL`, `MINDSTORE_LOGIN_LINE1..3`, `OIDC_ISSUER`,
`OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_REDIRECT_URL`, `OIDC_ADMIN_GROUP`,
`OIDC_PROVIDER_NAME`.

### 2.4 Visual language — Mission Control

The visual identity is the Mission Control system (static aurora, subtle grid, fine
grain, HUD chips, crew cards, <35 KB gzip):

- **Atmosphere**: true-black/deep-indigo base with pre-baked static aurora radial
gradients, a faint grid and static fine grain (tiny data-URI noise) that also dithers
banding. No runtime blur filters, no animated grain, no full-screen blend modes. In
true black / OLED skin the background uses pure black.
- **Glass-lite chrome**: HUD, popovers, inspector and the login popover use translucent
fill + 1px specular rim + inset highlight and small shadow — the glass look without
`backdrop-filter`. Optional blur is a Cinematic-only enhancement on fixed chrome,
never on node cards or over the moving canvas; `prefers-reduced-transparency`
forces opaque surfaces.
- **Typography**: one embedded subset variable sans with tabular numerals; tabular
times; German UI text. Focus may animate weight/tracking on the single focused
card only; no layout-thrashing animated text.
- **Colour**: low-saturation accent per node kind (plain, bookmark, markdown, PDF,
office document), one distinct signal accent for selection/action; kind is always
icon + label + shape as well as colour (never colour alone), contrast ≥4.5:1.
- **Native theming**: CSS tokens switch between deep-space dark (default) and a light
  skin via `prefers-color-scheme`; a HUD control/palette action cycles system/dark/light
  and persists the choice. Surfaces, fields, lifts and backdrop recolor from tokens;
  `prefers-reduced-motion` stills the check-in spinner.
- **Crew art**: NOVA, ORBIT and ATLAS use compact brand-approved sprites matching the
Mission Control palette; no neon/cyberpunk clichés.

### 2.5 The scene, creation and drag/drop

- **Empty** (no roots): one ghost node at the center, a dim ring, ORBIT pointing at it
and the hint „Doppelklick, um den ersten Knoten zu schaffen". Anonymous readers see
it too; the hint opens the login popover when they try to create.
- **Roots**: up to 255 roots in a loose orbit around the center, closed, scaled to fit,
kind icon + title + subtitle. At overview scale they degrade to kind dots; the Atlas
(2.8) is the readable 255-root overview. A closed node shows its children as an
**orbit** of small dots around it — one dot per child up to 12, then dots plus a count.
- **Card**: glass-lite surface with rim light, icon by kind (bookmark shows favicon),
title, one-line subtitle, updated time, presence marker. Hover: scale 1.03, rim
brightens. Drag (authenticated): follows pointer with inertia; drop on another card
moves under it (target soft ring); drop between siblings reorders; drop on empty space
moves to root (within limits). Anonymous drags open the login popover instead.
- **Keyboard move/reorder**: arrows move focus; `Alt+←/→` reorder sibling position;
`Alt+↑` moves to parent; `Alt+↓` moves under selected child — WCAG 2.2 single-pointer
alternative for every drag operation.
- **Create**: double-click empty space or `N` spawns a card at the pointer (authenticated
only; otherwise login popover); it pops in from scale 0.6 with a slight overshoot and
takes focus for typing the title. `Esc` cancels.
- **Drop/paste creation** (authenticated): dropping or pasting files creates the right
kind (markdown `.md`, PDF, office document); pasted URLs create a bookmark; pasted
text creates a markdown/plain node. Show a ghost target/insertion preview; multi-file
uploads queue with progress and completion via NOVA.
- Read-only visitors can pan, zoom, focus, open the content stage, search, use Atlas,
follow public updates and read everything; write controls are gated by login rather
than blocked by a wall.

### 2.6 Focus — the signature move and content stage

Click a card:

1. **Flight**: the camera flies to the clicked node on a subtle curved arc (damped
spring, no camera overshoot). A single speed-line/vignette overlay fades in proportion
to camera velocity; edges fade to luminous threads during fast flight and redraw crisp
at rest (performance + visual signature).
2. **Unlock**: the node settles at center at full scale; its children burst radially in
a staggered wave, inner ones first, each with an outward velocity kick and settle
overshoot.
3. **Push**: every other root is shoved outward along its direction from the center with
an impulse falling with distance — near ones fly far, far ones barely move.
4. **Context**: ancestors remain visible as a dim trail toward the top, siblings shrink
into an outer ring, deeper open branches scale down ring by ring; fog and scale show
depth.
5. **Content stage**: the focused card morphs (View Transitions API where available,
otherwise a short crossfade+scale) into a stage with its children in a halo. It opens
the matching surface: markdown editor with live preview, sandboxed PDF viewer, office
document download/open, bookmark preview/open, and an inspector (creator, timestamps,
blob size/hash, move/rename/trash, copy deep link). Readers see read-only content;
editing requires login.

Click a child to dive again; `Backspace`, the trail or a breadcrumb chip zooms out with
the same flight reversed. Collapse folds children back into the orbit. Keyboard:
arrows move focus between parent/children/siblings, `Enter` opens, `Esc` steps back,
`N` creates.

### 2.7 Motion, performance tiers and baseline hardware

| Motion | Spring (damping ratio ζ / stiffness) | Why |
|---|---|---|
| camera flight | ζ 0.9, k 700 | calm, never overshoots |
| layout shift, push, collapse | ζ 0.8, k 380 + impulse | physical, a touch of bounce |
| spawn, pop-in | ζ 0.6, k 800 | playful accent, short |
| colour, opacity | ζ 1.0 | never overshoots |

One integrator (semi-implicit Euler, fixed 120 Hz substeps) drives every JS motion.
The loop runs **only while something is active**; at rest there is no rAF loop, no
redraw, no CSS filter animation. Pause everything when `document.visibilityState` is
hidden. Animate only `transform` and `opacity`; no blur/filter/shadows on moving cards;
`will-change` only during active gesture/flight.

**Rendering tiers** — default **Auto** starts in Lite and measures real frame timing
during interaction; it promotes to Balanced only after sustained p95 frame ≤18 ms over
2 s (never auto-promotes to Cinematic); it downgrades immediately on slow frames.
Manual pin persists (localStorage, in-memory fallback).

| Tier | When | Backdrop | DOM cards | DPR cap | Edges | Crew/motion |
|---|---|---|---|---|---|---|
| **Lite** | Auto start, `prefers-reduced-motion`, `hardwareConcurrency ≤ 4`, software rendering | Static pre-baked aurora/grid/grain; no parallax; no backdrop-filter | ≤150 | 1.0 | Simplified Canvas2D, dirty redraw; fade to thread during fast flight | Small transform/opacity idle only; static under reduced motion |
| **Balanced** | Auto promotion on stable frames | Static aurora; optional 2-layer slow transform-only parallax | ≤300 | 1.25 | Canvas2D dirty redraw; fade during fast flight | Full springs + basic crew reactions |
| **Cinematic** | Explicit opt-in only | Static + optional slow aurora drift; optional backdrop-filter on fixed HUD/login only | ≤600 | 2.0 | Full edge canvas | Full choreography + richer crew reactions |

- Under `prefers-reduced-motion`: no flights, no parallax drift, no impulses, static
crew — targets dissolve; direct manipulation (drag, pinch, wheel) stays.
- Under `prefers-reduced-transparency`: opaque panels instead of glass-lite.
- **Budgets**: shell HTML+CSS+JS ≤ ~250 KB gzip, JS ≤ ~60 KB gzip, crew sprites ≤ ~30 KB
total, embedded font subset ≤ ~120 KB; long tasks <50 ms; release gate runs on a
4-core/8 GB VM with integrated graphics and software rendering (e.g.
`MOZ_WEBRENDER=0` / `LIBGL_ALWAYS_SOFTWARE=1`) in Firefox ESR/LibreWolf on Windows
and Linux.
- **Canvas rules**: viewport-sized Canvas2D only; draw visible edges/dots only;
batch paths, no per-edge save/restore/shadow; pre-rendered dot glyphs; DPR capped per
tier; no canvas redraw while idle.
- **Gestures**: Pointer Events + pointer capture, `touch-action: none`, wheel with
`ctrlKey` pinch zoom, two-finger/trackpad pan, drag threshold, momentum decay;
44×44 px touch targets.

### 2.8 Orientation, search and company

- **Trail + minimap + Atlas**: ancestor trail, live minimap of the open tree with
viewport frame, and a full-space **Atlas** overview (root constellations, search
highlights, viewport frame, click-to-fly). Zoom-to-fit preserves the current focus and
selection (avoids the Obsidian Canvas trap where fit jumps away from the selection).
- **URL state**: `/s/{space}/n/{node}` plus serialized open trail/branch state; deep links
auto-expand ancestors; reload, share and browser back/forward land on the same view.
- **Command palette** `Ctrl/⌘ K`: instant search over titles and full text (SQLite
FTS5 or an equivalent native index; semantic search through the agent when configured),
filters by kind/creator/date, recent nodes, and actions (create, move, trash/restore,
present, tier, crew on/off, login/logout). Keyboard-first with arrow navigation.
- **Presence** (authenticated users only; anonymous readers are not listed): avatar
chips, selection rings, and **live cursors** in world space — throttled ~20 Hz while
moving (adaptive lower under crowd), interpolated client-side, no trails, idle fade,
paused when tab hidden, server relays latest-wins and never stores/replays; silent
for 30 s = gone.
- **Follow mode**: clicking an avatar/presence chip makes the camera spring-track that
peer; any local input immediately detaches with a „Folgen beendet" hint.
- **Presenter/Tour mode**: an authenticated presenter drives the camera, followers ride
along; optional ephemeral laser pointer and emoji reactions rendered on an overlay,
never stored or replayed.
- Keyboard-first overall: arrows move focus, `Enter` opens, `Esc` steps back, `N` creates.

### 2.9 Content, files, security and recovery

- **Content stage** (see 2.6): markdown edits with live preview and a sanitizing
renderer (allowlist; raw HTML disabled); PDF shown in a sandboxed embed/viewer; office
documents open/download; bookmarks open in a new tab with `noopener noreferrer` and
show favicon/title. Content edits are authorized writes; anonymous readers get clean
read-only views.
- **Uploads**: drag/drop or paste, kind detection, size limits, content-addressed
deduplication in the file store (1.5), progress + completion/error surfaced through NOVA;
copy deep link and download actions in the inspector.
- **Trash and undo**: delete shows subtree count confirmation and moves the subtree to
trash (1.9); restore from trash UI; undo toast for recent create/rename/move/delete
actions sends the inverse write; maintenance purges after 30 days.
- **Failure handling**: optimistic changes are marked pending; server rejection hydrates
the authoritative node and shows a clear error toast; a 401 opens the login popover
and preserves the draft/target; offline/reconnect states are visible via NOVA. No
silent data loss; server-authoritative LWW applies to concurrent edits.
- **Security**: self-hosted assets only, strict CSP, CSRF/origin checks on writes,
sanitized markdown, sandboxed PDFs, safe download headers, no remote calls from
LibreWolf; public read is intentional, writes always require a valid session.

### 2.10 Crew sidekicks — NOVA, ORBIT, ATLAS

Small functional companions in the Mission Control visual language,
never decoration and never blocking content:

| Mascot | Role | Where it lives | Cheap state reactions |
|---|---|---|---|
| **ORBIT** | Navigator | Empty state, breadcrumb/trail, Atlas/minimap corner, tour/follow mode | Points to ghost node on first run; glides along the camera arc; click opens Atlas |
| **NOVA** | Systems Engineer | Login popover, save/sync, reconnect, write rejection, maintenance, upload progress | Commit stamp/ack pulse, calm reconnect pose, friendly error state; click opens system status |
| **ATLAS** | Crew Agent | „Frag den Mindspace" bar, agent activity stream, citation chips, ghost suggestions | Pulses while agent reads, flies marker to cited node, thinking/suggested/done poses; click opens Ask bar |

- Assets: simplified/compressed brand-approved SVG/WebP sprites derived from the Mission
Control palette (≤ ~10 KB each, ≤ ~30 KB total); loaded lazily, never giant inline SVG parsed on
the main thread.
- Motion: wrapper `transform`/`opacity` only, 2–3-keyframe blink/bob loops (6–12 s),
paused off-screen, static under `prefers-reduced-motion`; no continuous JS timers.
- Size ≤48 px, hit target ≥44 px only on the active control, accessible label and
keyboard equivalent; decorative copies `aria-hidden`; global „Crew an/aus" toggle in
the HUD persisted per user; German captions; mascots never carry sole status meaning.

### 2.11 AI-native canvas (hooks for §6, ATLAS)

- **Ask bar** in the palette/HUD: „Frag den Mindspace" — grounded answers based on node
titles/content with citation chips; clicking a citation flies the camera to the source
node. Streaming response via `fetch` `ReadableStream` (POST), not `EventSource`.
- **Non-destructive suggestions**: agent proposes ghost cards/halos or a summary node
(„Verbinde/vergleiche Auswahl"); user accepts or dismisses; nothing mutates silently.
Accepted or agent-authored changes go through the normal write queue, are attributed
and visibly pending until acknowledged.
- **Agent presence**: ATLAS represents the agent's activity stream; an optional
follow-agent toggle lets the camera follow its reading/editing; all agent edits are
attributed, reversible via undo/trash and subject to the same validation limits.
- If `OPENAPI_AGENT_*` is not configured, AI controls hide/disable gracefully; full-text
search still works. Agent permissions/endpoint detail belong to §6.

### 2.12 Accessibility

- Canvas container is a labelled region with a concise text summary; a visually hidden
**semantic tree mirror** (nested lists / `role="tree"`) follows the same filtered tree
so screen-reader users can navigate, search and act without spatial vision.
- Full keyboard operation: arrows focus parent/children/siblings, `Enter` opens,
`Esc` steps back, `N` creates, `+`/`-` zoom, keys pan; move/reorder/into-parent have
keyboard commands (no drag-only operations, WCAG 2.2 2.5.7); visible focus never
obscured; dialogs/popovers have names, focus return and traps.
- `aria-live` announcements for remote changes, uploads, AI suggestions and undo/trash
actions; contrast ≥4.5:1; kind and presence shown by icon/shape/label as well as
colour; 44×44 px targets; reduced-motion and reduced-transparency respected; crew
labels and off switch; all UI text German. Target WCAG 2.2 AA / BFSG-ready.

### 2.13 Firefox, LibreWolf and baseline compatibility

- Target minimum: Firefox ESR 128+ and LibreWolf on Windows 10/11 and Linux, 1366×768
or 1080p, integrated graphics or software rendering. No WebGL, no mandatory
`backdrop-filter`, no Chromium-only CSS or APIs; feature-detect View Transitions,
Popover, `content-visibility`, OffscreenCanvas alternatives and degrade cleanly.
- Native APIs relied on are available in Firefox: ES modules, Pointer Events,
`EventSource`, Web Locks + BroadcastChannel, ResizeObserver/IntersectionObserver,
`prefers-reduced-motion`, `prefers-reduced-transparency` where supported.
- No external fonts, CDNs, telemetry or runtime network calls beyond same-origin
application/API/OIDC routes; CSP self-only; works with LibreWolf privacy protections
and strict same-origin cookies.
- Release checks include the software-rendered 4-core/8 GB matrix and frame-time
measurements from the Lite tier.

## 3. Mind-spaces and realtime push [set]

### 3.1 Mind-spaces

A mind-space is one tree with up to 255 roots, shared by many users at once. Default
roots are **publicly readable without authentication**; per-root ACLs (1.12) can
restrict `view`, `modify` or `admin` to public, authenticated users, specific users or
lists. Writes require a session plus the matching root permission; space creation/
renaming remains an `OIDC_ADMIN_GROUP` action (§5). The application holds any number
of spaces in one database (1.6); each space has its own RAM image, change-event
sequence and subscriber hub. URLs carry the space: `/s/{space}`; focus deep links are
`/s/{space}/n/{node}`.

### 3.2 Server push: SSE

Reads are public; clients write with ordinary `POST`/`PATCH`/`DELETE` requests carrying
the session cookie and read changes over **one `EventSource` per browser** (not per
tab) at `GET /api/v1/s/{space}/events?since={seq}`. Push is one-directional, which is
exactly what SSE is built for (auto-reconnect, `Last-Event-ID`, plain HTTP through
proxies); writes here are a few per minute per user, so WebSockets are unnecessary.

- **Initial handoff**: `EventSource` cannot set custom headers and only sends
`Last-Event-ID` automatically on reconnect; the initial cursor is therefore the
`since` query parameter from the snapshot's `seq`. A gap older than the 1024-event ring
receives a `reset` event and the client refetches the snapshot.
- **Leader tab**: a browser tab elected with `navigator.locks` owns the EventSource and
fans events to other tabs via `BroadcastChannel`; if it closes, another tab is elected;
fallback is one EventSource per tab where Web Locks/BroadcastChannel are unavailable.

Per space a **hub** goroutine owns the subscriber set (register / unregister / publish
through channels, no locks); hubs are created lazily only for existing spaces:

- The event is serialized once; every subscriber gets the same bytes.
- Each subscriber has a small bounded channel; a full buffer evicts that subscriber
(the hub closes its channel, the browser reconnects) — one slow client never stalls
others or the writer.
- Every event carries the space's sequence number `seq`; the ring of the last 1024
events answers `Last-Event-ID`/`since`. A gap yields `reset` (refetch snapshot).
- Heartbeat comment every 15 s keeps proxies/NATs open; headers:
`Content-Type: text/event-stream`, `Cache-Control: no-cache, no-transform`,
`X-Accel-Buffering: no`, flushed after every event.
- Reverse proxies must not buffer the stream (Caddy flushes SSE by itself,
`flush_interval -1` forces it; nginx needs `proxy_buffering off`, HTTP/1.1 upstream and
a raised read timeout). HTTP/2 matters: HTTP/1.1 allows only six connections per host
across tabs.

Events: `hello` (you or anonymous, users online, current `seq`), `node.upsert` (whole
node after server normalization, including affected parents and shifted siblings),
`node.delete`, `space.rename`, `trash.*`, `acl.changed`, `list.changed`, `presence`,
`presence.leave`, `reset`. Node events are tagged with their root internally and the
hub filters live broadcast and ring replay per subscriber using the root `view`
permission (1.12), so hidden roots never leak titles, URLs or hashes over SSE; global
`acl.changed`/`list.changed` events tell every client to refetch the filtered snapshot.
The stream itself is public for anonymous readers (default-public roots);
authenticated subscribers additionally see presence. **Presence is ephemeral**: view,
selection, live cursor position, laser/reactions of authenticated users, sent at most
~20 Hz while moving, relayed latest-wins, never stored, never replayed; a client silent
for 30 s is shown as gone. On session expiry/logout the client leaves presence and
continues reading anonymously.

### 3.3 Writes and consistency

1. Writes require a valid session and the required root permission (`modify` or
   `admin`, 1.12); anonymous attempts and unauthorized actions are rejected before
   optimistic application, and anonymous attempts open the login popover (2.3).
2. The client applies its own change immediately and marks it pending.
3. The write queue commits the batch and swaps the RAM image.
4. The hub publishes `node.upsert`/`node.delete`/`trash.*` with the server's result
   (final position, depth, timestamps, and the parent/sibling nodes whose
   `child_count` or `pos` changed); the client reconciles and clears `pending`.
5. Incoming events touching one of the client's own pending changes are dropped until
   its acknowledgement arrives — the local change is the better guess; on rejection
   the authoritative node is hydrated and an error toast shown (2.9).

The server is the only authority and orders every change, so conflicting edits resolve
per field, last write wins; a move under a full parent, a cycle or a 256th level is
rejected with an error for that node. No CRDT, no operational transform: both exist
for editing without a central authority, and there is one here.

### 3.4 Snapshot, replay and scale

On load the client reads `GET /api/v1/s/{space}` (public for default roots). The
default response is a streamed gzip-compressed NDJSON snapshot: a header line with
space metadata, auth state hint, visible-root `permissions` and `seq`, then only nodes
from roots the requester may `view`, depth-first (plus bookmarks); `Accept:
application/json` returns one JSON object for small spaces. The header's `seq` seeds
the stream via `?since={seq}` so no change is lost or applied twice.

The snapshot is streamed incrementally so large spaces do not block first paint; the
client builds its RAM image as lines arrive and mounts only visible cards. The server
caps snapshot response memory and relies on the RAM image; operator tooling can report
space size in the HUD status popover (NOVA).

### 3.5 Ephemeral realtime limits

Presence, cursors, laser pointer and reactions are coalesced and rate-limited per
connection (latest-wins; excess drops at the hub), authorized only for authenticated
users, paused when the tab is hidden/idle, and never persisted. Anonymous readers get
node/space change events and snapshot reads but do not appear in the user list. A
slow subscriber is evicted, never waited for.

## 4. Node API [set]

Implemented under `/api/v1` (`internal/server`):

- **Public reads** (filtered to roots with `view`): `GET /api/v1/spaces`,
  `GET /api/v1/s/{space}` (gzip NDJSON stream by default, JSON with
  `Accept: application/json`; meta carries `permissions` for visible roots),
  `GET /api/v1/s/{space}/events?since={seq}` (SSE with `Last-Event-ID`, 15 s heartbeat,
  per-subscriber root filtering), `GET /api/v1/s/{space}/search?q=&kind=&creator=&from=&to=`,
  `GET /api/v1/s/{space}/nodes/{node}`, `GET /api/v1/s/{space}/nodes/{node}/content`
  (safe download/inline headers, PDF CSP sandbox), `GET .../nodes/{node}/favicon`,
  `GET /api/v1/s/{space}/trash` (view-filtered), `GET /api/v1/lists`,
  `GET /api/v1/lists/{list}` (public user lists).
- **Authenticated writes** (session cookie + `X-Mindstore-CSRF: 1` + same-origin check +
  root `modify` unless noted): `POST /api/v1/s/{space}/nodes`,
  `PATCH /api/v1/s/{space}/nodes/{node}`, `PUT /api/v1/s/{space}/nodes/{node}/content`,
  `POST /api/v1/s/{space}/nodes/{node}/move`, `POST /api/v1/s/{space}/upload`,
  `POST /api/v1/s/{space}/nodes/{node}/favicon`,
  `POST /api/v1/s/{space}/nodes/{node}/favicon/fetch`,
  `POST`/`DELETE /api/v1/s/{space}/presence`. `DELETE /api/v1/s/{space}/nodes/{node}`,
  `POST /api/v1/s/{space}/trash/{trash}/restore`, `DELETE /api/v1/s/{space}/trash/{trash}`,
  `DELETE /api/v1/s/{space}/trash` require root `admin`.
- **Rights and lists**: `GET /api/v1/s/{space}/nodes/{node}/acl` (root `admin`) returns
  root entries; `PUT /api/v1/s/{space}/nodes/{node}/acl` (root `admin`, CSRF) replaces
  them with `{entries:[{principal,permission}]}`; `POST /api/v1/lists` (any session +
  CSRF), `PATCH`/`DELETE /api/v1/lists/{list}` (list creator or global admin).
- **Admin**: `POST`/`PATCH /api/v1/spaces`, `GET /api/v1/admin/status`,
  `POST /api/v1/admin/maintenance`.
- Error mapping: validation `400`, login required `401`, CSRF/permission/admin `403`,
  missing `404`, limit/conflict/cycle `409`, presence rate limit `429`, closed `503`.
- **Permissions in snapshots**: meta/JSON includes `permissions: {root_id:
  "view"|"modify"|"admin"}` for the requester; hidden roots/nodes/trash entries are
  omitted and direct node/content/favicon reads of hidden roots return `404`.

## 5. Auth (OIDC) [set]

- **Authorization**: anonymous = read-only on roots with `public=view` (snapshot, SSE,
  search/Atlas/downloads, lists) plus presence-free; authenticated = root-level
  `modify` creates/edits/moves/uploads and presence; root `admin` changes ACLs and
  deletes/restores/purges; global `OIDC_ADMIN_GROUP` is implicit `admin` everywhere and
  creates/renames spaces and runs maintenance. Roles `public`, `authenticated`,
  `user:<email>` and `list:<uuid>` are assigned per root ACL (1.12).
- **Flow**: OIDC Authorization Code (state + nonce validated; PKCE supported/optional),
  callback `/api/auth/callback`, login entry `/api/auth/login`, logout
  `/api/auth/logout`, session probe `/api/auth/me`. Session cookie absolute 21 days,
  HttpOnly, Secure, SameSite=Lax, HMAC-signed; no silent renewal.
- **UI**: read first; small top-right login chip/button when anonymous, avatar/menu
  when logged in; login popover keeps the view/draft; 401 on write opens it without
  losing work; logout drops presence and write rights while reading continues.
- **Config**: canonical names in 2.3; provider label from `OIDC_PROVIDER_NAME`
  (default Authelia), never hardcoded; all configured brand lines/logo (including
  dark variant) rendered. `Makefile` and `nixos/module.nix` must use the same names and
  `/api/auth/callback` redirect URL.

## 6. AI agent integration [set]

`internal/agent` calls an OpenAI-compatible `POST {OPENAPI_AGENT_URL}/chat/completions`
with bearer `OPENAPI_AGENT_TOKEN` and `OPENAPI_AGENT_MODEL`. `POST /api/v1/s/{space}/ask`
streams NDJSON chunks `{delta}` and finishes with `{done:true,citations:[…],suggestions:[…]}`.
Citations are parsed from `[node:ID]` and validated against the real node set (unknown or
hallucinated IDs are dropped). Suggestions are parsed from validated `SUGGEST:` lines,
returned as ghost cards and never written until a signed-in user accepts them through the
normal write queue. Without configuration the Ask bar, ATLAS and endpoint hide/return 503.
