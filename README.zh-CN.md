<p align="center">
  <a href="./README.md">English</a> &middot; <strong>中文</strong>
</p>

# sub2proxy 使用指南

> 基于 `sing-box` 内核的轻量级**订阅转本地代理枢纽**（Daemon 常驻 + SQLite 持久化 + 全功能 TUI + CLI 控制）。
> **零 TUN 虚拟网卡、零 FakeIP、零系统代理/DNS 劫持**，专注把各类代理订阅稳定、批量地转换为标准本地 **`mixed`（同端口同时支持 SOCKS5 + HTTP/HTTPS）** 代理，便于直接接入其他项目（爬虫、脚本、指纹浏览器、AI Agent、终端工具等）。

---

## 核心特性

- **强订阅兼容**：自动识别 `sing-box` JSON（含 WireGuard `endpoints`）、Clash / Mihomo YAML、Base64 / 明文分享链接列表与本地文件；内嵌核心支持 **14 种节点协议**（`vless` 含 Xray `encryption`、`vmess`、`trojan`、`shadowsocks`、`ssr`、`snell`、`hysteria`、`hysteria2`、`tuic`、`anytls`、`wireguard`、`ssh`、`socks`、`http`）及链式代理（`detour` / `dialer-proxy`）。
- **内置垃圾节点过滤 + 自动地域分组**：默认自动剔除“剩余流量 / 套餐到期 / 官网 / 防失联 / TG 群 / 公告”等非代理节点，并按 34 套全球地域模板自动建组（香港、日本、美国、新加坡、台湾、德国等）。
- **多代理转换同时共存**：可在同一个 `sing-box` 实例里同时运行多个批量端口池、多个地区高可用网关入口、多个固定节点端口（甚至同一节点映射到多个不同端口），自动检测并跳过已占用端口。
- **SQLite 强持久化 + 端口粘性**：所有订阅、节点、分组、端口池、已分配端口号及随机账密均持久化在 SQLite，重启或订阅刷新后老节点的端口与账密保持稳定不漂移。
- **后台常驻 + TUI/CLI 双控**：关闭 TUI 可选择**保持后台代理继续运行**；随时重新打开 TUI 即可接入，或用 CLI 命令脚本化控制。
- **默认英文 TUI，一键切中文**：支持在设置或命令面板即时切换英文（`en`）/ 中文（`zh`）并持久化保存。
- **多种外部接入方式**：支持导出 **CSV（`standard` 完整列 / `simple` 精简列，UTF-8 BOM 兼容 Excel）**、**JSON**、**TXT**、**Shell 环境变量**、变动自动落盘，以及可选本机只读 HTTP Feed API（默认 `127.0.0.1:38470`）。

---

## 一、3 分钟快速上手（TUI 图形终端）

### 1. 启动程序
直接运行编译好的可执行文件（Windows PowerShell / Windows Terminal 推荐）：

```powershell
.\dist\sub2proxy.exe
```

- 首次运行会自动在后台拉起常驻守护进程 `sub2proxy daemon`，并打开交互式 TUI 界面。
- 如果后台进程已经在运行，直接重新接入，**不会中断现有代理端口**。
- 如果只想临时在前台运行（退出界面就停止所有代理），可加 `--standalone`：
  ```powershell
  .\dist\sub2proxy.exe --standalone
  ```

### 2. 切换界面语言（默认英文 -> 中文）
- **方法 A**：按 **`Ctrl+P`** 打开命令面板 -> 直接回车选择 **`Switch Language (EN / 中文)`**，界面立刻切换为中文并保存。
- **方法 B**：按 **`5`** 进入 `Logs & Settings` -> 按 **`]`** 切到 `Settings` 子页 -> 第一行就是 `Language`，按 **`Enter`** 或 **`Space`** 即时在 `en` / `zh` 间切换。

