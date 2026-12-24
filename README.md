<p align="center"><img src="website/icons/logo.svg" width="128" height="128" alt="CommandBlock logo"></p>

# CommandBlock

**CommandBlock** is a native desktop app that builds Minecraft Java Edition servers with AI. You describe the server you want in plain language; the AI researches plugins and mods on Modrinth and Hangar, weighs the candidates, and proposes a plan. CommandBlock itself downloads and verifies files, configures the server, compiles generated plugins/mods when nothing in the catalog fits, tests startup, and then lets you play locally or sync to a third-party host.

![CommandBlock building a server](website/screenshots/build-dark.png)

Built with [MyGo](https://github.com/egoist/mygo) native UI in pure Go — no webview, no frontend, no cgo.

## Features

- <img src="website/icons/chat.svg" width="20" height="20" alt=""> **Describe → Review → Play or Sync.** A chat brief turns your request into a server spec, then a plan card shows exactly what will be installed, generated, and configured before anything runs.
- <img src="website/icons/search.svg" width="20" height="20" alt=""> **Plugin research.** Searches Modrinth (Paper, Fabric, NeoForge) and Hangar (Paper) and gives the AI compatibility, freshness, popularity, licensing, and server-side facts to weigh. Every choice includes a reason and rejected alternatives.
- <img src="website/icons/generate.svg" width="20" height="20" alt=""> **Generated plugins/mods.** When no catalog item fits, the AI can write a Paper plugin, Fabric mod, or NeoForge mod from a scaffolded Gradle project, compile it with a managed JDK, and repair build errors. Generated code is clearly marked and requires approval.
- <img src="website/icons/local.svg" width="20" height="20" alt=""> **The app does the heavy lifting.** Downloads, checksum verification, dependency resolution, Gradle builds, Java runtime setup, config validation, backups, and server processes are deterministic Go code — the model only decides and edits files.
- <img src="website/icons/test.svg" width="20" height="20" alt=""> **Live progress.** A checklist shows each build step, every AI action, and download speed and time left. The server is test-started, and the AI repairs problems it finds.
- <img src="website/icons/local.svg" width="20" height="20" alt=""> **Made for bad connections.** Downloads resume where they stopped, AI requests are retried, and the app waits up to 5 minutes for the internet to come back.
- <img src="website/icons/play.svg" width="20" height="20" alt=""> **Local Play.** Start/stop the server, follow the console, send commands, and see the LAN address. EULA acceptance is explicit and never automatic.
- <img src="website/icons/sync.svg" width="20" height="20" alt=""> **Hosting sync.**
  - **Calagopus panel** via its client API: uploads changed files (with resumable uploads for large files), restarts the server, checks startup, and rolls back automatically on failure.
  - **SFTP** for any host with file access: uploads only changed files and guides you to restart in the host panel.
  - **Manual ZIP** for hosts like Aternos or unknown panels: produces a small update ZIP and rollback ZIP with exact steps.
- <img src="website/icons/shield.svg" width="20" height="20" alt=""> **Safe incremental sync.** Only managed files are synced (server software, plugin/mod jars, `server.properties`, edited configs). Worlds, logs, caches, and player data are never touched. A manifest diff means later syncs upload only what changed.
- <img src="website/icons/key.svg" width="20" height="20" alt=""> **BYOK AI provider.** Any OpenAI-compatible chat API with tool calling. After pasting an API key, CommandBlock loads the provider's model list (with manual entry fallback). Each provider keeps its own key, stored in the OS credential store via `mygo.Secrets`.
- <img src="website/icons/shield.svg" width="20" height="20" alt=""> **Delete and debug.** Deleted servers move to the system trash. Settings → Activity log opens a log of what the app did, without keys or passwords.

## Download

Get the newest version from the [releases page](https://github.com/wayback09/CommandBlock/releases/latest).

- **Windows:** `commandblock-setup-…-amd64.exe` for most PCs, or `arm64` for ARM PCs. It is not signed, so Windows may warn about an unknown publisher: choose **More info → Run anyway**.
- **Linux:** `.deb` (Ubuntu 24.04, Debian 13 or newer), `.rpm` (Fedora) or `.tar.gz`.

## Requirements to build it yourself

- Go 1.27.3 or newer (the project pins the MyGo CLI as a Go tool).
- Linux native UI needs GTK 4 and a Vulkan-capable driver. macOS and Windows use the system desktop stack.

## Run and build

```sh
# Development with live reload
go tool mygo dev

# Run tests
go test ./... -count=1

# Native UI checks
go tool mygo vet

# Package for this machine
go tool mygo build
```

Built artifacts land in `build/<os>-<arch>/`.

## How it works

1. **Brief** — chat with the agent; missing preferences are asked with selectable questions. The result is a `ServerSpec` (Minecraft version, loader, players, memory, difficulty, features, hosting intent).
2. **Plan** — the agent searches the catalogs, resolves candidates to pinned compatible versions and dependencies, optionally plans generated items, and submits a plan. You approve it, optionally accepting the Minecraft EULA at the same time.
3. **Build** — CommandBlock installs the server software, plugins/mods, and managed Java runtime. The agent edits configs and generated source inside a sandboxed workspace; `build_generated` compiles generated projects; a test start generates default configs and verifies startup with bounded repair attempts.
4. **Play** — run the server locally with console access.
5. **Host** — connect a host once, then use **Sync changes** whenever the workspace changes. Sync stops, uploads the delta, restarts (where supported), verifies startup, and rolls back to a snapshot if it breaks. SFTP/manual hosts wait for your confirmation; a rollback package or automatic restore is always available.

## Project layout

```
.
├── main.go                 app entry: CommandBlock window, MyGo native view
├── mygo.json               MyGo app manifest (name, identifier, version)
├── resources/icon.png
└── internal/
    ├── model/              shared domain types (ServerSpec, Plan, Manifest, Revision, Diff)
    ├── workspace/          project store, managed manifest, safe paths, atomic IO, ZIP handling
    ├── catalog/            Modrinth + Hangar clients, candidate normalization, dependency flattening
    ├── agent/              OpenAI-compatible client, brief/plan/build loops, tools, prompts
    ├── server/             Paper/Fabric/NeoForge installers, JDK manager, plugin installer,
    │                       config validation, local process runner and health checks
    ├── generator/          Paper/Fabric/NeoForge Gradle templates and build pipeline
    ├── hosting/            adapter contract, Calagopus, SFTP, manual ZIP, host profiles/guides
    ├── netx/               shared HTTP client: retries, offline detection, request logging
    ├── applog/             rotating activity log with secrets removed
    ├── deploy/             sync planner, transactional executor, snapshots, rollback, journal
    └── appui/              native UI screens, routing, local Play, hosting panel
```

## Data and safety

Per-user data lives under the MyGo app data directory:

```
logs/commandblock.log                everything the app does (rotated, without keys or passwords)
servers/<id>/workspace/              server root (managed files only are synced)
servers/<id>/state/spec.json         server preferences
servers/<id>/state/plan.json         last approved/proposed plan
servers/<id>/state/managed.json      hashes of files CommandBlock owns
servers/<id>/state/backups/          config backups before edits
servers/<id>/state/deploy/<host>/    per-host manifest, journal, history, snapshots
```

- Synced files exclude `world*`, `logs/`, `cache/`, `crash-reports/`, `plugins-src/`, and runtime data.
- Remote files changed outside CommandBlock trigger a drift prompt; changed files are backed up before overwrite.
- A write-ahead journal recovers from crashes mid-sync by rolling back before the next sync.
- AI file tools are jailed to the server workspace and cannot edit `eula.txt`, server jars, launch scripts, worlds, or runtime folders.

## Testing

The test suite covers workspace manifest/diff/ZIP safety, catalog merging and dependency resolution, agent brief/plan/build flows against a scripted OpenAI-compatible server, deploy transactions including drift and rollback, Calagopus and SFTP adapters, generator templates/builds, server installers/process checks, and native UI views via MyGo's `ui.NewTester`.

## License

CommandBlock is licensed under the [Apache License, Version 2.0](LICENSE). See [NOTICE](NOTICE) and [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) for attribution and third-party license information.

Plugins, mods, source files, and configurations generated by CommandBlock for a server belong to the respective user who requested them. CommandBlock claims no ownership over that generated output; users may use, modify, and distribute it subject to third-party licenses, the Minecraft EULA, hosting provider terms, and applicable law. CommandBlock's own source code, built-in templates, and bundled assets remain licensed under Apache-2.0.
