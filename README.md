# VST Browser Demo

### https://vst.run

This project encompasses a Go-based gateway, embedded VST/CLAP host, worker agent, and a Sveltekit app to allow
users to try out plugins in their browser without having to download and run plugins in a DAW.

### Features:

* Live playback of notes
* Multi-chain processing (the web app purposely forces a single chain for simplicity, but the graph supports it)
* Graph snapshot support, allowing for recall of previous plugin and parameter hierarchies. Snapshots can also be shared.
* EC2 spot instance provisioning for workers
* Session support

Note that Dockerfiles containing plugin families are intentionally omitted from this repository. While only demos and free plugins are offered,
Dockerfiles contained direct download links, which circumvent some sign-up forms. As such, this repository
is geared towards explaining the architecture than it is to run locally.


## Architecture

EC2 instances run a worker agent that registers with a gateway. The gateway connects a WebSocket session with a worker, and
messages between the two are exchanged. The worker passes messages along to an engine, which is responsible for creating namespaced
Podman containers, and exposing sockets for control messages and output. The engine handles the graph; the worker 
communicates engine errors to the gateway as needed.

```text
Browser (Svelte)
  │ JSON control, PCM, JPEG
  ▼
Gateway
  ├─ session API, reconnect grace, session cap, resume
  ├─ worker registry, leases, heartbeats, idle eviction
  ├─ snapshot interception
  ├─ remote worker backend
  └─ instance controller (optional direct EC2 provisioning)
        ▲
        │ authenticated WSS tunnel
        ▼
Worker agent
  └─ engine process
        ├─ graph, audio ticker, JPEG capture
        └─ one rootless Podman container per plugin node
              └─ plugin host (CLAP/VST2/VST3), Xvfb, Wine where needed
```

## Configuration Metadata

Plugin images carry labels for key, name, kind, format, path, plugin ID, developer, product URL,
demo status, and resource usage. The catalog is delivered to the client in the engine's
`catalog` message.

## Limits

- Snapshots and suspended sessions are in memory; a gateway restart loses them.
- Direct EC2 provisioning has no Spot interruption-drain controller; heartbeat loss and the
  deletion deadline are the current fallbacks.
- WebSocket/worker flow control uses bounded write deadlines; extreme slow-client behavior closes
  the session rather than applying per-frame backpressure.
- Active DSP state does not survive a worker move; patch/parameter state does for tested plugins.

## Quick Start

Prerequisites: Go, Node/pnpm, Podman, and `mise`.

```bash
mise run image        # host, base, runtimes, and shared developer plugin images
mise run build        # web app, gateway, engine, worker, catalog
mise run host         # rebuild the host image baked into plugin images
mise run build-sweeper # build the AWS deadline-sweeper Lambda bootstrap
```

Each plugin image bakes the host binary in at `/usr/local/bin/plugin-host` as its final layer,
so `mise run host` followed by an image rebuild refreshes it without re-running the earlier
image layers.

Run the gateway, a local worker, and the web client in three terminals:

```bash
mise run gateway-dev  # gateway on :8080
mise run worker-dev   # local worker connected to :8080
mise run web-dev      # SvelteKit/Vite on :5175
```

Open `http://localhost:5175`, add a plugin, open its editor, and play the piano. The gateway is an
API/WebSocket server only; the SvelteKit/Vite dev server (or your static host and proxy)
serves the web assets and proxies `/api` to the gateway.