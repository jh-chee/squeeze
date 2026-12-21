# Squeeze roadmap

This roadmap turns the current prototype into a dependable daily-driver for
large video libraries. Work is ordered so each phase supports the next one:
the durable library becomes the foundation for smarter selection, estimates,
recoverable jobs, and safe cleanup.

## Product principles

- Stay local-first: video contents never leave the machine.
- Keep the single-binary Go deployment model.
- Preserve the configured media-root sandbox for every filesystem operation.
- Never overwrite an existing file or permanently delete by default.
- Treat estimates as estimates and show how they were calculated.
- Keep large libraries responsive without rendering or probing everything
  again unnecessarily.

## R1 — Persistent library and recent folders

**Status:** Core persistence implemented.

### Goal

Replace browser-session scan caching and process-local history with a durable
SQLite index. Restarting Squeeze should restore known folders and media
metadata without re-running FFprobe for unchanged files.

Implemented:

- numbered SQLite schema migrations using a static, pure-Go driver
- persistent folders, scan runs, media metadata, probe failures, and presence
- recent-folder dropdown with counts, total size, scan scope, and missing state
- automatic reopening of the most recent accessible folder after restart
- incremental scans that reuse metadata by path, size, and modification time
- `-data-dir` override for portable installations and isolated tests
- cold/warm/changed-file integration coverage

Still planned as R1 polish:

- pin, remove, clear-history, and locate-missing controls
- explicit index rebuild and richer permission/corruption recovery feedback
- optional filesystem watching after the explicit rescan workflow is proven

### Recent-folder experience

Add a **Recent folders** dropdown to the library header. Each entry should show:

- folder name and full canonical path
- last-opened and last-scanned time
- recursive/non-recursive scan mode
- indexed video count and total size
- status such as Ready, Scanning, Missing, or Permission denied

Behavior:

- The most recently opened folder appears first.
- Restarting Squeeze reopens the last folder when it is still accessible.
- Selecting a recent folder revalidates the path before exposing it.
- Users can pin frequently used folders, remove individual entries, or clear
  recent-folder history.
- Missing folders stay visible with a warning and a Locate/Remove action.
- WSL paths are stored canonically as Linux paths, with the user-entered
  Windows path retained as an optional display alias.
- `-root` remains supported and can create or update a recent entry.

### Media index

For every video, persist:

- canonical and root-relative path
- filename, extension, containing folder, and modification time
- file size and storage-per-minute ratio
- duration, resolution, frame rate, codec, and bitrate
- thumbnail-cache key and probe status/error
- first-seen, last-seen, and last-probed timestamps

Incremental scan rules:

1. Enumerate the selected folder.
2. Match files by canonical path.
3. Reuse metadata when size and modification time are unchanged.
4. Run FFprobe only for new or changed files.
5. Mark missing files instead of immediately erasing their history.
6. Reconcile missing entries after a successful complete scan.

### Suggested storage model

Use a pure-Go SQLite driver so builds remain static and cross-platform.
Suggested tables:

- `folders`
- `scan_runs`
- `media_files`
- `saved_filters`
- `jobs`
- `job_tasks`
- `reviews`
- `sample_estimates`

Schema changes should use numbered migrations. The database should live in the
OS-specific user-data directory, with an optional `-data-dir` override for
portable deployments.

### Acceptance criteria

- A warm reopen of a 1,000-video folder does not launch FFprobe for unchanged
  files.
- Recent folders survive both browser refresh and process restart.
- A changed file is re-probed; an unchanged file is not.
- A removed or disconnected folder cannot escape the media-root sandbox.
- Corrupt index entries can be rebuilt without touching video files.

## R2 — Advanced filters and bulk selection

**Status:** Core filters, SQLite presets, and full-result bulk selection
implemented.

### Goal

Let users turn a large indexed library into a precise compression batch without
selecting files one by one.

### Filters

- minimum/maximum file size
- minimum/maximum duration
- minimum/maximum storage per minute
- resolution or minimum pixel count
- codec, container/extension, frame rate, and folder
- modified date and indexed date
- include/exclude filename patterns
- include/exclude files matching known output postfixes
- only new, changed, failed, or never-compressed files