### 3. 添加订阅并一键启动本地 `mixed` 代理
1. 在 **`[1] 订阅 (Subs)`** 页面按 **`a`** 打开「添加订阅」弹窗：
   - 填写订阅名称（如 `主力机场`）；
   - 按 `Tab` 或 `↓` 切到 `URL / 文件路径`，直接按 **`Ctrl+V`** 从剪贴板粘贴完整 `https://...` 订阅链接（自动清洗换行、零宽字符和引号；可用 `←`/`→`/`Home`/`End` 查看和修改任意位置）；
   - 按 **`Ctrl+S`**（或切到「创建」按钮按 `Enter`）保存。
2. 按 **`S`**（大写 S，**一键按地区启动混合代理**）：
   - 弹窗中勾选 `启动前同步订阅 (Sync Before Launch)`；
   - `启动模式 (Launch Mode)` 选择：
     - **`gateway`**：每个有节点的地区自动开 **1 个高可用 `mixed` 端口**（底层 `urltest` 自动测速优选）；
     - **`batch`**：把每个地区下的**全部节点批量展开**为连续的独立 `mixed` 端口；
   - `协议` 保持默认 **`mixed`**，`起始端口` 默认自动避让已有端口（如 `20000`）；
   - 可选填 `导出 CSV 路径`（如 `.\proxies.csv`），启动后自动导出；
   - 按 **`Ctrl+S`** 确认，自动完成：**拉取订阅 -> 过滤垃圾信息节点 -> 按地区建组 -> 启动 `sing-box` 监听全部本地 `mixed` 端口 -> 跳转 `[4] 代理池` 查看所有运行中的端口**！

### 4. 退出 TUI（保持代理后台运行）
按 **`q`** 或 **`Ctrl+C`**，会弹出退出确认框：
- **`[d]` 仅退出界面（保持后台常驻，推荐）**：关闭终端窗口后，所有本地 `mixed` 代理端口继续在后台稳定供其他项目使用；
- **`[s]` 停止后台进程并退出**：关闭所有本地代理端口并安全退出后台进程；
- **`[Esc]` 取消**。

> 可在 `[5] 设置` 中修改 `TUI 退出行为 (tui_quit_behavior)` 为 `ask`（每次询问）/ `detach`（直接后台常驻）/ `stop`（直接停止）。

---

## 二、常见实战场景（手把手教程）

### 场景 A：把“美国整个地区”的所有节点全部转成本地 `mixed` 代理并导出 CSV

**方式 1：TUI 内操作（零命令）**
1. 订阅同步后（已自动过滤垃圾节点并建好地区分组），按 **`2`** 进入 **`[2] 分组 (Groups)`**；
2. 用 `↑`/`↓` 选中 **`美国节点`**，按 **`b`** 打开「批量建端口池向导」；
3. 确认字段：
   - `来源类型` 已自动填好 `group`，`来源` 已选中 `美国节点`；
   - `协议` 为 **`mixed`**（单端口同时通 SOCKS5 和 HTTP）；
   - `最大节点数 (Max Count)` 保持 **`0`**（表示**不限数量，美国全部节点全量展开**）；
   - `起始端口` 自动填入下一个空闲端口（如 `20000`）；
   - 可选按 **`F2`** 预览将分配的端口数和冲突跳过情况；
   - 按 **`Ctrl+S`** 创建并立即生效。
4. 按 **`4`** 进入 **`[4] 代理池 (Proxies)`** -> 按 **`v`** 可做端到端自检（验证每个本地端口确实能打通），按 **`i`** 可批量探测每个端口的真实出口 IP 与国家（自动写入 CSV）；
5. 按 **`x`** 打开「导出弹窗」：
   - 格式选 **`csv`**，模板选 **`standard`**（20 列完整信息，含 `socks5_url`、`http_url`、延迟、出口 IP、国家）或 **`simple`**（7 列精简版，方便指纹浏览器直接导入）；
   - 范围选刚创建的美国池或 **`美国节点`**；
   - 勾选 **`UTF-8 BOM`**（Windows Excel 打开中文不乱码）；
   - 填好文件路径（如 `.\us_proxies.csv`），按 **`Ctrl+S`** 导出（若勾选「保存为自动导出任务」，以后每次订阅刷新/测速都会自动重写该 CSV！）。

