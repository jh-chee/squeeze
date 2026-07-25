# Squeeze

Squeeze is a local-first video compression workbench. Point one binary at a
media root, choose any folder beneath it in the browser, rank videos by likely
compression value, run FFmpeg jobs, and review the result before deciding
whether to remove the original.

The prototype already supports:

- nested-folder browsing and recursive scans
- thumbnails and FFprobe metadata
- sorting by size, duration, and size-per-second
- batch selection with sequential or bounded-parallel execution
- detected H.264/H.265 software and GPU encoders with encoder-specific quality controls
- CRF/quality, preset, audio, output-size, container, and postfix settings
- live per-file progress and batch savings
- uninterrupted original/compressed review with synchronized playback
- approval deletes the original; rejection deletes only the compressed copy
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
selected folder; this avoids exposing the rest of the machine.

The system folder picker remains an optional fallback. On Windows, macOS, and
WSL it uses built-in system facilities. WSL
opens the Windows Explorer folder dialog and translates the result into its
mounted Linux path automatically. Other Linux desktops need Zenity, KDialog,
or YAD. Headless systems can bypass the graphical picker:

```sh
./bin/squeeze -root /path/to/your/videos -open=false
```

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
- Originals can only be deleted from a completed review whose output still
  exists. The UI requires a second explicit confirmation.
- Rejected compressed copies can only be deleted while their original still
  exists and is non-empty.
- Job history is currently in memory, so it resets when the process restarts.
  Files already written to disk are not affected.

See [docs/PRODUCT_PLAN.md](docs/PRODUCT_PLAN.md) for the product shape and
[docs/ROADMAP.md](docs/ROADMAP.md) for the prioritized daily-driver roadmap.
