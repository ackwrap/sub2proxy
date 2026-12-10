<p align="center">
  <strong>English</strong> &middot; <a href="./README.zh-CN.md">中文</a>
</p>

# sub2proxy User Guide

> A lightweight **subscription-to-local-proxy hub** built on the `sing-box` core (always-on daemon + SQLite persistence + full-featured TUI + CLI control).
> **No TUN virtual adapter, no FakeIP, no system proxy/DNS hijacking** — it focuses on turning all kinds of proxy subscriptions into stable, batch-generated standard local **`mixed`** endpoints (one port serving SOCKS5 and HTTP/HTTPS at the same time), ready to plug into other projects (crawlers, scripts, antidetect browsers, AI agents, terminal tools, etc.).

---

## Core Features

- **Broad subscription compatibility**: automatically detects `sing-box` JSON (including WireGuard `endpoints`), Clash / Mihomo YAML, Base64 / plain-text share-link lists and local files; the embedded core supports **14 node protocols** (`vless` incl. Xray `encryption`, `vmess`, `trojan`, `shadowsocks`, `ssr`, `snell`, `hysteria`, `hysteria2`, `tuic`, `anytls`, `wireguard`, `ssh`, `socks`, `http`) plus chained proxies (`detour` / `dialer-proxy`).
- **Built-in junk-node filter + automatic region grouping**: by default it drops non-proxy entries such as "traffic remaining / plan expiry / official site / stay connected / TG group / announcements", and auto-creates groups from 34 global region templates (Hong Kong, Japan, United States, Singapore, Taiwan, Germany, etc.).
- **Multiple proxy conversions coexisting**: one `sing-box` instance can run several batch port pools, several regional high-availability gateway endpoints, and several pinned-node ports (even the same node mapped to multiple ports) at once, while skipping ports already in use.
- **Strong SQLite persistence + sticky ports**: every subscription, node, group, port pool, allocated port number and random credential is stored in SQLite, so ports and credentials of existing nodes stay stable across restarts and subscription refreshes.
- **Always-on daemon + TUI/CLI dual control**: when you close the TUI you may **keep the background proxies running**; reopen the TUI any time to reattach, or script everything through CLI commands.
- **English-first TUI, one-keystroke Chinese**: switch between English (`en`) / Chinese (`zh`) instantly from Settings or the command palette, and the choice is persisted.
- **Many integration options**: export **CSV (`standard` full columns / `simple` compact columns, UTF-8 BOM for Excel)**, **JSON**, **TXT**, **Shell environment variables**, write files automatically on change, and optionally enable a local read-only HTTP Feed API (defaults to `127.0.0.1:38470`).

---

## 1. Quick Start in 3 Minutes (TUI)

### 1. Launch the program
Run the compiled executable directly (Windows PowerShell / Windows Terminal recommended):

```powershell
.\dist\sub2proxy.exe
```

- On first run it automatically spawns the always-on `sub2proxy daemon` in the background and opens the interactive TUI.
- If the background process is already running, the TUI simply reattaches — **existing proxy ports are not interrupted**.
- If you only want a temporary foreground run (all proxies stop when you exit the UI), add `--standalone`:
  ```powershell
  .\dist\sub2proxy.exe --standalone
  ```

### 2. Switch the UI language (default English -> Chinese)
- **Option A**: press **`Ctrl+P`** to open the command palette, then press `Enter` on **`Switch Language (EN / 中文)`** — the UI switches to Chinese immediately and the choice is saved.
- **Option B**: press **`5`** to open `Logs & Settings`, press **`]`** to move to the `Settings` sub-tab; the first row is `Language` — press **`Enter`** or **`Space`** to toggle between `en` / `zh` instantly.

### 3. Add a subscription and start local `mixed` proxies in one go
1. On the **`[1] Subs`** page press **`a`** to open the "Add subscription" dialog:
   - Enter a subscription name (e.g. `main`);
   - Press `Tab` or `↓` to move to `URL / File Path`, then press **`Ctrl+V`** to paste a full `https://...` subscription link from the clipboard (newlines, zero-width characters and quotes are sanitized; use `←`/`→`/`Home`/`End` to inspect and edit any position);
   - Press **`Ctrl+S`** (or move to the "Create" button and press `Enter`) to save.
