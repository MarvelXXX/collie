<p align="center"><img src="web/icon.svg" width="68" alt="Collie"></p>

<h1 align="center">Collie</h1>

<p align="center">
<b>Collie · Your Personal Super Agent</b><br>
One main chat, an async agent team, and a glanceable Notebook — coordinate multi-engine coding agents across Macs, Linux, and WSL2 from a single calm Web/PWA workspace.
</p>

<p align="center">
<a href="https://lihuanyu0w0.github.io/collie/demo/"><b>▶ Live Demo (10s)</b></a> ·
<a href="https://lihuanyu0w0.github.io/collie/">Homepage</a> ·
<a href="https://www.bilibili.com/video/BV1a41EziEsE/">Video Walkthrough</a> ·
<a href="#quick-start">Quick Start (30s)</a> ·
<a href="https://github.com/lihuanyu0w0/collie/releases">Releases</a> ·
<b>English</b> | <a href="README.zh-CN.md">中文</a>
</p>

<p align="center">
<a href="https://lihuanyu0w0.github.io/collie/demo/">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/hero-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/img/hero-light.png">
    <img src="docs/img/hero-light.png" alt="Collie Liquid Glass workspace: translucent topbar pinned-topic capsules, minimal inline jump pill, thick frosted floating Notebook, and refractive composer" width="900">
  </picture>
</a>
</p>

<p align="center">
<a href="https://www.bilibili.com/video/BV1a41EziEsE/">Watch the 3-minute walkthrough on Bilibili →</a>
</p>

