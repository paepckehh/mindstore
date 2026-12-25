# mindstore — Idea Vault

A deliberately broad idea dump for `paepcke.de/mindstore`: things that fit the core
concept — **one CGO-free static Go binary, public-read/auth-write spatial tree,
single-authority write queue, content-addressed files, embedded WebUI** — without
breaking the baseline-hardware / Firefox ESR / offline / zero-CDN rules. Effort:
S (days), M (1–2 weeks), L (multi-week), XL (moon-shot). Prioritize by *wow per KB*.

## 1. Spatial canvas & navigation

1. **Constellation tours** (M): scripted camera paths through curated nodes with
   captions and stop marks; presenter mode plays them like a story. Export tour as URL.
2. **Minimap heatmap** (S): color roots by recent activity (SSE changes, presence,
   unread-for-you) instead of uniform dots.
3. **Semantic zoom labels** (S): at medium zoom show kind labels and child counts on
   orbits; at far zoom cluster roots into named constellations.
4. **Canvas bookmarks / waypoints** (S): pin three "home views" per user (overview,
   team root, personal focus) and switch with Alt+1/2/3.
5. **Split-focus "compare two nodes"** (M): dual stage panes + curved connector arc;
   useful for decisions and AI comparisons.
6. **Depth fog explorer** (S): slider to dim levels beyond N to prevent giant trees
   from becoming visual noise.
7. **Node gravity wells** (S): opt-in soft attraction between linked nodes in Atlas.
8. **Bookmark URL preview cards** (M): cached OpenGraph title/description/thumbnail in
   the stage; thumbnails stored as content-addressed blobs.
9. **Temporal scrubbing** (L): snapshot the tree over time (event log already exists)
   and replay how the mind-space grew; "history constellation" behind the live tree.
10. **Branch diff/merge view** (L): compare two spaces or two time ranges and highlight
    added/moved/changed nodes; merge via copy-through-write-queue.

## 2. Full-text search & knowledge discovery

11. **Search in canvas ("highlight all")** (S): after FTS query, ring all matching
    cards simultaneously and dim the rest; `F3` still steps one by one.
12. **Saved searches as virtual nodes** (M): a node kind that stores an FTS query and
    renders live matches as ghost children (read-only projection, no DB children).
13. **Faceted keyword cloud** (M): FTS5 vocab + index_text frequency produces a clickable
    keyword cloud; filters compose with kind/creator/date.
14. **Trigram/typo-tolerant search** (M): second FTS5 trigram table for substring/fuzzy
    flows and German compound splitting hints ("Mindspace Suche" → Mind + Space + Suche).
15. **"More like this"** (S): FTS5 bm25 term vectors from a node's indexed text to find
    neighbouring notes without an LLM.
16. **Server-side semantic re-rank** (M): optional agent endpoint re-ranks top 50 FTS
    hits with embeddings; citations and fallback stay local.
17. **Index health panel** (S): admin view of FTS rows, pending tasks, zstd index sizes,
    per-space coverage, "rebuild index" button.
18. **Search query language** (S): `kind:pdf creator:alice after:2025-01 has:ocr`
    parsed into existing filters; palette autocompletes fields.
19. **OCR confidence badges** (M): keep per-step confidence/engine in index metadata;
    show "OCR via tesseract" in inspector for trust.
20. **Duplicate detector** (S): group nodes by normalized BLAKE3 of visible text and
    offer merge-into-one via normal write queue.

## 3. Content, files & document intelligence

21. **PDF page thumbnails** (M): pure-Go raster fallback is hard; instead extract
    embedded page images / first-viewport previews where available, cache as blobs.
22. **Annotated PDF export** (L): append node subtitles/markdown as an annex PDF using
    pdfcpu (pure Go) and check it into the store.
23. **Office→Markdown preview** (M): render docx/xlsx/pptx text tables into sanitized
    Markdown in the content stage instead of download-only.
24. **Image safe-mode transcoding** (S): always strip EXIF/GPS and normalize orientation
    for uploads; show a "privacy cleaned" check in the check-in dialog.
25. **Audio/video sidecars** (L): if ffmpeg exists at startup, extract transcript to
    index_text and waveform preview; otherwise keep original download only.
26. **Archive unpacker** (M): safe zip/tar listing into child nodes (limits, no path
    traversal) with per-entry content hashes.
27. **Diff-aware markdown check-in** (S): show words/bytes saved and whether zstd stored
    raw or compressed; markdown linter hints (broken relative links, empty headings).
