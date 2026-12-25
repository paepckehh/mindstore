# BUGS.md — Verifizierte Fehler (Bug-Hunt)

Stand: 2026-12-25. Nur codepfad-verified Befunde; Verdachtsfälle sind separat markiert.

## Runde 2 (2026-12-25)

Behoben mit Test (Test scheitert am Fix-vorher-Stand, besteht danach):

- **P1-1** · `scene.js` rief in `onPointerDown` das nicht definierte `ZERO_UUID`
  und die nicht deklarierte Variable `drag` auf (Regression aus Runde 1, `P2-7`).
  Jeder Klick auf eine Karte warf eine `ReferenceError`, die Sibling-Achse und
  Drop-Mitte wurden nie berechnet. Test: `TestScenePointerDownComputesDragAxisViaNode`.
- **P1-2** · `opMoveNode` verwendete beim Umsortieren innerhalb desselben
  Nicht-Root-Elternknotens `node.ChildCount` (des verschobenen Knotens) statt
  `child_count` des Elternknotens; Positionen > 1 wurden mit `ErrValidation`
  abgelehnt. Test: `TestStructuralChangesIncludeParentsAndShiftedSiblings`.
- **P1-3** · `handleSnapshot` legte für jede gültige, aber unbekannte Space-UUID
  einen Hub an, bevor die Existenz geprüft wurde. Anonyme Requests konnten so
  unbegrenzt Goroutinen und Map-Einträge im Manager leaken. Jetzt wird der Hub
  erst nach erfolgreicher Space-Prüfung erzeugt. Test:
  `TestSnapshotUnknownSpaceDoesNotCreateHub`.
- **P2-4** · Strukturelle Operationen (Create/Delete/Move/Restore) publizierten
  nur die neuen/verschobenen Knoten selbst; `child_count` des Elternknotens und
  `pos` verschobener Geschwister blieben bei SSE-Clients bis zum Reload stale.
  Die Change-Liste enthält jetzt die betroffenen Eltern- und Geschwisterknoten
  (dedupliziert per `skip`-Set); Snapshot-`seq` zählt diese Events mit. Test:
  `TestStructuralChangesIncludeParentsAndShiftedSiblings`.
- **P2-5** · `scene.js` entfernte beim Aufräumen von `rootOffsets` die Springs aus
  der Map, aber nicht aus `engine.springs` (Leak bei wiederholtem Fokus/Flug).
  Test: `TestSceneRootOffsetCleanupViaNode`.
