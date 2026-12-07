# sub2proxy Integration Examples

This guide provides ready-to-run snippets for consuming local SOCKS5/HTTP/Mixed proxy pools exposed by `sub2proxy` via exported CSV/JSON files, the optional local HTTP Feed API, CLI automation scripts, and shell environment variables.

---

## 1. Reading `proxies.csv` in External Applications

Export a UTF-8 BOM CSV file from `sub2proxy`:

```bash
sub2proxy export --format csv --template standard --alive-only --bom -o ./proxies.csv
```

The `standard` template columns are:

```text
port,protocol,listen,export_host,socks5_url,http_url,username,password,pool_name,bind_type,group_name,subscription,node_name,node_type,latency_ms,status,exit_ip,country,asn,node_uid
```

> Tip: Use `encoding="utf-8-sig"` in Python (or strip `\uFEFF` in JS/Go) so UTF-8 BOM exported for Windows Excel is handled seamlessly.

### 1.1 Python (`csv` + `requests`)

```python
import csv
import itertools
import requests

def load_proxies(path="proxies.csv"):
    with open(path, "r", encoding="utf-8-sig", newline="") as f:
        return [row for row in csv.DictReader(f) if row.get("http_url") or row.get("socks5_url")]

proxies = load_proxies("proxies.csv")
ring = itertools.cycle(proxies)

for i in range(3):
    entry = next(ring)
    proxy_url = entry["http_url"] or entry["socks5_url"]
    resp = requests.get(
        "https://api.ip.sb/geoip",
        proxies={"http": proxy_url, "https": proxy_url},
        timeout=10,
    )
    print(f"[{i+1}] port={entry['port']} country={entry['country']} -> {resp.json().get('ip')}")
```

### 1.2 Python Async (`httpx` + SOCKS5)

Install `httpx[socks]` (`pip install "httpx[socks]"`):

```python
import asyncio
import csv
import httpx

async def check_one(entry):
    proxy_url = entry["socks5_url"] or entry["http_url"]
    async with httpx.AsyncClient(proxy=proxy_url, timeout=10.0) as client:
        r = await client.get("https://api.ip.sb/geoip")
        return entry["port"], entry["node_name"], r.status_code, r.json().get("ip")

async def main():
    with open("proxies.csv", "r", encoding="utf-8-sig", newline="") as f:
        rows = list(csv.DictReader(f))
    results = await asyncio.gather(*(check_one(row) for row in rows[:10]), return_exceptions=True)
    for res in results:
        print(res)

asyncio.run(main())
```

### 1.3 Node.js (`fs` + `undici` / `https-proxy-agent`)

```javascript
import fs from "node:fs";
import { ProxyAgent, fetch } from "undici";

function parseStandardCSV(filePath) {
  const raw = fs.readFileSync(filePath, "utf8").replace(/^\uFEFF/, "");
  const [headerLine, ...lines] = raw.trim().split(/\r?\n/);
  const headers = headerLine.split(",");
  return lines.map((line) => {
    const cols = line.split(",");
    return Object.fromEntries(headers.map((h, i) => [h, cols[i] ?? ""]));
  });
}

const proxies = parseStandardCSV("./proxies.csv").filter((p) => p.http_url);
const picked = proxies[0];
const dispatcher = new ProxyAgent(picked.http_url);

const res = await fetch("https://api.ip.sb/geoip", { dispatcher });
console.log(picked.node_name, await res.json());
```

### 1.4 Go (`encoding/csv` + `net/http`)

```go
package main

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

func main() {
	raw, err := os.ReadFile("proxies.csv")
	if err != nil {
		panic(err)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})

	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) < 2 {
		panic("no proxy entries")
	}

	idx := map[string]int{}
	for i, col := range rows[0] {
		idx[col] = i
	}

	proxyStr := rows[1][idx["http_url"]]
	proxyURL, err := url.Parse(proxyStr)
	if err != nil {
		panic(err)
	}

	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}
	resp, err := client.Get("https://api.ip.sb/ip")
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	fmt.Printf("Proxy %s -> %s", proxyStr, string(body))
}
```

---

## 2. Consuming the Local Read-Only HTTP Feed API

When `Feed API` is enabled in `sub2proxy` settings, tools on the same machine can fetch live proxy lists over HTTP. The default address is `127.0.0.1:38470`; the Feed only accepts loopback listen addresses and loopback request hosts. Proxy listeners have their own separate listen settings.

Feed responses and `--alive-only` exports list bindings loaded by the running core. A group gateway must also pass end-to-end verification to appear with `--alive-only` or `alive=1`. Without `--alive-only`, the CLI export can include configured bindings that have yet to be loaded.