28. **Block-level content hashes** (L): chunk Markdown into content-defined blocks for
    near-duplicate detection and delta search excerpts.
29. **Favicon theme extraction** (S): derive a node accent colour from favicon dominant
    colour (low-saturation clamp) and cache it; visually groups bookmarks.
30. **Link rot checker** (M): optional maintenance step HEAD/GET checks bookmarks (SSRF
    guard reused), updates `checked_at`, flags dead links with NOVA reaction.
31. **Reader mode** (S): clean reading typography for Markdown in stage (width, line
    height, focus mode) persisted per user.
32. **Math & diagram rendering** (M): offline embedded tiny renderer for code fences
    and Mermaid-like text diagrams? If too heavy, syntax-highlighted code + ASCII
    diagram zoom only.

## 4. OCR & universal extraction

33. **OCR quality ladder** (S): per-image auto-upscale ×2 for small text before native
    OCR; try tesseract psm 6 then psm 3 on low-confidence output.
34. **Handwriting / table prompts** (S): `OPENAI_OCR_PROMPT` templates per media type;
    table OCR emits Markdown table into index_text.
35. **Searchable scans with page markers** (M): PDF extraction prefixes `[page N]`
    and keeps page numbers in FTS snippets so users can jump near the right page.
36. **Barcode/QR decode** (M): pure-Go QR decode experiment; store decoded payload in
    index_text and link field.
37. **OCR re-run queue** (S): admin endpoint to re-run extraction for nodes missing
    index_text after engine upgrades; progress via NDJSON same as upload.
38. **Dictionary/stop-word tuning** (S): small embedded German/English stop-word list
    for keyword extraction without external NLP.

## 5. Bookmark enrichment & web memory

39. **Site knowledge card** (S): stage shows llms.txt excerpt, sitemap summary and top
    headings gathered by the crawler.
40. **Read-later rainbow** (S): per-user "to read" flag (stored as bookmark side data)
    with a subtle ring; no new node needed.
41. **RSS/Atom autodiscovery** (M): detect feed link on bookmark save and show latest
    entries (fetched on explicit refresh, SSRF-safe) in stage.
42. **Screenshot preview** (L): no headless browser allowed; optional external snapshot
    endpoint via env var if operator provides one, otherwise skip gracefully.
43. **Bookmark archive fallback** (M): store fetched HTML text excerpt in index_text
    on request so dead sites remain searchable (small, compressed).
44. **Link graph** (M): show same-host bookmarks as faint constellation clusters;
    cross-host citations become optional relation edges stored as side data.

## 6. Realtime, presence & collaboration

45. **Live text cursors in Markdown editor** (M): reuse presence channel with node+line
    selection, ephemeral, latest-wins; no OT — server-authoritative LWW stays.
46. **Follow-presenter breadcrumb trail** (S): followers see presenter's last visited
    nodes as fading orbit dots.
47. **Reaction burst on node** (S): reactions already exist; anchor them to node screen
    coordinates instead of global overlay.
48. **Quiet hours / presence DND** (S): toggle "invisible" (reads work, not listed);
    authenticated only, client-side presence suppression.
49. **Shared selection lasso** (M): drag-select multiple nodes and save as a temporary
    group overlay in presence; AI "compare selection" consumes it.
50. **Change radar** (S): NOVA badge counts new nodes since your last visit per space
    (stored locally localStorage timestamp; SSE ring helps replay).
51. **Web Push via VAPID** (L): optional PWA push for mentions; adds crypto/deps and
    external push service — likely skip for strict offline/no-network rule.
52. **Voice room huddle** (XL): WebRTC needs signaling + TURN; out of scope for
    baseline, document as optional future plugin.

## 7. AI-native canvas

53. **Ghost graph planning** (M): ask ATLAS to propose a subtree; ghost cards connect
    with dashed edges, accept-all or per-card accept through write queue.
54. **"Explain this neighborhood"** (S): ATLAS reads focused node + ancestors + open
    children and streams a concise briefing with citations.
55. **Agent edit attribution badge** (S): agent writes carry actor `system`/`agent:model`
    and show a small ATLAS chip in inspector.
56. **Ask bar command palette mode** (S): prefix `/` for search, `?` for agent, `:` for
    actions in one keyboard surface.
57. **Local embedding cache** (L): pure-Go toy embedding via hashed n-grams as a
    no-network fallback for "similar nodes" when no LLM configured.
