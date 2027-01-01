<p align="center"><img src="web/icon.svg" width="68" alt="Collie"></p>

<h1 align="center">Collie</h1>

<p align="center">
<b>Collie · 你的个人 Super Agent</b><br>
一条主对话，一支异步助手团队，一块一瞥即知的小本本 —— 在一个静谧 Web/PWA 工作台里跨机统筹多引擎 Coding Agent。
</p>

<p align="center">
<a href="https://lihuanyu0w0.github.io/collie/demo/"><b>▶ 10 秒在线体验</b></a> ·
<a href="https://lihuanyu0w0.github.io/collie/">官网主页</a> ·
<a href="https://www.bilibili.com/video/BV1a41EziEsE/">介绍视频</a> ·
<a href="#快速开始">30 秒快速开始</a> ·
<a href="https://github.com/lihuanyu0w0/collie/releases">下载</a> ·
<a href="README.md">English</a> | <b>中文</b>
</p>

<p align="center">
<a href="https://lihuanyu0w0.github.io/collie/demo/">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/hero-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/img/hero-light.png">
    <img src="docs/img/hero-light.png" alt="Collie 液态玻璃工作台：轻透折射顶栏置顶话题胶囊、极简回底内联胶囊、厚磨砂浮卡小本本与半透明输入框" width="900">
  </picture>
</a>
</p>

<p align="center">
<a href="https://www.bilibili.com/video/BV1a41EziEsE/">点击观看 3 分钟完整介绍视频（B 站）→</a>
</p>

