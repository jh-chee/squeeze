# Squeeze

Squeeze is a local-first video compression workbench. Point one binary at a
media root, choose any folder beneath it in the browser, rank videos by likely
compression value, run FFmpeg jobs, and review the result before deciding
whether to remove the original.

The prototype already supports:

- nested-folder browsing and recursive scans
- thumbnails and FFprobe metadata
- sorting by size, duration, and size-per-second
- advanced size, duration, storage-rate, resolution, codec, folder, date, and
  filename filters with persistent named presets
- bulk selection across the complete result set, including top-N, inversion,
  and source-size targets
- batch selection with sequential or bounded-parallel execution
- detected H.264/H.265 software and GPU encoders with encoder-specific quality controls
- CRF/quality, preset, audio, output-size, container, and postfix settings
- live per-file progress and batch savings
- encodes stop as soon as the output grows past the original; the source is
  flagged "Grew last time" in the library, with a filter to hide such files
- sample-based size/time estimates with confidence ranges and cache reuse
- a persistent queue with pause, stop-after-current, cancel, retry, reorder,
  concurrency, restart recovery, and disk-space preflight
- uninterrupted original/compressed review with synchronized playback
- configurable review cleanup: use the Squeeze recovery folder or permanently
  delete
- persistent review history with one-click recovery undo and safe bulk cleanup
- a persistent SQLite media index with incremental rescans
- recent folders that survive browser refresh and process restart
- a single Go binary with the web UI embedded

## Run from source

Requirements: Go 1.26+, Node 18+ (build only), and FFmpeg/FFprobe with
at least one supported H.264 or H.265 encoder.

Squeeze inspects the installed FFmpeg build and offers supported software
(`libx264`, `libx265`) and hardware encoders (NVIDIA NVENC, Intel QSV, and AMD
AMF). A listed hardware encoder still requires its compatible GPU and driver;
if runtime initialization fails, the affected task reports FFmpeg's error.

```sh
make build
./bin/squeeze
```

Squeeze opens <http://127.0.0.1:8787> automatically. Paste the absolute media
folder path into the setup screen. Under WSL, either `C:\Users\you\Videos` or
`/mnt/c/Users/you/Videos` works. The browser can only navigate inside the
selected folder; this avoids exposing the rest of the machine. Squeeze
remembers folders in its local SQLite library and automatically reopens the
most recently used accessible folder the next time it starts.

The system folder picker remains an optional fallback. On Windows, macOS, and
WSL it uses built-in system facilities. WSL
opens the Windows Explorer folder dialog and translates the result into its
mounted Linux path automatically. Other Linux desktops need Zenity, KDialog,
or YAD. Headless systems can bypass the graphical picker:

```sh
./bin/squeeze -root /path/to/your/videos -open=false
```

By default, the library database is stored in the operating system's user
configuration directory. Use `-data-dir /path/to/squeeze-data` to keep it in a
specific location, such as beside a portable binary.

For development:

```sh
make run
```

This launches Squeeze directly without writing a binary to `bin/`. To start
against the repository directory immediately instead of using the path-entry
screen:

```sh
make dev
```

The UI uses npm only as a reproducible, dependency-free asset pipeline. There
is no Node runtime in the final binary.

Build cross-platform release binaries with:

```sh
make release
```

The resulting `dist/` executables still expect `ffmpeg` and `ffprobe` to be
installed and available on `PATH`.

## Safety model

- Paths received from the browser are resolved beneath the selected media root;
  absolute paths, traversal, and symlinks that escape the root are rejected.
- Outputs are written beside their originals with a postfix such as
  `_squeezed`. Existing files are never overwritten.
- Originals can only be removed from a completed review whose output still
  exists. Rejected compressed copies can only be removed while their original
  still exists and is non-empty. The UI requires explicit confirmation and
  clearly distinguishes recoverable from permanent cleanup.
- Recoverable files are moved, never copied, into `.squeeze-trash/files` inside
  the configured media root. This keeps large moves atomic and same-filesystem.
  The directory is hidden from browsing and scans; SQLite records the original
  path for Undo.
- After all completed outputs are reviewed, **Empty recovery folder**
  permanently removes its contents and records that Undo is no longer
  available.
- Media metadata, folder history, jobs, tasks, review decisions, estimates, and
  saved filters persist in SQLite. Running work is marked Interrupted during
  graceful shutdown or restart rather than being silently resumed.

See [docs/PRODUCT_PLAN.md](docs/PRODUCT_PLAN.md) for the product shape and
[docs/ROADMAP.md](docs/ROADMAP.md) for the prioritized daily-driver roadmap.
