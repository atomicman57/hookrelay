# README media

Captured on 2026-12-14 from source `a14b0c086167079648b30ee3d21be84fd8fc5fd4`.

- `quickstart.gif`: real execution of the README five-minute quickstart using
  `make up`, `make seed` and its HTTP requests. A separate Compose project used
  loopback ports 15432/18080/19090 to avoid other local services. The recording
  shows API response fields and receiver counters, with credentials and generated
  IDs excluded from output. Receiver mode 500 produced attempt 1; switching to
  mode ok allowed the default five-second retry to succeed on attempt 2.
- `sandbox.png`: Playwright Chromium screenshot of the live public sandbox at
  <https://hookrelay-6kqr.onrender.com>, before submitting an event.
- `signed-delivery.png`: cropped result panel after one sandbox demo publish to
  its built-in receiver. The event summary and signed-header block are masked;
  the actual attempt result and signature verification remain visible.

Terminal capture: `asciinema rec --window-size 94x27` (asciicast v2), rendered
with `agg --font-size 14 --theme github-dark --fps-cap 8 --idle-time-limit 2`.
Build output and key creation output are suppressed; blue lines label the actual
operations. Idle pauses are shortened for playback. No paid APIs are involved.
All GIF frames and both screenshots were inspected before commit. There is no
browser chrome or desktop content. Both GIFs and screenshots are repository
assets, so GitHub renders them without an external image host.

The demo builder prefers system Go 1.27.5 or newer (a separately trusted input).
Otherwise it snapshots `.gotoolchain/go.tgz` into a private temporary directory,
verifies the pinned archive SHA-256, and extracts the entire toolchain there on
every build. The old extracted cache and manifest are discarded, so changing a
cached binary, compiler, source file or manifest cannot authorize code. Legacy
caches need no manifest; missing or corrupt archives trigger a verified download.
The private extraction remains alive through the build and is then removed.
This prevents cache changes between verification and execution from changing the
build inputs; it does not defend against a process that already controls this
user's private temporary files or the trusted system installation.
CI's demo image smoke test checks the container user and PID 1 are `postgres`
and verifies that `POST /v1/endpoints` returns 403 with `demo_locked` in its body.
