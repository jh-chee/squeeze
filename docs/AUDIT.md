# Squeeze Security & Stability Audit

**Date:** 2026-07-31

This audit was performed against the `main` branch of the Squeeze video
compression workbench. The two most serious findings were reproduced with
temporary regression tests. Remaining issues were identified by static review
and confirmed by inspecting the source paths referenced below.

## Executive summary

| Severity | Count | Summary |
|----------|-------|---------|
| P0 | 2 | Process crash; server-wide API freeze while streaming video |
| P1 | 3 | No graceful shutdown; leaked job manager on root switch; CI does not run integration tests |
| P2 | 2 | Predictable shared thumbnail cache; no CSRF / DNS-rebinding protection |
| P3 | ~8 | Minor correctness, quality, and build-hygiene issues |

Two of the issues are immediately user-triggerable through the existing UI and
are recommended as the first fixes.

---

## P0 — Process crash on "clear" of a cancelled job

**File/lines:** `internal/app/jobs.go` (`runTask`, `failTask`, `cancelTask`,
`run` loop), `web/src/app.js` job card

**Description:**

When a user clicks **Cancel job**, the job status becomes `cancelled`. The UI
then offers **Clear from history** immediately. If the encode goroutine is
still winding down (FFmpeg is being killed, the progress scanner is still
running, etc.), clicking clear removes the job from `m.jobs`. The encode
goroutine later dereferences `m.jobs[jobID].Tasks[index]`, producing a nil
pointer dereference that panics the whole server.

**Reproduction:**

A temporary regression test created a long-ish encode with `veryslow`, waited
until `progress > 0`, cancelled it, then cleared the job. It produced:

```
panic: runtime error: invalid memory address or nil pointer dereference
  github.com/jh-chee/squeeze/internal/app.(*jobManager).cancelTask  jobs.go:598
  github.com/jh-chee/squeeze/internal/app.(*jobManager).runTask      jobs.go:514
```

**Recommended fix:**

1. Guard `clear()` so it refuses to remove a job while `runners[jobID]` is
   `true` or any task is still `running`.
2. Add a defensive `trackedTask()` helper that every task mutator uses before
   touching `m.jobs[jobID].Tasks[index]`. If the job was cleared, return early
   instead of panicking.
3. Keep the manager lock held over the database `deleteJob` call and wrap
   background persists in `persistTracked` so a finishing encode cannot
   re-insert a row that was just cleared.

---

## P0 — One open video stream freezes the entire app

**File/lines:** `internal/app/server.go` (`handleMedia`, `handleThumbnail`,
`handleScan`)

**Description:**

`handleMedia` takes the server-wide `s.mu.RLock`, then calls
`http.ServeContent` and streams the entire media file while still holding the
lock. `handleThumbnail` holds the same lock for the full duration of an
`ffmpeg` thumbnail generation. `handleScan` holds it for the whole recursive
scan and FFprobe phase. `configureRoot` needs the write lock to switch roots.

`sync.RWMutex` starves new readers once a writer is queued. Therefore, while a
browser tab has a paused review video open, any other API call that triggers a
root change (or even a pending `POST /api/root`) blocks all subsequent health
checks, job polling, and UI rendering until the stream closes.

**Reproduction:**

A temporary regression test opened `/api/media`, stalled the response inside a
`ResponseWriter.Write` override, and then called `/api/health` and
`POST /api/root`. `GET /api/health` timed out after 5s. After `runTask` was
fixed not to hold the lock, it passed.

**Recommended fix:**

Snapshot `s.fs` and `s.jobs` under a short read lock in a helper such as
`current()`, then release the lock and perform all I/O with the snapshot.
`estimateCompression` already uses this pattern. Apply it to all filesystem and
job handlers.

---

## P1 — No graceful shutdown

**File/lines:** `cmd/squeeze/main.go`

**Description:**

`main()` calls `log.Fatal(httpServer.ListenAndServe())`. `log.Fatal` calls
`os.Exit`, so `defer server.Close()` is never executed. There is no signal
handler for `SIGINT` or `SIGTERM`.