| Endpoint | Description |
| --- | --- |
| `GET /proxies.csv?group=日本节点&alive=1&template=standard` | Filtered CSV (`template=standard\|simple`, `bom=1`) |
| `GET /proxies.json?pool=jp-batch&alive=1` | Structured JSON (`generated_at`, `total`, `alive_count`, `entries`) |
| `GET /proxies.txt?scheme=socks5&alive=1` | Line-delimited URLs or `host:port` (`template=url\|hostport`) |
| `GET /health` | Daemon health & live binding counts |

### `curl` Examples

```bash
# Fetch alive Japanese proxies as CSV
curl -fsSL "http://127.0.0.1:38470/proxies.csv?group=%E6%97%A5%E6%9C%AC%E8%8A%82%E7%82%B9&alive=1"

# Fetch structured JSON feed
curl -fsSL "http://127.0.0.1:38470/proxies.json?alive=1" | jq '.entries[] | {port, node_name, exit_ip, country}'

# Fetch plain SOCKS5 URL list
curl -fsSL "http://127.0.0.1:38470/proxies.txt?scheme=socks5&alive=1"
```

### Python Feed Consumer

```python
import requests

feed = requests.get("http://127.0.0.1:38470/proxies.json", params={"alive": "1"}, timeout=5).json()
for entry in feed["entries"]:
    print(entry["port"], entry["protocol"], entry["http_url"], entry["exit_ip"], entry["country"])
```

---

## 3. CLI Automation Scripts

`sub2proxy` exposes every operation via script-friendly commands with `--json` output:

```bash
#!/usr/bin/env bash
set -euo pipefail

# 1. Start the persistent background daemon (idempotent if already running)
sub2proxy daemon start --background

# 2. Add & sync a subscription
SUB_ID=$(sub2proxy sub add \
  --name "main-sub" \
  --url "https://example.com/subscription" \
  --ua "clash-meta/2.4.0" \
  --cron "0 0 */6 * * *" \
  --json | jq -r '.id')

sub2proxy sub update --id "$SUB_ID"

# 3. Auto-create regional groups
sub2proxy group auto

# 4. Create a dynamic sticky-port batch pool with per-port random credentials
sub2proxy pool create-batch \
  --name "jp-batch" \
  --group "日本节点" \
  --protocol dual \
  --start-port 20000 \
  --limit 20 \
  --auth random \
  --sync dynamic

# 5. Reload core, verify local ports, and probe exit IPs
sub2proxy reload
sub2proxy probe verify --all
sub2proxy probe exit-ip --all

# 6. Export Excel-ready CSV with UTF-8 BOM
sub2proxy export --format csv --template standard --alive-only --bom -o ./proxies.csv
```

Or use the one-shot `quick` pipeline:

```bash
sub2proxy quick "https://example.com/subscription" \
  --name quick \
  --protocol mixed \
  --start-port 20000 \
  --limit 30 \
  --alive-only \
  --probe-exit-ip \
  --export-csv ./proxies.csv
```

To launch only one subscription's regional gateways:

```bash
sub2proxy pool start-regions \
  --sub "$SUB_ID" \
  --mode gateway \
  --auth random \
  --alive-only \
  --export-csv ./regional.csv
```

`quick --by-region` creates the same managed groups and pools for its subscription. Re-running a regional launch updates those pools' settings while keeping their sticky ports. Manually created pools are independent. `--alive-only` verifies the gateways before listing or exporting them, and any requested exit IP probe and CSV export are scoped to this launch's active bindings. Cancellation stops subsequent stages; previously saved groups and pools remain available for inspection or retry.

---

## 4. Shell Environment Variables (PowerShell & Bash)

`sub2proxy export --format env` generates ready-to-eval environment variable snippets for any exposed port (such as a Group Gateway on `:10810`).

### PowerShell (Windows / pwsh)

```powershell
# Apply proxy variables to the current PowerShell session
sub2proxy export --format env --template pwsh --port 10810 | Out-String | Invoke-Expression

# Verify outbound IP
curl.exe https://api.ip.sb/ip
```

### Bash / Zsh (Linux / macOS)

```bash
# Apply proxy variables to the current shell session
eval "$(sub2proxy export --format env --template bash --port 10810)"

# Verify outbound IP
curl https://api.ip.sb/ip
```

### `.env` File for Docker / Python / Node.js

```bash
sub2proxy export --format env --template dotenv --port 10810 --host host.docker.internal -o .env.proxy
```