2. Press **`S`** (uppercase S, **launch mixed proxies by region in one keystroke**):
   - In the dialog, enable `Sync Before Launch`;
   - Under `Launch Mode` choose:
     - **`gateway`**: one **high-availability `mixed` port per region with nodes** (backed by `urltest` for automatic latency-based selection);
     - **`batch`**: **expand every node** in each region into sequential independent `mixed` ports;
   - Keep `Protocol` at the default **`mixed`**; `Start Port` defaults to the next free port (e.g. `20000`);
   - Optionally fill in `Export CSV Path` (e.g. `.\proxies.csv`) to export right after launch;
   - Press **`Ctrl+S`** to confirm; it then automatically **fetches the subscription -> filters junk entries -> builds region groups -> starts `sing-box` listening on all local `mixed` ports -> jumps to `[4] Proxies`** so you can see every running port.

### 4. Quit the TUI (keep proxies running in the background)
Press **`q`** or **`Ctrl+C`** to open the quit confirmation:
- **`[d]` Quit the UI only (keep the daemon running, recommended)**: after you close the terminal, all local `mixed` proxy ports keep serving other projects in the background;
- **`[s]` Stop the background process and quit**: closes all local proxy ports and shuts the daemon down gracefully;
- **`[Esc]` Cancel**.

> In `[5] Settings` you can change `TUI Quit Behavior (tui_quit_behavior)` to `ask` (ask every time) / `detach` (detach to background) / `stop` (stop immediately).

---

## 2. Common Real-World Scenarios (Step-by-Step Tutorials)

### Scenario A: Turn every node in the "United States" region into local `mixed` proxies and export CSV

**Approach 1: In the TUI (no commands)**
1. After the subscription is synced (junk nodes already filtered and region groups already built), press **`2`** to open **`[2] Groups`**;
2. Use `↑`/`↓` to select **`美国节点`** (US Nodes), then press **`b`** to open the "Batch create port pool" wizard;
3. Verify the fields:
   - `Source Type` is pre-filled with `group` and `Source` already points at `美国节点`;
   - `Protocol` is **`mixed`** (one port serving both SOCKS5 and HTTP);
   - `Max Count` stays **`0`** (meaning **no limit — expand all US nodes**);
   - `Start Port` is auto-filled with the next free port (e.g. `20000`);
   - Optionally press **`F2`** to preview how many ports will be allocated and which conflicts are skipped;
   - Press **`Ctrl+S`** to create and apply immediately.
4. Press **`4`** to open **`[4] Proxies`** -> press **`v`** for an end-to-end self-check (verifies every local port actually works), press **`i`** to probe each port's real exit IP and country in bulk (written into the CSV automatically);
5. Press **`x`** to open the "Export" dialog:
   - Choose format **`csv`** and template **`standard`** (20 full columns incl. `socks5_url`, `http_url`, latency, exit IP, country) or **`simple`** (7 compact columns, easy to import into antidetect browsers);
   - Choose the scope: the US pool you just created or **`美国节点`**;
   - Enable **`UTF-8 BOM`** (so Excel on Windows renders Chinese correctly);
   - Set the file path (e.g. `.\us_proxies.csv`) and press **`Ctrl+S`** to export (tick "save as auto-export task" and the CSV is rewritten automatically on every subscription refresh / latency test!).

**Approach 2: CLI**
```powershell
# 1. Turn all US nodes (--limit 0 means unlimited) into a local mixed port pool
.\dist\sub2proxy.exe pool create-batch --name us-all --group "美国节点" --protocol mixed --start-port 20000 --limit 0

# 2. (Optional) verify local ports end-to-end and probe the real exit IP
.\dist\sub2proxy.exe probe verify --all
.\dist\sub2proxy.exe probe exit-ip --all

# 3. Export all US proxies to CSV (with UTF-8 BOM)
.\dist\sub2proxy.exe export --format csv --template standard --group "美国节点" --bom -o .\us_proxies.csv
```

---

### Scenario B: Multiple proxy conversions coexisting (no conflicts)

You can create and run several local proxy sets inside the same `sub2proxy` instance, for example:
- **Pool 1**: Japan batch pool (`:20000 ~ :20015`, `mixed`, no auth)
- **Pool 2**: US batch pool (`:20016 ~ :20040`, `mixed`, random per-port credentials via `--auth random`)
- **Pool 3**: Hong Kong high-availability single gateway (`:10808`, `mixed`, backed by `urltest` picking the fastest HK node)
- **Pool 4**: a pinned dedicated-line node port (`:10888`, `mixed`, reusable even if it is already in Pool 1)