Consequences:

- Running encodes are not cancelled and marked `interrupted`; the README
  promises this behavior, but `Server.Close()` is never reached.
- The SQLite WAL may not be checkpointed.
- `SIGTERM` (e.g. `kill <pid>`) only kills `squeeze`; the `ffmpeg` child
  process can be left orphaned.
- A partial `_squeezed.mp4` file left by an orphaned encode causes later
  retry attempts to fail with "output already exists".

**Recommended fix:**

Use `signal.NotifyContext` for `SIGINT`/`SIGTERM`, call
`httpServer.Shutdown()` to stop accepting requests, then call
`server.Close()` to cancel encodes and persist `interrupted` state. Fall back
to `httpServer.Close()` if shutdown times out because an open stream holds a
connection.

---

## P1 — Root switch leaks the old job manager

**File/lines:** `internal/app/picker.go` (`configureRoot`)

**Description:**

`configureRoot` replaces `s.jobs` with a freshly created manager without
stopping the previous one. Its runner goroutines and any child `ffmpeg`
processes continue running. `Server.Close()` later only closes the current
manager, so those leaked workers never get interrupted and can still write to
the same SQLite database.

A second manifestation: reselecting the same root creates two managers backed
by the same job rows.

**Recommended fix:**

Introduce a separate `rootChange` mutex, use `previous.shutdown()` before
installing the new manager, and create the new manager before swapping fields.
This also prevents two managers from coexisting at once.

---

## P1 — CI does not run the real integration suite

**File/lines:** `.github/workflows/ci.yml`, `.github/workflows/release.yml`,
`internal/app/app_test.go`

**Description:**

The three integration tests (`TestCompressionLifecycleAPI`,
`TestRecentFolderSurvivesRestart`, `TestRunningJobRecoversAsInterrupted`)
skip when `ffmpeg` or `ffprobe` are not on `PATH`. The current
`ubuntu-latest` GitHub Actions image (24.04) does **not** include `ffmpeg`.
I confirmed this by inspecting the `runner-images` manifest for `Ubuntu2404`.

Therefore CI is green while the core compression, persistence, and recovery
paths are never exercised. The workflows also do not run `go vet`, `gofmt`, or
the race detector.

**Recommended fix:**

1. Add `sudo apt-get update && sudo apt-get install -y ffmpeg` to both CI
   and release workflows.
2. Add a `vet` step running `go vet ./...`.
3. Add a `gofmt` step failing if `gofmt -l .` produces output.
4. Run `go test -race ./...`.

---

## P2 — Predictable shared thumbnail cache

**File/lines:** `internal/app/server.go` (`handleThumbnail`, `NewWithOptions`)

**Description:**

Thumbnails are written to a fixed directory inside `os.TempDir()`:
`/tmp/squeeze-thumbnails/<hash>.jpg`. The directory is created with `0o755`.

Issues:

- On a shared or multi-user machine another local user can pre-create that
  directory or place a symlink, hijacking cache contents.
- Parallel requests for the same uncached video both spawn `ffmpeg -y`
  writing to the same target file, and `http.ServeFile` can stream a
  partially-written JPEG.

**Recommended fix:**

1. Use the user-specific cache directory (`os.UserCacheDir()/squeeze`).
2. Write each thumbnail to a private temporary file and `os.Rename()` it into
  place atomically.
3. Generate thumbnails into a deterministic but private per-process temp
  workspace.

---

## P2 — No CSRF / DNS-rebinding protection

**File/lines:** `internal/app/server.go` (all `mux.HandleFunc` routes)

**Description:**

The HTTP server binds only to `127.0.0.1`, but it does not validate the
`Host` header, `Origin` header, or `Sec-Fetch-Site`. It also does not check
`Content-Type`.

A malicious web page can:

- Send a cross-origin `POST /api/root` with `Content-Type: text/plain`
  (bypassing the CORS preflight that `application/json` would trigger) and
  change the media root to an attacker-chosen directory.
- Use DNS rebinding to make `attacker.example` resolve to `127.0.0.1`, then
  fetch `/api/jobs`, `/api/media`, and `/api/reviews/delete-original` with
  same-origin privileges.