### Bulk actions

- Select all matching results, not only rendered rows.
- Select the top 10, 25, 50, 100, or a custom number.
- Select enough files to reclaim a target amount of storage.
- Invert selection or exclude chosen folders.
- Show selected count, input size, duration, and estimated processing load.
- Save, rename, duplicate, and delete reusable filter presets.

### Acceptance criteria

- Filters operate on the complete indexed result set.
- Grid/table pagination never changes the selection.
- The UI clearly distinguishes “all matching” from “currently visible.”
- Saved filters survive restart and schema migrations.

## R3 — Sample-based compression estimates

**Status:** Implemented with source/settings fingerprint caching, three-point
sampling, confidence ranges, runtime projection, and temporary-file cleanup.

### Goal

Estimate output size, savings, quality, and runtime before committing to a full
encode.

### Sampling strategy

- Take short samples near 15%, 50%, and 85% of the video.
- Avoid sampling past the duration boundary for short videos.
- Encode samples with the exact selected codec and settings.
- Aggregate sample output bitrate and encoding speed.
- Extrapolate expected output size and encode time.
- Show a confidence range rather than a guaranteed number.

The estimate panel should show:

- projected output size
- projected bytes and percentage saved
- estimated encode duration
- measured encoding speed
- sample locations and total sampled duration
- warning when samples may not represent the full video

Cache estimates by source fingerprint plus compression-settings fingerprint.
Temporary samples must be cleaned after success, failure, cancellation, and
restart recovery.

Optional follow-up:

- VMAF/SSIM scoring when the installed FFmpeg supports it
- original/sample A/B preview
- compare two compression recipes before queuing

### Acceptance criteria

- Estimation never modifies the source.
- Repeating an unchanged source/settings pair reuses a valid estimate.
- Changing a relevant setting invalidates the estimate.
- The UI labels all projected numbers as estimates.
- Temporary files do not accumulate after interrupted estimates.

## R4 — Recoverable queue controls

**Status:** Implemented with transactional SQLite snapshots, restart
interruption recovery, graceful shutdown, disk-space preflight, and live queue
controls.

### Goal

Make large batches controllable and safe across failures or process restarts.

### Controls

- cancel a queued or running item
- pause dispatching new tasks
- resume a paused queue
- retry one failed item or all failed items
- reorder queued tasks
- change concurrency for tasks not yet started
- optionally stop after the current task
- clear completed tasks without deleting outputs

### Persistence and recovery

- Persist every job, task, settings snapshot, input path, and intended output.
- Write state transitions transactionally.
- On startup, mark previously running tasks as Interrupted.
- Let users retry interrupted tasks after verifying source/output state.
- Detect a valid completed output before deciding whether to retry.
- Never silently overwrite a partial or existing output.

### Resource safeguards

- Preflight available disk space.
- Reserve configurable free-space headroom.
- Surface FFmpeg stderr in a readable failure detail view.
- Gracefully stop child processes before forced termination.
- Allow an optional CPU/concurrency limit and overnight schedule.

### Acceptance criteria

- Restarting during a batch does not lose the queue.
- Cancelled tasks leave no partial file presented as a valid output.
- Retrying never overwrites an existing valid file.
- Parallel jobs remain race-safe under cancellation and restart.

## R5 — Recovery-folder deletion and undo

**Status:** Implemented with a portable, same-filesystem Squeeze recovery
folder, optional permanent deletion, bulk cleanup, and persistent Undo history.

### Goal

Replace permanent deletion as the default with recoverable, platform-native
cleanup behavior.

### Behavior

- **Approve** removes the original using the configured cleanup method.
- **Reject** removes the compressed output using the configured cleanup method.
- **Keep both** changes only review state.
- Show the exact path and action in the confirmation dialog.
- Record cleanup actions in review history.
- Offer Undo for files moved to the Squeeze recovery folder.
- Allow explicit permanent deletion with a clear no-Undo warning.
- Allow the recovery folder to be emptied only after all completed outputs have
  been reviewed.

Implementation strategy:

- Keep recoverable files under `.squeeze-trash/files` inside each configured
  media root.
- Use an atomic rename on the same filesystem, including Windows-mounted WSL
  drives, so recycling a large video does not require copying it.
- Hide the recovery directory from folder browsing and media scans.
- Persist the original and recovery paths in SQLite and refuse restoration if
  the destination is occupied.
- The Squeeze recovery folder is separate from the operating system's native
  Trash/Recycle Bin.

Before removing either version:

1. Revalidate both paths inside the configured root.
2. Confirm that the version being kept exists and is non-empty.
3. Confirm that input and output are not the same file.
4. Refuse the action if the safe version cannot be verified.

### Acceptance criteria

- Approve and Reject preserve the intended surviving version.
- The default cleanup path is recoverable on supported platforms.
- Recovery-folder setup or restoration failures stop safely without falling back
  to permanent deletion.
- Review history records what moved, when, and whether restoration is possible.

## R6 — Windows download with FFmpeg included

**Status:** Planned, not started. Explored 2026-12-21.

### Goal

Let Windows users download one zip, unzip it, and run Squeeze without
installing FFmpeg first. Today a missing FFmpeg stops Squeeze with an install
hint (`winget install Gyan.FFmpeg`).

### Plan

- Look up `ffmpeg` and `ffprobe` in the folder of the Squeeze executable first,
  then on PATH. Today only PATH is searched.
- In the Release workflow, download a pinned Gyan FFmpeg essentials build (for
  example the `9.1` tag of `GyanD/codexffmpeg`), verify its SHA-256, and pack
  `squeeze.exe`, `ffmpeg.exe`, `ffprobe.exe`, the GPLv3 text and a link to the
  matching FFmpeg source into `squeeze-windows-amd64-with-ffmpeg.zip`.
- Keep the plain `squeeze-windows-amd64.exe` for users who already have FFmpeg.

### Findings

- A GPL build is needed for `libx264` and `libx265`. Shipping FFmpeg as a
  separate program next to Squeeze is aggregation under the GPL, so Squeeze
  itself does not become GPL (usual reading of the GPL FAQ, not legal advice).
- Size of `ffmpeg.exe` plus `ffprobe.exe` (and DLLs), FFmpeg 9.1: Gyan
  essentials static 77 MB zipped; Gyan full shared 93 MB; BtbN gpl shared
  74 MB. DLL (shared) builds barely help, because `avcodec` alone is about
  100 MB.
- A custom build with all decoders but only the H.264/HEVC encoders Squeeze
  uses (x264, x265, NVENC, QSV, AMF) would likely be much smaller, at the cost
  of building FFmpeg in CI. Only worth it if the zip size becomes a problem.

### Rejected

- Download FFmpeg on first run: needs a setup screen, download, checksum check
  and progress; reconsider only if the zip size matters.
- Embed FFmpeg inside `squeeze.exe`: about 200 MB, slow first start, and
  antivirus tools often flag programs that write and run other programs.
- macOS and Linux bundles: users there install FFmpeg with `brew` or `apt`.

## Delivery order

1. R1 database, migrations, folder registry, and indexed scans
2. R1 recent-folder dropdown and restart restoration
3. R2 filter/query API and table/grid controls
4. R2 saved filters and bulk selection rules
5. R3 sampling engine and estimate UI
6. R4 persistent jobs and restart reconciliation
7. R4 pause/cancel/retry/reorder controls
8. R5 cross-platform recovery abstraction
9. R5 review integration, history, and undo

## Cross-cutting work

Every phase should include:

- API and filesystem-boundary tests
- generated FFmpeg fixtures for integration tests
- race-detector coverage for scanners and job workers
- database migration and recovery tests
- Windows, macOS, Linux, and WSL behavior notes
- keyboard and screen-reader behavior for new controls

## Deferred ideas

These remain useful but should not displace R1–R5:

- duplicate and perceptual-near-duplicate detection
- automatic watch-folder compression rules
- native completion notifications
- CSV/JSON reports and reclaimed-space history
- output mirroring to a separate root
- AV1 and deeper hardware capability tuning