58. **Suggested links** (M): find semantic neighbours and offer one-click "link/cite in
    markdown" suggestions (never mutate silently).

## 8. Storage, ops & resilience

59. **Export a space as static bundle** (M): self-contained HTML+JSON+blobs snapshot
    for archival/hand-off; import goes through the write queue.
60. **Incremental backup export** (S): copy verified zstd snapshots to an SFTP/object
    store target if env-configured; local snapshots remain source of truth.
61. **Point-in-time restore CLI** (M): `mindstore restore --snapshot file --to tmp`
    verifies zstd + quick_check and swaps atomically under maintenance pause.
62. **Blob dedupe inspector** (S): admin view of largest blobs, refcounts, orphan
    estimate; "mark orphan for garbage collection" manual action only.
63. **Rate-limit telemetry in status** (S): expose write-queue depth, group-commit
    sizes, FTS pending count, SSE subscribers in admin JSON.
64. **Read replica for search** (L): move FTS queries to a separate reader pool / file
    if spaces exceed memory; keep API unchanged.
65. **Schema migration dry-run** (S): `mindstore migrate --dry-run` prints planned
    migrations and checks fresh-equals-upgraded schema parity.
66. **Client-side offline draft queue** (M): IndexedDB draft autosave for Markdown and
    pending creates; flushes on login/reconnect through normal write queue.

## 9. Accessibility & inclusion

67. **VoiceOver/Orca tree tour** (S): semantic tree mirror with roving tabindex and
    "read subtree summary" hotkey.
68. **High-contrast/forced-colors skin** (S): CSS `forced-colors` polish + pattern
    fills so kind is distinguishable without colour.
69. **Dyslexia-friendly font toggle** (S): use system Atkynson/OpenDyslexic if present,
    fallback to wider letter spacing (embedded font stays baseline).
70. **Keyboard-only canvas minimap** (S): arrow-key pan/zoom and Enter on minimap dots.
71. **Screen-reader live region throttling** (S): coalesce rapid SSE changes into one
    polite summary per second to avoid chatter.

## 10. Delightful micro-features

72. **Daily "memory constellation"** (S): on visit, highlight nodes updated in last 24h
    as a slowly fading constellation (static under reduced motion).
73. **Node age rings** (S): thin orbit arc showing days since update; no motion.
74. **Copy as Markdown subtree** (S): copy focused subtree as indented Markdown links.
75. **Deep-link QR code** (S): tiny pure-Go QR encoder for stage "share to phone" in
    popover; offline, no external QR service.
76. **Crew speech bubbles** (S): short contextual German lines from NOVA/ORBIT/ATLAS
    on first-run/error/commit, dismissible and toggleable.
77. **Canvas ambient mode** (S): optional screenslow drift through roots for office
    TV displays; paused on hidden/reduced motion.
78. **Check-in sound** (S): optional tiny WebAudio blip on commit/OCR done, muted by
    default and respects reduced motion.
79. **Theme presets** (S): Mission Control (default), Paper (light), CRT amber, OLED
    black — all token-based, no external assets.
80. **Birthday/anniversary nodes** (S): nodes with date metadata get a subtle comet
    marker on that day each year.

## 11. Integrations (optional, fail-closed)

81. **Webhook outbox** (M): per-space write hooks (URL + secret HMAC) with retry and
    circuit breaker; disabled by default, admin-only, strict SSRF guard.
82. **Git mirror** (L): export Markdown nodes as a Git repository with one commit per
    batch; read-only mirror for backup/search outside mindstore.
83. **Matrix/Slack unfurl bot** (M): incoming webhook creates bookmark node from shared
    links, attributed to bot actor through write queue.
84. **Email-in** (L): IMAP poller creating Markdown/attachments with OCR; credentials
    via env, strict allowlist senders.
85. **CalDAV/ICS date nodes** (M): render an ephemeral calendar strip from nodes with
    dates; no external service required.
86. **OIDC group spaces** (M): map IdP groups to read/write/admin per space while
    keeping public-read default per space opt-in.

## Anti-ideas (explicit non-goals)

- No CRDT/OT or client-authoritative writes — the server write queue is the product.
- No WebGL/Three.js or blur-heavy glassmorphism — baseline laptops and Firefox ESR rule.
- No external CDNs/fonts/telemetry/analytics in the clients.
- No automatic blob deletion; storage is append-only with explicit maintenance purges.
- No silent AI mutations; every agent write stays attributed, pending and reversible.