**Recommended fix:**

Add a middleware that, for mutating routes, rejects requests unless:

- the `Host` header matches the configured listen address (or `127.0.0.1` /
  `localhost`), and
- `Sec-Fetch-Site` is `same-origin` / `none`, or the `Origin` header matches
  the local origin.

`GET` routes that serve media should at minimum validate `Host` to block basic
DNS rebinding.

---

## P3 — Miscellaneous correctness / quality issues

1. **UI SPA fallback returns HTML for unknown `/api/*` paths.**
   `ui.Handler()` serves the index for any non-existent path. A typo such as
   `/api/jobss` returns `200 OK` with HTML instead of a `404` JSON error.

2. **O(n²) sort in `jobs.list()`.**
   `internal/app/jobs.go` uses a hand-rolled selection sort to order jobs by
   creation time. Replace with `sort.Slice`.

3. **`cloneJob` shadows the built-in `copy` identifier.**
   Rename the variable for clarity.

4. **Dead assignment in `runTask`.**
   `duration := task.Duration` is overwritten by the FFprobe result on the
   next line.

5. **Thumbnail `-ss 1` breaks for sub-second clips.**
   `handleThumbnail` seeks to 1 second. Clips shorter than one second get no
   thumbnail. Add a fallback to `-ss 0`.

6. **Preset validation message is wrong for hardware encoders.**
   `validateSettings` rejects an invalid preset with
   `"unsupported x264 preset"` even when the user selected NVIDIA/Intel/AMD.
   The API also accepts `ultrafast`/`superfast` for QSV encoders, which then
   fail at runtime.

7. **Committed generated UI artifacts can drift or be removed.**
   `internal/ui/dist/` is tracked by git but `make clean` deletes it and
   `go:embed all:dist` fails if it is missing. The build requires `npm run build`
   in `web/`, but a fresh checkout that runs `go build` directly will error.

8. **`writeJSON` and `writeAPIError` ignore write errors.**
   Not actionable for users, but makes silent failures possible.

9. **Request logging uses `fmt.Printf` rather than the configured `log` sink.**

10. **Unbounded `ffmpeg` estimate jobs.**
    `POST /api/estimates` runs multiple `ffmpeg` invocations and only uses
    the request context for cancellation. There is no concurrency limit;
    rapid estimate requests can spawn an arbitrary number of processes.

---

## What was not found

- **Path traversal / symlink escape:** `sandbox.resolve` and `sandbox.outputPath`
  correctly normalize paths, reject absolute inputs, and re-evaluate symlinks
  against `realRoot`.
- **XSS from filename rendering:** `web/src/app.js` consistently uses
  `escapeHTML` for filesystem-derived strings in HTML templates.
- **Arbitrary file overwrite:** outputs are checked with `os.Stat` before
  encoding and `-n` is passed to ffmpeg.

---

## Recommended priority order

1. P0 — nil deref on clear while encode is stopping.
2. P0 — release the server lock during I/O streaming.
3. P1 — graceful shutdown / signal handling.
4. P1 — root switch job-manager leak.
5. P2 — thumbnail cache hardening.
6. P2 — CSRF / DNS-rebinding middleware.
7. P1/P3 — CI additions (ffmpeg, vet, gofmt, race) and test fixes.
8. P3 — assorted cleanup and build-hygiene.

---

## Addendum 2026-12-22 — open items from a bug hunt

Found by review; the four that could lose data or crash were fixed in `bf87205`. Still open:

1. A database save can fail after a file was already recycled or deleted, so the review is not recorded.
2. Audio "copy" into MP4 fails for PCM audio (the default, AAC, is fine).
3. A partial output stays behind if deleting it fails.
4. Switching the root folder while a job is being created, or two scans at once, can leave a stuck job or hide files from the library.
5. A file whose duration ffprobe cannot read is listed as 0 seconds long.
6. Reviewing the same video in two tabs leaves one tab's review stale.
7. A double-click on a review button sends two requests (the server refuses the second).