Key points:
- Each time you press `b` / `g` / `a` in the TUI to create a pool, ports already in use are avoided automatically and a unique pool name is suggested;
- On **`[4] Proxies`** press **`f`** to toggle between "show all coexisting ports" and "show only the selected pool's ports"; press **`w`** to switch focus between the "pool list" above and the "port detail" below;
- On subscription refresh, pools with `sync_mode = dynamic` add/remove nodes automatically while **keeping each existing node's original port and random credentials** (sticky ports).

---

### Scenario C: One-line fast launch (for scripts / automation)

```powershell
# Option 1: one high-availability mixed port per region, then export CSV
.\dist\sub2proxy.exe quick "https://example.com/your-sub" --by-region --mode gateway --start-port 20000 --export-csv .\regions.csv

# Option 2: expand all nodes per region into independent mixed ports, then export CSV
.\dist\sub2proxy.exe quick "https://example.com/your-sub" --by-region --mode batch --limit 0 --start-port 20000 --export-csv .\all_nodes.csv

# Option 3: keep only JP and US nodes, test liveness first, expand the first 30 working nodes, then export CSV
.\dist\sub2proxy.exe quick "https://example.com/your-sub" --include "JP|US|日本|美国" --alive-only --limit 30 --start-port 20000 --export-csv .\alive_jp_us.csv
```

---

### Scenario D: Integrate with external projects (CSV / local read-only HTTP feed)

See [docs/integration-examples.md](docs/integration-examples.md) for multi-language snippets (Python `requests`/`httpx`, Node.js `undici`, Go, PowerShell/Bash).

1. **Read the CSV file directly** (the `standard` template contains all columns):
   - `socks5_url`: `socks5://127.0.0.1:20000` (includes `user:pass@` automatically when auth is enabled)
   - `http_url`: `http://127.0.0.1:20000`
   - Other columns: `port, protocol, listen, export_host, username, password, pool_name, bind_type, group_name, subscription, node_name, node_type, latency_ms, status, exit_ip, country, asn, node_uid`
2. **Local read-only HTTP Feed API** (enable `HTTP Feed API` in `[5] Settings`; listens on **`127.0.0.1:38470`** by default):
   ```powershell
   # CSV of all available proxies
   curl.exe "http://127.0.0.1:38470/proxies.csv?alive=1"

   # JSON pool containing only US nodes
   curl.exe "http://127.0.0.1:38470/proxies.json?group=%E7%BE%8E%E5%9B%BD%E8%8A%82%E7%82%B9"

   # Plain-text proxy list (one socks5://... per line)
   curl.exe "http://127.0.0.1:38470/proxies.txt?scheme=socks5&alive=1"

   # Daemon health status
   curl.exe "http://127.0.0.1:38470/health"
   ```
3. **Verify a single local `mixed` port**:
   - On `[4] Proxies` select any port and press **`c`** -> choose to copy a `curl -x` test command, or run in a terminal:
     ```powershell
     curl.exe -x http://127.0.0.1:20000 https://api.ip.sb/ip
     curl.exe -x socks5h://127.0.0.1:20000 https://api.ip.sb/ip
     ```

---

## 3. TUI Shortcut Reference

### 1. Global shortcuts and modal form operations
| Key | Action |
| --- | --- |
| `1` ~ `5` / `Tab` / `Shift+Tab` / click a top tab | Switch between the five views |
| `Ctrl+P` | Open the fuzzy-search **command palette** (language switch, launch-by-region, export, reload and every other action) |
| `?` | Toggle the shortcut help overlay |
| `q` / `Ctrl+C` | Open the quit confirmation (detach to background / stop the daemon / cancel) |
| **In modal forms** `Tab` / `↑` / `↓` | Move between inputs, toggles, dropdowns and buttons |
| **In single-line inputs** `Ctrl+V` | Paste directly from the system clipboard (newlines / zero-width characters sanitized) |
| **In single-line inputs** `←` / `→` / `Home` / `End` / `Backspace` / `Delete` / `Ctrl+U` | Move the cursor, jump to start/end, delete and clear |
| **On toggles / dropdowns** `Space` / `←` / `→` / `Enter` | Toggle a switch or pick an option |
| **In modal forms** `F2` | Live preview (regex filter preview, group-match preview, port-pool conflict preview) |
| **In modal forms** `Ctrl+S` / `Esc` | Submit and save / cancel and close |