**方式 2：CLI 命令行**
```powershell
# 1. 把美国地区全部节点（--limit 0 不限数量）转为本地 mixed 代理端口池
.\dist\sub2proxy.exe pool create-batch --name us-all --group "美国节点" --protocol mixed --start-port 20000 --limit 0

# 2. （可选）端到端验证本地端口并探测真实出口 IP
.\dist\sub2proxy.exe probe verify --all
.\dist\sub2proxy.exe probe exit-ip --all

# 3. 导出美国地区全部代理为 CSV（带 UTF-8 BOM）
.\dist\sub2proxy.exe export --format csv --template standard --group "美国节点" --bom -o .\us_proxies.csv
```

---

### 场景 B：多个代理转换同时共存（互不冲突）

你可以在同一个 `sub2proxy` 实例里同时创建并运行多套本地代理，例如：
- **池 1**：日本地区批量池（`:20000 ~ :20015`，`mixed`，无密码）
- **池 2**：美国地区批量池（`:20016 ~ :20040`，`mixed`，每端口随机独立账密 `--auth random`）
- **池 3**：香港高可用单入口网关（`:10808`，`mixed`，底层 `urltest` 自动选最快香港节点）
- **池 4**：某条专线节点固定端口（`:10888`，`mixed`，即使它已在池 1 中也能复用暴露）

操作要点：
- 在 TUI 里每次按 `b` / `g` / `a` 新建代理池，程序会自动避开所有已用端口并建议唯一池名称；
- 在 **`[4] 代理池`** 页按 **`f`** 可以在「显示全部共存端口」和「仅看当前选中池端口」之间切换；按 **`w`** 在上方「池列表」和下方「端口明细」之间切焦点；
- 订阅刷新时，开启 `sync_mode = dynamic` 的池会自动同步增删节点，同时**保留老节点原有端口号与原随机账密**（Sticky Port）。

---

### 场景 C：一行命令极速启动（适合脚本 / 自动化）

```powershell
# 方式 1：按地区每区开 1 个高可用 mixed 端口，并导出 CSV
.\dist\sub2proxy.exe quick "https://example.com/your-sub" --by-region --mode gateway --start-port 20000 --export-csv .\regions.csv

# 方式 2：按地区全量展开所有节点为独立 mixed 端口，并导出 CSV
.\dist\sub2proxy.exe quick "https://example.com/your-sub" --by-region --mode batch --limit 0 --start-port 20000 --export-csv .\all_nodes.csv

# 方式 3：只筛选日本和美国节点，先测活再展开前 30 个可用节点并导 CSV
.\dist\sub2proxy.exe quick "https://example.com/your-sub" --include "JP|US|日本|美国" --alive-only --limit 30 --start-port 20000 --export-csv .\alive_jp_us.csv
```

---

### 场景 D：外部项目接入（CSV / 本机只读 HTTP Feed）

详细的多语言代码片段（Python `requests`/`httpx`、Node.js `undici`、Go、PowerShell/Bash）见 [docs/integration-examples.md](docs/integration-examples.md)。

1. **直接读取 CSV 文件**（`standard` 模板包含完整列）：
   - `socks5_url`：`socks5://127.0.0.1:20000`（带鉴权时自动含 `user:pass@`）
   - `http_url`：`http://127.0.0.1:20000`
   - 其它列：`port, protocol, listen, export_host, username, password, pool_name, bind_type, group_name, subscription, node_name, node_type, latency_ms, status, exit_ip, country, asn, node_uid`