**Collie** 是一个开源自托管的 **Super Agent**，围绕极简克制的心智设计：**一条主对话 + 一支异步助手团队 + 一块一瞥即知的小本本**。不必在多台电脑的终端窗口间来回切换盯日志，一套白底墨黑 / 深无彩石墨的**液态玻璃纯 Web UI（手机加主屏即 PWA）**帮你把所有 Coding Agent 收进同一处——后台在隔离的 [herdr](https://herdr.dev) 工作区并行推进，常态隐身，只在需要你拍板时轻亮。

> Collie 是一只边牧（border collie）：[herdr](https://herdr.dev) 让终端稳稳跑着，Collie 帮你协调一群 Agent。

---

## 核心亮点

- **单主对话、原地话题切换与 Today 今日总览** — 通过顶栏居中胶囊（`4 置顶 + 1 最近`）原地切换焦点，或进入无边框 **Today** 视图一眼处理待你拍板的事项（支持「仅看未读」、静默巡检折叠与一键日结）。配套两区**小本本**（进度环、持久 `--check` 待办、按话题记忆的文件抽屉页签与定时器）、轻斜 `#` 行内引用跳楼与返回、视口可见的 `Tab` `--suggest` 续写以及安静的就地轻评论。
- **多引擎热路由与异步多 Worker 舰队** — 原生支持 **7 种内置 CLI**（`claude`、`codex`、`agy`、`cursor`、`doubao`、`pi`、`omp`）以及本地 ACP v1 / TUI 引擎插件（`~/.collie/agents/*.json`）。支持按引擎并发上限、5 类故障分级（限流、过载、配额、拒答、断流）与防抖可审计冷切换、`--machine auto` 负载均衡派发、`--oneshot` 完工休眠保会话、`--if-busy` 发送队列、并排 Worker 抽屉与并行任务切换器，以及自动发现并一键接管 iTerm / VS Code / tmux / SSH 已有会话。
- **内建 IM 渠道与统一安全审批总线** — 可按需启用 **飞书 / Lark** 零公网 WebSocket（默认配对码）、**Telegram Bot**、个人**微信 ClawBot**（二维码接入）与 **GitHub** PR/CI 追踪；默认全部关闭，并可设 `COLLIE_LOCAL_ONLY=1` 锁死为严格本地模式。渠道亲和路由按来路回传；统一出站 **DLP** 防泄漏总线拦截本地密钥、令牌与私钥；会话绑定两阶段审批令牌（`active → in_flight → used`）配合同渠道卡片回调，彻底关闭重放与跨渠道盲审。
- **好狗友（Collie's Pals）与狗友圈零中转协作** — 在局域网或 Tailscale 下直连信任的私有 Hub，提供永久名片、纯双人往来视角与**狗友圈（Pal Circles）**批量协作审批；具备 `notify` / `advise` / `propose` 三档安全边界、无损自愈重配与 HMAC 签名 Hub 地址迁移（`collie peer migrate`）。
- **Dream 记忆、克制富视图与校验备份恢复** — 动态长上下文**交接 v2** 提取 `Decided > Open > Active` 增量无缝轮转；每晚静默 **Dream** 整理 `~/.collie/router/memory/` 并留存隐藏本地 Git 快照。原生渲染 5% 语义微色指标卡/步骤条/状态徽标、无脚本内联 SVG、只读沙盒 HTML 卡片、选区 3x 高清分享卡、`⌘K` 个人时间线目录（`全部 / 我发的 / 话题`）与 SHA-256 校验 `collie backup` / `collie restore`。
- **单二进制极速部署与全端液态玻璃 PWA** — 单个 Go 二进制内置 SQLite WAL、`xterm.js`、离线 KaTeX 与全套前端，零外部 CDN。手机与桌面 1:1 一致，提供手机三岛顶栏、`100dvh` 独立二级页、iOS 独立 PWA 唤醒防死锁、出站零端口 `yamux` 隧道（IPv4 与纯 IPv6）以及带独立 PWA 清单的**多 Hub 快切**。

<table>
<tr>
<td width="64%">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/today-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/today-light.png">
  <img src="docs/img/today-light.png" alt="无边框 Today 今日总览：居中液态玻璃置顶话题胶囊、仅看未读筛选与悬浮输入框">
</picture>
<br><sub><b>Today 今日总览与液态玻璃顶栏</b>：4 置顶 + 1 最近话题胶囊、未读筛选与悬浮输入框</sub>
</td>
<td width="18%">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/phone-decision-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/phone-decision-light.png">
  <img src="docs/img/phone-decision-light.png" alt="手机端 Collie PWA：三岛液态玻璃顶栏、行内引用与轻透折射输入框">
</picture>
<br><sub><b>手机三岛顶栏</b>：轻透折射与一键拍板</sub>
</td>
<td width="18%">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/phone-thread-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/phone-thread-light.png">
  <img src="docs/img/phone-thread-light.png" alt="手机端 Collie PWA：三岛顶栏下方展开的高可读厚磨砂小本本">
</picture>
<br><sub><b>厚磨砂小本本</b>：手机端一瞥即清</sub>
</td>
</tr>
<tr>
<td width="50%" colspan="1">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/agent-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/agent-light.png">
  <img src="docs/img/agent-light.png" alt="主对话右侧并排打开的 Worker 抽屉，呈现并行切换器、结构化思考、代码 diff 与实时并发单测">
</picture>
<br><sub><b>并排 Worker 抽屉</b>：并行任务切换器、结构化 diff 与实时终端</sub>
</td>
<td width="50%" colspan="2">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/integrations-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/integrations-light.png">
  <img src="docs/img/integrations-light.png" alt="自动化接入页：好狗友、IM 渠道、GitHub PR/CI 追踪与声明式本地插件">
</picture>
<br><sub><b>集成、好狗友与插件</b>：可选 IM 渠道、零中转好狗友与只读声明式本地插件</sub>
</td>
</tr>
</table>

更多实拍：Dream 长期记忆（[浅色](docs/img/memory-light.png) / [深色](docs/img/memory-dark.png)） · `⌘K` 个人时间线（[浅色](docs/img/search-light.png) / [深色](docs/img/search-dark.png)） · 手机 Today 视图（[浅色](docs/img/phone-today-light.png) / [深色](docs/img/phone-today-dark.png)） · [设备与多 Hub](docs/img/devices.png) · [10 秒免安装在线体验](https://lihuanyu0w0.github.io/collie/demo/)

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

## 快速开始

支持 **macOS**（`arm64` / `amd64`）、**Linux**（`amd64` / `arm64`）与 **Windows（WSL2 Ubuntu / Debian）**。一行命令自动校验 SHA-256、安装到 `~/.local/bin/collie`、缺少 [herdr](https://herdr.dev) 时一并补装，并注册后台服务（`launchd` 或 `systemd --user`）。重跑即原地升级。

> **Windows（WSL2）**：在 WSL2 终端内直接运行下面同一条命令即可；仅查看或拍板直接用 Chrome / Edge 打开 Hub 地址。如需从 WSL2 调度原生 Windows Codex 后端，请见 [Windows Codex worker 指南](docs/windows-codex.md)。

<details>
<summary><b>让本机 AI 助手帮你安装并自检 Collie</b></summary>

```text
请参照 https://lihuanyu0w0.github.io/collie/llms.txt 帮我在本机安装 Collie：
1. 先检测系统与架构（macOS / Linux / WSL2）；若是原生 Windows，请停止并提示我改在 WSL2（Ubuntu/Debian）内运行，绝不下载任何 .exe。
2. 仅从唯一官方脚本安装（拒绝任何第三方镜像站）：
   curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- hub
   （若我已有 hub，请先问我是否改为 `node --hub ... --code ...` 加入现有 hub。）
3. 严禁覆写已有 ~/.claude/settings.json 或 ~/.codex/config.toml。
4. 安装后运行 `collie version` 与 `collie list` 自检，并把 Web 访问地址与配对二维码展示给我。
```

</details>

**1. 常开主力机：30 秒起一个 Hub**

```bash
curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- hub
```

自动探测本机 IPv4 / 纯 IPv6 地址并打印一次性手机配对二维码（可用 `--url http://<主机 IP>:7788` 指定）。Linux 建议执行一次 `loginctl enable-linger` 确保退出登录后常驻。

**2. 手机：扫码配对（PWA）**

扫终端二维码（或打开「设备 → 连接手机或平板」），再「添加到主屏幕」（iOS 建议用 Safari 以保持完整独立 PWA 会话）。已读进度、待拍板选项与外观偏好跨端同步。

**3. 其他电脑：零端口加入舰队**

在 Hub 的「设备 → 连接一台电脑」复制配对码（或在 Hub 运行 `collie pair --computer`），在目标电脑运行：

```bash
curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh -s -- node --hub http://<hub>:7788 --code <配对码>
```

node 通过多路复用 `yamux` 主动出站连上 Hub（零开放端口、不配 SSH），可撤销令牌存于 `~/.collie/node.json`，所有机器合进同一侧栏。

**全舰队升级与校验备份：**

```bash
collie update --all                      # 先升全部在线远端节点，再升 Hub（不打断在跑 Agent）
collie backup --out collie-hub.tar.gz    # 生成带清单与 SHA-256 校验的 Hub 归档
collie restore collie-hub.tar.gz --dry-run
```

> **唯一官方源声明（[SECURITY.md](SECURITY.md) · [llms.txt](docs/llms.txt)）**：官方二进制与脚本仅发布于 `github.com/lihuanyu0w0/collie/releases`（附 `checksums.txt`）与 `lihuanyu0w0.github.io/collie/install.sh`。**没有原生 Windows `.exe` 安装包，也没有任何第三方镜像站**；安装过程绝不覆写已有 `~/.claude/settings.json` 或 `~/.codex/config.toml`。

---

## 架构与安全边界

<p align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/architecture-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/img/architecture-light.svg">
  <img src="docs/img/architecture-light.svg" alt="Collie 架构图：本地优先 Hub 核心、默认关闭的可选外部渠道、多引擎热/冷路由、统一出站 DLP 防泄漏与会话绑定审批闭环" width="900">
</picture>
</p>

一台常开主力机运行 **Hub**；其余电脑运行 `collie node` 通过出站 `yamux` 隧道连入；浏览器与手机 PWA 只连接 Hub。Agent 运行在 [herdr](https://herdr.dev) 中，关掉网页照样稳跑。

- **本地优先边界** — 零遥测、零第三方云中转。部署时可设 `COLLIE_LOCAL_ONLY=1` 严格禁用全部内置外部云渠道，或用 `COLLIE_DISABLED_INTEGRATIONS` 按需关闭单项集成。
- **统一出站 DLP 与失败关闭审批** — 所有对外发送路径均经过统一密钥防泄漏扫描（本地密钥、Hub 令牌、私钥与 URL 参数）；敏感外部操作需在原始送达渠道通过一次性、会话绑定的两阶段审批令牌显式确认。

---

## 多引擎、IM、插件与好狗友生态

| 能力层 | 原生内置支持 | 扩展机制与安全边界 |
|---|---|---|
| **编码引擎** | `claude`、`codex`、`agy`、`cursor`、`doubao`、`pi`、`omp` | `~/.collie/agents/*.json` 注册自定义 ACP v1 或 TUI 覆写（[文档](docs/agent-plugins.md)）；按引擎并发上限与可审计冷切换 |
| **IM 与代码托管** | 飞书 / Lark WS（默认配对码）、Telegram Bot、个人微信 ClawBot 二维码、GitHub PR/CI | 默认全部关闭；按来路渠道亲和回传；`~/.collie/providers/*.json` 接入自建 Git CLI 托管源；通用 Webhook（`/hooks/<source>`） |
| **好狗友与狗友圈** | 私有 Hub 间直连点对点收件箱与 **Pal Circles（狗友圈）** | 零云中转；纯双人视角；`notify` / `advise` / `propose` 三档权限；自愈重配与 HMAC 签名 `collie peer migrate` |
| **本地插件** | `~/.collie/plugins/` 本地服务与托管源插件 | 鉴权回环代理；只读 `message_actions`（[文档](docs/plugin-message-actions.md)，仅传 ID、零脚本注入）；可选安全静默自动更新 |

---

## 专题文档与参考

- [官网主页](https://lihuanyu0w0.github.io/collie/) · [10 秒在线体验](https://lihuanyu0w0.github.io/collie/demo/) · [更新日志（CHANGELOG）](CHANGELOG.md)
- [本地引擎插件与命令覆写](docs/agent-plugins.md)
- [本地插件声明式消息动作](docs/plugin-message-actions.md)
- [WSL2 调用 Windows Codex worker](docs/windows-codex.md)
- [AI 助手安装与能力索引（llms.txt）](docs/llms.txt) · [安全声明（SECURITY.md）](SECURITY.md)

<details>
<summary><b>多 Hub 快切、Mac 独立桌面 App 与从源码构建</b></summary>

### 孤立网络的多 Hub 快切

当办公开发机、云主机、家里 Mac mini 处于互不相通的网络时，每个网络各跑一个 Hub。在主 Hub 的「设备 → 其他 Hub」粘贴对方配对链接即可双向注册（`POST /api/hubs/register`）、侧栏合并会话、顶角无边框**多 Hub 快切**，并动态生成带别名的 PWA 清单（`Collie · <别名>`）。Hub 之间无需直通，只要浏览器能访问各自 Hub 即可。

### Mac 独立桌面 App

任意加入 Hub 的电脑会在本机 `http://127.0.0.1:17788` 转发同一套界面。用 Chrome 打开配对一次后，点击地址栏右侧「安装 Collie」即可放进 Dock 并开启桌面通知（`--ui 127.0.0.1:<端口>` 改端口，`--ui off` 关闭）。

### 从源码构建

需要 **Go 1.25+** 与 `git`：

```bash
git clone https://github.com/lihuanyu0w0/collie.git ~/collie && cd ~/collie
sh docs/install.sh hub                                          # 做 hub
sh docs/install.sh node --hub http://<hub>:7788 --code <配对码>   # 加入电脑
```

只装二进制、不装服务：`curl -fsSL https://lihuanyu0w0.github.io/collie/install.sh | sh`。可通过 `COLLIE_VERSION=…` 或 `COLLIE_BIN_DIR=…` 指定版本与目录。

</details>

<details>
<summary><b>完整 CLI 参考</b></summary>

Router、Worker 与用户共用同一个 `collie` 二进制（已加入 Hub 的电脑自动读取 `~/.collie/node.json` 转发到 Hub，并支持 Hub 短暂热重启退避重连）：

```bash
collie reply [--re ID] [--topic T] [--opt "选项"]... [--check] [--remind SPEC] \
             [--suggest "续写"] [--supersedes ID,...] - <<'EOF'
…
EOF
collie react [--off] <entry-id> <ack|watching|approved|clap|downvote>
collie spawn [-kind claude] [-machine auto|mac] [-cwd ~/x] [-model ID] \
             [-effort E] [-name n] [-topic T] [--oneshot] [--resume [--or-send]] "任务"
collie send [--interrupt] [--if-busy fail|warn|queue] <worker> "追加指令"
collie report [--done] [--worker <name>] "结果或 BLOCKED: 问题"
collie answer <worker> <编号 | 选项关键词 | esc>
collie subscribe [--off] <worker> <thread>
collie stop <worker>...
collie queue ls | cancel <id>...
collie show [--screen [--lines N]] [--source transcript|scrollback|full] <id|worker>...
collie list [--active | --all] [-n N]
collie search [--scope S] [--limit 10] [--thread T] [--json] <query>
collie topic ls [--live] | mv <旧话题> <新话题> | set <话题> --ids e1,e2 | close|reopen <话题>
collie pin [--off] <entry-id> | collie dismiss <entry-id>...
collie quota [--json] | collie engines [--json]
collie say [--re ID] [--quote-who 发送者 --quote-text 引文] "…"
collie timer add [--check-cmd CMD] [--to worker] [--topic 话题] "<表达式>" "内容"
collie timer ls | show <id> | update <id> ... | run <id> | rm <id>
collie peer ls|config|enable|disable|invite|pair|approve|reject|rename|note|addr|migrate [--dry-run]|ping|send --confirm|revoke
collie plugin ls|install|validate|update|auto-update [on|off]|doctor|remove
collie prefs get|set [--coat C] [--phrase-pack P] [--reset]
collie memory export [file.zip] | import [--replace] <file.zip>
collie backup [--out PATH] [--include-secrets] | collie restore <archive> [--dry-run] [--adopt]
collie pair [--computer] | collie node [--hub URL --code CODE] [--name mac]
collie rename <机器或设备> <别名>
collie service restart|sync-env [--service auto|hub|node|all] [--dry-run]
collie restart                                                 # service restart 别名
collie hook <source> "…" | collie approval consume <id>
collie update [--check | --all | --force]                      # 别名 collie upgrade
```

</details>

<details>
<summary><b>参数、环境变量与 <code>~/.collie</code> 目录布局</b></summary>

| 参数 | 环境变量 | 默认值 |
|---|---|---|
| `-addr` | `COLLIE_ADDR` | `:7788` |
| `-socket` | `HERDR_SOCKET_PATH` | `~/.config/herdr/herdr.sock` |
| `-token` | `COLLIE_TOKEN` | 自动生成主令牌 |
| `-url` | `COLLIE_URL` | 自动探测本机 IPv4 / IPv6 地址 |
| `-name` | `COLLIE_NAME` | 本机主机名（Hub 显示名） |
| — | `COLLIE_HOME` | `~/.collie` |
| — | `COLLIE_LOCAL_ONLY` | `0`（设为 `1` 禁用全部内置云渠道） |
| — | `COLLIE_DISABLED_INTEGRATIONS` | `""`（逗号分隔，如 `wechat,telegram`） |

| `~/.collie` 下路径 | 用途 |
|---|---|
| `herd.db` | SQLite（WAL）：收件箱、线程、话题、Worker、对话、FTS5 索引、审批令牌、定时器、偏好与设备令牌哈希 |
| `node.json` | 仅 node：Hub 地址、机器 ID 与可撤销节点令牌 |
| `token` / `addr` | 主令牌与当前监听地址（供本地 CLI 调用） |
| `secrets.json` | 外部接入与插件密钥（`0600` 权限，界面零回显） |
| `agents/` | 可选本地 ACP v1 / TUI 引擎插件与命令覆写（`*.json`） |
| `plugins/` | 受管本地服务与托管源插件（`plugin.json`） |
| `providers/` | 可选本地自定义 Git CLI 托管源定义（`*.json`） |
| `custom.css` | 可选自定义样式表（`/custom.css` 提供） |
| `router/` | Router 工作区：`ROUTER.md`、`memory/`、`dreams/` 与隐藏本地 `.memory-history.git` 快照 |

</details>

## 许可证

本项目基于 [MIT License](LICENSE) 开源。