### 2. Common keys per view

| View | Shortcuts |
| --- | --- |
| **`[1] Subs`** | `S` launch mixed proxies by region · `a` add subscription · `e` edit · `m` manual paste / import local file · `f` regex filter preview · `u` sync current / `U` sync all · `Space` start/stop · `h` sync history · `d` delete |
| **`[2] Groups`** | `S` launch mixed proxies by region · `A` one-click smart region grouping · `a` create custom group · `e` edit · `g` convert to single-port HA gateway · `b` expand the whole group into a port pool · `t` test latency for the whole group · `Enter` inspect group nodes · `d` delete |
| **`[3] Nodes`** | `/` live search · `f` multi-dimension filter · `s` cycle sort · `Space` multi-select / `Ctrl+A` select all · `t`/`T` real-proxy latency test for current/all · `P` TCP ping · `i` probe exit IP · `p` pin to a fixed port · `b` batch-create pools from selected nodes · `r` rename · `*` favorite · `x` start/stop · `Enter`/`D` open the detail drawer (`y` copies the share link) |
| **`[4] Proxies`** | `w` switch focus (pool list / port detail) · `f` toggle all pools vs. current pool's ports · `S` launch by region · `b` batch pool wizard · `g` group gateway · `a` pinned node port · `e` edit pool or single binding · `R` rebuild pool · `v` end-to-end self-check · `i` bulk exit-IP probe · **`x` visual export (CSV/JSON/TXT/Env + auto-export)** · `c` copy proxy URL/`curl`/env vars · `s` show/hide credentials · `d` delete |
| **`[5] Logs & Settings`** | `[` / `]` switch between the "Logs / Active Connections / Settings & Auto-export" sub-tabs<br>**Logs**: `l` cycle level · `/` search keyword · `Space` pause scrolling · `C` clear<br>**Connections**: `k` kill current · `K` kill all · `r` refresh<br>**Settings**: `Enter`/`Space` quick toggle (first row is `Language`, plus `Built-in Junk Filter`, `Auto-Group on Sync`, `HTTP Feed API`) · `e` full settings form · `a`/`X`/`d` manage auto-export tasks · `r` reload core · `B` back up SQLite · `S` stop daemon |

---

## 4. CLI Command Reference

All control commands talk to the always-on daemon over a local token-authenticated IPC channel, and accept the global flags `--data-dir <path>` and `--json` (script-friendly):

```powershell
# Daemon lifecycle
sub2proxy daemon start --background     # start the always-on process in the background
sub2proxy daemon status                 # show core, ports, rates, feed status
sub2proxy daemon restart                # restart the background process (after updating the exe)
sub2proxy daemon stop                   # gracefully stop the background process

# Application updates (through the running daemon)
sub2proxy update status                 # show the update policy and last check
sub2proxy update check                  # check for a newer stable release now
sub2proxy update install                # install the latest stable release
sub2proxy update mode check             # off = disabled, check = check only, install = auto-install

# Subscription management
sub2proxy sub list
sub2proxy sub add --name main --url "https://example.com/sub" --ua clash-meta/2.4.0
sub2proxy sub import --file .\nodes.yaml --name local
sub2proxy sub update --all              # or --id 1
sub2proxy sub delete --id 1

# Group and node management
sub2proxy group auto                    # auto-create groups from 34 global region templates
sub2proxy group list
sub2proxy group create --name "US Picks" --type urltest --include "US|美国" --exclude "rate"
sub2proxy group select --id 2 --uid <node_uid>   # zero-downtime hot switch inside a selector group
sub2proxy node list --group 2

# Local proxy pools and port management
sub2proxy pool list
sub2proxy pool bindings                 # show every allocated local port (add --pool 1 to filter)
sub2proxy pool start-regions --sync --mode gateway --start-port 20000 --export-csv .\proxies.csv
sub2proxy pool create-batch --name us-all --group "美国节点" --protocol mixed --start-port 20000 --limit 0
sub2proxy pool create-gateway --name jp-gw --group "日本节点" --protocol mixed --port 10810
sub2proxy pool create-pin --name hk-1 --node-uid <uid> --protocol mixed --port 10888
sub2proxy pool rebuild --id 1
sub2proxy pool delete --id 1

# Latency tests, end-to-end self-check and exit IP
sub2proxy probe delay --all             # real latency test through sing-box
sub2proxy probe tcping --all            # TCP reachability pre-check
sub2proxy probe verify --all            # end-to-end verification by connecting through local ports
sub2proxy probe exit-ip --all           # probe real exit IP / country / ASN

# Export and logs
sub2proxy export --format csv --template standard --alive-only --bom -o .\proxies.csv
sub2proxy export --format json --alive-only -o .\proxies.json
sub2proxy export --format txt --scheme socks5 --alive-only -o .\proxies.txt
sub2proxy export --format env --shell pwsh --port 20000
sub2proxy reload                        # manually rebuild dynamic pools and hot-reload sing-box
sub2proxy logs -f --level warn          # stream logs in real time
```