2. **本机只读 HTTP Feed API**（在 `[5] 设置` 中开启 `HTTP Feed API`，默认监听 **`127.0.0.1:38470`**）：
   ```powershell
   # 获取全部可用代理的 CSV
   curl.exe "http://127.0.0.1:38470/proxies.csv?alive=1"

   # 仅获取美国节点的 JSON 代理池
   curl.exe "http://127.0.0.1:38470/proxies.json?group=%E7%BE%8E%E5%9B%BD%E8%8A%82%E7%82%B9"

   # 获取纯文本代理列表（每行一条 socks5://...）
   curl.exe "http://127.0.0.1:38470/proxies.txt?scheme=socks5&alive=1"

   # 查看守护进程健康状态
   curl.exe "http://127.0.0.1:38470/health"
   ```
3. **验证单个本地 `mixed` 端口是否通畅**：
   - 在 `[4] 代理池` 选中任意端口按 **`c`** -> 选择复制 `curl -x` 测试命令，或在终端运行：
     ```powershell
     curl.exe -x http://127.0.0.1:20000 https://api.ip.sb/ip
     curl.exe -x socks5h://127.0.0.1:20000 https://api.ip.sb/ip
     ```

---

## 三、TUI 快捷键大全

### 1. 全局快捷键与弹窗表单操作
| 按键 | 功能 |
| --- | --- |
| `1` ~ `5` / `Tab` / `Shift+Tab` / 鼠标点击顶部 Tab | 切换 5 大视图 |
| `Ctrl+P` | 打开模糊搜索**命令面板**（包含语言切换、一键按地区启动、导出、重载等全部动作） |
| `?` | 打开/关闭快捷键帮助浮层 |
| `q` / `Ctrl+C` | 弹出退出确认框（后台常驻 / 停止守护进程 / 取消） |
| **表单弹窗内** `Tab` / `↑` / `↓` | 在输入框、开关、下拉项、按钮间移动 |
| **单行输入框内** `Ctrl+V` | 从系统剪贴板直接粘贴（自动清洗换行/零宽字符） |
| **单行输入框内** `←` / `→` / `Home` / `End` / `Backspace` / `Delete` / `Ctrl+U` | 光标左右移动、跳首尾、删除与清空 |
| **开关/下拉项** `Space` / `←` / `→` / `Enter` | 切换开关或选项 |
| **表单弹窗内** `F2` | 实时预览（支持正则过滤预览、分组命中预览、端口池冲突预览） |
| **表单弹窗内** `Ctrl+S` / `Esc` | 提交保存 / 取消关闭 |

### 2. 五大视图常用按键

| 视图 | 快捷键 |
| --- | --- |
| **`[1] 订阅 (Subs)`** | `S` 一键按地区启动混合代理 · `a` 添加订阅 · `e` 编辑 · `m` 手工粘贴/本地文件导入 · `f` 过滤正则预览 · `u` 同步当前 / `U` 同步全部 · `Space` 启停 · `h` 同步历史 · `d` 删除 |
| **`[2] 分组 (Groups)`** | `S` 一键按地区启动混合代理 · `A` 一键智能地域分组 · `a` 新建自定义分组 · `e` 编辑 · `g` 转为单端口高可用网关 · `b` 将整组批量展开为端口池 · `t` 整组测速 · `Enter` 查看组内节点 · `d` 删除 |
| **`[3] 节点 (Nodes)`** | `/` 实时搜索 · `f` 多维筛选 · `s` 切换排序 · `Space` 多选 / `Ctrl+A` 全选 · `t`/`T` 真代理测速当前/全部 · `P` TCP Ping · `i` 探测出口 IP · `p` 固定绑定端口 · `b` 将已选节点批量建池 · `r` 改名 · `*` 收藏 · `x` 启停 · `Enter`/`D` 展开右侧详情抽屉（`y` 复制分享链） |
| **`[4] 代理池 (Proxies)`** | `w` 切换上下焦点（池列表 / 端口明细）· `f` 切换显示全部池 / 当前池端口 · `S` 按地区一键启动 · `b` 批量建池向导 · `g` 分组网关 · `a` 固定节点端口 · `e` 编辑池或单条端口 · `R` 重建池 · `v` 端到端自检 · `i` 批量探测出口 IP · **`x` 可视化导出（CSV/JSON/TXT/Env + 自动导出）** · `c` 复制代理 URL/`curl`/环境变量 · `s` 显示/隐藏账密 · `d` 删除 |
| **`[5] 日志与设置 (Logs & Settings)`** | `[` / `]` 在「日志 / 活跃连接 / 设置与自动导出」三个子页间切换<br>**日志**：`l` 切级别 · `/` 搜关键字 · `Space` 暂停滚屏 · `C` 清空<br>**连接**：`k` 踢断当前 · `K` 全部断开 · `r` 刷新<br>**设置**：`Enter`/`Space` 快速切换（首项即 `Language`，含 `Built-in Junk Filter`、`Auto-Group on Sync`、`HTTP Feed API`）· `e` 完整设置表单 · `a`/`X`/`d` 管理自动导出任务 · `r` 重载核心 · `B` 备份 SQLite · `S` 停止守护进程 |

