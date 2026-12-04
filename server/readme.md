# Synapse Local Server — API Specification

## Overview

A lightweight HTTP server (written in **Go**) that runs as a local daemon on
the developer's machine. It receives `CollectedContent` payloads from the
Synapse Chrome extension and persists each item as a **Markdown file with YAML
Front Matter**. Images are sent as **base64** by the extension and saved to
local disk by the server.

> **Why Go?**  
> Single static binary, ~5–10 MB idle RSS, capable stdlib HTTP server.

---

## File Layout

Content and operational data (views / likes / comments / …) are stored in two
**separate roots**:

```
<storage_root>/                      # content only
└── <year>/                          # 2026
    └── <month>/                     # 05
        ├── <day>-<platform>-<title-or-content>.md
        └── images/
            └── <short_id>_<n>.<ext>   # Saved images

<metrics_root>/                      # engagement metrics only
└── <platform>/                      # bilibili | x | wxh | ...
    └── <year>/                      # 2026
        └── <month>/                 # 05
            └── <day>-<title>.md     # one file per item
```

Markdown filenames are readable. The title part uses `title` when present;
otherwise it uses the first 8 characters of `text`. If two different items
resolve to the same filename, the server appends the first 8 characters of the
SHA-256 URL hash.

### Markdown File Format

```markdown
---
id: "aa1783c36ca7450f"
hash_id: "aa1783c36ca7450f0372106d3630ec..."  # full SHA-256 of URL
source: "X"
type: "text"
title: "A readable post title"
url: "https://x.com/user/status/12345"
original_date: "2026-05-14T08:00:00Z"
collected_at: "2026-05-14T15:30:00+08:00"
author_username: "kamalei"
author_display_name: "Kamal Lei"
status_id: "12345"                 # X only. Durable id. Dedupe on this, not on url.
conversation_id: "100"             # X only. Root status id. Equals status_id for an original post.
in_reply_to_status_id: "99"        # X only. Parent status id. Omitted when this post is not a reply.
in_reply_to_username: "someone"    # X only. Screen name, without @.
thread_position: 1                 # X only. 0-based index. 0 is the root. Omitted when unknown.
tags:
  - "ai"
  - "tools"
images:
  - "images/aa1783c36ca7450f_0.jpg"
images_remote_fallback:    # only present if base64 decode failed
  - "https://pbs.twimg.com/..."
videos:
  - "https://video.twimg.com/..."
links:
  - "https://example.com"
status: "collected"
server_version: "2"
---

Post text content here.

![image](images/aa1783c36ca7450f_0.jpg)
```

X posts are identified by `status_id` (the `/status/<id>` snowflake), not by the
full URL. The URL still embeds the screen name, so a rename or a
`twitter.com` / `?s=` / `/photo/1` variant used to be stored as a second file.
`/collect` and `/upsert` now treat those as the same post. `hash_id` stays the
id of the first file so already-published items keep a stable `id`.

Thread fields are omitted when X did not expose them. `conversation_id` equals
`status_id` for an original post. `thread_position` is `0` for that root and is
left out when hidden replies make the index unknown. Other platforms do not
get these keys.

### Metrics File Format

Metrics live under `<metrics_root>/<platform>/<year>/<month>/<day>-<title>.md` and are
rewritten on every collect/upsert that carries an `engagement` payload. Content
files never contain operational data.

```markdown
---
id: "aa1783c36ca7450f"
hash_id: "aa1783c36ca7450f0372106d3630ec..."
source: "Bilibili"
title: "A readable post title"
url: "https://www.bilibili.com/video/BV..."
author_username: "284623903"
author_display_name: "284623903"
original_date: "2026-05-14T08:00:00Z"
collected_at: "2026-05-14T15:30:00+08:00"
content_path: "2026/05/14-bilibili-a-readable-post-title.md"   # link back to content
metrics_updated_at: "2026-05-14T16:00:00+08:00"
views: 197
likes: 3
comments: 1
reposts: 0
reads: 12
collects: 2
---
```

Only metrics that were actually reported are written — absent values are omitted
rather than written as `0`. A second item resolving to the same title within the
same month gets the 8-character hash suffix.

---

## Authentication

Every request (except `/health`) must carry:

```
Authorization: Bearer <token>
```

Token is set via `--token` flag. Returns **401** on mismatch.

---

## Endpoints

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| `GET` | `/health` | ❌ | Health check + uptime + cache size |
| `POST` | `/collect` | ✅ | Save one item |
| `POST` | `/collect/batch` | ✅ | Save multiple items |
| `GET` | `/check?url=...` | ✅ | Single URL dedup check |
| `POST` | `/check/batch` | ✅ | Batch URL dedup check |
| `GET` | `/stats` | ✅ | Storage statistics |

### `POST /collect` — Request Body

