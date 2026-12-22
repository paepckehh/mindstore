CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value ANY
) STRICT;

CREATE TABLE IF NOT EXISTS blobs (
  hash       BLOB PRIMARY KEY CHECK (length(hash) = 64),
  size       INTEGER NOT NULL CHECK (size >= 0),
  media_type TEXT NOT NULL,
  refcount   INTEGER NOT NULL CHECK (refcount > 0),
  created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS spaces (
  id         BLOB PRIMARY KEY CHECK (length(id) = 16),
  name       TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 128),
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS nodes (
  id           BLOB PRIMARY KEY CHECK (length(id) = 16),
  space_id     BLOB NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  parent_id    BLOB REFERENCES nodes(id) ON DELETE CASCADE,
  pos          INTEGER NOT NULL CHECK (pos BETWEEN 0 AND 255),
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
CREATE UNIQUE INDEX IF NOT EXISTS nodes_sibling_pos ON nodes(space_id, parent_id, pos);
CREATE INDEX IF NOT EXISTS nodes_roots ON nodes(space_id) WHERE parent_id IS NULL;
CREATE INDEX IF NOT EXISTS nodes_content ON nodes(content_hash) WHERE content_hash IS NOT NULL;

CREATE TABLE IF NOT EXISTS bookmarks (
  node_id      BLOB PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
  url          TEXT NOT NULL,
  checked_at   INTEGER NOT NULL,
  favicon_hash BLOB REFERENCES blobs(hash)
) STRICT;

CREATE TABLE IF NOT EXISTS trash (
  id         BLOB PRIMARY KEY CHECK (length(id) = 16),
  space_id   BLOB NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  parent_id  BLOB,
  pos        INTEGER NOT NULL,
  deleted_at INTEGER NOT NULL,
  deleted_by TEXT NOT NULL,
  payload    BLOB NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS trash_space ON trash(space_id, deleted_at);