---

## 四、CLI 控制命令速查

所有控制命令直接通过本地 Token 鉴权 IPC 向常驻守护进程发消息，均支持全局参数 `--data-dir <路径>` 和 `--json`（便于脚本解析）：

```powershell
# 守护进程生命周期
sub2proxy daemon start --background     # 后台启动常驻进程
sub2proxy daemon status                 # 查看核心、端口、速率、Feed 状态
sub2proxy daemon restart                # 重启后台进程（更新 exe 后执行）
sub2proxy daemon stop                   # 优雅停止后台进程

# 程序版本更新（通过正在运行的守护进程）
sub2proxy update status                 # 查看更新策略和上次检查结果
sub2proxy update check                  # 立即检查最新稳定版
sub2proxy update install                # 安装最新稳定版
sub2proxy update mode check             # off = 关闭，check = 仅检查，install = 自动安装

# 订阅管理
sub2proxy sub list
sub2proxy sub add --name main --url "https://example.com/sub" --ua clash-meta/2.4.0
sub2proxy sub import --file .\nodes.yaml --name local
sub2proxy sub update --all              # 或 --id 1
sub2proxy sub delete --id 1

# 分组与节点管理
sub2proxy group auto                    # 按 34 套全球地域模板自动建组
sub2proxy group list
sub2proxy group create --name "美国精选" --type urltest --include "US|美国" --exclude "倍率"
sub2proxy group select --id 2 --uid <node_uid>   # selector 组零断流热切节点
sub2proxy node list --group 2

# 本地代理池与端口管理
sub2proxy pool list
sub2proxy pool bindings                 # 查看全部已分配本地端口（可加 --pool 1）
sub2proxy pool start-regions --sync --mode gateway --start-port 20000 --export-csv .\proxies.csv
sub2proxy pool create-batch --name us-all --group "美国节点" --protocol mixed --start-port 20000 --limit 0
sub2proxy pool create-gateway --name jp-gw --group "日本节点" --protocol mixed --port 10810
sub2proxy pool create-pin --name hk-1 --node-uid <uid> --protocol mixed --port 10888
sub2proxy pool rebuild --id 1
sub2proxy pool delete --id 1

# 测速、端到端自检与出口 IP
sub2proxy probe delay --all             # 通过 sing-box 真实测速
sub2proxy probe tcping --all            # TCP 连通性初筛
sub2proxy probe verify --all            # 端到端实连本地代理端口验证
sub2proxy probe exit-ip --all           # 探测真实出口 IP / 国家 / ASN

# 导出与日志
sub2proxy export --format csv --template standard --alive-only --bom -o .\proxies.csv
sub2proxy export --format json --alive-only -o .\proxies.json
sub2proxy export --format txt --scheme socks5 --alive-only -o .\proxies.txt
sub2proxy export --format env --shell pwsh --port 20000
sub2proxy reload                        # 手动重建动态池并热重载 sing-box
sub2proxy logs -f --level warn          # 实时流式跟踪日志
```

---

## 五、数据文件、日志与排查指南

### 程序自动更新

