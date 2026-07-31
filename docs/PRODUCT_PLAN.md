# Squeeze product plan

## Product shape

Squeeze is a local web application, not an upload service. A Go process owns
filesystem and FFmpeg access; the browser is a control surface. The operator
selects an allowed media root through the operating system's folder picker,
then chooses nested folders inside that root. This is both faster for large
libraries and safer than attempting to upload local videos through an HTML
folder input. A `-root` flag remains available for headless operation.

FFmpeg remains the right default engine. It has broad demuxer support, reliable
metadata inspection through FFprobe, mature `libx264`, machine-readable
progress, and is readily available across platforms. The architecture keeps
the command builder isolated so hardware encoders and H.265/AV1 can be added
later.

## Core workflow

1. **Choose** — use the native folder picker, then browse any nested folder.
2. **Discover** — recursively probe videos and generate representative frames.
3. **Prioritize** — sort/filter by bytes, duration, resolution, or storage per
   minute. The last figure is the exact file-size-to-runtime ratio, presented
   as a ranking aid rather than a promised compression saving.
4. **Configure** — select an opinionated preset or tune CRF, x264 preset, audio,
   maximum height, postfix, and execution mode.
5. **Run** — queue selected files sequentially or with bounded concurrency.
6. **Review** — play both versions together, inspect absolute/percentage
   savings, then approve, reject, or keep both.

## Architecture

```text
Browser UI
  ├── Library / folder navigator
  ├── Compression settings
  ├── Live queue
  └── Review comparator
          │ JSON + local media streams
          ▼
Single Go binary
  ├── sandboxed filesystem service
  ├── incremental FFprobe scanner + thumbnail cache
  ├── SQLite media index + recent-folder registry
  ├── persistent, recoverable job scheduler
  ├── sample-estimation + FFmpeg command runner
  ├── configurable recovery/permanent cleanup + undo history
  └── embedded static UI
          │
          ▼
FFmpeg / FFprobe child processes
```

## Milestones

### M1 — runnable vertical slice (implemented)

- sandboxed folder navigation and nested scans
- metadata, thumbnails, selection, and value-oriented sorting
- detected x264/x265, NVIDIA NVENC, Intel QSV, and AMD AMF encoders
- encoder-specific quality settings with sequential/parallel batch execution
- live progress and savings
- uninterrupted synchronized review, approval, and compressed-copy rejection
- native Windows/macOS/Linux folder picker integration
- dependency-free npm UI build embedded in one Go binary

### M2 — durable daily-driver

- persistent media index and recent-folder restoration (implemented)
- SQLite job/review history and restart recovery (implemented)
- cancel/pause/retry/reorder controls and graceful child-process shutdown
  (implemented)
- filesystem watcher or explicit rescan reconciliation
- generated browser-compatible proxies for unsupported source codecs
- collision policy and configurable output mirror directory
- notification center plus optional OS notifications

### M3 — encoding intelligence

- presets for archival, sharing, and near-lossless workflows
- AV1 and deeper runtime hardware capability checks
- sampled quality metrics (VMAF/SSIM) during review
- audio/subtitle/attachment policy and multi-stream controls
- projected size/time from a short sample encode

### M4 — packaging and hardening

- cross-platform release bundles and FFmpeg discovery guidance
- end-to-end tests with generated media fixtures
- accessibility and keyboard workflow pass
- authenticated non-loopback mode if remote access is ever enabled

## Current boundaries

Browser playback depends on source codec support; compressed MP4 outputs are
broadly playable, but a FLV or unusual source may need a proxy before the
original side can play. The server intentionally binds to loopback by default
and should not be exposed to a network without an authentication layer.

The detailed implementation sequence for persistence, recent folders, advanced
selection, sample estimates, recoverable queues, and recovery-folder cleanup lives
in [ROADMAP.md](ROADMAP.md).