- **P2-6** · `markdown.js` `safeUrl` ließ protokoll-relative Pfade mit Backslash
  (`/\evil.example`) durch; Browser normalisieren `\` zu `/` und lösen auf eine
  fremde Origin auf. Backslashes in relativen Pfaden werden jetzt abgelehnt.
  Test: `TestMarkdownSanitizerViaNode`.
- **P2-7** · `enrich.Service` verwarf bei vollem 1024er-Task-Kanal neue Bookmark-
  Tasks, markierte die URL aber bereits in `seen`; bei Bursts oder >1024
  Lesezeichen gingen Enrichments dauerhaft verloren. Ersetzt durch eine
  nicht blockierende, abarbeitbare Queue mit Wake-Signal. Test:
  `TestEnrichQueueDoesNotDropBurst`.
- **P2-8** · `app.js` `removeSubtreeLocal` las den Elternknoten erst, nachdem der
  Teilbaum aus `state.nodes` gelöscht war; Fokus/Auswahl fielen dadurch auf `null`
  statt auf den Elternknoten (auch bei Remote-Delete). Eltern-ID wird jetzt vor
  dem Löschen ermittelt. Test: `TestAppUIStateInvariantsViaNode`.
- **P2-9** · Space-Wechsel: `switchSpace` leerte `pendingNodes` nicht, und
  `loadSnapshot` übernahm pending Knoten des alten Space in den neuen; zusätzlich
  fehlten Space-ID-Guards für verspätete Antworten/Events. `pendingNodes` wird
  geleert, `loadSnapshot` filtert nach `space_id`, `applyNode`/`node.upsert`
  ignorieren fremde Spaces, `createNode` bricht nach Space-Wechsel ab. Test:
  `TestAppUIStateInvariantsViaNode`.

Beobachtungen (nicht behoben, Begründung):

- `allowBucket`-Maps (`pres`, `favFetch` in `internal/server/api.go`) wachsen pro
  `user/nodeID` unbegrenzt; betrifft nur authentifizierte Nutzer, bisher kein
  Aufräum-Mechanismus. Kein akuter Korruptions- oder Sicherheitsfehler; späterer
  Prune/Reset bei Schwellwert möglich.
- Weitere async UI-Handler (`moveNode`, `deleteNode`, `updateNodeField`,
  `saveMarkdownNow`, `uploadFiles`) haben noch keinen vollständigen Space-Wechsel-
  Guard; `applyNode`/Events verhindern bereits das Einschleusen fremder Knoten,
  Folgeaktionen eines alten Requests sind aber noch möglich.
- `handleCreateNode` übernimmt ein optionales `bookmark.favicon_hash`/
  `checked_at` vom Client; dadurch kann eine authentifizierte Anfrage einen
  Blob-Ref auf einen beliebigen/nicht vorhandenen Hash setzen (Scrub meldet
  missing). Kein Code-Ausführungsrisiko.

**Bilanz Runde 2:** 9 behoben (Go ×4 mit Tests, JS ×5 mit Node-Tests), 3 Beobachtungen.

## Runde 1 (2026-12-24, Fix-Runde)

Behoben mit Test (Test scheitert am Fix-vorher-Stand, besteht danach):

- **P0-1** · Snapshot/Seq-Wettlauf — `handleSnapshot` liest jetzt `hub.Seq()` **vor**
  `spaceImage`; der gestempelte Seq-Wert geht unverändert in Meta/JSON/`done`-Frame.
  Ein Commit zwischen den Reads liefert alt-Image mit seq ≤ Event-Seq → SSE-Replay
  holt Event N+1 nach. Test: `TestSnapshotSeqAllowsEventReplay` (Replay-Invariante).
- **P0-2** · PDF-Textextraktion — Caps: max. 256 Streams, Ausgabe ≤ 2 MiB
  (`maxPDFTextOut`, orientiert an `maxIndexTextLen`-Klasse), Streams mit komprimiertem
  Payload > 256 KiB werden nicht dekomprimiert; nicht dekomprimierte Flate-Streams
  werden nicht mehr als Text gescannt (vorher: Garbage-Extraktion aus rohen Bytes).
  `extractPDFImages` wird auf die 6 tatsächlich OCR-ten Bilder begrenzt.
  Tests: `internal/ocr/pdf_test.go` (4 Fälle, inkl. Baseline-Nachweis 406 KB Garbage).
- **P1-3** · Trash-Restore nach Eltern-Purge — Fallback auf Root-Ebene
  (`targetParent = uuid.Nil`) nur bei `errors.Is(err, ErrNotFound)`; echte DB-Fehler
  werden weitergereicht. Test: `TestTrashRestoreAfterParentPurge`.
- **P1-4** · Automatischer Trash-Purge — `MaintenanceConfig.TrashTTL < 0` deaktiviert
  den Schritt (Detail „disabled (TrashTTL < 0)"), `== 0` bleibt Default 30 Tage.
  Neuer Env-Knopf `MINDSTORE_TRASH_TTL` (Duration; negativ = aus), verdrahtet in
  `main.go` und `handleAdminMaintenance`. Test:
  `TestMaintenanceTrashPurgeDisableSentinel`, `TestTrashTTLEnv`. Nicht umgesetzt
  (bewusst): Umlenkung des Purge-Schritts über die Write-Queue/Change-Events —
  Purge läuft weiterhin unter Writer-Pause, kein Korruptionsrisiko.
- **P1-6** · SSE-Reconnect — `es.onerror` schließt die EventSource und öffnet sie mit
  exponentiellem Backoff (1 s → 30 s Cap) unter dem **aktuellen** `lastSeq` neu;
  Backoff-Reset bei `onopen`, Timer-Aufräum in `close()`. Kein Server-Eingriff.
- **P2-7** · Drag-Drop-Achse — Drop-Auswertung entlang der dominanten Sibling-Achse
  gegen die Mitte zwischen erstem und letztem Sibling (screen-space, aus Layout-
  Weltpunkten abgeleitet); Fallback auf altes Verhalten ohne Layoutdaten.
- **P2-8** · `createNode`-Fehlpfad — `selectedId` wird mitgeräumt, `updateURL(true)`
  nach Fokus-Reset (Guard für Fokus-Wechsel während `await` existierte bereits).
- **P2-9** · Space-Wechsel — alter Realtime-Verbund wird jetzt am **Anfang** von
  `switchSpace` geschlossen, vor `loadSnapshot`; kein Leak alter Events mehr.
- **P2-10** · Pop-in-Springs — Unmount-Loop entfernt `this.pops`-Eintrag und Spring
  aus `engine.springs` (Muster wie `rootOffsets`).
- **P2-11** · `loadSnapshot` — Pending-Ids werden nicht mehr verworfen: pendency-
  Knoten, die im Snapshot fehlen (Optimistik-Create), bleiben bis zum Ack erhalten.
- **P3-13** · Favicon-Fetch — Token-Bucket pro `user/nodeID` (Burst 3, 1/5 s Refill)
  über den gemeinsamen `allowBucket`-Mechanismus; 429 bei Überschreitung.
  Test: `TestFaviconFetchRateLimited` (Baseline ohne Fix: kein 429).

Nicht behoben, mit Begründung:

- **P1-5** · SafeNext `%2F` — **widerlegt**: `http.Redirect` wendet auf `/`-Pfade
  `path.Clean` an (`/%2F%2Fevil.example%2F` → `Location: /evil.example/`, gleiche
  Origin), und konforme Browser dekodieren `%2F` im Pfad nicht zu `/`. Kein
  Open Redirect. Optionaler Härtungshinweis: `strings.HasPrefix(u.Path, "//")` nach
  `url.Parse`.
- **P2-12** · `/ask` anonym + unthrottled — Produktscheidung (Anwender): kein Fix
  in dieser Runde; Route bleibt Public-Read gemäß AGENTS.md. Offen als bewusste
  Abwägung (Token-Bucket oder Session-Pflicht).
- **P3-14** · `SetPresenceTTL` ohne Wirkung auf laufende Hubs — latenter Stolperstein
  ohne Aufrufer (Impact heute null); Fix auf später verschoben, bis ein Aufrufer
  existiert (Propagierung oder Setter-Entfernung).

Nicht verifiziert (unverändert, Beobachtungen ohne Fix):

- Suchindex-Fenster bei nil-RAM-Image (`internal/search/service.go`) — codepath-proven,
  Reichweite unbelegt.
- Hub-Eviction vor Erst-Lesen (`hub.go` + `sse.go`) — dynamischer Test nötig.
- History-Gap bei `updateURL(false)` — dynamischer Test nötig.
- Remote-Node-Updates ohne aria-live — Auslegungsfrage.

Explizit geprüft und in Ordnung (nicht neu melden): siehe ursprüngliche Liste
(Writer-Batching, Blob-Refcounts, Migrationen, CSRF, SSRF-Stack, CSP/Sanitizer,
Leader-Election, Render-Tiers, Reduced-Motion, Transform-Hygiene).

**Bilanz Fix-Runde:** 11 behoben (Go ×5 mit Tests, JS ×6), 1 widerlegt (P1-5),
2 offen per Entscheidung (P2-12, P3-14), 4 Beobachtungen unverändert.