守护进程启动时、运行期间每 12 小时检查一次 [GitHub Release](https://github.com/ackwrap/sub2proxy/releases)。默认只检查稳定版。在 `[5] 设置 → 程序更新` 可修改策略，`u` 立即检查、`U` 确认安装。

安装时会核对官方 SHA-256、备份 SQLite 和旧程序，并保留已有订阅及端口配置。由 `daemon start --background` 或 TUI 启动的后台守护进程会自动重启，新版启动失败时尝试恢复旧版。前台、由外部服务管理的进程和 `--standalone` 会在下次正常重启时使用新版。安装目录需要可写，后台重启会短暂中断现有代理连接。

### 1. 文件位置一览
| 文件 | 默认位置 | 用途 |
| --- | --- | --- |
| SQLite 数据库 | `~/.sub2proxy/sub2proxy.db`（可用 `--data-dir` 或 `SUB2PROXY_DATA_DIR` 自定义） | 持久化全部订阅、节点、分组、端口池、粘性端口、账密与设置 |
| 数据库备份 | `~/.sub2proxy/backups/` | 在 `[5] 设置` 按 `B` 一键在线安全备份 |
| 守护进程发现与锁 | `~/.sub2proxy/daemon.lock`、`daemon.runtime.json` | 防止重复启动；供 TUI/CLI 自动发现控制面地址与 Token |
| **错误排查日志** | **可执行文件同目录 `sub2proxy-error.log`**（如 `dist\sub2proxy-error.log`；目录只读时自动回退 `~/.sub2proxy/sub2proxy-error.log`） | 自动记录脱敏后的 `sing-box` 报错、订阅同步失败、API `>=400` 报错与异常堆栈，满 5 MiB 自动轮转为 `.1` |

### 2. 常见问题排查
1. **重新编译了新版 `sub2proxy.exe`，但界面行为/接口没变化？**
   - 因为旧版后台常驻守护进程还在运行，先执行一次：
     ```powershell
     .\dist\sub2proxy.exe daemon restart
     ```
2. **添加订阅时提示 URL 非法？**
   - 在输入框按 **`Ctrl+V`** 直接读取剪贴板粘贴，按 **`Home`** 检查开头是否为完整的 `http://` 或 `https://`，若粘贴错了按 **`Ctrl+U`** 一键清空重粘。
3. **某些订阅拉取超时（订阅域名被墙）？**
   - 先用本地文件导入或手工导入节点拉起一个本地代理，然后在订阅编辑弹窗勾选 **`经本地代理拉取 (Use Local Proxy)`** 再同步。
4. **希望局域网其他机器或 Docker 容器访问本地代理？**
   - 在 `[5] 设置` 将 `默认监听 (Default Listen)` 改为 `0.0.0.0`，建议同时把 `默认鉴权` 改为 `shared` 或 `random`，并将 `导出主机 (Export Host)` 设为宿主机局域网 IP（如 `192.168.1.10` 或 `host.docker.internal`），导出 CSV 中的代理地址会自动替换为该 IP。
5. **想关闭或自定义内置垃圾节点过滤？**
   - 按 `5` -> `]` 进入设置，找到 **`内置垃圾节点过滤 (Built-in Junk Filter)`** 按 `Enter` 即可开关；下一行 **`内置垃圾过滤正则`** 按 `Enter` 可自定义正则（清空保存自动恢复内置默认规则）。

---

## 六、从源码编译

需要 Go 1.24+（本机实测 Go 1.27.4）：

```powershell
# Windows 本地编译（产出 dist\sub2proxy.exe）
.\scripts\build.ps1

# 或手动编译
go build -tags "with_quic,with_utls,with_wireguard,with_gvisor,with_clash_api" -ldflags "-s -w" -o .\dist\sub2proxy.exe ./cmd/sub2proxy

# 跨平台全量发布构建（Windows / Linux / macOS, amd64 / arm64）
.\scripts\build.ps1 -Release
```

Linux / macOS 下可使用对应脚本 `./scripts/build.sh`（全平台发布加 `--release`）。