```jsonc
{
  "source":      "X",                       // required
  "type":        "text",                    // optional: text|image|video|article
  "title":       "A readable post title",   // optional, used in filename
  "text":        "Post text...",            // required
  "url":         "https://x.com/...",      // required (dedup key)
  "timestamp":   "2026-05-14T08:00:00Z",  // required (ISO 8601)
  "collectedAt": "2026-05-14T15:30:00+08:00", // required
  "author": { "username": "...", "displayName": "..." },
  "tags":   ["ai"],
  "images": [
    {
      "data":         "base64encodedBytes...",  // base64 image
      "mime_type":    "image/jpeg",
      "original_url": "https://..."            // kept as fallback reference
    }
  ],
  "videos": ["https://video.twimg.com/..."],
  "links":  ["https://example.com"]
}
```

### Responses

| Status | Meaning |
|--------|---------|
| 200 | `{"status":"saved","id":"...","path":"2026/05/14-x-readable-title.md","metrics_path":"x/2026/05/readable-title.md","images_downloaded":2}` |
| 409 | `{"status":"duplicate","id":"...","message":"content already exists"}` |
| 400 | `{"error":"missing required field: url"}` |
| 401 | `{"error":"unauthorized"}` |
| 500 | `{"error":"..."}` |

`metrics_path` is empty when the item carries no `engagement` payload or when
`--metrics-root` is not configured.

### `POST /check/batch` — Request / Response

```json
// Request
{ "urls": ["https://...", "https://..."] }

// Response
{ "existing": ["https://..."] }
```

---

## CLI Flags

```
--token          string   Bearer token for auth (required)
--storage-root   string   Root directory for content Markdown (required)
--metrics-root   string   Root directory for engagement metrics (<platform>/<year>/<month>/<day>-<title>.md); empty disables metrics storage
--port           int      Listen port (default 7070)
--host           string   Bind address (default 127.0.0.1)
--log-level      string   debug|info|warn|error (default info)
--config         string   Path to optional config.yaml
--migrate-metrics         Move legacy engagement_* front matter of existing content files into the metrics tree, then exit
--migrate-apply           With --migrate-metrics: actually write the changes (default is a dry run)
--dedupe                  Report X posts that share a status id, then exit (default is a dry run)
--dedupe-apply            With --dedupe: archive the extra files and refresh the keeper's permalink
```

## `config.yaml` (optional)

```yaml
token: "your-secret-token"
storage_root: "/Users/lei/synapse-data"
metrics_root: "/Users/lei/studio/social/metrics"
port: 7070
host: "127.0.0.1"
log_level: "info"
```

CLI flags take priority over YAML values.

---

## Startup — ID Cache

On startup, the server walks all `*.md` files under `storage_root`, reads
`hash_id` from each file's YAML front matter using a **bounded goroutine pool
(max 4 workers)**, and loads them into `map[string]struct{}`.

- **Write-through**: every successful save immediately adds to cache.
- **No persistence file**: rebuilt from disk on restart for consistency.
- Memory: ~32 bytes/entry → 100k entries ≈ 3 MB.

---

## Image Handling

Images are sent as **base64** payloads by the Chrome extension. The server:

1. Decodes base64 → saves to `images/<short_id>_<n>.<ext>`
2. Rewrites front matter `images` array to relative local paths
3. If decode/write fails → keeps `original_url` in `images_remote_fallback`
4. Item is **always saved** even if images fail

---

## Running

```bash
# Build
cd server
go build -o synapse-server .

# Run
./synapse-server --token mysecret \
  --storage-root /Users/lei/synapse-data \
  --metrics-root /Users/lei/studio/social/metrics

# With config file
./synapse-server --config config.yaml

# One-shot migration: move legacy engagement_* out of existing content files
./synapse-server --storage-root /Users/lei/synapse-data \
  --metrics-root /Users/lei/studio/social/metrics \
  --migrate-metrics            # dry run
  # add --migrate-apply to write

# Collapse X posts stored twice under different permalinks (rename, host, query).
# Dry run prints the groups and writes nothing. --dedupe-apply moves each extra
# file to <storage-root>/.dedupe-archive/<timestamp>/ and leaves image files in
# place. Posts that do not share a status id are not touched, even if the text matches.
./synapse-server --storage-root /path/to/social-media-data --dedupe
./synapse-server --storage-root /path/to/social-media-data \
  --metrics-root /path/to/metrics \
  --dedupe --dedupe-apply

# Install as macOS LaunchAgent (auto-start at login)
cp com.synapse.server.plist ~/Library/LaunchAgents/
# Edit the plist to set your token and storage-root, then:
launchctl load ~/Library/LaunchAgents/com.synapse.server.plist
```

---

## Source Files

```
server/
├── SPEC.md                    # This file
├── main.go                    # Entry point, flags, routing, graceful shutdown
├── config.go                  # Config struct + YAML loader
├── handler.go                 # HTTP handlers
├── storage.go                 # Markdown writer + metrics writer + base64 image saver
├── migrate.go                 # Legacy engagement_* → metrics tree migration
├── cache.go                   # In-memory ID cache + disk scanner
├── hash.go                    # SHA-256 URL hashing
├── middleware.go              # Auth + request logging middleware
├── go.mod / go.sum
├── config.example.yaml        # Example config file
└── com.synapse.server.plist   # macOS LaunchAgent descriptor
```