---

## 5. Data Files, Logs and Troubleshooting

### Application updates

The daemon checks [GitHub Releases](https://github.com/ackwrap/sub2proxy/releases) at startup and every 12 hours. The default policy only checks for stable releases. Change the policy in `[5] Settings → Software Updates`, press `u` to check now, or press `U` to confirm installation.

The updater verifies the official SHA-256 checksum and backs up SQLite and the previous executable. The built-in background daemon restarts after installation and attempts to restore the previous version if the replacement fails to start. Foreground, externally supervised, and `--standalone` processes run the new executable on their next normal restart. The installation directory must be writable; a restart briefly interrupts proxy connections.

### 1. File locations
| File | Default location | Purpose |
| --- | --- | --- |
| SQLite database | `~/.sub2proxy/sub2proxy.db` (override with `--data-dir` or `SUB2PROXY_DATA_DIR`) | Persists all subscriptions, nodes, groups, port pools, sticky ports, credentials and settings |
| Database backup | `~/.sub2proxy/backups/` | Online safe backup with `B` in `[5] Settings` |
| Daemon discovery and lock | `~/.sub2proxy/daemon.lock`, `daemon.runtime.json` | Prevents duplicate starts; lets the TUI/CLI auto-discover the control endpoint and token |
| **Troubleshooting log** | **`sub2proxy-error.log` next to the executable** (e.g. `dist\sub2proxy-error.log`; falls back to `~/.sub2proxy/sub2proxy-error.log` when the directory is read-only) | Automatically records redacted `sing-box` errors, subscription sync failures, API `>=400` errors and stack traces; rotates to `.1` at 5 MiB |

### 2. FAQ
1. **Rebuilt a newer `sub2proxy.exe` but the UI/API behavior did not change?**
   - The old always-on daemon is still running; run this once:
     ```powershell
     .\dist\sub2proxy.exe daemon restart
     ```
2. **"Invalid URL" when adding a subscription?**
   - Press **`Ctrl+V`** in the input to paste straight from the clipboard, press **`Home`** to check that it starts with a full `http://` or `https://`, and press **`Ctrl+U`** to clear and re-paste if it was mangled.
3. **Some subscriptions time out (domain blocked)?**
   - First bootstrap a local proxy from a local file or manual import, then enable **`Use Local Proxy`** in the subscription edit dialog and sync again.
4. **Want other LAN machines or Docker containers to reach the local proxies?**
   - In `[5] Settings` set `Default Listen` to `0.0.0.0`, preferably also set `Default Auth Mode` to `shared` or `random`, and set `Export Host` to the host's LAN IP (e.g. `192.168.1.10` or `host.docker.internal`) — exported proxy URLs in the CSV are rewritten to that IP automatically.
5. **Want to disable or customize the built-in junk filter?**
   - Press `5` -> `]` to open Settings, find **`Built-in Junk Filter`** and press `Enter` to toggle it; on the next row press `Enter` on **`Built-in Junk Regex`** to customize the pattern (saving an empty value restores the built-in defaults).

---

## 6. Building from Source

Requires Go 1.24+ (verified with Go 1.27.4 locally):

```powershell
# Local Windows build (produces dist\sub2proxy.exe)
.\scripts\build.ps1

# Or build manually
go build -tags "with_quic,with_utls,with_wireguard,with_gvisor,with_clash_api" -ldflags "-s -w" -o .\dist\sub2proxy.exe ./cmd/sub2proxy

# Full cross-platform release build (Windows / Linux / macOS, amd64 / arm64)
.\scripts\build.ps1 -Release
```

On Linux / macOS use the matching script `./scripts/build.sh` (add `--release` for a full platform release).