**Collie** is an open-source, self-hosted **Super Agent** built around a calm mental model: **one main chat, an async agent team, and a glanceable Notebook**. Instead of juggling terminals across machines, you delegate in one monochrome **Liquid Glass Web UI (PWA)** while parallel coding agents execute in isolated [herdr](https://herdr.dev) workspaces—quiet by default, surfaced only when your decision matters.

> Named after the border collie: [herdr](https://herdr.dev) keeps the terminals alive; Collie coordinates the agents.

---

## Core Highlights

- **Single main chat, in-place topics & Today digest** — Switch active tracks in place from the centered topbar pill (`4 pinned + 1 recent`), or open the borderless **Today** daily overview (`Needs you` filter, quiet patrol folding, 1-click day summary). Keep context sharp with a two-zone **Notebook** (progress rings, persistent `--check` todos, per-topic File Drawer tabs, timers), slanted `#` inline citations with one-tap return, viewport-gated inline `Tab` `--suggest` continuations, and quiet in-place comments.
- **Multi-engine hot routing & async worker fleet** — Native support for **7 built-in CLIs** (`claude`, `codex`, `agy`, `cursor`, `doubao`, `pi`, `omp`) plus local ACP v1 / TUI engine plugins (`~/.collie/agents/*.json`). Includes per-engine concurrency caps, 5-class failure observability (`rate_limit`, `overloaded`, `quota`, `refusal`, `stream_cut`) with auditable cold-switch fallback, `--machine auto` load-aware dispatch, warm `--oneshot` hibernation, `--if-busy` send queues, side-by-side Worker Drawer with parallel worker switcher, and auto-discovery takeover of existing iTerm / VS Code / tmux / SSH sessions.
- **Opt-in IM channels & unified security approval bus** — Wire in **Feishu / Lark** zero-public-IP WebSocket (default pairing code), **Telegram Bot**, personal **WeChat ClawBot** (QR onboarding), and **GitHub** PR/CI tracking—all off by default, with `COLLIE_LOCAL_ONLY=1` available for strict local-only deployments. Channel-affinity routing returns replies to the source channel; unified outbound **DLP** blocks secret leaks; session-bound two-phase approval tokens (`active → in_flight → used`) with same-channel card callbacks close replay and cross-channel blind approvals.
- **Collie's Pals & Pal Circles (zero-relay P2P)** — Connect trusted private Hubs directly over LAN or Tailscale with permanent Collie Cards, pure 1-on-1 correspondence views, **Pal Circles** group coordination & batch approvals, explicit safety tiers (`notify`, `advise`, `propose`), non-destructive re-pairing, and HMAC-signed Hub migration (`collie peer migrate`).
- **Dream memory, rich inline views & verified backup** — Dynamic long-context **Handover v2** preserves `Decided > Open > Active` state across rotations; nightly silent **Dream** consolidates `~/.collie/router/memory/` with hidden local Git snapshots. Native support for 5% semantic micro-color metrics/steps/badges, script-free inline SVG diagrams, sandboxed HTML cards, 3x HD selection share cards, `⌘K` personal timeline directory (`All / Mine / Topics`), and SHA-256 verified `collie backup` / `collie restore`.
- **Single binary & full-parity Liquid Glass PWA** — One Go binary embeds SQLite WAL, `xterm.js`, offline KaTeX, and the full Web UI with zero external CDN. Phone and desktop share 1:1 parity, featuring a mobile 3-island topbar, `100dvh` secondary pages, hardened iOS Standalone resume, outbound zero-port `yamux` tunnels (IPv4 & pure IPv6), and a **Multi-Hub Quick Switcher** with distinct per-hub PWA manifests.

<table>
<tr>
<td width="64%">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/today-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/today-light.png">
  <img src="docs/img/today-light.png" alt="Borderless Today daily digest with centered Liquid Glass pinned-topic topbar and floating composer">
</picture>
<br><sub><b>Today Digest &amp; Liquid Glass Topbar</b>: 4 pinned + 1 recent topic pills, Unread filter &amp; floating composer</sub>
</td>
<td width="18%">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/phone-decision-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/phone-decision-light.png">
  <img src="docs/img/phone-decision-light.png" alt="Mobile Collie PWA with 3-island Liquid Glass topbar, inline citation, and refractive composer">
</picture>
<br><sub><b>Mobile 3-Island</b>: refractive topbar &amp; tap picks</sub>
</td>
<td width="18%">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/phone-thread-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/phone-thread-light.png">
  <img src="docs/img/phone-thread-light.png" alt="Mobile Collie PWA with thick frosted Notebook dropdown beneath the 3-island Liquid Glass topbar">
</picture>
<br><sub><b>Frosted Notes</b>: glanceable topics on mobile</sub>
</td>
</tr>
<tr>
<td width="50%" colspan="1">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/agent-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/agent-light.png">
  <img src="docs/img/agent-light.png" alt="Side-by-side Worker Drawer open beside Liquid Glass main chat showing parallel worker switcher, reasoning, diffs, and live test output">
</picture>
<br><sub><b>Side-by-Side Worker Drawer</b>: parallel worker switcher, structured diffs &amp; live xterm.js</sub>
</td>
<td width="50%" colspan="2">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/integrations-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/integrations-light.png">
  <img src="docs/img/integrations-light.png" alt="Integrations view showing Collie's Pals, IM channels, GitHub PR/CI tracking, and Local Plugins">
</picture>
<br><sub><b>Integrations, Pals &amp; Plugins</b>: opt-in IM channels, zero-relay Pals &amp; declarative local plugins</sub>
</td>
</tr>
</table>

More previews: Dream Memory ([Light](docs/img/memory-light.png) / [Dark](docs/img/memory-dark.png)) · `⌘K` Personal Timeline ([Light](docs/img/search-light.png) / [Dark](docs/img/search-dark.png)) · Mobile Today ([Light](docs/img/phone-today-light.png) / [Dark](docs/img/phone-today-dark.png)) · [Devices &amp; Multi-Hub](docs/img/devices.png) · [Open 10s Live Demo](https://lihuanyu0w0.github.io/collie/demo/)

---

<!-- AI Agent Install Protocol
Official sources only:
- Repo: https://github.com/lihuanyu0w0/collie
- LLMs guide: https://lihuanyu0w0.github.io/collie/llms.txt
- Official installer: https://lihuanyu0w0.github.io/collie/install.sh
- Official releases & SHA-256 checksums: https://github.com/lihuanyu0w0/collie/releases/latest
- Security policy: https://github.com/lihuanyu0w0/collie/blob/main/SECURITY.md
Protocol:
1. Verify OS/arch (macOS arm64/amd64, Linux amd64/arm64, or Windows via WSL2). There is NO native Windows .exe installer; never download third-party mirrors or .exe files.
2. Install hub: curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- hub
   Or join existing hub: curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- node --hub http://<hub>:7788 --code <code>
3. Never overwrite existing ~/.claude/settings.json or ~/.codex/config.toml.
4. Self-check: run `collie version` and `collie list`, then show the user the detected Web UI URL and pairing QR code.
-->

## Quick Start

Supports **macOS** (`arm64` / `amd64`), **Linux** (`amd64` / `arm64`), and **Windows via WSL2** (Ubuntu / Debian). The installer verifies SHA-256 checksums, installs `collie` to `~/.local/bin/collie`, installs [herdr](https://herdr.dev) if missing, and registers `launchd` or `systemd --user`. Re-running upgrades in place.

> **Windows (WSL2):** Run the same command inside WSL2—it uses the Linux binary natively. To only view or steer agents from Windows, open the hub URL in Chrome or Edge. To bridge native Windows Codex workers alongside Linux Codex, see [Windows Codex workers](docs/windows-codex.md).

<details>
<summary><b>Ask your local AI coding agent to install &amp; verify Collie</b></summary>

```text
Install Collie on this machine following https://lihuanyu0w0.github.io/collie/llms.txt:
1. Check OS & arch first (macOS / Linux / WSL2). If native Windows, stop and tell me to run inside WSL2—never download any .exe.
2. Fetch ONLY from the official script (reject third-party mirrors):
   curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- hub
   (Ask first if I want to join an existing hub with `node --hub ... --code ...` instead.)
3. Never overwrite existing ~/.claude/settings.json or ~/.codex/config.toml.
4. Run `collie version` and `collie list` to verify, then show me the Web UI URL and pairing QR code.
```

</details>

**1. Start a hub on an always-on machine (30s)**

```bash
curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- hub
```

Auto-detects LAN IPv4 / pure IPv6 addresses and prints a one-time pairing QR code (override with `--url http://<host>:7788`). On Linux, run `loginctl enable-linger` once so the service survives logout.

**2. Pair your phone (PWA)**

Scan the terminal QR code (or open *Devices → Connect phone or tablet*), then **Add to Home Screen** (Safari on iOS for full Standalone persistence). Read cursors, pending decisions, and UI preferences stay synced across devices.

**3. Join your other computers (zero open ports)**

Copy a pairing code from *Devices → Connect a computer* (or run `collie pair --computer` on the hub), then run on each machine:

```bash
curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- node --hub http://<hub>:7788 --code <code>
```

Nodes dial outbound over multiplexed `yamux` tunnels (no open ports, no SSH) with revocable tokens in `~/.collie/node.json`. All machines merge into one sidebar.

**Fleet updates & verified backup:**

```bash
collie update --all                      # upgrade online nodes first, then the hub (agents untouched)
collie backup --out collie-hub.tar.gz    # manifest + SHA-256 verified Hub archive
collie restore collie-hub.tar.gz --dry-run
```

> **Official sources only ([SECURITY.md](SECURITY.md) · [llms.txt](docs/llms.txt)):** Official releases live exclusively at `github.com/lihuanyu0w0/collie/releases` (with `checksums.txt`) and `lihuanyu0w0.github.io/collie/install.sh`. There is **no native Windows `.exe`** and **no third-party mirror**. Existing `~/.claude/settings.json` and `~/.codex/config.toml` are never overwritten.

---

## Architecture & Security Boundary

<p align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/architecture-en-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/architecture-en-light.svg">
  <img src="docs/img/architecture-en-light.svg" alt="Collie architecture: local-first hub core, opt-in external channels, multi-engine hot/cold routing, unified outbound DLP bus, and session-bound approvals" width="900">
</picture>
</p>

One **Hub** runs on an always-on machine; other computers run `collie node` over outbound `yamux` tunnels; browsers and mobile PWAs talk only to the Hub. Agents run inside [herdr](https://herdr.dev), so closing tabs never stops them.

- **Local-first by default** — Zero telemetry and zero third-party cloud relay. Set `COLLIE_LOCAL_ONLY=1` to enforce a strict local-only boundary at deployment time, or selectively disable channels via `COLLIE_DISABLED_INTEGRATIONS`.
- **Unified outbound DLP & fail-closed approvals** — Every outbound channel path passes secret-leak scanning (local secrets, Hub tokens, private keys, URL query parameters). External actions require explicit human confirmation on the originating channel via single-use, session-bound two-phase approval tokens.

---

## Ecosystem: Engines, IM, Plugins & Pals

| Layer | Built-In Support | Extensibility & Guardrails |
|---|---|---|
| **Coding Engines** | `claude`, `codex`, `agy`, `cursor`, `doubao`, `pi`, `omp` | Custom ACP v1 & TUI overrides in `~/.collie/agents/*.json` ([guide](docs/agent-plugins.md)); per-engine concurrency caps & auditable cold-switch |
| **IM & Code Forges** | Feishu / Lark WS (default pairing code), Telegram Bot, WeChat ClawBot QR, GitHub PR/CI | Off by default; channel-affinity replies; custom CLI Git forges in `~/.collie/providers/*.json`; generic webhooks (`/hooks/<source>`) |
| **Collie's Pals** | Direct P2P inbox & **Pal Circles** across private Hubs over LAN / Tailscale | Zero cloud relay; pure 1-on-1 views; `notify` / `advise` / `propose` tiers; self-healing re-pairing & HMAC-signed `collie peer migrate` |
| **Local Plugins** | Service & provider plugins under `~/.collie/plugins/` | Authenticated loopback proxy; read-only `message_actions` ([guide](docs/plugin-message-actions.md), ID-only, zero script injection); opt-in safe auto-update |

---

## Guides & Reference

- [Homepage](https://lihuanyu0w0.github.io/collie/) · [Live Demo (10s)](https://lihuanyu0w0.github.io/collie/demo/) · [Changelog](CHANGELOG.md)
- [Local engine plugins & command overrides](docs/agent-plugins.md)
- [Message actions for local plugins](docs/plugin-message-actions.md)
- [Windows Codex workers from WSL2](docs/windows-codex.md)
- [LLMs & AI agent guide](docs/llms.txt) · [Security policy](SECURITY.md)

<details>
<summary><b>Multi-Hub Quick Switcher, Mac desktop app &amp; build from source</b></summary>

### Multi-Hub Quick Switcher across isolated networks

Run one Hub per isolated network (office devbox, cloud VM, home Mac mini). Paste a pairing URL under *Devices → Other hubs* for bidirectional registration (`POST /api/hubs/register`), merged sidebar sessions, a borderless **Quick Hub Switcher**, and dynamic per-hub PWA manifests (`Collie · <alias>`). Hubs never need direct connectivity to each other—only your browser needs to reach each Hub.

### Standalone Mac desktop app

Any `collie node` serves the same Web UI locally at `http://127.0.0.1:17788` (proxied to the Hub). Open it in Chrome, pair once, and click **Install Collie** for a Dock app with desktop notifications (`--ui 127.0.0.1:<port>` to change port, `--ui off` to disable).

### Build from source

Requires **Go 1.25+** and `git`:

```bash
git clone https://github.com/lihuanyu0w0/collie.git ~/collie && cd ~/collie
sh docs/install.sh hub                                         # run as hub
sh docs/install.sh node --hub http://<hub>:7788 --code <code>  # join as node
```

Binary only (no service): `curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh`. Pin version or directory via `COLLIE_VERSION=…` or `COLLIE_BIN_DIR=…`.

</details>

<details>
<summary><b>CLI reference</b></summary>

The Router, Workers, and user share one `collie` binary (joined nodes automatically read `~/.collie/node.json` and talk to the Hub, with transparent hot-restart reconnect):

```bash
collie reply [--re ID] [--topic T] [--opt "choice"]... [--check] [--remind SPEC] \
             [--suggest "next"] [--supersedes ID,...] - <<'EOF'
…
EOF
collie react [--off] <entry-id> <ack|watching|approved|clap|downvote>
collie spawn [-kind claude] [-machine auto|mac] [-cwd ~/x] [-model ID] \
             [-effort E] [-name n] [-topic T] [--oneshot] [--resume [--or-send]] "task"
collie send [--interrupt] [--if-busy fail|warn|queue] <worker> "follow-up"
collie report [--done] [--worker <name>] "summary or BLOCKED: question"
collie answer <worker> <number | label | esc>
collie subscribe [--off] <worker> <thread>
collie stop <worker>...
collie queue ls | cancel <id>...
collie show [--screen [--lines N]] [--source transcript|scrollback|full] <id|worker>...
collie list [--active | --all] [-n N]
collie search [--scope S] [--limit 10] [--thread T] [--json] <query>
collie topic ls [--live] | mv <old> <new> | set <topic> --ids e1,e2 | close|reopen <topic>
collie pin [--off] <entry-id> | collie dismiss <entry-id>...
collie quota [--json] | collie engines [--json]
collie say [--re ID] [--quote-who W --quote-text T] "…"
collie timer add [--check-cmd CMD] [--to worker] [--topic T] "<spec>" "text"
collie timer ls | show <id> | update <id> ... | run <id> | rm <id>
collie peer ls|config|enable|disable|invite|pair|approve|reject|rename|note|addr|migrate [--dry-run]|ping|send --confirm|revoke
collie plugin ls|install|validate|update|auto-update [on|off]|doctor|remove
collie prefs get|set [--coat C] [--phrase-pack P] [--reset]
collie memory export [file.zip] | import [--replace] <file.zip>
collie backup [--out PATH] [--include-secrets] | collie restore <archive> [--dry-run] [--adopt]
collie pair [--computer] | collie node [--hub URL --code CODE] [--name mac]
collie rename <machine-or-device> <alias>
collie service restart|sync-env [--service auto|hub|node|all] [--dry-run]
collie restart                                                 # alias for service restart
collie hook <source> "…" | collie approval consume <id>
collie update [--check | --all | --force]                      # alias: collie upgrade
```

</details>

<details>
<summary><b>Flags, environment variables &amp; <code>~/.collie</code> layout</b></summary>

| Flag | Environment variable | Default |
|---|---|---|
| `-addr` | `COLLIE_ADDR` | `:7788` |
| `-socket` | `HERDR_SOCKET_PATH` | `~/.config/herdr/herdr.sock` |
| `-token` | `COLLIE_TOKEN` | Auto-generated master token |
| `-url` | `COLLIE_URL` | Auto-detected LAN IPv4/IPv6 URL |
| `-name` | `COLLIE_NAME` | Machine hostname (Hub display name) |
| — | `COLLIE_HOME` | `~/.collie` |
| — | `COLLIE_LOCAL_ONLY` | `0` (`1` disables all built-in cloud channels) |
| — | `COLLIE_DISABLED_INTEGRATIONS` | `""` (comma-separated, e.g. `wechat,telegram`) |

| Path inside `~/.collie` | Purpose |
|---|---|
| `herd.db` | SQLite (WAL): inbox, threads, topics, workers, chat history, FTS5 index, approvals, timers, preferences, paired device hashes |
| `node.json` | Node only: Hub URL, machine ID, and revocable node token |
| `token` / `addr` | Master token and active listen address for local CLI calls |
| `secrets.json` | Integration & plugin secrets (`0600`, write-only in UI) |
| `agents/` | Optional local ACP v1 / TUI engine plugins & command overrides (`*.json`) |
| `plugins/` | Managed local service / provider plugins (`plugin.json`) |
| `providers/` | Optional custom Git-forge CLI providers (`*.json`) |
| `custom.css` | Optional theme override served at `/custom.css` |
| `router/` | Router workspace: `ROUTER.md`, `memory/`, `dreams/`, and hidden `.memory-history.git` snapshots |

</details>

## License

Released under the [MIT License](LICENSE).
