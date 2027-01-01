// Collie demo mode: the real web app, driven by made-up data in the browser.
// It replaces fetch("/api/…") and EventSource before app.js loads, so every
// screen works without a hub. Nothing leaves the page.
(() => {
  "use strict";
  window.__collieDemo = true;
  const now = Date.now();
  const ago = (min) => new Date(now - min * 60000).toISOString();
  const later = (min) => new Date(Date.now() + min * 60000).toISOString();
  const idN = (id) => parseInt(String(id || "").replace(/^[a-z]+/i, ""), 10) || 0;
  try {
    const qp = new URLSearchParams(location.search || "");
    const ql = qp.get("lang");
    if ((ql === "en" || ql === "zh") && window.CollieI18n?.setPref) window.CollieI18n.setPref(ql);
  } catch {}
  const isEn = () => { try { return window.CollieI18n?.getLang?.() === "en"; } catch { return false; } };
  window.__collieDemoHtmlUrl = (p) => (/bench-pagination\.html$/i.test(p || "") ? (isEn() ? "bench-pagination.html?lang=en" : "bench-pagination.html") : "");

  // ───────────────────────────── the scene
  const machines = [
    { id: "", name: "devbox", os: "linux/amd64", home: "/home/alex", local: true, online: true, version: "v0.4.14", agents: ["claude", "codex", "agy", "doubao", "cursor", "pi", "omp"] },
    { id: "macbook", name: "macbook", os: "darwin/arm64", home: "/Users/alex", online: true, version: "v0.4.14", agents: ["claude", "codex"] },
  ];
  let demoHubs = [
    { key: "h_home", name: "Home Mac mini", url: "https://home-mac.example.com", token: "demo-remote-hub-token" },
  ];
  const remoteHomeAgents = [
    { pane_id: "w1:p1", workspace_id: "w1", workspace_label: "home-docs", name: "home-docs", title: "", is_agent: true, machine: "", kind: "claude", status: "idle", cwd: "/Users/alex/code/personal-notes", topic: "整理周末阅读笔记", created_at: ago(60 * 3), run: ["sonnet", "medium"] },
  ];
  const agent = (o) => ({ workspace_label: o.name, title: "", is_agent: true, machine: o.pane_id.includes("@") ? o.pane_id.split("@")[1] : "", ...o });
  const agents = [
    agent({ pane_id: "w1:p1", workspace_id: "w1", name: "collie", kind: "claude", status: "idle", cwd: "/home/alex/.collie/router" }),
    agent({ pane_id: "w2:p1@macbook", workspace_id: "w2@macbook", name: "claude-1", kind: "claude", status: "working", cwd: "/Users/alex/code/shop-web", topic: "首页加暗色模式", created_at: ago(38), run: ["opus", "high"] }),
    agent({ pane_id: "w3:p1", workspace_id: "w3", name: "codex-1", kind: "codex", status: "idle", cwd: "/home/alex/code/shop-api", topic: "修复 /orders 分页的边界问题", created_at: ago(26), run: ["gpt-6.1-sol", "high"] }),
    agent({ pane_id: "w4:p1", workspace_id: "w4", name: "agy-1", kind: "agy", status: "waiting", cwd: "/home/alex/code/shop-api", topic: "整理数据库迁移脚本", created_at: ago(20), run: ["", ""] }),
    agent({ pane_id: "w5:p1", workspace_id: "w5", name: "fix-flaky-test", label: "查分页单测", kind: "codex", status: "working", cwd: "/home/alex/code/shop-api", created_at: ago(14), run: ["gpt-6.1-sol", "medium"] }),
    agent({ pane_id: "w6:p1@macbook", workspace_id: "w6@macbook", name: "release-notes", label: "写v1.4日志", kind: "claude", status: "done", cwd: "/Users/alex/code/shop-web", created_at: ago(14), run: ["sonnet", "low"] }),
    // Plan A (#t16992) enriched herd seed: one blocked/needs-confirmation row
    // (pinned amber) and one fresh just-finished unread row (bold + halo dot).
    agent({ pane_id: "w8:p1", workspace_id: "w8", name: "review-auth", label: "评审确认", kind: "codex", status: "blocked", cwd: "/home/alex/code/shop-api", topic: "确认分页游标排序的评审意见", created_at: ago(9), run: ["gpt-6.1-sol", "high"] }),
    agent({ pane_id: "w9:p1@macbook", workspace_id: "w9@macbook", name: "ux-polish", label: "胶囊样式收尾", kind: "claude", status: "done", cwd: "/Users/alex/code/shop-web", topic: "移动端引导胶囊对齐", created_at: ago(3), run: ["sonnet", "medium"] }),
  ];
  const shells = [
    { pane_id: "w7:p1", workspace_id: "w7", workspace_label: "logs", name: "logs", kind: "", status: "shell", cwd: "/home/alex/code/shop-api", title: "", is_agent: false, machine: "" },
  ];
  let lastReadEntryId = "";
  const state = () => ({ ok: true, agents, shells, machines, ...(lastReadEntryId ? { last_read_entry_id: lastReadEntryId } : {}) });

  const workers = [
    { name: "fix-flaky-test", label: "查分页单测", kind: "codex", cwd: "/home/alex/code/shop-api", task: "找出 TestOrdersPagination 偶发失败的原因并修好", thread: "chat:main", pane_id: "w5:p1", workspace_id: "w5", machine: "", created_by: "collie", created_at: ago(14), status: "working", run: ["gpt-6.1-sol", "medium"] },
    { name: "release-notes", label: "写v1.4日志", kind: "claude", cwd: "/Users/alex/code/shop-web", task: "根据 v1.3..main 的提交写 v1.4 发布说明", thread: "chat:main", pane_id: "w6:p1@macbook", workspace_id: "w6@macbook", machine: "macbook", created_by: "collie", created_at: ago(14), status: "done", last_report: "CHANGELOG 已更新：6 条改动，2 条需要注意的升级事项。", report_at: ago(6), run: ["sonnet", "low"] },
    { name: "review-auth", label: "评审确认", kind: "codex", cwd: "/home/alex/code/shop-api", task: "处理 shop-api #58 评审：确认游标排序改动并回复评审意见", thread: "chat:main", pane_id: "w8:p1", workspace_id: "w8", machine: "", created_by: "collie", created_at: ago(9), status: "blocked", run: ["gpt-6.1-sol", "high"] },
    { name: "ux-polish", label: "胶囊样式收尾", kind: "claude", cwd: "/Users/alex/code/shop-web", task: "把 onboarding 引导三短语改成极淡描边居中胶囊并跑齐明暗与多视口截图", thread: "chat:main", pane_id: "w9:p1@macbook", workspace_id: "w9@macbook", machine: "macbook", created_by: "collie", created_at: ago(3), status: "done", last_report: "胶囊三短语已改为极淡描边居中样式，明暗与 390/1440 截图全绿。", report_at: ago(1), run: ["sonnet", "medium"] },
  ];
  let seq = 100;
  const dismissed = new Set();
  const entry = (role, text, o = {}) => ({ id: "e" + (++seq), role, thread: "chat:main", text, at: o.at || new Date().toISOString(), ...o });
  const earlierTimelineSeed = [
    ["检查 checkout 接口重试幂等键有没有覆盖超时分支。", "接口幂等排查"],
    ["把 shop-web 构建缓存切到 pnpm store，顺便量一下 CI 耗时。", "CI 构建提速"],
    ["核对一下 Redis 连接池在晚高峰的等待队列长度。", "缓存连接池"],
    ["把灰度发布脚本的回滚阈值改成 5xx 超过 0.5% 自动止损。", "发布灰度方案"],
    ["整理一份本周慢查询 Top 5，先挑扫描行数最多的两条看。", "慢查询治理"],
    ["确认移动端抽屉关闭后焦点有没有回到触发按钮。", "无障碍与焦点"],
    ["把 staging 环境的 Webhook 测试回调改成只读沙箱地址。", "测试环境整理"],
    ["核实一下静态资源的 Cache-Control 头部是不是带了 immutable。", "首页首屏性能"],
    ["帮我比对 v1.3 和 main 的环境变量清单，别漏新必填项。", "v1.4 发布说明"],
    ["查一下后台任务超时后的清理日志，确认没有残留锁文件。", "后台任务巡检"],
    ["把订单导出接口的批次大小调到 500 行，再测一次内存峰值。", "订单分页测试"],
    ["确认暗色主题下分割线和次级文字的对比度都够清晰。", "暗色模式验收"],
    ["帮我列一下数据库迁移前需要提前通知的下游服务。", "旧回滚脚本处理"],
    ["核对证书自动续签任务的上一次执行记录和告警邮箱。", "测试环境证书续签"],
    ["看一下最近三天客户端 499 比例有没有跟 CDN 节点切换重合。", "接口监控告警"],
    ["把集成测试里的固定端口改成随机可用端口，避免并发撞车。", "测试稳定性"],
    ["顺手查一下依赖锁文件里有没有重复打包的 markdown 解析器。", "首页首屏性能"],
    ["整理一份新成员本地启动 devbox 的三步速查清单。", "开发文档整理"],
    ["验证一下游标分页在首条记录被删除时是否会漏下一行。", "游标排序评审"],
    ["把夜间定时巡检的结果汇总改成只报异常项，正常保持静默。", "发布清单提醒"],
    ["确认对象存储生命周期规则只清理 30 天前的临时导出包。", "存储成本巡检"],
    ["帮我复核一下登录令牌刷新窗口，避免手机休眠唤醒后掉线。", "鉴权稳定性"],
    ["查一下构建产物 gzip 体积变化，确认首屏脚本没超预算。", "首页首屏性能"],
    ["把周报里的关键里程碑按已上线和待验收两栏归拢一下。", "发布清单提醒"],
    ["复查一下订单取消状态在列表统计里是否需要单独标注。", "订单分页测试"],
    ["把压测报告里的 P50/P95/P99 表格补上样本量和机器规格。", "慢查询治理"],
  ].map(([text, topic], i) => ({
    id: "e" + (10 + i * 2),
    role: "user",
    thread: "chat:main",
    topic,
    text,
    at: ago(60 * (120 - i * 2.4)),
  }));
  const earlierEntries = [
    ...earlierTimelineSeed,
    { id: "e62", role: "user", thread: "chat:main", topic: "优惠券空值校验", text: "帮我查一下 shop-api 里优惠券接口 SCHEMA_AND_ID 校验报错的栈，看看是不是上周迁移改出来的。", at: ago(60 * 52) },
    { id: "e63", role: "collie", thread: "chat:main", topic: "优惠券空值校验", text: "查到了：`coupon_validator.go` 在空购物车时跳过了 `SCHEMA_AND_ID` 默认值填充，导致老客户端传空串时返回 400。已经在 `~/code/shop-api/internal/coupons/validator.go` 补上兜底并加了单测。", at: ago(60 * 51.8) },
    { id: "e64", role: "event", thread: "chat:main", tone: "done", ref: "coupon-fix", text: "coupon-fix 回报：已修复 SCHEMA_AND_ID 空值校验并补单测。", at: ago(60 * 51.5) },
    { id: "e68", role: "user", thread: "chat:main", topic: "订单分页测试", text: "结算页的缓存过期配置是不是要改名？顺便把压测基线跑一下。", at: ago(60 * 38) },
    { id: "e69", role: "collie", thread: "chat:main", topic: "订单分页测试", text: "对，`cart.ttl` 统一改成 `cart.expire_after`（兼容旧字段一个版本）。1020 并发压测跑完了，P99 从 142ms 降到 89ms，报告在 [压测看板](https://metrics.example.com/shop-api/run-1020) 可以直接看。", at: ago(60 * 37.5) },
    { id: "e74", role: "user", thread: "chat:main", topic: "首页首屏性能", text: "商品图片首屏加载有点慢，让 macbook 上的 Claude 改成懒加载试试。", at: ago(60 * 26) },
    { id: "e75", role: "collie", thread: "chat:main", topic: "首页首屏性能", text: "已经改好合入了：首屏大图保留高优先级，折叠区下方的商品卡片全部加上 `loading=\"lazy\"`，首屏体积少了约 30%。", at: ago(60 * 25.4) },
    { id: "e80", role: "user", thread: "chat:main", topic: "发布清单提醒", text: "明天早上提醒我看一下 v1.4 的发布清单。", at: ago(60 * 18) },
    { id: "e81", role: "collie", thread: "chat:main", topic: "发布清单提醒", text: "好，明早 09:00 提醒你。", at: ago(60 * 18) },
  ];
  const eOrderAsk = entry("user", "订单接口的分页测试偶尔会挂，帮我查一下。顺便把 v1.4 的发布说明写了。\n\n附件：\n/home/alex/.collie/uploads/20261215/a1b2c3-ci-failure.png\n/home/alex/.collie/uploads/20261215/d4e5f6-query-plan.png", { at: ago(15), topic: "订单分页测试" });
  const eParallelReply = entry("collie", "好，分两路并行：\n\n- **fix-flaky-test**（Codex · devbox）查 `TestOrdersPagination` 为什么偶发失败\n- **release-notes**（Claude · macbook）按 v1.3 以来的提交写发布说明\n\n有结果我再告诉你。", { at: ago(14.5), topic: "订单分页测试", claps: 2 });
  const eSpawnFix = entry("event", "派出 fix-flaky-test（codex · devbox）", { tone: "spawn", ref: "fix-flaky-test", at: ago(14) });
  const eSpawnRel = entry("event", "派出 release-notes（claude · macbook）", { tone: "spawn", ref: "release-notes", at: ago(14) });
  const eHomeAsk = entry("user", "另外首页首屏好像有点慢，有空看看。", { at: ago(7.2), topic: "首页首屏性能" });
  const eMigOpt = entry("collie", "顺便问一下，`shop-api/migrations` 整理完了（41 → 33 个文件），那 3 个从没在生产跑过的旧回滚脚本怎么处理？", { at: ago(6.5), topic: "旧回滚脚本处理", options: ["移到 archive 留档", "直接删掉"], pick: { state: "picked", text: "移到 archive 留档", at: ago(6.2) } });
  const eMigDone = entry("collie", "已将 3 个未上线回滚脚本移入 `migrations/archive/`，并验证空库一路升到最新 33 个脚本全绿。", { at: ago(6.1), topic: "旧回滚脚本处理", re: { entry: eMigOpt.id, who: "你选择了", text: "「移到 archive 留档」" } });
  const eRelEv = entry("event", "release-notes 回报：CHANGELOG 已更新：6 条改动，2 条需要注意的升级事项。", { tone: "done", ref: "release-notes", at: ago(6) });
  const eFixEv = entry("event", "fix-flaky-test 回报：已定位 TestOrdersPagination 偶发失败根因并补齐第二排序键与压测。", { tone: "done", ref: "fix-flaky-test", at: ago(5.8) });
  const eRelOpt = entry("collie", "发布说明写好了：6 条改动，其中 **配置项改名** 和 **Node 22 起步** 需要在升级说明里提醒。要我直接开 PR 吗？升级指南放在团队文档（https://docs.example.com/shop-web/upgrade-guide-v1-4#node-22，第 2 节）。详见 ~/code/shop-web/CHANGELOG.md\n\n顺带附上首页明暗主题验收宽截图与架构图：~/code/shop-web/docs/preview-dark.png 、~/code/shop-web/docs/preview-light.png 、~/code/shop-web/docs/architecture.svg\n\n分页测试那边还在跑，初步看是按 `created_at` 排序时同一秒内的订单顺序不稳定。首屏慢的事等它跑完我再派人看。", { at: ago(5.5), topic: "v1.4 发布说明", re: { entry: eRelEv.id, worker: "release-notes", who: "release-notes", text: "CHANGELOG 已更新：6 条改动，2 条需要注意的升级事项。" }, report_workers: [{ name: "release-notes", label: "写v1.4日志" }], options: ["直接开 PR", "我先看一眼改动", "先不用"] });
  const eFixReport = entry("collie", "**fix-flaky-test** 找到根因了：同一秒创建的订单只按 `created_at` 排序，顺序不稳定。已在 `~/code/shop-api/internal/orders/list.go:362-385` 补上 `id DESC` 作为第二排序键，对比上次 [压测基线](#e69) 后 P99 从 142ms 降至 28.5ms：\n\n```go\nconst listSQL = `\n\tSELECT id, user_id, status, total_cents, created_at\n\tFROM orders\n\tWHERE user_id = $1\n\tORDER BY created_at DESC, id DESC\n\tLIMIT $2 OFFSET $3`\n```\n\n200 轮压测对比图表：`~/code/shop-api/bench-pagination.html`，原始分位明细表：`~/code/shop-api/docs/orders-benchmark.csv`，全接口压测与索引复盘长报告已整理到 `~/code/shop-api/docs/perf-audit-v1.4.md`（含 8 列宽表，支持顶栏下载、复制原文或新标签宽屏阅读），压测看板见 `https://metrics.example.com/shop-api/run-1020`，暗色首屏基准图见 `~/code/shop-web/docs/preview-dark.png`。\n\n另外冷备归档路径 `hdfs://cluster-east/warehouse/shop_orders/dt=2026-12-15`、`/api/orders` 路由签名与本地复现命令 `go test -count=1 ./...` 均保持不变；顺带扫到已取消（`cancelled`）的订单目前仍计入列表页眉的 `total_count`，不确定前端是不是故意这样展示的，你空了看一眼。", { at: ago(2.5), topic: "订单分页测试", re: { entry: eParallelReply.id, who: "Collie", text: "好，分两路并行：fix-flaky-test 查 TestOrdersPagination 为什么偶发失败" }, report_workers: [{ name: "fix-flaky-test", label: "查分页单测" }], files: ["~/code/shop-api/bench-pagination.html", "~/code/shop-api/docs/orders-benchmark.csv"], claps: 5 });
  const eIdxWindow = entry("user", "先把 `orders` 复合索引的上线窗口排到今晚 23:00，用 `CONCURRENTLY` 建索引避免锁表。", { at: ago(2.0), topic: "订单分页测试", re: { entry: eFixReport.id, who: "Collie", text: "fix-flaky-test 找到根因了：同一秒创建的订单只按 created_at 排序，顺序不稳定。" } });
  const eIdxReply = entry("collie", "明白，已经按 `CREATE INDEX CONCURRENTLY` 整理进今晚 23:00 的变更单，建完自动跑一遍 200 轮翻页回归。", { at: ago(1.8), topic: "订单分页测试", re: { entry: eIdxWindow.id, who: "你", text: "先把 orders 复合索引的上线窗口排到今晚 23:00，用 CONCURRENTLY 建索引避免锁表。" } });
  const eKeepOldIdx = entry("user", "另外把旧的单列索引先留 3 天观察慢查询，确认 P99 稳在 30ms 内再下线。", { at: ago(1.4), topic: "订单分页测试", re: { entry: eFixReport.id, who: "Collie", text: "fix-flaky-test 找到根因了：同一秒创建的订单只按 created_at 排序，顺序不稳定。" } });
  const eHomeReply = entry("collie", `收到，[首屏反馈](#${eHomeAsk.id}) 先记下了；等分页变更落完，我会先量手机端 LCP 和资源瀑布图，再拆具体优化项。`, { at: ago(1.1), topic: "首页首屏性能", re: { entry: eHomeAsk.id, who: "你", text: "另外首页首屏好像有点慢，有空看看。" } });
  const eHomeConfirm = entry("user", "好，优先排查手机端首屏，桌面端目前体感还可以。", { at: ago(0.8), topic: "首页首屏性能", re: { entry: eHomeReply.id, who: "Collie", text: "收到，首页首屏慢的事先记下了；等分页变更落完，我会先量手机端 LCP 和资源瀑布图，再拆具体优化项。" } });
  const eCertCheck = entry("collie", "另外巡检扫到 1 项需你线下处理的待办：测试环境证书明天到期，空了在控制台点一下续签即可（办完直接点「已处理」，不用回复我）。", { at: ago(0.65), topic: "测试环境证书续签", check: true });
  const eExtReviewAsk = entry("user", "帮我看下这条评审建议，是不是和刚修的分页排序可以合并推进？", { at: ago(0.58), topic: "游标排序评审", source_label: "飞书 · 后端评审群", re: { who: "Maya", text: "shop-api #58 建议把分页游标从 created_at 换成 (created_at, id) 复合键并补边界页单测，避免并发写入漏页。" } });
  const eSpawnReview = entry("event", "派出 review-auth（codex · devbox）", { tone: "spawn", ref: "review-auth", at: ago(0.55) });
  const eReviewOpt = entry("collie", `shop-api #58 的游标排序评审需要你拍板：沿用 [分页根因修复](#${eFixReport.id}) 的 \`(created_at, id)\` 复合键并补边界页单测，我倾向直接按建议改。要怎么处理？`, { at: ago(0.45), topic: "游标排序评审", options: ["按建议改", "保持现状"] });
  const eSpawnUx = entry("event", "派出 ux-polish（claude · macbook）", { tone: "spawn", ref: "ux-polish", at: ago(0.3) });
  const demoPeerOutEv = entry("event", "已发知会给 Sam 的 Collie：订单分页复合索引已排在今晚 23:00 上线窗口", { tone: "done", ref: "peer:sam:orders-index-window", at: ago(0.22) });
  const demoPeerAckEv = entry("event", "Sam 的 Collie 回执：收到，今晚发布前我会同步切到新索引监控看板", { tone: "info", ref: "peer:sam:orders-index-window", at: ago(0.18) });
  const eUxEv = entry("event", "ux-polish 回报：胶囊三短语已改为极淡描边居中样式，明暗与 390/1440 截图全绿。", { tone: "done", ref: "ux-polish", at: ago(0.15) });
  const entries = [
    eOrderAsk, eParallelReply, eSpawnFix, eSpawnRel, eHomeAsk,
    eMigOpt, eMigDone, eRelEv, eFixEv, eRelOpt, eFixReport,
    eIdxWindow, eIdxReply, eKeepOldIdx, eHomeReply, eHomeConfirm,
    eCertCheck, eExtReviewAsk, eSpawnReview, eReviewOpt, eSpawnUx,
    demoPeerOutEv, demoPeerAckEv, eUxEv,
  ];
  const pinnedIds = [eParallelReply.id, eHomeAsk.id, eFixReport.id, eIdxWindow.id, eIdxReply.id, eHomeConfirm.id];
  const pinnedTopics = [];
  const pendingSummary = (t) => String(t || "").replace(/```[\s\S]*?```/g, " ").replace(/\[image:[^\]]+\]/g, " ")
    .replace(/\[([^\]\n]+)\]\([^)\n]+\)/g, "$1").split("\n")
    .map((l) => l.replace(/^\s*(?:>\s*)?\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*/i, "").replace(/^\s*(?:[#>*•\-]+|\d+[.)])\s+/, "").replace(/^\s*\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*/i, "").replace(/\*\*|__|`/g, "").trim())
    .filter(Boolean).join(" ").slice(0, 120);
  function computePending() {
    const all = [...earlierEntries, ...entries];
    const out = [];
    const seen = new Set();
    for (let i = 0; i < all.length; i++) {
      const e = all[i];
      if (e.role !== "collie" || (!e.options?.length && !e.check) || dismissed.has(e.id) || e.pick) continue;
      let resolved = false;
      const chain = new Set([e.id]);
      for (let j = i + 1; j < all.length; j++) {
        const next = all[j];
        const reId = next.re?.entry || "";
        if (next.role === "user") {
          if (reId && chain.has(reId)) { resolved = true; break; }
        } else if (next.role === "collie" && reId && chain.has(reId)) {
          chain.add(next.id);
        }
      }
      if (!resolved) {
        seen.add(e.id);
        out.push({ id: e.id, at: e.at, summary: pendingSummary(e.text), kind: e.options?.length ? "opt" : "check", ...(e.options?.length ? { options: e.options } : {}), ...(e.check ? { check: true } : {}) });
      }
    }
    const rank = (p) => (p.kind === "opt" ? 0 : 1);
    out.sort((a, b) => rank(a) - rank(b) || (+new Date(b.at) - +new Date(a.at)));
    return out;
  }
  function computePinned() {
    const all = [...earlierEntries, ...entries];
    const out = [];
    for (let i = pinnedIds.length - 1; i >= 0; i--) {
      const id = pinnedIds[i];
      const e = all.find((x) => x.id === id && (x.role === "collie" || x.role === "user"));
      if (!e) continue;
      out.push({ id: e.id, at: e.at, summary: pendingSummary(e.text), role: e.role, ...(e.topic ? { topic: e.topic } : {}) });
    }
    return out;
  }
  let routerRun = { kind: "claude", model: "sonnet", effort: "", args: "", ask_permissions: false };
  let routerHandover = false;
  const routerSig = (s) => ({
    kind: s.router_kind === "antigravity" ? "agy" : s.router_kind === "oh-my-pi" ? "omp" : (s.router_kind || "claude"),
    model: s.router_model || "",
    effort: s.router_effort || "",
    args: (s.router_args || []).join(" "),
    ask_permissions: !!s.ask_permissions,
  });
  const routerPending = () => {
    const cur = routerSig(settings.settings);
    return cur.kind !== routerRun.kind || cur.model !== routerRun.model || cur.effort !== routerRun.effort || cur.args !== routerRun.args || cur.ask_permissions !== routerRun.ask_permissions;
  };
  const demoTopicSeeds = [
    { ids: [eOrderAsk.id, eParallelReply.id, eFixReport.id, eIdxWindow.id, eIdxReply.id, eKeepOldIdx.id],
      title: "订单分页测试", workers: ["fix-flaky-test"], progress: { task_id: "v1.4-release", done: 2, doing: 1, total: 4 } },
    { ids: [eHomeAsk.id, eHomeReply.id, eHomeConfirm.id], title: "首页首屏性能" },
    { ids: [eRelOpt.id], title: "v1.4 发布说明", workers: ["release-notes"] },
    { ids: [eMigOpt.id, eMigDone.id], title: "旧回滚脚本处理" },
    { ids: [eCertCheck.id], title: "测试环境证书续签" },
    { ids: [eExtReviewAsk.id, eReviewOpt.id],
      title: "游标排序评审", workers: ["review-auth"] },
    { ids: ["e80", "e81"], title: "发布清单提醒" },
  ];
  {
    const byId = new Map([...earlierEntries, ...entries].map((e) => [e.id, e]));
    for (const seed of demoTopicSeeds) {
      for (const id of seed.ids) {
        const msg = byId.get(id);
        if (msg && msg.role === "user" && !msg.topic) msg.topic = seed.title;
      }
    }
  }
  function demoTopics(pending) {
    const messages = new Map([...earlierEntries, ...entries].filter((e) => e.role !== "event").map((e) => [e.id, e]));
    return demoTopicSeeds.flatMap(({ ids, title, workers: names = [], progress }) => {
      const list = ids.map((id) => messages.get(id)).filter(Boolean);
      if (!list.length) return [];
      const root = list[0];
      const latest = list.at(-1);
      const decision = pending.find((p) => ids.includes(p.id));
      const active = workers.filter((w) => names.includes(w.name) && !w.ended
        && ["working", "starting", "waiting", "retrying", "blocked", "error"].includes(w.status));
      return [{
        root_id: root.id, latest_id: latest.id, latest_at: latest.at, latest_role: latest.role,
        topic: title, title, preview: pendingSummary(latest.text),
        total_count: list.length, reply_count: list.length - 1, entry_ids: list.map((e) => e.id),
        parent_ids: Object.fromEntries(list.filter((e) => messages.has(e.re?.entry)).map((e) => [e.id, e.re.entry])),
        workers: names, worker_links: Object.fromEntries(names.map((name) => [name, { entry_id: latest.id, owns: true, topic_match: true }])),
        active_workers: active.map((w) => w.name), stuck: active.some((w) => w.status === "blocked" || w.status === "error"),
        pinned: pinnedTopics.includes(title),
        unread: latest.role === "collie" && Number(latest.id.slice(1)) > Number(lastReadEntryId?.slice(1) || 0),
        ...(decision ? { pending_ids: [decision.id], pending_kind: decision.kind, focus_id: decision.id } : {}),
        ...(progress ? { progress } : {}),
      }];
    });
  }
  function addDemoTopicEntry(message, parent = "", worker = "") {
    let topic = demoTopicSeeds.find((row) => row.ids.includes(parent));
    if (!topic) {
      topic = { ids: [], title: pendingSummary(message.text).slice(0, 64) };
      demoTopicSeeds.push(topic);
    }
    topic.ids.push(message.id);
    if (worker) (topic.workers ||= []).push(worker);
  }
  const sup = (pending = computePending()) => ({
    router: { alive: true, status: routerStatus, pane_id: "w1:p1", kind: routerRun.kind, context: 23, rotate_at: 70, model: routerRun.model, effort: routerRun.effort, pending: routerPending(), handover: routerHandover },
    entries, pending, topics: demoTopics(pending), pinned: computePinned(), pinned_topics: [...pinnedTopics], ...(lastReadEntryId ? { last_read_entry_id: lastReadEntryId } : {}), workers, queued: 0, queued_router: 0, paused: !!settings.settings.paused, earlier: true,
    delegate_decision: { enabled: settings.settings.delegate_decision_enabled !== false, ...(settings.settings.delegate_decision_label ? { label: settings.settings.delegate_decision_label } : {}) },
    ui_prefs: demoUIPrefsView(),
    follow: { next: new Date(new Date().setHours(33, 0, 0, 0)).toISOString(), next_text: isEn() ? "Re-check dark mode regression tests on homepage" : "复查首页暗色模式的回归测试" }, // a check-again tomorrow 09:00
    timers_count: timers.filter((t) => t.enabled).length,
    integrations_summary: {
      connected: [demoFeishu, demoGitHub, demoGitCLI].filter((x) => x.enabled && x.health.state === "connected").length,
      error: [demoFeishu, demoGitHub, demoGitCLI].filter((x) => x.enabled && x.health.state === "error").length,
      total: 3,
    },
    peers_summary: {
      total: demoPeers.length,
      active: demoPeers.filter((x) => x.status === "active").length,
      online: demoPeers.filter((x) => x.status === "active").length,
      paused: demoPeers.filter((x) => x.status === "paused").length,
      pending_incoming: demoPeers.filter((x) => x.status === "pending_incoming").length,
      pending_outgoing: demoPeers.filter((x) => x.status === "pending_outgoing").length,
      enabled: demoPeersEnabled,
    },
    plugins_summary: {
      total: demoPlugins.length,
      running: demoPlugins.filter((x) => x.state === "connected").length,
      stopped: demoPlugins.filter((x) => x.state !== "connected" && x.state !== "error").length,
      error: demoPlugins.filter((x) => x.state === "error").length,
      update_available: demoPlugins.filter((x) => !x.readonly && x.update_available).length,
      safe_auto_update: !!settings.settings.plugin_safe_auto_update,
    },
  });
  let demoPeersEnabled = true;
  let demoPeerHubName = "Alex 的 Collie";
  let demoPeerHubBio = "帮你放牧一群 Agent 的边牧｜盯进度、收结论，只把关键决策端给你";
  let demoPeerCardCode = "DEMO2026CARD";
  const demoPeerHubID = "hub_4c8e91a2d301";
  // Local Collie identity (defaults to Collie's native name & monochrome line
  // mark; POST /api/identity below still allows customizing nickname/avatar
  // with the same view shape and error codes as the real hub).
  const demoIdentity = {
    name: "Collie",
    assistant_name: "",
    assistant_avatar: "",
    default_name: "Collie",
    max_name_runes: 32,
    max_avatar_bytes: 65536,
  };
  const demoIdentityView = () => ({
    name: demoIdentity.name,
    assistant_name: demoIdentity.assistant_name,
    assistant_avatar: demoIdentity.assistant_avatar,
    default_name: demoIdentity.default_name,
    max_name_runes: demoIdentity.max_name_runes,
    max_avatar_bytes: demoIdentity.max_avatar_bytes,
  });
  const demoAvatarDataRe = /^data:image\/(?:png|jpeg|webp);base64,[A-Za-z0-9+/]+={0,2}$/;
  const demoAvatarFixtureRe = /^avatars\/[A-Za-z0-9._-]+\.(?:png|jpe?g|webp)$/i;
  const demoValidCoats = new Set(["border-collie", "shiba", "husky", "russian-blue", "ragdoll", "black-cat"]);
  const demoValidPhrasePacks = new Set(["collie", "minimal", "neko", "anime", "worker", "custom"]);
  const demoUIPrefsAllowedKeys = new Set(["coat", "phrase_pack", "phrase_custom", "delegate_decision_enabled", "delegate_decision_label", "composer_dispatch_bar_enabled", "reset"]);
  const demoCleanDelegateLabel = (raw) => String(raw ?? "")
    .replace(/[\r\n\t]+/g, " ")
    .replace(/[\u0000-\u001F\u007F-\u009F\u200B-\u200F\u202A-\u202E\u2066-\u2069\uFEFF]+/g, "")
    .replace(/\s+/g, " ")
    .trim();
  const demoCleanPhraseCustom = (raw) => {
    const out = [];
    for (const line of String(raw ?? "").split(/\r\n|\r|\n/)) {
      const cleaned = line
        .replace(/[\u0000-\u001F\u007F]/g, " ")
        .replace(/[\u0080-\u009F\u200B-\u200F\u202A-\u202E\u2066-\u2069\uFEFF]+/g, "")
        .trim();
      if (!cleaned) continue;
      const chars = Array.from(cleaned);
      const cut = chars.length > 48 ? chars.slice(0, 48).join("").trim() : cleaned;
      if (cut) out.push(cut);
      if (out.length >= 60) break;
    }
    return out.join("\n");
  };
  const demoReadLocalPref = (k, def) => {
    try {
      const v = localStorage.getItem("collie." + k);
      return v == null ? def : JSON.parse(v);
    } catch { return def; }
  };
  const demoUIPrefs = {
    coat: demoValidCoats.has(demoReadLocalPref("coat", "border-collie")) ? demoReadLocalPref("coat", "border-collie") : "border-collie",
    phrase_pack: demoValidPhrasePacks.has(demoReadLocalPref("phrasePack", "collie")) ? demoReadLocalPref("phrasePack", "collie") : "collie",
    phrase_custom: demoCleanPhraseCustom(demoReadLocalPref("phraseCustom", "")),
    delegate_decision_enabled: demoReadLocalPref("delegateDecisionEnabled", true) !== false,
    delegate_decision_label: demoCleanDelegateLabel(demoReadLocalPref("delegateDecisionLabel", "")).slice(0, 24),
    composer_dispatch_bar_enabled: demoReadLocalPref("composerDispatchBarEnabled", false) === true,
    updated_at: 0,
  };
  const demoUIPrefsView = () => ({
    coat: demoUIPrefs.coat,
    phrase_pack: demoUIPrefs.phrase_pack,
    phrase_custom: demoUIPrefs.phrase_custom,
    delegate_decision_enabled: demoUIPrefs.delegate_decision_enabled,
    delegate_decision_label: demoUIPrefs.delegate_decision_label,
    composer_dispatch_bar_enabled: demoUIPrefs.composer_dispatch_bar_enabled,
    updated_at: demoUIPrefs.updated_at,
  });
  const demoPeers = [
    {
      id: "sam",
      hub_id: "hub_9f2a4c8e1d7b",
      name: "Sam 的 Collie",
      avatar: "avatars/pine.png",
      note: "擅长把复杂系统讲清楚，偏好结论先行",
      addrs: ["http://192.168.1.42:7788"],
      primary_addr: "http://192.168.1.42:7788",
      mode: "advise",
      status: "active",
      auto_approve_send: true,
      protocol_ver: 2,
      today_count: 2,
      last_ok_at: ago(4),
      last_active_at: ago(6),
      created_at: ago(60 * 24 * 3),
      updated_at: ago(6),
    },
    {
      id: "lin",
      hub_id: "hub_3b7e1d5c8a20",
      name: "Lin 的 Collie",
      avatar: "avatars/plum.png",
      note: "",
      addrs: ["http://192.168.1.58:7788"],
      primary_addr: "http://192.168.1.58:7788",
      mode: "notify",
      status: "active",
      protocol_ver: 2,
      today_count: 1,
      last_ok_at: ago(18),
      last_active_at: ago(28),
      created_at: ago(60 * 24 * 2),
      updated_at: ago(28),
    },
    {
      id: "zhou",
      hub_id: "hub_6e1c9a47b0d3",
      name: "周远的 Collie",
      avatar: "avatars/terracotta.png",
      note: "线上问题找我，Go / 分布式 / 可观测",
      addrs: ["http://192.168.1.77:7788"],
      primary_addr: "http://192.168.1.77:7788",
      mode: "advise",
      status: "pending_incoming",
      protocol_ver: 2,
      today_count: 0,
      last_ok_at: null,
      last_active_at: ago(12),
      created_at: ago(12),
      updated_at: ago(12),
    },
  ];
  const demoPeerBlocklist = [];
  const demoCircles = [
    {
      id: "release-sync",
      name: "Release Sync",
      topic: "orders-index-window",
      member_ids: ["sam", "lin"],
      created_at: ago(60 * 24),
      updated_at: ago(15),
    },
  ];
  function buildDemoCircleViews() {
    return demoCircles.map((c) => {
      const members = (c.member_ids || []).map((mid) => {
        const p = demoPeers.find((x) => x.id === mid);
        return p
          ? { id: p.id, hub_id: p.hub_id, name: p.name, status: p.status, link_mode: p.link_mode || "direct", pull_online: !!p.pull_online, auto_approve_send: !!p.auto_approve_send }
          : { id: mid, name: mid, status: "missing" };
      });
      const activeCount = members.filter((m) => m.status === "active").length;
      return {
        ...c,
        note: [c.topic ? `#${c.topic}` : "", `${members.length} 位成员`].filter(Boolean).join(" · "),
        members,
        member_count: members.length,
        active_count: activeCount,
      };
    });
  }
  const demoBroadcasts = {
    bc_demo_orders_v2: {
      broadcast_id: "bc_demo_orders_v2",
      circle_id: "release-sync",
      circle_name: "Release Sync",
      topic_id: "orders-index-window",
      kind: "fyi",
      subject: "订单分页复合索引今晚 23:00 切流",
      body: "orders 表复合索引 (created_at, id) 今晚 23:00 上线，旧单列索引保留 3 天；接口字段无破坏性变更。",
      reply_policy: "sender_only",
      audience_count: 2,
      delivered_count: 1,
      queued_count: 0,
      failed_count: 1,
      retryable: true,
      created_at: ago(10),
      recipients: [
        { peer_id: "sam", hub_id: "hub_9f2a4c8e1d7b", peer_name: "Sam 的 Collie", msg_id: "pm_bc_sam_1", status: "delivered", link_mode: "direct" },
        { peer_id: "lin", hub_id: "hub_3b7e1d5c8a20", peer_name: "Lin 的 Collie", msg_id: "pm_bc_lin_1", status: "failed", link_mode: "direct", error: "连接超时" },
      ],
    },
  };
  // Newest-first correspondence records per demo pal (mirrors GET /api/super/peers/{id}/messages).
  const demoPeerMessages = {
    sam: [
      {
        msg_id: "pm_sam_05",
        peer_id: "sam",
        topic_id: "orders-index-window",
        thread: "peer:sam:orders-index-window",
        direction: "in",
        kind: "ack",
        subject: "收到，今晚发布前我会同步切到新索引监控看板",
        title: "收到，今晚发布前我会同步切到新索引监控看板",
        body: "收到，今晚发布前我会同步切到新索引监控看板",
        in_reply_to: "pm_sam_04",
        entry_id: demoPeerAckEv.id,
        status: "received",
        hop: 1,
        created_at: demoPeerAckEv.at,
      },
      {
        msg_id: "pm_sam_04",
        peer_id: "sam",
        topic_id: "orders-index-window",
        thread: "peer:sam:orders-index-window",
        direction: "out",
        kind: "fyi",
        subject: "订单分页复合索引已排在今晚 23:00 上线窗口",
        title: "订单分页复合索引已排在今晚 23:00 上线窗口",
        body: "shop-api 的 orders 复合索引 (created_at, id) 已排在今晚 23:00 用 CONCURRENTLY 建索引，旧单列索引保留 3 天观察慢查询，上线期间接口签名无变化。",
        entry_id: demoPeerOutEv.id,
        status: "delivered",
        hop: 0,
        created_at: demoPeerOutEv.at,
      },
      {
        msg_id: "pm_sam_03",
        peer_id: "sam",
        topic_id: "orders-pagination-check",
        thread: "peer:sam:orders-pagination-check",
        direction: "in",
        kind: "reply",
        subject: "查了下游结算服务，确实依赖稳定翻页顺序",
        title: "查了下游结算服务，确实依赖稳定翻页顺序",
        body: "刚核对完下游结算批处理：确实只认 cursor 不做二次去重，加上 id DESC 第二排序键后可以完全消掉跨页重复拉取。压测通过后知会我一声就行。",
        in_reply_to: "pm_sam_02",
        status: "received",
        hop: 1,
        created_at: ago(58),
      },
      {
        msg_id: "pm_sam_02",
        peer_id: "sam",
        topic_id: "orders-pagination-check",
        thread: "peer:sam:orders-pagination-check",
        direction: "out",
        kind: "ask",
        subject: "确认下游是否依赖 /api/orders 同一秒排序稳定",
        title: "确认下游是否依赖 /api/orders 同一秒排序稳定",
        body: "我们准备给 /api/orders 补上 id DESC 作为第二排序键，麻烦帮忙看下结算服务那边有没有硬编码单列 cursor 假设？",
        status: "delivered",
        hop: 0,
        created_at: ago(72),
      },
      {
        msg_id: "pm_sam_01",
        peer_id: "sam",
        topic_id: "v1-4-upgrade-doc",
        thread: "peer:sam:v1-4-upgrade-doc",
        direction: "in",
        kind: "fyi",
        subject: "v1.4 升级说明里已补充 Node 22 要求",
        title: "v1.4 升级说明里已补充 Node 22 要求",
        body: "我这边已把 Node 22 最低版本和环境变量变更同步进团队升级文档第 2 节，发版前不需要再额外补一份说明。",
        status: "received",
        hop: 0,
        created_at: ago(60 * 26),
      },
    ],
    lin: [
      {
        msg_id: "pm_lin_01",
        peer_id: "lin",
        topic_id: "homepage-lcp",
        thread: "peer:lin:homepage-lcp",
        direction: "in",
        kind: "fyi",
        subject: "移动端首页首屏图片已切懒加载",
        title: "移动端首页首屏图片已切懒加载",
        body: "首屏下方卡片已经全部加上懒加载，今天下午的灰度里 LCP 下降了约 280ms，等今晚发完再汇总一份对比。",
        status: "received",
        hop: 0,
        created_at: ago(32),
      },
    ],
  };
  const demoFeishu = {
    kind: "feishu",
    name: "飞书机器人",
    subtitle: "长连接双向对话 · 零公网门槛",
    description: "在飞书私信或群里 @Collie 直接派活，回复与选项按钮自动同步，点一下就能拍板。",
    enabled: true,
    configured: true,
    secret_set: true,
    config: {
      region: "cn",
      app_id: "cli_demo84f00009f21",
      allow_open_ids: ["ou_demo9a2f7c10"],
      allow_open_id: "ou_demo9a2f7c10",
      feedback_chat_ids: ["oc_demo7c3e91a2"],
      feedback_chat_id: "oc_demo7c3e91a2",
      group_mention_only: true,
      feedback_thread_follow_up: false,
      instant_chat_sync: true,
    },
    health: {
      state: "connected",
      detail: "长连接在线",
      last_ok_at: ago(3),
      last_active_at: ago(3),
      today_count: 6,
    },
    extra: {
      pairing: { active: false },
      bot_name: "Alex的边牧 · Collie",
      onboard_presets: {
        owner_name: "Alex",
        default_name: "Alex的边牧 · Collie",
        name_template: "{user}的边牧 · Collie",
        fallback_name: "我的边牧 · Collie",
        default_desc: "帮你放牧一群 Agent 的边牧｜盯进度、收结论、只把关键决策端给你 · https://lihuanyu0w0.github.io/collie/",
        homepage_url: "https://lihuanyu0w0.github.io/collie/",
        default_avatar: "cobalt",
        limits: {
          cn: { name_min: 2, name_max: 32, desc_max: 120 },
          intl: { name_min: 2, name_max: 64, desc_max: 240 },
        },
        avatars: [
          { id: "cobalt", label: "钴蓝领巾", color: "#1d4ed8", preview: "avatars/cobalt.png", url: "https://lihuanyu0w0.github.io/collie/avatars/cobalt.png" },
          { id: "terracotta", label: "赤陶领巾", color: "#c2410c", preview: "avatars/terracotta.png", url: "https://lihuanyu0w0.github.io/collie/avatars/terracotta.png" },
          { id: "pine", label: "松绿领巾", color: "#15803d", preview: "avatars/pine.png", url: "https://lihuanyu0w0.github.io/collie/avatars/pine.png" },
          { id: "plum", label: "梅紫领巾", color: "#7e22ce", preview: "avatars/plum.png", url: "https://lihuanyu0w0.github.io/collie/avatars/plum.png" },
        ],
      },
    },
  };
  let demoFeishuOnboard = null;
  const demoGitHub = {
    kind: "github",
    name: "GitHub",
    subtitle: "PR · Issue · CI 主动追踪",
    description: "零公网增量拉取关注仓库与 @我 的动态，支持只提醒、自动调研出建议，或交给负责该 PR 的 Agent。",
    enabled: true,
    configured: true,
    secret_set: false,
    config: {
      auth_mode: "gh",
      watch_mentions: true,
      repos: ["example-dev/collie", "example-dev/shop-api"],
      events: { pr: true, issue: true, ci: true },
      handle_mode: "advise",
      configured: true,
    },
    health: {
      state: "connected",
      detail: "已连通 · @alex",
      last_ok_at: ago(5),
      last_active_at: ago(12),
      today_count: 4,
    },
    extra: { engine: "gitforge", term_pr: "PR", supports_gh: true, supports_pat: true, user: "alex" },
  };
  const demoGitCLI = {
    kind: "git-cli",
    name: "自建 Git CLI",
    subtitle: "MR 评审 · 评论 @我 · CI 追踪",
    description: "通过 ~/.collie/providers/*.json 可插拔声明式 CLI 适配器复用本机登录态，免公网追踪 MR 评审与失败检查。",
    enabled: false,
    configured: false,
    secret_set: false,
    config: {
      auth_mode: "cli",
      watch_mentions: true,
      repos: ["team-core/service-api"],
      events: { mr: true, mention: true, ci: true },
      handle_mode: "advise",
      configured: false,
    },
    health: {
      state: "unconfigured",
      today_count: 0,
    },
    extra: {
      engine: "gitforge",
      term_pr: "MR",
      provider_type: "cli",
      cli_label: "git-forge-cli",
      provider_path: "~/.collie/providers/git-cli.json",
    },
  };
  let demoPlugins = [
    {
      id: "custom-chat-bridge",
      name: "Custom Chat Bridge",
      subtitle: "只读消息轮询 · 转发至主会话",
      description: "通过本机已登录会话轮询外部聊天频道，命中前缀指令后附带前文上下文转发至 Collie 主会话。",
      kind: "service",
      version: "0.4.2",
      latest_version: "0.5.0",
      update_available: true,
      icon: "chat",
      enabled: true,
      state: "connected",
      raw_state: "running",
      summary: "PID 41820 · 运行 3d",
      error: "",
      install_dir: "~/.collie/plugins/custom-chat-bridge",
      source: "https://github.com/example/custom-chat-bridge.git (main@8f3a19c)",
      manager: "systemd --user (collie-custom-chat-bridge.service)",
      config_path: "~/.collie/plugins/custom-chat-bridge/config.json",
      log_source: "journalctl --user -u collie-custom-chat-bridge.service",
      capabilities: { start: true, stop: true, restart: true, check: true, logs: true, config: true, update: true, uninstall: true, toggle: true },
      config_schema: [
        { key: "trigger_prefixes", label: "触发前缀", type: "string_list", default: ["/collie", "/c"], help: "仅命中前缀且满足词边界的消息才入站" },
        { key: "poll_interval_sec", label: "轮询间隔（秒）", type: "number", default: 3, min: 1, max: 120 },
        { key: "allow_self_only", label: "仅响应本人消息", type: "boolean", default: true },
        { key: "delivery_mode", label: "投递方式", type: "select", default: "super_say", options: [{ value: "super_say", label: "主会话直达（推荐）" }, { value: "webhook", label: "仅写入收件箱 Webhook" }] },
        { key: "webhook_secret", label: "回调签名密钥", type: "secret", env: "CHAT_BRIDGE_SECRET", help: "保存在 ~/.collie/secrets.json (0600)，界面永不回显明文" },
      ],
      _config: { trigger_prefixes: ["/collie", "/c"], poll_interval_sec: 3, allow_self_only: true, delivery_mode: "super_say" },
      _secretSet: { webhook_secret: true },
      _logs: [
        "2026-12-01 17:38:04 INFO  bridge ready · pid=41820 · mode=super_say · secret=[REDACTED]",
        "2026-12-01 17:39:11 INFO  poll ok · channels=6 · matched=0 · elapsed=142ms",
        "2026-12-01 17:40:02 INFO  hit prefix='/c' channel='dev-ops' -> delivered /api/super/say (200)",
      ],
    },
    {
      id: "self-hosted-git",
      name: "Self-Hosted Git",
      subtitle: "PR 评审 · 评论 @我 · CI 追踪",
      description: "复用本机 self-git CLI 登录态，定时增量拉取待评审变更、评论提及与失败流水线。",
      kind: "provider",
      version: "1.1.0",
      icon: "git",
      enabled: true,
      state: "connected",
      raw_state: "ready",
      summary: "1 分钟前拉取 · 2 个仓库",
      error: "",
      install_dir: "~/.collie/plugins/self-hosted-git",
      source: "~/dev/collie-self-hosted-git (symlink)",
      manager: "CLIProvider (provider.json)",
      config_path: "~/.collie/plugins/self-hosted-git/config.json",
      log_source: "~/.collie/plugins/self-hosted-git/sync.log",
      web_proxy_url: "/plugins/self-hosted-git/",
      message_actions: [
        {
          id: "checks",
          title: "Review checks",
          title_zh: "评审检查",
          icon: "git",
          scope: "topic",
          path: "/checks",
          summary: true,
        },
      ],
      capabilities: { start: false, stop: false, restart: false, check: true, logs: true, config: true, update: true, uninstall: true, toggle: true },
      config_schema: [
        { key: "repos", label: "关注仓库", type: "string_list", default: ["team/backend-core", "team/web-console"] },
        { key: "poll_interval", label: "轮询周期（秒）", type: "number", default: 60, min: 15, max: 600 },
        { key: "api_token", label: "个人访问令牌（可选）", type: "secret", env: "SELF_GIT_TOKEN" },
      ],
      _config: { repos: ["team/backend-core", "team/web-console"], poll_interval: 60 },
      _secretSet: { api_token: false },
      _logs: [
        "2026-12-01 17:37:00 INFO  auth probe ok · user=alex · cli=self-git v2.4.1",
        "2026-12-01 17:40:00 INFO  poll repos=2 · new_events=1 -> queued candidate",
      ],
    },
  ];
  const demoPluginView = (x) => {
    const { _config, _secretSet, _logs, ...pub } = x;
    return pub;
  };
  let demoPluginPreviewMap = new Map();
  let routerStatus = "idle";

  // Conversations, by pane. Tool steps read as one quiet line in the app.
  const tool = (name, input, output, error, extra) => ({ kind: "tool", name, input, output, error, ...(extra || {}) });
  const chats = {
    "w2:p1@macbook": [
      { kind: "user", text: "[image:~/.collie/images/0d3a9e5c71b2f4e8a6c1.png]\n首页加一个暗色模式：跟随系统，右上角可以手动切换，记住用户的选择。参考这张图的配色。" },
      { kind: "assistant", text: "先看看现在的样式是怎么组织的。" },
      tool("Read", "src/styles/theme.css", "48 lines"),
      tool("Grep", "color: #", "src/components/Header.tsx:12\nsrc/components/Card.tsx:31\nsrc/pages/Home.tsx:77"),
      tool("Read", "src/components/Header.tsx", "64 lines"),
      { kind: "assistant", text: "颜色大多已经走 CSS 变量，只有三处写死了。计划：\n\n1. `theme.css` 里补一套 `[data-theme=dark]` 变量，并在 `prefers-color-scheme: dark` 下默认启用\n2. 三处硬编码颜色改成变量\n3. Header 加一个切换按钮，选择存进 `localStorage`" },
      tool("Edit", "src/styles/theme.css", "+31 −2"),
      tool("Edit", "src/components/Card.tsx", "+1 −1"),
      tool("Edit", "src/pages/Home.tsx", "+2 −2"),
    ],
    "w3:p1": [
      { kind: "user", turn_id: "turn-w3-1", text: "/orders?page=N 在最后一页会多返回一条重复记录，修一下并补测试。" },
      { kind: "thought", turn_id: "turn-w3-1", step_id: "w3-th1", summary: "检查分页 offset 计算与跨页边界测试", duration_ms: 2100, text: "先阅读 `internal/orders/list.go` 里的分页 offset 推导逻辑，确认 `page` 是从 0 还是从 1 开始计数，再补一条跨页去重单测。" },
      tool("Read", "internal/orders/list.go", "112 lines", false, { turn_id: "turn-w3-1", step_id: "w3-t1", category: "read", duration_ms: 220 }),
      tool("Read", "internal/orders/list_test.go", "86 lines", false, { turn_id: "turn-w3-1", step_id: "w3-t2", category: "read", duration_ms: 190 }),
      { kind: "assistant", turn_id: "turn-w3-1", phase: "interim", text: "找到了：`offset` 用的是 `page * size`，但 `page` 从 1 开始，最后一页会和前一页重叠一条。改成 `(page-1) * size`，再加一个跨页不重复的测试。" },
      tool("Edit", "internal/orders/list.go", "+3 −1", false, {
        turn_id: "turn-w3-1", step_id: "w3-t3", category: "edit", duration_ms: 640,
        diff_stat: { added: 3, removed: 1 },
        diff: "@@ -34,4 +34,6 @@ func calcOffset(page, size int) int {\n-  return page * size\n+  if page <= 1 {\n+    return 0\n+  }\n+  return (page - 1) * size\n }",
      }),
      tool("Edit", "internal/orders/list_test.go", "+24", false, {
        turn_id: "turn-w3-1", step_id: "w3-t4", category: "edit", duration_ms: 520,
        diff_stat: { added: 24, removed: 0 },
      }),
      tool("Bash", "go test ./internal/orders/...", "ok  shop-api/internal/orders  0.41s", false, { turn_id: "turn-w3-1", step_id: "w3-t5", category: "command", duration_ms: 1850 }),
      { kind: "assistant", turn_id: "turn-w3-1", phase: "final", text: "改好了，跨页去重测试全部通过。" },
    ],
    "w4:p1": [
      { kind: "user", turn_id: "turn-w4-1", text: "migrations/ 里有不少重复和废弃的脚本，整理一下，保证从空库能一路升到最新。" },
      { kind: "thought", turn_id: "turn-w4-1", step_id: "w4-th1", summary: "派出研究子代理梳理重复索引与废弃回滚文件", duration_ms: 1800, text: "`migrations/` 文件较多，先派一个只读 `research` 子代理扫描重复建索引与从未执行过的回滚脚本，再合并验证空库迁移。" },
      tool("invoke_subagent", "扫描 migrations/ 目录下所有 SQL 脚本，找出重复加索引和未执行过的回滚文件。", 'Created the following subagent:\n{\n  "conversationId": "a84f2c19-9012-4e7b-b3d1-0123456789ab",\n  "subagentDescriptor": {\n    "typeName": "research",\n    "role": "Migration Auditor"\n  }\n}', false, {
        turn_id: "turn-w4-1", step_id: "w4-t1", category: "subagent", duration_ms: 6200,
        subagent: {
          type: "research",
          role: "Migration Auditor",
          prompt: "扫描 migrations/ 目录下所有 SQL 脚本，找出重复加索引和未执行过的回滚文件。\n\n输出：\n1. 可合并的重复索引脚本分组\n2. 从未上线过的废弃回滚脚本\n3. 合并后的依赖顺序校验建议",
          id: "a84f2c19-9012-4e7b-b3d1-0123456789ab",
        },
      }),
      tool("update_steps", "3/3 · 全部完成", "OK", false, {
        turn_id: "turn-w4-1", step_id: "w4-t2", duration_ms: 140,
        detail: "[x] 扫描并分组重复索引脚本\n[x] 清理废弃回滚文件并验证空库迁移\n[x] 补充 migrations/README.md 规范",
      }),
      tool("Bash", "make db-reset && make migrate", "ok: 33 migrations applied", false, { turn_id: "turn-w4-1", step_id: "w4-t3", category: "command", duration_ms: 4900 }),
      tool("Edit", "migrations/README.md", "+18", false, { turn_id: "turn-w4-1", step_id: "w4-t4", category: "edit", duration_ms: 480, diff_stat: { added: 18, removed: 0 } }),
      { kind: "assistant", turn_id: "turn-w4-1", phase: "final", text: "整理完了：\n\n- 合并了 6 个只加索引的小脚本，删掉 3 个从没在生产跑过的回滚脚本\n- 从空库升级到最新验证通过（41 → 33 个文件）\n- `migrations/README.md` 写了命名规则和怎么加新脚本" },
    ],
    "w5:p1": [
      { kind: "user", turn_id: "turn-w5-1", text: "[collie] 找出 TestOrdersPagination 偶发失败的原因并修好。完成后 collie report。" },
      { kind: "thought", turn_id: "turn-w5-1", step_id: "w5-t1-th1", summary: "先高频复现偶发失败，确认排序键与时间戳精度", duration_ms: 2600, text: "先用 `-count=50` 复现 `TestOrdersPagination` 的偶发失败。分页测试偶发不稳定常见于排序字段存在并列值（例如同一秒或同一毫秒内创建的订单），缺少确定性的第二排序键。" },
      tool("Bash", "go test -run TestOrdersPagination -count=50 ./internal/orders", "--- FAIL: TestOrdersPagination (0.14s)\n    list_test.go:64: page 2 repeated order #1042\nFAIL\tshop-api/internal/orders\t1.82s (3 of 50 failed)", true, {
        turn_id: "turn-w5-1", step_id: "w5-t1-s1", category: "command", status: "error", duration_ms: 4200,
      }),
      tool("Read", "internal/orders/list.go", " 58 │ const listSQL = `\n 59 │   SELECT id, user_id, status, total_cents, created_at\n 60 │   FROM orders\n 61 │   WHERE user_id = $1\n 62 │   ORDER BY created_at DESC\n 63 │   LIMIT $2 OFFSET $3`", false, {
        turn_id: "turn-w5-1", step_id: "w5-t1-s2", category: "read", duration_ms: 240,
      }),
      { kind: "thought", turn_id: "turn-w5-1", step_id: "w5-t1-th2", summary: "确认根因：仅按 created_at 排序导致同秒订单乱序", duration_ms: 3100, text: "50 次里挂 3 次，根因明确：`listSQL` 仅按 `created_at DESC` 排序，同秒内插入的订单在不同查询计划下相对顺序不固定。补上 `id DESC` 作为第二排序键即可保证分页确定性，无需改动接口签名。" },
      { kind: "assistant", turn_id: "turn-w5-1", phase: "interim", text: "50 次里挂 3 次。测试在同一秒内插入多条订单，而查询只按 `created_at` 排序，同一秒的顺序数据库不保证。加上 `id DESC` 作为第二排序键。" },
      tool("Edit", "internal/orders/list.go", "+2 −1", false, {
        turn_id: "turn-w5-1", step_id: "w5-t1-s3", category: "edit", duration_ms: 680,
        diff_stat: { added: 2, removed: 1 },
        diff: "@@ -58,6 +58,7 @@ const listSQL = `\n   SELECT id, user_id, status, total_cents, created_at\n   FROM orders\n   WHERE user_id = $1\n-  ORDER BY created_at DESC\n+  -- Tie-break same-second orders deterministically by primary key\n+  ORDER BY created_at DESC, id DESC\n   LIMIT $2 OFFSET $3`",
      }),
      tool("Bash", "go test -run TestOrdersPagination -count=100 ./internal/orders", "=== RUN   TestOrdersPagination\n--- PASS: TestOrdersPagination (0.01s)\nPASS\nok  \tshop-api/internal/orders\t1.24s", false, {
        turn_id: "turn-w5-1", step_id: "w5-t1-s4", category: "command", duration_ms: 3400,
      }),
      { kind: "assistant", turn_id: "turn-w5-1", phase: "final", text: "已定位并修复 `TestOrdersPagination` 偶发失败：\n\n- **根因**：同秒创建的订单仅按 `created_at DESC` 排序，相邻页边界出现重复记录\n- **修复**：在 `internal/orders/list.go` 补充 `id DESC` 第二排序键\n- **验证**：`go test -run TestOrdersPagination -count=100` 100/100 通过" },
      { kind: "user", turn_id: "turn-w5-2", text: "顺便加个 `-race` 并发翻页压测用例，把整个 `internal/orders` 跑 200 轮确认稳定。" },
      { kind: "thought", turn_id: "turn-w5-2", step_id: "w5-t2-th1", summary: "检查订单分页缓存的并发读取与写回路径", duration_ms: 2200, text: "查看 `internal/orders/cache.go` 与 `list_test.go`，设计 16 并发协程同时翻页与写入新订单的 `-race` 用例。" },
      tool("Read", "internal/orders/list_test.go", " 74 │ func TestOrdersPagination(t *testing.T) {\n 75 │   seedOrders(t, db, 45)\n 76 │   got := collectAllPages(t, svc, 10)\n 77 │   requireUniqueOrderIDs(t, got)\n 78 │ }", false, {
        turn_id: "turn-w5-2", step_id: "w5-t2-s1", category: "read", duration_ms: 210,
      }),
      tool("Bash", "go test -race -run TestOrdersPagination -count=20 ./internal/orders", "WARNING: DATA RACE\nRead at 0x00c00018a218 by goroutine 19:\n  shop-api/internal/orders.(*PageCache).Get()\n      internal/orders/cache.go:52 +0x94\nFAIL\tshop-api/internal/orders\t0.94s", true, {
        turn_id: "turn-w5-2", step_id: "w5-t2-s2", category: "command", status: "error", duration_ms: 3900,
      }),
      { kind: "thought", turn_id: "turn-w5-2", step_id: "w5-t2-th2", summary: "捕获缓存副本共享切片的数据竞争，改为返回浅拷贝", duration_ms: 2900, text: "`-race` 捕获到 `PageCache.Get()` 直接返回了底层切片引用，并发翻页调用方读取时与驱逐写入冲突。改为返回 `slices.Clone` 副本并补充并发压测用例。" },
      tool("Edit", "internal/orders/cache.go", "+8 −3", false, {
        turn_id: "turn-w5-2", step_id: "w5-t2-s3", category: "edit", duration_ms: 560,
        diff_stat: { added: 8, removed: 3 },
        diff: "@@ -48,6 +48,11 @@ func (c *PageCache) Get(key string) ([]Order, bool) {\n   c.mu.RLock()\n-  items, ok := c.entries[key]\n-  c.mu.RUnlock()\n-  return items, ok\n+  items, ok := c.entries[key]\n+  if !ok {\n+    c.mu.RUnlock()\n+    return nil, false\n+  }\n+  out := append([]Order(nil), items...)\n+  c.mu.RUnlock()\n+  return out, true\n }",
      }),
      tool("Bash", "go test -race -run TestOrdersPagination -count=200 ./internal/orders", "=== RUN   TestOrdersPagination\n=== RUN   TestOrdersPaginationConcurrent/workers=16\n    running 142/200 iterations under -race…", false, {
        turn_id: "turn-w5-2", step_id: "w5-t2-s4", category: "command", status: "running", started_at: now - 8400,
      }),
    ],
    "w6:p1@macbook": [
      { kind: "user", turn_id: "turn-w6-1", text: "[collie] 根据 v1.3..main 的提交写 v1.4 发布说明。完成后 collie report。" },
      { kind: "thought", turn_id: "turn-w6-1", step_id: "w6-th1", summary: "归类 v1.3..main 的 27 个提交，提炼升级注意事项", duration_ms: 1900, text: "先拉取 `v1.3..main` 的提交列表，筛选面向用户的行为变化和破坏性配置变更，按「需要注意 / 改动」两段写入 `CHANGELOG.md`。" },
      tool("Bash", "git log --oneline v1.3..main", "27 commits", false, { turn_id: "turn-w6-1", step_id: "w6-t1", category: "command", duration_ms: 420 }),
      tool("Edit", "CHANGELOG.md", "+38", false, { turn_id: "turn-w6-1", step_id: "w6-t2", category: "edit", duration_ms: 710, diff_stat: { added: 38, removed: 0 } }),
      { kind: "assistant", turn_id: "turn-w6-1", phase: "final", text: "## v1.4 发布说明（原版核对）\n\n已整理 `v1.3..main` 共 27 个提交，写入 `CHANGELOG.md`。\n\n### 升级注意事项\n\n| 项目 | 变更前 | 变更后 | 兼容策略 |\n| --- | --- | --- | --- |\n| 缓存过期配置 | `cart.ttl` | `cart.expire_after` | 旧键保留兼容 1 个版本 |\n| 最低运行环境 | Node 20 | Node 22 | 构建与运行均需升级 |\n\n### 配置迁移示例\n\n```yaml\ncart:\n  expire_after: 30m\n```\n\n其余 6 条功能改动（订单状态筛选、预计送达时间、空购物车券码兜底、首屏懒加载降体积 30%、拼音搜索、依赖升级）均已附对应提交号。" },
    ],
    "w1:p1": [
      { kind: "user", text: "[collie] 1 个事件 · 对话 · 订单接口的分页测试偶尔会挂……" },
      tool("Bash", 'collie spawn -kind codex -name fix-flaky-test -label "查分页单测" "…"', "spawned fix-flaky-test on devbox"),
      tool("Bash", 'collie spawn -kind claude -machine macbook -name release-notes -label "写v1.4日志" "…"', "spawned release-notes on macbook"),
      tool("Bash", "collie reply \"好，分两路并行……\"", "ok"),
    ],
  };
  const lives = {
    "w2:p1@macbook": { status: "working", tail: "Editing src/components/Header.tsx…", meta: "42s · ↓ 1.8k tokens" },
    "w5:p1": { status: "working", tail: "Running go test -run TestOrdersPagination -count=200 ./internal/orders", meta: "18s" },
  };
  const approvals = {};
  const demoLogLines = Array.from({ length: 58 }, (_, i) => {
    const mm = String(Math.floor(i / 4)).padStart(2, "0"), ss = String((i * 13) % 60).padStart(2, "0");
    if (i % 9 === 0) return `12:${mm}:${ss} \x1b[33mWARN\x1b[0m  slow query orders_by_created_at (${110 + i}ms)`;
    return `12:${mm}:${ss} \x1b[32mINFO\x1b[0m  GET /orders?page=${(i % 6) + 1} 200 ${12 + (i % 19)}ms`;
  }).join("\n");
  const screens = {
    "w2:p1@macbook": "╭───────────────────────────────────────────────╮\n│ ✻ Claude Code                                 │\n│   ~/code/shop-web                             │\n╰───────────────────────────────────────────────╯\n\n> 首页加一个暗色模式：跟随系统，右上角可以手动切换，记住用户的选择。\n\n● 先看看现在的样式是怎么组织的。\n\n● Read(src/styles/theme.css)\n  ⎿  Read 48 lines\n\n● Grep(color: #)\n  ⎿  src/components/Header.tsx:12\n     src/components/Card.tsx:31\n     src/pages/Home.tsx:77\n\n● Read(src/components/Header.tsx)\n  ⎿  Read 64 lines\n\n● 颜色大多已经走 CSS 变量，只有三处写死了。计划：\n  1. theme.css 里补一套 [data-theme=dark] 变量，默认跟随系统\n  2. 三处硬编码颜色改成变量\n  3. Header 加切换按钮，选择存进 localStorage\n\n● Update(src/styles/theme.css)\n  ⎿  Updated with 31 additions and 2 removals\n     + :root[data-theme=\"dark\"] {\n     +   --surface: #111214;\n     +   --ink: #ededeb;\n     + }\n\n● Update(src/components/Card.tsx)\n  ⎿  Updated with 1 addition and 1 removal\n\n● Update(src/pages/Home.tsx)\n  ⎿  Updated with 2 additions and 2 removals\n\n✻ Editing src/components/Header.tsx… (42s · ↓ 1.8k tokens)\n\n╭───────────────────────────────────────────────╮\n│ >                                             │\n╰───────────────────────────────────────────────╯\n  ? for shortcuts                    opus · high",
    "w7:p1": "alex@devbox:~/code/shop-api$ tail -n 60 -f logs/api.log\n" + demoLogLines + "\nalex@devbox:~/code/shop-api$ ",
  };
  const wrapCols = (s, max = 88) => s.split("\n").flatMap((line) => {
    const out = [];
    let cur = "", w = 0;
    for (const ch of line) {
      const cw = ch.codePointAt(0) > 0x2e7f ? 2 : 1;
      if (w + cw > max) { out.push(cur); cur = ch; w = cw; } else { cur += ch; w += cw; }
    }
    out.push(cur);
    return out;
  }).join("\n");
  const screenOf = (id) => screens[id] || wrapCols((chats[id] || []).filter((m) => m.kind !== "tool" && m.kind !== "thought").map((m) => (m.kind === "user" ? "> " : "● ") + m.text).join("\n\n"));

  const external = [
    { id: "x1", kind: "claude", pid: 4242, cwd: "/Users/alex/code/notes", app: "iTerm", started: ago(90), session: "s1", title: "周报草稿", updated: ago(20), machine: "macbook", status: "idle", can_send: false, live: true },
    { id: "cd-2", kind: "claude", pid: 4310, cwd: "/Users/alex/code/shop-web", app: "Claude 桌面版", started: ago(240), session: "s2", title: "重构购物车状态管理", updated: ago(55), machine: "macbook", status: "idle", can_send: true, live: true },
  ];
  const history = [
    { id: "h1", kind: "codex", cwd: "/home/alex/code/shop-api", name: "codex-3", session: "s3", ended: ago(60 * 20), topic: "升级 Go 到 1.25" },
    { id: "h2", kind: "claude", cwd: "/Users/alex/code/shop-web", name: "claude-4", session: "s4", ended: ago(60 * 30), topic: "图片懒加载", machine: "macbook" },
    // Plan A (#t16992): enough 散养的 (Strays) rows to exercise the default-3 + expand toggle.
    { id: "h3", kind: "codex", cwd: "/home/alex/code/shop-api", name: "codex-5", session: "s5", ended: ago(60 * 50), topic: "订单导出 CSV 流式写入" },
    { id: "h4", kind: "claude", cwd: "/Users/alex/code/shop-web", name: "claude-6", session: "s6", ended: ago(60 * 70), topic: "结算页骨架屏对齐", machine: "macbook" },
    { id: "h5", kind: "agy", cwd: "/home/alex/code/shop-api", name: "agy-2", session: "s7", ended: ago(60 * 90), topic: "迁移脚本回滚演练" },
    { id: "h6", kind: "codex", cwd: "/home/alex/code/shop-api", name: "codex-7", session: "s8", ended: ago(60 * 120), topic: "优惠券兜底单测补全" },
    { id: "h7", kind: "claude", cwd: "/Users/alex/code/shop-web", name: "claude-8", session: "s9", ended: ago(60 * 150), topic: "暗色模式对比度验收", machine: "macbook" },
    { id: "h8", kind: "codex", cwd: "/home/alex/code/shop-api", name: "codex-9", session: "s10", ended: ago(60 * 200), topic: "压测基线脚本固化" },
    // Archived Collie-dispatched workers: hidden from Strays, surfaced in empty "All" search overview.
    { id: "h-arch-1", kind: "codex", cwd: "/home/alex/code/shop-api", name: "coupon-fix", label: "优惠券空值校验修复", created_by: "collie", session: "s-arch-1", ended: ago(60 * 4), topic: "补齐空购物车 SCHEMA_AND_ID 默认值并过单测" },
    { id: "h-arch-2", kind: "claude", cwd: "/Users/alex/code/shop-web", name: "img-lazy-load", label: "商品首屏图片懒加载", created_by: "collie", session: "s-arch-2", ended: ago(60 * 26), topic: "折叠区图片统一加 loading=lazy，首屏体积下降 30%", machine: "macbook" },
    { id: "h-arch-3", kind: "codex", cwd: "/home/alex/code/shop-api", name: "cart-bench", label: "结算页压测基线对比", created_by: "collie", session: "s-arch-3", ended: ago(60 * 38), topic: "1020 并发 P99 由 142ms 降至 89ms" },
    { id: "h-arch-4", kind: "agy", cwd: "/home/alex/code/shop-api", name: "migrations-audit", label: "旧迁移脚本盘点", created_by: "collie", session: "s-arch-4", ended: ago(60 * 64), topic: "梳理 41→33 个迁移文件并标出 3 个废弃回滚脚本" },
  ];
  const extChats = {
    x1: [{ kind: "user", text: "根据这周的 commit 帮我写周报，分成已完成、进行中、下周计划。" }, { kind: "assistant", text: "**已完成**\n- 订单列表分页修复\n- 迁移脚本整理（41 → 33）\n\n**进行中**\n- 首页暗色模式\n\n**下周计划**\n- v1.4 发布" }],
    "cd-2": [{ kind: "user", text: "购物车的状态现在分散在三个 context 里，合并成一个 store。" }, { kind: "assistant", text: "合并完成，三个 context 换成了一个 `useCart` store，组件改动 9 处，测试全部通过。" }],
  };

  const triggers = [
    { id: "t31", source: "chat", thread: "chat:main", from: "you", action: "respond", status: "delivered", text: entries[0].text, at: ago(15), targets: ["collie"] },
    { id: "t32", source: "worker", thread: "chat:main", from: "release-notes", action: "respond", status: "delivered", text: "report from release-notes: CHANGELOG 已更新（v1.3..main 共 27 个提交）\n\n需要注意：\n- 配置项 cart.ttl 改名为 cart.expire_after（兼容旧字段一个版本）\n- 构建与运行最低 Node 版本升至 22\n\n主要改动：订单状态筛选、结算预计送达时间、空购物车券码兜底、首屏图片懒加载（体积约降 30%）、拼音搜索与依赖升级。", at: ago(6), targets: ["collie"] },
    { id: "t33", source: "github", thread: "github:alex/shop-api#58", from: "octo-dev", action: "candidate", status: "delivered", text: "issue_comment: 分页最后一页有重复数据，能看一下吗？@collie", at: ago(40), targets: ["collie"] },
    { id: "t34", source: "timer", thread: "chat:main", from: "", action: "respond", status: "delivered", text: "每天 9 点：检查各个任务的进展，有卡住的告诉我", at: ago(60 * 3), targets: ["collie"] },
  ];
  const demoOlderSpecs = [
    { source: "github", thread: "github:alex/shop-web#112", from: "maya", action: "candidate", status: "delivered", text: "review_comment: 首页骨架屏在窄屏下高度略抖动，建议固定卡片最小高度" },
    { source: "worker", thread: "chat:main", from: "fix-flaky-test", action: "respond", status: "delivered", text: "report from fix-flaky-test: 已定位订单列表分页排序缺少 id 兜底，正在补充回归单测" },
    { source: "github", thread: "github:alex/shop-api#54", from: "ci-bot", action: "notify", status: "delivered", text: "check_run: integration-tests 通过（耗时 3m 42s，0 flaky）" },
    { source: "timer", thread: "chat:main", from: "", action: "respond", status: "delivered", text: "每 2 小时巡检：检查进行中分支测试状态与阻塞项" },
    { source: "github", thread: "github:alex/shop-api#58", from: "octo-dev", action: "candidate", status: "delivered", text: "pull_request_review: 新增游标排序测试覆盖边界页，LGTM" },
    { source: "chat", thread: "chat:main", from: "you", action: "respond", status: "delivered", text: "把昨天合并的迁移脚本顺手整理一下，确认回滚路径干净" },
  ];
  for (let i = 0; i < 56; i++) {
    const sp = demoOlderSpecs[i % demoOlderSpecs.length];
    triggers.push({
      id: "t" + (35 + i),
      source: sp.source,
      thread: sp.thread,
      from: sp.from,
      action: sp.action,
      status: sp.status,
      text: `${sp.text}（记录 #${i + 1}）`,
      at: ago(60 * (4 + i)),
      targets: ["collie"],
    });
  }
  const threads = [
    { id: "chat:main", triggers: triggers.filter((t) => t.thread === "chat:main"), subscribers: [], last_at: ago(6) },
    { id: "github:alex/shop-api#58", triggers: triggers.filter((t) => t.thread === "github:alex/shop-api#58"), subscribers: ["codex-1"], last_at: ago(40) },
    { id: "github:alex/shop-web#112", triggers: triggers.filter((t) => t.thread === "github:alex/shop-web#112"), subscribers: ["claude-2"], last_at: ago(60 * 4) },
    { id: "github:alex/shop-api#54", triggers: triggers.filter((t) => t.thread === "github:alex/shop-api#54"), subscribers: [], last_at: ago(60 * 6) },
  ];
  const timers = [
    { id: "tm1", spec: "weekdays 09:00", text: "检查各个任务的进展，有卡住的告诉我", target: "", enabled: true, next_run: later(60 * 18), owner: "you" },
    { id: "tm2", spec: "in 30m", text: "看一下 fix-flaky-test 跑完没有", target: "", enabled: true, next_run: later(16), owner: "collie" },
    // Plan A (#t16992): four enabled timers so the slim auto meta can show 「2 接入 · 4 定时」-class counts.
    { id: "tm3", spec: "every 2h", text: "巡检进行中分支的测试与阻塞项", target: "", enabled: true, next_run: later(95), owner: "collie" },
    { id: "tm4", spec: "daily 18:30", text: "汇总当天完工的 Agent 任务", target: "", enabled: true, next_run: later(60 * 22), owner: "you" },
  ];
  const memFile = (name, text, min, size) => ({ name, text, size: size ?? text.length * 2, mod: ago(min) });
  const memory = {
    dir: "~/.collie", up_front: 5734, messages: 2867, loaded: 8601, budget: 24576, dreaming: false, last_dream: ago(60 * 9), last_dream_outcome: "ok", next_dream: later(60 * 15), dreams: [
      { name: "2026-12-15-0400.md", text: "从 fix-flaky-test 里记下了分页测试的坑，写进 shop-api.md；合并了两条重复的笔记，并沉淀出两条跨会话习惯\n\n- shop-api.md：同一秒内的订单按 created_at 排序不稳定，要加 id 兜底\n- agents.md：Codex 在 devbox 上跑 shop-api 的测试更稳\n- instructions.md：补充 2 条从近期对话识别的偏好（标记为 `(inferred)`），方便在记忆页随时核对或删掉\n- 归档已完成任务：dark-mode-fix.md 已移入 tasks/done/" },
      { name: "2026-12-13-0400.md", text: "归档了 CI 缓存提速任务，精简了 notes/machines.md 里过期的版本号\n\n- tasks/done/ci-cache.md：记录构建耗时从 9 分钟降到 4 分钟\n- notes/machines.md：更新 devbox 与 macbook 的可用工具清单" },
    ],
    files: [
      memFile("okr.md", "# 活跃目标\n\n## 发布 shop-api 与 shop-web v1.4 稳定版\n- [x] 整理 v1.3 以来 27 个提交，生成中文发布说明与配置迁移提醒\n- [ ] 修复 /orders 游标分页同一秒内排序偶发失败并通过压力回归\n- [ ] 合并数据库迁移清理分支，完成双仓打标\n\n## 移动端首屏加载与明暗体验达标\n- [x] 校准首页暗色模式对比度与焦点环\n- [ ] 将手机端 390×844 弱网首屏 LCP 压到 1.5s 以内", 60 * 4, 620),
      memFile("instructions.md", "# 你的约定\n- 发布说明用中文，每条一句话\n- 跑测试优先用 devbox，界面相关的活放 macbook\n- 动生产数据库前先问我\n- (inferred) 排查接口问题时先给根因和复现命令，再贴代码改动\n- (inferred) 合并 PR 前希望同步确认单元测试和明暗主题截图", 60 * 24, 1843),
      memFile("tasks/v1.4-release.md", "# v1.4 发布\n目标：整理 v1.3 以来的 27 个提交写发布说明（重点提醒配置项改名与 Node 22 起步），定位并修复 /orders 分页同一秒内记录重复的偶发失败（fix-flaky-test），回归通过后一起开 PR。\n- [x] 发布说明（release-notes）\n- [ ] 分页测试修复（fix-flaky-test）\n- [ ] 开 PR", 6, 2253),
      memFile("tasks/mobile-lcp.md", "# 手机端首屏 LCP 与资源瀑布图\n- **状态**：排在 `/orders` 分页索引上线后启动\n- **目标**：梳理移动端首屏关键请求链路，把 LCP 压到 1.5s 以内\n- [ ] 抓取 390×844 弱网瀑布图\n- [ ] 检查字体与首屏脚本阻塞项\n- [ ] 输出优化前后对比报告", 18),
      memFile("tasks/done/dark-mode-fix.md", "# 首页暗色模式修复\n- [x] 定位对比度问题\n- [x] 合入修复（ux-polish）\n已完成：11 月 18 日合入。", 50),
      memFile("tasks/done/ci-cache.md", "# CI 缓存提速\n- [x] 缓存依赖目录\n已完成：构建从 9 分钟降到 4 分钟。", 90),
      memFile("notes/index.md", "# 笔记索引\n- shop-api.md：订单服务，怎么跑测试、分页的坑\n- shop-web.md：前端，怎么起、发布说明放哪\n- agents.md：哪个 agent 在哪台电脑上好用\n- machines.md：devbox 和 macbook 各装了什么", 60 * 30, 1638),
      memFile("notes/shop-api.md", "# shop-api\n- 仓库 ~/code/shop-api（devbox），Go 1.25，测试 `make test`\n- 分页测试偶发失败：同一秒内的订单按 `created_at` 排序不稳定，排序要加 `id` 兜底（fix-flaky-test 查出来的）\n- 测试数据库用 docker 起，`make db`；跑完 `make db-down`\n- CI 只跑 `./internal/...`（截至 11-18）", 60 * 9),
      memFile("notes/shop-web.md", "# shop-web\n- 仓库 ~/code/shop-web（macbook），Vite + React，`pnpm dev`\n- 发布说明写在 CHANGELOG.md，按「需要注意 / 改动」两段\n- 首页明暗主题基准图：![首页暗色预览](~/code/shop-web/docs/preview-dark.png)", 60 * 30),
      memFile("notes/agents.md", "# agent 经验\n- Codex 在 devbox 上跑 shop-api 的测试更稳，Claude 偶尔会改错测试本身\n- 界面相关的活给 macbook 上的 Claude\n- macbook 上没装 Antigravity", 60 * 9),
      memFile("notes/machines.md", "# 电脑\n- devbox：Linux，claude / codex / agy 都有\n- macbook：claude、codex；周末常关机", 60 * 24 * 3),
      memFile("messages.md", "# What Collie recently told the human (written by the hub, oldest first)\n\n- 11-19 09:45 [chat:main] 好，分两路并行：fix-flaky-test 查分页测试，release-notes 写发布说明。\n- 11-19 09:53 [chat:main] shop-api/migrations 整理完了（41 → 33 个文件），那 3 个旧回滚脚本怎么处理？\n- 11-19 09:54 [chat:main] 发布说明写好了：6 条改动，要我直接开 PR 吗？", 5, 2867),
    ],
  };
  const settings = {
    bin: "collie", hook_key: "demo-key", router_dir: "~/.collie/router",
    settings: {
      router_kind: "claude", router_model: "sonnet", router_fallback_kind: "", router_fallback_model: "", worker_model: "", worker_effort: "", worker_kind: "codex", worker_cwd: "~/code", worker_machine: "", notify_level: "normal", default_web_plugin: "", stall_minutes: 20, reply_chars: 400, rotate_pct: 70, dream_at: "04:00", ask_permissions: false,
      morning_brief: { enabled: true, at: "09:00" },
      weekly_review: { enabled: true, day: "mon", at: "09:00" },
      stale_follow: { enabled: true, at: "17:30" },
      proactive_checkin: { enabled: true, start_at: "09:00", end_at: "22:00", interval_hours: 4 },
    },
  };
  const models = {
    claude: { models: [{ id: "opus", label: "Opus", efforts: ["low", "medium", "high", "max"] }, { id: "sonnet", label: "Sonnet", efforts: ["low", "medium", "high"] }, { id: "haiku", label: "Haiku" }], default: "sonnet", efforts: ["low", "medium", "high", "max"], default_effort: "" },
    codex: { models: [{ id: "gpt-6.1-sol", label: "GPT-6.1-Sol", efforts: ["low", "medium", "high", "xhigh"] }, { id: "gpt-6.1-mini", label: "GPT-6.1-Mini", efforts: null }], default: "gpt-6.1-sol", efforts: ["low", "medium", "high", "xhigh"], default_effort: "medium" },
    agy: {
      models: [
        { id: "gemini-4-pro-xhigh", label: "Gemini 4 Pro (XHigh)", efforts: [] },
        { id: "gemini-4-pro-high", label: "Gemini 4 Pro (High)", efforts: [] },
        { id: "gemini-4-pro-medium", label: "Gemini 4 Pro (Medium)", efforts: [] },
        { id: "gemini-4-pro-low", label: "Gemini 4 Pro (Low)", efforts: [] },
        { id: "gemini-pro-orchestrator", label: "Orchestrator", efforts: [] },
      ],
      default: "gemini-4-pro-high",
      default_effort: "high",
      efforts: ["low", "medium", "high", "xhigh"],
    },
    doubao: {
      models: [
        { id: "9", label: "Auto", efforts: ["low", "medium", "high"] },
        { id: "5", label: "Doubao 2.1 Pro", efforts: ["low", "medium", "high"] },
        { id: "5101", label: "DeepSeek V4.1 Flash", efforts: ["low", "high", "max"] },
        { id: "5262373378", label: "GPT 6.1 Sol", efforts: ["low", "medium", "high", "xhigh", "max"] },
      ],
      default: "9",
      default_effort: "high",
      efforts: ["low", "medium", "high"],
    },
    cursor: {
      models: [
        { id: "auto", label: "Auto", efforts: [] },
        { id: "composer-2.5", label: "Composer 2.5", efforts: [] },
        { id: "claude-4.6-opus-max", label: "Claude 4.6 Opus (Max)", efforts: [] },
        { id: "gpt-5.4-high", label: "GPT 5.4 High", efforts: [] },
      ],
      default: "auto",
      efforts: [],
    },
    pi: {
      models: [
        { id: "anthropic/claude-sonnet-4-5", label: "claude-sonnet-4-5", note: "anthropic · 200K", efforts: ["off", "minimal", "low", "medium", "high", "xhigh", "max"] },
        { id: "openai/gpt-5.4", label: "gpt-5.4", note: "openai · 272K", efforts: ["off", "minimal", "low", "medium", "high", "xhigh", "max"] },
        { id: "deepseek/deepseek-chat", label: "deepseek-chat", note: "deepseek · 128K", efforts: [] },
      ],
      default: "anthropic/claude-sonnet-4-5",
      default_effort: "medium",
      efforts: ["off", "minimal", "low", "medium", "high", "xhigh", "max"],
    },
    omp: {
      models: [
        { id: "anthropic/claude-sonnet-4-5", label: "Claude Sonnet 4.5", note: "anthropic", efforts: ["off", "low", "medium", "high", "max", "auto"] },
        { id: "openai/gpt-5.4", label: "GPT-5.4", note: "openai", efforts: ["off", "medium", "high", "xhigh", "auto"] },
        { id: "deepseek/deepseek-flash", label: "DeepSeek Flash", note: "deepseek", efforts: [] },
      ],
      default: "anthropic/claude-sonnet-4-5",
      default_effort: "auto",
      efforts: ["off", "low", "medium", "high", "xhigh", "max", "auto"],
    },
  };

  let demoQuotaUpdatedAt = ago(2);
  let demoQuotaLastManual = 0;
  const demoQuota = (allMachines = false) => {
    const localAgents = [
      {
        kind: "agy",
        name: "Antigravity",
        plan: "Pro",
        status: "ok",
        source: "cli",
        updated_at: demoQuotaUpdatedAt,
        pools: [
          {
            group: "Gemini",
            windows: [
              { id: "5h", label: "5 小时", remaining_pct: 86, resets_at: later(142), duration_mins: 300 },
              { id: "weekly", label: "周额度", remaining_pct: 39, resets_at: later(60 * 24 * 5 + 180), duration_mins: 10080 },
            ],
          },
          {
            group: "Claude / GPT",
            compact_full: true,
            windows: [
              { id: "5h", label: "5 小时", remaining_pct: 100 },
              { id: "weekly", label: "周额度", remaining_pct: 100 },
            ],
          },
        ],
      },
      {
        kind: "codex",
        name: "Codex",
        plan: "Plus",
        status: "ok",
        source: "app-server",
        updated_at: demoQuotaUpdatedAt,
        pools: [
          {
            group: "",
            windows: [
              { id: "5h", label: "5 小时窗口", remaining_pct: 82, resets_at: later(198), duration_mins: 300 },
              { id: "weekly", label: "周额度", remaining_pct: 64, resets_at: later(60 * 24 * 4 + 320), duration_mins: 10080 },
            ],
          },
        ],
      },
      {
        kind: "claude",
        name: "Claude Code",
        plan: "Max",
        status: "optin",
        source: "auth-status",
        updated_at: demoQuotaUpdatedAt,
        note: "按对话被动同步 · 未开启状态行采集",
      },
      {
        kind: "cursor",
        name: "Cursor",
        plan: "CLI 已登录",
        status: "external",
        source: "status",
        updated_at: demoQuotaUpdatedAt,
        note: "CLI 未开放实时额度接口",
        link_text: "控制台 ↗",
        link_url: "https://cursor.com/settings",
      },
    ];
    const cd = demoQuotaLastManual ? Math.max(0, Math.ceil((demoQuotaLastManual + 30000 - Date.now()) / 1000)) : 0;
    const snap = {
      updated_at: demoQuotaUpdatedAt,
      stale: false,
      refreshing: false,
      refresh_cooldown_sec: cd,
      agents: localAgents,
      token_usage: {
        today_tokens: 12400000,
        week_tokens: 84000000,
        models: [
          { model: "claude-sonnet-4-5", today_tokens: 5400000, week_tokens: 34000000 },
          { model: "gpt-5.4", today_tokens: 3200000, week_tokens: 21500000 },
          { model: "gemini-2.5-pro", today_tokens: 1900000, week_tokens: 13200000 },
          { model: "claude-opus-4-6", today_tokens: 1000000, week_tokens: 8400000 },
          { model: "o4-mini", today_tokens: 550000, week_tokens: 4300000 },
          { model: "claude-haiku-4-5", today_tokens: 350000, week_tokens: 2600000 },
        ],
      },
    };
    if (allMachines) {
      snap.machines = [
        {
          machine: "",
          name: machines[0]?.name || "linux-hub",
          local: true,
          online: true,
          updated_at: demoQuotaUpdatedAt,
          stale: false,
          refreshing: false,
          refresh_cooldown_sec: cd,
          agents: localAgents,
          token_usage: {
            today_tokens: 8200000,
            week_tokens: 58000000,
            models: [
              { model: "claude-sonnet-4-5", today_tokens: 3600000, week_tokens: 23000000 },
              { model: "gpt-5.4", today_tokens: 2200000, week_tokens: 15500000 },
              { model: "gemini-2.5-pro", today_tokens: 1200000, week_tokens: 9200000 },
              { model: "claude-opus-4-6", today_tokens: 650000, week_tokens: 5600000 },
              { model: "o4-mini", today_tokens: 350000, week_tokens: 2900000 },
              { model: "claude-haiku-4-5", today_tokens: 200000, week_tokens: 1800000 },
            ],
          },
        },
        {
          machine: machines[1]?.id || "macbook",
          name: machines[1]?.name || "MacBook",
          local: false,
          online: true,
          updated_at: demoQuotaUpdatedAt,
          stale: false,
          refreshing: false,
          token_usage: {
            today_tokens: 4200000,
            week_tokens: 26000000,
            models: [
              { model: "claude-sonnet-4-5", today_tokens: 1800000, week_tokens: 11000000 },
              { model: "gpt-5.4", today_tokens: 1000000, week_tokens: 6000000 },
              { model: "gemini-2.5-pro", today_tokens: 700000, week_tokens: 4000000 },
              { model: "claude-opus-4-6", today_tokens: 350000, week_tokens: 2800000 },
              { model: "o4-mini", today_tokens: 200000, week_tokens: 1400000 },
              { model: "claude-haiku-4-5", today_tokens: 150000, week_tokens: 800000 },
            ],
          },
          agents: [
            {
              kind: "codex",
              name: "Codex",
              plan: "Plus",
              status: "ok",
              source: "app-server",
              updated_at: demoQuotaUpdatedAt,
              pools: [
                {
                  group: "",
                  windows: [
                    { id: "5h", label: "5 小时窗口", remaining_pct: 91, resets_at: later(198), duration_mins: 300 },
                  ],
                },
              ],
            },
            {
              kind: "claude",
              name: "Claude Code",
              plan: "未登录",
              status: "degraded",
              source: "auth-status",
              updated_at: demoQuotaUpdatedAt,
              note: "本机 Claude Code 尚未登录",
            },
          ],
        },
      ];
    }
    return snap;
  };

  // ───────────────────────────── streams
  const streams = new Set();
  class FakeES {
    constructor(url) {
      this.url = String(url); this.readyState = 0; this.ls = {}; this.onopen = null; this.onerror = null; this.onmessage = null;
      streams.add(this);
      setTimeout(() => { if (this.readyState === 2) return; this.readyState = 1; this.onopen?.({}); this.prime(); }, 30);
    }
    addEventListener(t, f) { (this.ls[t] ||= []).push(f); }
    removeEventListener(t, f) { this.ls[t] = (this.ls[t] || []).filter((x) => x !== f); }
    close() { this.readyState = 2; streams.delete(this); }
    emit(t, data) { if (this.readyState !== 1) return; const e = { type: t, data: JSON.stringify(data) }; (this.ls[t] || []).forEach((f) => f(e)); }
    get path() { return new URL(this.url, location.href).pathname.replace(/^.*?\/api\//, "/api/"); }
    get isRemoteHome() { try { return new URL(this.url, location.href).hostname === "home-mac.example.com"; } catch { return false; } }
    prime() {
      const p = this.path, m = /^\/api\/(panes|external)\/([^/]+)\/(chat|stream)$/.exec(p);
      if (this.isRemoteHome && p === "/api/events") {
        this.emit("state", { ok: true, agents: remoteHomeAgents, shells: [], machines: [{ id: "", name: "home-mac", os: "darwin/arm64", local: true, online: true, version: "v0.4.14", agents: ["claude", "codex"] }] });
        return;
      }
      if (p === "/api/events") { this.emit("state", state()); this.emit("super", sup()); return; }
      if (!m) return;
      const id = decodeURIComponent(m[2]);
      if (m[1] === "external") { this.emit("patch", { base: 0, from: 0, msgs: extChats[id] || [] }); return; }
      if (m[3] === "chat") { this.emit("patch", { base: 0, from: 0, msgs: chats[id] || [] }); this.emit("live", liveOf(id)); return; }
      this.emit("frame", { cols: 96, rows: 30, text: screenOf(id) });
    }
  }
  FakeES.CONNECTING = 0; FakeES.OPEN = 1; FakeES.CLOSED = 2;
  window.EventSource = FakeES;
  const liveOf = (id) => {
    const a = agents.find((x) => x.pane_id === id);
    if (a?.status === "blocked" && approvals[id]) return { status: "blocked", approval: approvals[id] };
    return { status: a?.status || "idle", ...(a?.status === "working" ? lives[id] || {} : {}) };
  };
  const pushAll = () => {
    for (const s of streams) {
      if (s.isRemoteHome) continue;
      if (s.path === "/api/events") { s.emit("state", state()); s.emit("super", sup()); }
      const m = /^\/api\/panes\/([^/]+)\/chat$/.exec(s.path);
      if (m) { const id = decodeURIComponent(m[1]); s.emit("patch", { base: 0, from: 0, msgs: chats[id] || [] }); s.emit("live", liveOf(id)); }
    }
  };
  const setStatus = (id, st) => { const a = agents.find((x) => x.pane_id === id); if (a) a.status = st; const w = workers.find((x) => x.pane_id === id); if (w) w.status = st; };
  const wait = (ms) => new Promise((r) => setTimeout(r, ms));

  // ───────────────────────────── scripted replies
  let demoN = 0;
  const seenSayIds = new Map();
  function collieSay(text, re, clientMsgId, pick = false, inPlace = false) {
    if (clientMsgId && seenSayIds.has(clientMsgId)) return seenSayIds.get(clientMsgId);
    const all = [...earlierEntries, ...entries];
    const q = re && all.find((e) => e.id === re && (e.role === "collie" || e.role === "user"));
    if (pick && q && q.role === "collie" && q.options?.length) {
      q.pick = { state: "picked", text, at: new Date().toISOString() };
      if (clientMsgId) seenSayIds.set(clientMsgId, q.id);
      routerStatus = "working";
      pushAll();
      colliePickAnswer(text, q);
      return q.id;
    }
    const isInPlace = !pick && !!inPlace && !!q;
    const nowIso = new Date().toISOString();
    if (q && q.role === "collie" && ((q.options?.length && (!q.pick || q.pick.state === "receded")) || (q.check && !q.pick && !dismissed.has(q.id)))) {
      q.pick = { state: "custom", text, at: nowIso, ...(isInPlace ? { in_place: true } : {}) };
      dismissed.add(q.id);
    } else if (!q) {
      for (let i = entries.length - 1; i >= 0; i--) {
        const prev = entries[i];
        if (!prev || prev.role === "event") continue;
        if (prev.role === "collie" && prev.options?.length && !prev.pick && !dismissed.has(prev.id)) {
          const prevAt = +new Date(prev.at) || 0;
          if (prevAt && Math.max(0, Date.now() - prevAt) <= 5 * 60 * 1000) {
            prev.pick = { state: "receded", at: nowIso };
          }
        }
        break;
      }
    }
    const mine = entry("user", text, {
      ...(q ? { re: { entry: q.id, who: q.role === "user" ? "你" : "Collie", text: q.text } } : {}),
      ...(isInPlace ? { in_place: true } : {}),
    });
    if (clientMsgId) seenSayIds.set(clientMsgId, mine.id);
    entries.push(mine);
    addDemoTopicEntry(mine, q?.id);
    routerStatus = "working"; pushAll(); collieAnswer(text, mine);
    return mine.id;
  }
  async function colliePickAnswer(choice, targetEntry) {
    await wait(900);
    const en = isEn();
    const reply = entry("collie", en
      ? `Got it — moving ahead with "${choice}". I'll follow up once the next step settles.`
      : `收到，已按「${choice}」推进处理；有新进展我会第一时间同步给你。`, {
      ...(targetEntry.topic ? { topic: targetEntry.topic } : {}),
      re: { entry: targetEntry.id, who: en ? "You picked" : "你选择了", text: en ? `"${choice}"` : `「${choice}」` },
    });
    entries.push(reply);
    addDemoTopicEntry(reply, targetEntry.id);
    routerStatus = "idle";
    pushAll();
  }
  async function collieAnswer(text, fromEntry) {
    await wait(1400);
    const en = isEn();
    const name = "task-" + ["deps", "tests", "docs", "perf"][demoN++ % 4];
    const dispatch = entry("collie", en
      ? `On it. Handed this to **${name}** (Codex · devbox) in \`~/code/shop-api\`; I'll bring back a concise brief once it wraps up.`
      : `收到。这件事我交给 **${name}**（Codex · devbox）去做，它会在 \`~/code/shop-api\` 里动手；有结果或需要你拍板时我再说。`, {
      ...(fromEntry.topic ? { topic: fromEntry.topic } : {}),
      re: { entry: fromEntry.id, who: en ? "You" : "你", text: fromEntry.text },
    });
    entries.push(dispatch);
    addDemoTopicEntry(dispatch, fromEntry.id, name);
    const pane = "w" + (20 + demoN) + ":p1";
    const spawnedAt = new Date().toISOString();
    agents.push(agent({ pane_id: pane, workspace_id: pane.split(":")[0], name, kind: "codex", status: "working", cwd: "/home/alex/code/shop-api", created_at: spawnedAt, run: ["gpt-6.1-sol", "medium"] }));
    workers.push({ name, kind: "codex", cwd: "/home/alex/code/shop-api", task: text, thread: "chat:main", pane_id: pane, workspace_id: pane.split(":")[0], machine: "", created_by: "collie", created_at: spawnedAt, status: "working", run: ["gpt-6.1-sol", "medium"] });
    chats[pane] = [{ kind: "user", text: "[collie] " + text }, tool("Bash", "rg -n TODO --stats", "37 matches in 12 files")];
    lives[pane] = { status: "working", tail: "Reading the code", meta: "12s" };
    entries.push(entry("event", en ? `Spawned ${name} (codex · devbox)` : `派出 ${name}（codex · devbox）`, { tone: "spawn", ref: name }));
    routerStatus = "idle"; pushAll();
    await wait(5000);
    chats[pane].push({ kind: "assistant", text: en ? "Done — findings and patch are written to the report." : "看完了，结论和改动已经写进报告。" });
    setStatus(pane, "done");
    workers.find((w) => w.name === name).last_report = en ? "Done: fixed 2 edge cases and added unit tests." : "完成：发现 2 处问题，已修复并补了测试。";
    entries.push(entry("event", en ? `${name} reported: fixed 2 edge cases and added unit tests.` : `${name} 回报：完成：发现 2 处问题，已修复并补了测试。`, { tone: "done", ref: name }));
    routerStatus = "working"; pushAll();
    await wait(1200);
    const result = entry("collie", en
      ? `**${name}** finished: fixed 2 edge cases and added regression tests in \`shop-api\`. Ready for me to open a PR?`
      : `${name} 做完了：发现 2 处问题，都已修复并补了测试，改动在 \`shop-api\` 的工作区里。要我开 PR 吗？`, {
      ...(dispatch.topic ? { topic: dispatch.topic } : {}),
      options: en ? ["Open PR", "Review diff first", "Skip"] : ["开 PR", "先不用"],
      re: { entry: dispatch.id, who: "Collie", text: dispatch.text },
    });
    entries.push(result);
    addDemoTopicEntry(result, dispatch.id);
    routerStatus = "idle"; pushAll();
  }
  async function promptPane(id, text) {
    (chats[id] ||= []).push({ kind: "user", text });
    setStatus(id, "working"); lives[id] = { status: "working", tail: "Thinking…", meta: "3s" }; pushAll();
    await wait(1800);
    chats[id].push(tool("Read", "README.md", "52 lines"));
    pushAll();
    await wait(1600);
    chats[id].push({ kind: "assistant", text: "好的，已经按你说的改好了。这是演示模式，真实环境里这里会是 agent 的回答。" });
    setStatus(id, "done"); pushAll();
  }
  async function answerApproval(id) {
    delete approvals[id];
    setStatus(id, "working"); lives[id] = { status: "working", tail: "Running go test ./internal/orders/...", meta: "4s" };
    chats[id].push(tool("Bash", "go test ./internal/orders/...", "ok  \tshop-api/internal/orders\t0.412s"));
    pushAll();
    await wait(2600);
    chats[id].push({ kind: "assistant", text: "测试全部通过。改动：`list.go` 的 offset 修正，`list_test.go` 加了跨页不重复的用例。" });
    setStatus(id, "done"); pushAll();
  }

  const changelog = "# v1.4\n\n## 需要注意\n\n- **配置项改名**：`cart.ttl` 改为 `cart.expire_after`，旧名字还能用，下个版本移除。\n- **Node 22 起步**：构建和运行都需要 Node 22 以上。\n\n## 改动\n\n- 订单列表支持按状态筛选\n- 结算页显示预计送达时间\n- 修复优惠券在购物车为空时报错\n- 商品图片改为懒加载，首屏快了约 30%\n- 搜索框支持拼音\n- 依赖升级：react 19.2、vite 7\n";
  const perfAuditMd = `# shop-api v1.4 核心接口压测与分页稳定性复盘

> 测试环境：devbox（8 vCPU / 32 GB · PostgreSQL 16.4），压测基线对比 \`v1.3.8\` 与 \`v1.4.0-rc2\`（1020 并发持续 15 分钟）。

## 1. 全接口延迟与吞吐对比（宽表）

| 接口路由 | 压测场景 | v1.3 P50 | v1.3 P99 | v1.4 P50 | v1.4 P99 | 吞吐提升 | 关键变更与代码位置 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | --- |
| \`GET /api/orders\` | 同秒多单翻页 + 状态过滤 | 18.4 ms | 146.2 ms | 7.9 ms | 28.5 ms | +118% | 复合索引 \`(user_id, created_at DESC, id DESC)\` · \`~/code/shop-api/internal/orders/list.go\` |
| \`POST /api/coupons/check\` | 空购物车 + 历史券码校验 | 11.2 ms | 84.0 ms | 6.1 ms | 19.4 ms | +64% | 补齐 \`SCHEMA_AND_ID\` 默认值兜底，消除回表重试 |
| \`GET /api/catalog/home\` | 首页首屏商品流（含缩略图） | 24.6 ms | 162.8 ms | 12.0 ms | 49.1 ms | +92% | 折叠区懒加载 + Redis 热键预热 · \`~/code/shop-web/CHANGELOG.md\` |
| \`POST /api/checkout/quote\` | 运费与预计送达时间试算 | 15.8 ms | 112.5 ms | 9.3 ms | 34.7 ms | +57% | 配置切换至 \`cart.expire_after\`，合并区域费率批量查询 |
| \`GET /api/orders/export\` | 月度账单流式导出（>5 万行） | 42.0 ms | 310.0 ms | 29.5 ms | 118.0 ms | +41% | 游标分页流式写出，冷备落盘 \`hdfs://cluster-east/warehouse/shop_orders/dt=2026-11-20\` |

## 2. 复合索引与查询计划

将原来的单列时间索引替换为覆盖排序键的复合索引后，消除了同秒记录的 \`Incremental Sort\` 抖动：

\`\`\`sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_orders_user_created_id
\tON orders (user_id, created_at DESC, id DESC)
\tINCLUDE (status, total_cents);
\`\`\`

整体架构与读写分离链路示意：

![读写链路架构图](~/code/shop-web/docs/architecture.svg)

## 3. 回归验证清单

1. 连续 200 轮并发翻页回归：\`go test -run TestOrdersPagination -count=200 ./internal/orders\` 零失败。
2. 线上监控看板：\`https://metrics.example.com/shop-api/run-1020\`
3. 压测交互式分位曲线：\`~/code/shop-api/bench-pagination.html\`
`;
  const ordersListGo = `package orders

import (
\t"context"
\t"database/sql"
\t"fmt"
\t"time"
)

// Order is a single row in the customer order history page.
type Order struct {
\tID         int64     \`json:"id"\`
\tUserID     int64     \`json:"user_id"\`
\tStatus     string    \`json:"status"\`
\tTotalCents int64     \`json:"total_cents"\`
\tCreatedAt  time.Time \`json:"created_at"\`
}

const listSQL = \`
\tSELECT id, user_id, status, total_cents, created_at
\tFROM orders
\tWHERE user_id = $1
\tORDER BY created_at DESC, id DESC
\tLIMIT $2 OFFSET $3\`

// List returns one 1-indexed page of orders with deterministic tie-breaking.
func List(ctx context.Context, db *sql.DB, userID int64, page, size int) ([]Order, error) {
\tif page < 1 {
\t\tpage = 1
\t}
\tif size <= 0 || size > 100 {
\t\tsize = 20
\t}
\toffset := (page - 1) * size
\trows, err := db.QueryContext(ctx, listSQL, userID, size, offset)
\tif err != nil {
\t\treturn nil, fmt.Errorf("query orders page %d: %w", page, err)
\t}
\tdefer rows.Close()

\tvar out []Order
\tfor rows.Next() {
\t\tvar o Order
\t\tif err := rows.Scan(&o.ID, &o.UserID, &o.Status, &o.TotalCents, &o.CreatedAt); err != nil {
\t\t\treturn nil, err
\t\t}
\t\tout = append(out, o)
\t}
\treturn out, rows.Err()
}
`;

  const ordersBenchmarkCsv = [
    "route,scenario,v1_3_p50_ms,v1_3_p99_ms,v1_4_p50_ms,v1_4_p99_ms,throughput_gain,notes",
    "GET /api/orders,\"同秒多单翻页, 含状态过滤\",18.4,146.2,7.9,28.5,+118%,\"复合索引 (user_id, created_at DESC, id DESC)\"",
    "POST /api/coupons/check,\"空购物车 + \"\"历史券码\"\"校验\",11.2,84.0,6.1,19.4,+64%,补齐 SCHEMA_AND_ID 默认值兜底",
    "GET /api/catalog/home,首页首屏商品流,24.6,162.8,12.0,49.1,+92%,折叠区懒加载 + Redis 热键预热",
    "POST /api/checkout/quote,运费与预计送达试算,15.8,112.5,9.3,34.7,+57%,合并区域费率批量查询",
    "GET /api/orders/export,\"月度账单流式导出\n(>5 万行)\",42.0,310.0,29.5,118.0,+41%,游标分页流式写出",
    "GET /api/orders/:id,单笔订单详情,5.2,21.4,4.8,16.2,+18%,主键点查保持平稳",
  ].join("\n") + "\n";

  const demoOKRMd = [
    "# OKR — 活跃目标与关键推进项",
    "",
    "> 更新原则：统一滚动维护，里程碑完结先标 `[x]` 短留，夜间做梦再归档至 `memory/okr-done.md`。",
    "",
    "## O1 · 稳定性与首屏体验",
    "- `[~]` **v1.4 发布与分页修复**：游标复合键已定位，待开 PR 并跑通回归。",
    "- `[ ]` **补齐 Safari 键盘回归测试**：触发＝条件已就绪（视口高度补丁已合入 main）。",
    "- `[ ]` **前端脚本模块化拆分**：触发＝v1.4 稳定观察 24h 后启动。",
    "- `[x]` **订单接口 200 轮压测基线（11-28）**：P99 从 142ms 降至 89ms。",
    "",
    "## O2 · 工程运维与自动化",
    "- `[ ]` **清理孤立临时预览进程**：触发＝待确认是否保留异常退出日志目录。",
    "- `[ ]` **补充离线缓存冷启动基准**：触发＝IndexedDB 分片写入合入后。",
  ].join("\n") + "\n";

  const demoOKRDoneMd = [
    "# OKR — 已归档目标与里程碑",
    "",
    "## O0 · 构建与 CI 提速（已收官）",
    "- `[x]` **CI 依赖缓存升级**：构建耗时从 9 分钟降至 4 分钟。",
  ].join("\n") + "\n";

  const demoNotebook = () => {
    const today = new Date().toISOString().slice(0, 10);
    const en = isEn();
    const okrFile = "~/.collie/router/memory/okr.md";
    const okrDoneFile = "~/.collie/router/memory/okr-done.md";
    const o1Items = en ? [
      { id: "okr-1", objective: "O1 · Stability & first paint", title: "v1.4 release & pagination fix", detail: "Composite cursor identified; ready to open PR and run regressions.", status: "doing", state: "doing", line: 6, file_path: okrFile },
      { id: "okr-2", objective: "O1 · Stability & first paint", title: "Add Safari keyboard regression suite", detail: "Trigger = Ready (viewport height patch merged to main).", trigger: "Ready", trigger_detail: "Ready (viewport height patch merged to main)", status: "todo", state: "ready", line: 7, file_path: okrFile },
      { id: "okr-3", objective: "O1 · Stability & first paint", title: "Split frontend script bundles", detail: "Trigger = After 24h v1.4 soak.", trigger: "After 24h v1.4 soak", trigger_detail: "After 24h v1.4 soak", status: "todo", state: "waiting", line: 8, file_path: okrFile },
      { id: "okr-4", objective: "O1 · Stability & first paint", title: "200-run orders benchmark baseline (12-12)", detail: "P99 dropped from 142ms to 28.5ms.", status: "done", state: "done", line: 9, file_path: okrFile },
    ] : [
      { id: "okr-1", objective: "O1 · 稳定性与首屏体验", title: "v1.4 发布与分页修复", detail: "游标复合键已定位，待开 PR 并跑通回归。", status: "doing", state: "doing", line: 6, file_path: okrFile },
      { id: "okr-2", objective: "O1 · 稳定性与首屏体验", title: "补齐 Safari 键盘回归测试", detail: "触发＝条件已就绪（视口高度补丁已合入 main）。", trigger: "条件已就绪", trigger_detail: "条件已就绪（视口高度补丁已合入 main）", status: "todo", state: "ready", line: 7, file_path: okrFile },
      { id: "okr-3", objective: "O1 · 稳定性与首屏体验", title: "前端脚本模块化拆分", detail: "触发＝v1.4 稳定观察 24h 后启动。", trigger: "v1.4 稳定观察 24h 后启动", trigger_detail: "v1.4 稳定观察 24h 后启动", status: "todo", state: "waiting", line: 8, file_path: okrFile },
      { id: "okr-4", objective: "O1 · 稳定性与首屏体验", title: "订单接口 200 轮压测基线（12-12）", detail: "P99 从 142ms 降至 28.5ms。", status: "done", state: "done", line: 9, file_path: okrFile },
    ];
    const o2Items = en ? [
      { id: "okr-5", objective: "O2 · Ops & automation", title: "Clean orphaned preview processes", detail: "Trigger = Confirm whether to keep crash log dirs.", trigger: "Confirm keeping crash logs", trigger_detail: "Confirm whether to keep crash log dirs", status: "todo", state: "confirm", line: 12, file_path: okrFile },
      { id: "okr-6", objective: "O2 · Ops & automation", title: "Cold-start cache benchmark", detail: "Trigger = After sharded IndexedDB write lands.", trigger: "After IndexedDB patch", trigger_detail: "After sharded IndexedDB write lands", status: "todo", state: "waiting", line: 13, file_path: okrFile },
    ] : [
      { id: "okr-5", objective: "O2 · 工程运维与自动化", title: "清理孤立临时预览进程", detail: "触发＝待确认是否保留异常退出日志目录。", trigger: "待确认是否保留异常退出日志目录", trigger_detail: "待确认是否保留异常退出日志目录", status: "todo", state: "confirm", line: 12, file_path: okrFile },
      { id: "okr-6", objective: "O2 · 工程运维与自动化", title: "补充离线缓存冷启动基准", detail: "触发＝IndexedDB 分片写入合入后。", trigger: "IndexedDB 分片写入合入后", trigger_detail: "IndexedDB 分片写入合入后", status: "todo", state: "waiting", line: 13, file_path: okrFile },
    ];
    return {
      date: today,
      pinned_topics: [...pinnedTopics],
      tasks: [
        {
          id: "v1.4-release",
          kind: "task",
          title: en ? "v1.4 release & /orders pagination fix" : "v1.4 发布与 /orders 分页修复",
          note: en ? "fix-flaky-test landed patch; ready for PR" : "fix-flaky-test 已定位，待开 PR",
          tone: "active",
          worker: "fix-flaky-test",
          workers: [{ name: "fix-flaky-test", label: en ? "orders-flaky" : "分页修复", status: "working" }],
          phases: en ? [
            { text: "Reproduce same-second cursor flake", status: "done" },
            { text: "Add composite sort key & index", status: "done" },
            { text: "Run 200-iter concurrent stress test", status: "doing" },
          ] : [
            { text: "复现同秒订单游标抖动", status: "done" },
            { text: "补齐复合排序键与索引", status: "done" },
            { text: "跑通 200 轮并发压测回归", status: "doing" },
          ],
          progress_done: 2,
          progress_in_progress: 1,
          progress_total: 3,
          path: "tasks/v1.4-release.md",
          file_path: "~/.collie/router/memory/tasks/v1.4-release.md",
          updated_at: ago(14),
        },
        {
          id: "cursor-sort-review",
          kind: "task",
          title: en ? "shop-api #58 cursor sort decision" : "游标排序评审待拍板",
          note: en ? "Waiting for your go-ahead to apply composite cursor" : "等待你确认按评审建议切换复合游标",
          tone: "attn",
          entry_id: eReviewOpt?.id || "",
          phases: en ? [
            { text: "Audit review comment & tie-break impact", status: "done" },
            { text: "Confirm applying composite cursor patch", status: "doing" },
            { text: "Run boundary-page unit tests", status: "todo" },
          ] : [
            { text: "核对评审建议与同秒排序影响", status: "done" },
            { text: "确认按建议切换复合游标键", status: "doing" },
            { text: "补齐边界页单测并回复评审", status: "todo" },
          ],
          progress_done: 1,
          progress_in_progress: 1,
          progress_total: 3,
          path: "tasks/cursor-sort-review.md",
          file_path: "~/.collie/router/memory/tasks/cursor-sort-review.md",
          updated_at: ago(6),
        },
        {
          id: "mobile-lcp",
          kind: "task",
          title: en ? "Mobile homepage LCP & waterfall" : "手机端首屏 LCP 与资源瀑布图",
          note: en ? "Queued right after pagination index rollout" : "排在分页索引上线后启动",
          tone: "idle",
          phases: en ? [
            { text: "Capture critical-path request waterfall", status: "done" },
            { text: "Lazy-load below-the-fold product cards", status: "todo" },
            { text: "Re-test 390px throttled first paint", status: "todo" },
            { text: "Publish before/after comparison", status: "todo" },
          ] : [
            { text: "采集首屏关键资源瀑布图", status: "done" },
            { text: "折叠区图片统一延迟加载", status: "todo" },
            { text: "复测 390px 弱网首屏耗时", status: "todo" },
            { text: "合并指标对比报告", status: "todo" },
          ],
          progress_done: 1,
          progress_total: 4,
          path: "tasks/mobile-lcp.md",
          file_path: "~/.collie/router/memory/tasks/mobile-lcp.md",
          updated_at: ago(60 * 74),
        },
        {
          id: "w:claude-1",
          kind: "ad_hoc",
          ad_hoc: true,
          title: en ? "Homepage dark mode & mobile safe-area alignment" : "首页暗色模式切换与移动端顶部安全区适配排查",
          note: en ? "claude-1 editing Header toggle on macbook" : "claude-1 在 macbook 编写 Header 切换",
          tone: "active",
          worker: "claude-1",
          workers: [{ name: "claude-1", label: en ? "dark-mode" : "首页暗色模式适配", status: "working" }],
          updated_at: ago(38),
        },
      ],
      plans: [o1Items[0], o1Items[1], o1Items[2], o2Items[0], o2Items[1], o1Items[3]],
      okr: {
        exists: true,
        path: "okr.md",
        file_path: okrFile,
        done_exists: true,
        done_path: "okr-done.md",
        done_file_path: okrDoneFile,
        title: en ? "OKR — Active objectives & milestones" : "OKR — 活跃目标与关键推进项",
        objectives: [
          { id: "obj-1", title: en ? "O1 · Stability & first paint" : "O1 · 稳定性与首屏体验", line: 5, items: o1Items },
          { id: "obj-2", title: en ? "O2 · Ops & automation" : "O2 · 工程运维与自动化", line: 11, items: o2Items },
        ],
        counts: { todo: 4, doing: 1, done: 1, ready: 1, total: 6 },
      },
      artifacts: [
        { path: "~/code/shop-api/bench-pagination.html", name: "bench-pagination.html", title: en ? "200-run pagination benchmark" : "200 轮分页压测对比", ext: "html", at: ago(2.5) },
        { path: "~/code/shop-api/docs/orders-benchmark.csv", name: "orders-benchmark.csv", title: "orders-benchmark.csv", ext: "csv", at: ago(2.5) },
        { path: "~/code/shop-api/docs/perf-audit-v1.4.md", name: "perf-audit-v1.4.md", title: en ? "v1.4 latency & index audit" : "v1.4 压测与索引复盘", ext: "md", at: ago(2.5) },
      ],
      timers: timers.filter((t) => t.enabled).slice().sort((a, b) => new Date(a.next_run) - new Date(b.next_run)).map((t) => ({
        id: t.id, spec: t.spec, text: t.text, next_run: t.next_run,
      })),
    };
  };

  // ───────────────────────────── the API
  const json = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
  const demoUploads = new Map();
  let demoUploadSeq = 0;
  // Custom display names for the Devices page rename flow (key "" = the hub
  // itself). Mutated by the rename mock routes and reflected in /api/devices
  // and /api/state so the picker/sidebar sync exactly like the real hub.
  const deviceAliases = { "": "", macbook: "", iphone: "", chrome: "" };
  const demoNormalizeAlias = (raw) => String(raw || "").trim().slice(0, 40);
  const saveDemoUpload = (rawName, body) => {
    const clean = (rawName || "file.png").replace(/^.*[\\/]/, "") || "file.png";
    const blob = body instanceof Blob ? body : new Blob([body || ""]);
    const id = String(++demoUploadSeq).padStart(6, "0");
    const path = `/home/alex/.collie/uploads/demo/${id}-${clean}`;
    demoUploads.set(path, { blob, name: clean, size: blob.size || 0 });
    return { path, name: clean, size: blob.size || 0 };
  };
  const RealXHR = window.XMLHttpRequest;
  if (typeof RealXHR === "function") {
    window.XMLHttpRequest = function DemoXMLHttpRequest() {
      const inner = new RealXHR();
      let mockUrl = null;
      let timers = [];
      let aborted = false;
      const upload = { onprogress: null, onload: null };
      const xhr = {
        upload,
        readyState: 0,
        status: 0,
        statusText: "",
        responseText: "",
        withCredentials: false,
        onload: null,
        onerror: null,
        onabort: null,
        ontimeout: null,
        open(method, url, async = true) {
          const u = new URL(String(url || ""), location.href);
          const idx = u.pathname.indexOf("/api/");
          if (String(method || "").toUpperCase() === "POST" && idx >= 0 && u.pathname.slice(idx) === "/api/uploads") {
            mockUrl = u;
            xhr.readyState = 1;
            return;
          }
          mockUrl = null;
          inner.open(method, url, async);
        },
        setRequestHeader(k, v) { if (!mockUrl) inner.setRequestHeader(k, v); },
        abort() {
          if (!mockUrl) { inner.abort(); return; }
          aborted = true;
          timers.forEach((id) => clearTimeout(id));
          timers = [];
          xhr.readyState = 0;
          xhr.status = 0;
          xhr.onabort?.();
        },
        send(body) {
          if (!mockUrl) {
            inner.withCredentials = xhr.withCredentials;
            inner.onload = () => { xhr.readyState = inner.readyState; xhr.status = inner.status; xhr.statusText = inner.statusText; xhr.responseText = inner.responseText; xhr.onload?.(); };
            inner.onerror = () => xhr.onerror?.();
            inner.onabort = () => xhr.onabort?.();
            inner.ontimeout = () => xhr.ontimeout?.();
            inner.send(body);
            return;
          }
          const total = Math.max(1, body?.size || body?.byteLength || 1024);
          const steps = [[90, 0.28], [210, 0.66], [330, 1]];
          for (const [ms, frac] of steps) {
            timers.push(setTimeout(() => {
              if (aborted) return;
              const loaded = Math.round(total * frac);
              upload.onprogress?.({ lengthComputable: true, loaded, total });
              if (frac >= 1) upload.onload?.();
            }, ms));
          }
          timers.push(setTimeout(() => {
            if (aborted) return;
            const info = saveDemoUpload(mockUrl.searchParams.get("name"), body);
            xhr.readyState = 4;
            xhr.status = 200;
            xhr.statusText = "OK";
            xhr.responseText = JSON.stringify(info);
            xhr.onload?.();
          }, 440));
        },
      };
      return xhr;
    };
  }
  const realFetch = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const u = new URL(typeof input === "string" ? input : input.url, location.href);
    const pi = u.pathname.indexOf("/plugins/");
    if (pi >= 0 && u.pathname.slice(pi) === "/plugins/self-hosted-git/checks") {
      const pq = u.searchParams;
      const viewMode = pq.get("view") || "detail";
      const enLang = pq.get("lang") === "en" || isEn();
      if (viewMode === "summary") {
        return json({
          badges: {
            [eOrderAsk.id]: { value: "12/12", exact: enLang ? "All 12 checks passed" : "全部 12 项检查通过" },
            [eExtReviewAsk.id]: { value: "PR #58", exact: enLang ? "1 review comment awaiting decision" : "1 条评审建议待确认" },
          },
        });
      }
      return json(enLang ? {
        title: "Review checks",
        metrics: [
          { label: "CI checks", value: "12 of 12", exact: "12 passed, 0 failed" },
          { label: "Race stress", value: "200 runs", exact: "go test -race -count=200" },
        ],
        groups: [
          {
            title: "shop-api #58",
            subtitle: "Cursor tie-break & boundary tests",
            collapsed: false,
            rows: [
              { label: "Unit & race tests", value: "PASS (1.24s)" },
              { label: "P99 latency", value: "28.5 ms", exact: "Down from 142.0 ms baseline" },
            ],
          },
        ],
        note: "Read-only declarative summary from self-hosted-git plugin (ID-only request).",
      } : {
        title: "评审检查",
        metrics: [
          { label: "CI 检查", value: "12 / 12", exact: "12 项通过，0 失败" },
          { label: "并发压测", value: "200 轮", exact: "go test -race -count=200" },
        ],
        groups: [
          {
            title: "shop-api #58",
            subtitle: "复合游标排序与边界页单测",
            collapsed: false,
            rows: [
              { label: "单测与竞态检测", value: "通过 (1.24s)" },
              { label: "P99 延迟", value: "28.5 ms", exact: "较 142.0 ms 基线下降 80%" },
            ],
          },
        ],
        note: "来自 self-hosted-git 本地插件的只读声明式摘要（仅按消息/话题 ID 查询，不透传正文）。",
      });
    }
    const i = u.pathname.indexOf("/api/");
    if (i < 0) return realFetch(input, init);
    const isRemoteHome = u.hostname === "home-mac.example.com";
    const p = u.pathname.slice(i), q = u.searchParams, method = (init.method || "GET").toUpperCase();
    let body = {};
    try { body = init.body ? JSON.parse(init.body) : {}; } catch {}
    await wait(60);
    let m;
    if (isRemoteHome) {
      if (p === "/api/state") return json({ ok: true, agents: remoteHomeAgents, shells: [], machines: [{ id: "", name: "home-mac", os: "darwin/arm64", local: true, online: true, version: "v0.4.14", agents: ["claude", "codex"] }] });
      if (p === "/api/external" || p === "/api/history") return json({ sessions: [] });
      if (p === "/api/pair/new") return json({ code: "DEMO2026HOME", expires: new Date(Date.now() + 600000).toISOString(), kind: "browser" });
      if (p === "/api/hubs/register" && method === "POST") return json({ ok: true, existed: true, hub: { key: "h_devbox", name: body.name || "devbox", url: body.url || "" } });
      return json({ ok: true });
    }
    if (p === "/api/session") return json({ ok: true });
    if (p === "/api/state") return json(state());
    if (p === "/api/super") return json(sup());
    if (p === "/api/super/notebook") return json(demoNotebook());
    if (p === "/api/super/today") {
      const nowD = new Date();
      const pad2 = (n) => String(n).padStart(2, "0");
      const fmtYMD = (d) => `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
      const todayYMD = fmtYMD(nowD);
      const reqDate = String(q.get("date") || "").trim() || todayYMD;
      const dt = /^\d{4}-\d{2}-\d{2}$/.test(reqDate)
        ? new Date(Number(reqDate.slice(0, 4)), Number(reqDate.slice(5, 7)) - 1, Number(reqDate.slice(8, 10)))
        : new Date(nowD.getFullYear(), nowD.getMonth(), nowD.getDate());
      const prevD = new Date(dt.getFullYear(), dt.getMonth(), dt.getDate() - 1);
      const nextD = new Date(dt.getFullYear(), dt.getMonth(), dt.getDate() + 1);
      const isToday = reqDate === todayYMD;
      const en = isEn();
      if (isToday) {
        const nb = demoNotebook();
        const doneArts = (nb.artifacts || []).slice(0, 2).map((a) => ({
          kind: a.kind || "file", path: a.path || "", url: a.url || "",
          name: a.name || a.title || "", title: a.title || a.name || "", ext: a.ext || "", at: a.at || nowD.toISOString(),
        }));
        const remTimers = (nb.timers || []).slice(0, 2).map((tm) => {
          const td = new Date(tm.next_run || Date.now() + 3600000);
          return {
            id: tm.id, time: `${pad2(td.getHours())}:${pad2(td.getMinutes())}`,
            next_run: td.toISOString(), title: tm.text || tm.topic || "", spec: tm.spec || "", topic: tm.topic || "",
          };
        });
        return json({
          date: todayYMD,
          is_today: true,
          prev_date: fmtYMD(prevD),
          recent: [
            {
              topic: en ? "Orders pagination" : "订单分页修复",
              title: en ? "Orders pagination" : "订单分页修复",
              root_id: eOrderAsk?.id || "e1",
              latest_id: eOrderAsk?.id || "e1",
              latest_at: new Date(Date.now() - 8 * 60000).toISOString(),
              time: `${pad2(nowD.getHours())}:${pad2(Math.max(0, nowD.getMinutes() - 8))}`,
              summary: en ? "Composite cursor tie-break passed 200 race runs; awaiting PR approval." : "复合游标排序已通过 200 轮竞态压测，等待确认开 PR。",
              summary_source: "explicit",
              status: "attn",
              unread: true,
            },
          ],
          done: [
            {
              topic: en ? "v1.4 release notes" : "v1.4 发布复盘",
              title: en ? "v1.4 release notes" : "v1.4 发布复盘",
              root_id: eExtReviewAsk?.id || "e2",
              latest_id: eExtReviewAsk?.id || "e2",
              latest_at: new Date(Date.now() - 55 * 60000).toISOString(),
              time: `${pad2(Math.max(0, nowD.getHours() - 1))}:15`,
              summary: en ? "Benchmark report and rollout checklist compiled and archived." : "压测对比报告与灰度检查单已整理落盘。",
              summary_source: "explicit",
              status: "done",
              closed: true,
              done_reason: "closed",
              artifacts: doneArts,
            },
          ],
          remaining_timers: remTimers,
          quiet: [
            {
              id: "tm-quiet-ci",
              kind: "custom",
              title: en ? "Staging dependency drift check" : "依赖漂移巡检",
              time: `${pad2(Math.max(0, nowD.getHours() - 2))}:00`,
              fired_at: new Date(Date.now() - 120 * 60000).toISOString(),
              status: "silent",
              reason_kind: "check_cmd",
              reason: en ? "Checked — no changes" : "检查脚本无新增输出",
            },
            {
              id: "builtin:stale_follow",
              kind: "stale_follow",
              title: en ? "Stale item nudge" : "滞留事项轻提醒",
              time: "09:30",
              fired_at: new Date(nowD.getFullYear(), nowD.getMonth(), nowD.getDate(), 9, 30, 0).toISOString(),
              status: "skipped",
              reason_kind: "no_signals",
              reason: en ? "No signals to report" : "未检测到需汇报事项",
            },
          ],
          stats: {
            recent_count: 1, done_count: 1, artifact_count: doneArts.length,
            remaining_timer_count: remTimers.length, quiet_count: 2, open_pending_count: 1, active_worker_count: 1, wrapped_up: false,
          },
        });
      }
      const nextStr = fmtYMD(nextD);
      return json({
        date: reqDate,
        is_today: false,
        prev_date: fmtYMD(prevD),
        next_date: nextStr <= todayYMD ? nextStr : "",
        recent: [],
        done: [],
        remaining_timers: [],
        quiet: [],
        stats: { recent_count: 0, done_count: 0, artifact_count: 0, remaining_timer_count: 0, quiet_count: 0, open_pending_count: 0, active_worker_count: 0, wrapped_up: false },
      });
    }
    if (p === "/api/super/settings") {
      if (method === "POST" || method === "PATCH") {
        if (body.settings) settings.settings = { ...settings.settings, ...body.settings };
        if (typeof body.auto_update === "boolean") settings.settings.auto_update = body.auto_update;
        if (typeof body.plugin_safe_auto_update === "boolean") settings.settings.plugin_safe_auto_update = body.plugin_safe_auto_update;
        if (typeof body.delegate_decision_enabled === "boolean") {
          settings.settings.delegate_decision_enabled = body.delegate_decision_enabled;
          demoUIPrefs.delegate_decision_enabled = body.delegate_decision_enabled;
          demoUIPrefs.updated_at = Math.max(Date.now(), demoUIPrefs.updated_at + 1);
        }
        if (typeof body.delegate_decision_label === "string") {
          const cleanLbl = demoCleanDelegateLabel(body.delegate_decision_label).slice(0, 24);
          settings.settings.delegate_decision_label = cleanLbl;
          demoUIPrefs.delegate_decision_label = cleanLbl;
          demoUIPrefs.updated_at = Math.max(Date.now(), demoUIPrefs.updated_at + 1);
        }
        pushAll();
      }
      if (typeof settings.settings.auto_update !== "boolean") settings.settings.auto_update = true;
      if (typeof settings.settings.plugin_safe_auto_update !== "boolean") settings.settings.plugin_safe_auto_update = false;
      if (typeof settings.settings.delegate_decision_enabled !== "boolean") settings.settings.delegate_decision_enabled = true;
      if (typeof settings.settings.delegate_decision_label !== "string") settings.settings.delegate_decision_label = "";
      return json(settings);
    }
    if (p === "/api/super/router/recover" && method === "POST") {
      if (body && body.restore_primary) {
        routerHandover = false;
        routerStatus = "idle";
        pushAll();
        return json({ ok: true, mode: "restart", kind: settings.settings.router_kind, model: settings.settings.router_model || "", label: settings.settings.router_kind, settings: settings.settings }, 202);
      }
      const ent = entries.find((e) => e.id === body.entry_id);
      const idx = Number(body.option_index);
      const opt = ent && Array.isArray(ent.switch_options) ? ent.switch_options[idx] : null;
      if (!ent || !opt) return json({ error: "quota switch options not found", code: "recover_failed" }, 400);
      settings.settings.router_kind = opt.kind || settings.settings.router_kind;
      settings.settings.router_model = opt.model || "";
      ent.pick = { state: "picked", text: opt.label, at: new Date().toISOString() };
      routerRun = routerSig(settings.settings);
      routerStatus = "idle";
      pushAll();
      return json({ ok: true, mode: "restart", kind: opt.kind, model: opt.model || "", label: opt.label, target: opt.label, requeued: 1, settings: settings.settings }, 202);
    }
    if (p === "/api/super/router/restart" && method === "POST") {
      if (body && body.handover) {
        if (routerHandover) {
          return json({ error: "a handover is already in progress", code: "handover_in_progress" }, 409);
        }
        if (routerStatus !== "idle" && routerStatus !== "done") {
          return json({ error: "collie is still answering; wait for the turn to finish", code: "router_busy" }, 409);
        }
        routerHandover = true;
        pushAll();
        setTimeout(() => {
          routerHandover = false;
          routerRun = routerSig(settings.settings);
          routerStatus = "idle";
          pushAll();
        }, 900);
        return json({ ok: true, mode: "handover", pct: 23 }, 202);
      }
      routerHandover = false;
      routerRun = routerSig(settings.settings);
      routerStatus = "idle";
      pushAll();
      return json({ ok: true, mode: "restart" }, 202);
    }
    if (p === "/api/seen" && method === "POST") {
      const pane = String(body.pane || "").trim();
      let changed = false;
      if (pane) {
        for (const a of agents) {
          if (a.pane_id !== pane) continue;
          if (a.status === "done") { a.status = "idle"; changed = true; }
          else if (a.status === "error" && !a.seen) { a.seen = true; changed = true; }
        }
        for (const w of workers) {
          if (w.pane_id === pane && w.status === "done") { w.status = "idle"; changed = true; }
        }
        if (changed) pushAll();
      }
      return json({ ok: true });
    }
    if (p === "/api/super/seen") return json({ ok: true });
    if (p === "/api/super/typing") return json({ ok: true });
    if (p === "/api/chat/read" && method === "POST") {
      const cand = String(body.entry_id || body.last_read_entry_id || "").trim();
      if (!/^e[0-9]+$/.test(cand) || idN(cand) <= 0) return json({ error: "invalid entry_id" }, 400);
      const changed = idN(cand) > idN(lastReadEntryId);
      if (changed) {
        lastReadEntryId = cand;
        pushAll();
      }
      return json({ ok: true, last_read_entry_id: lastReadEntryId, changed });
    }
    const applyDemoReaction = (reqBody) => {
      const cand = String(reqBody.entry_id || reqBody.id || reqBody.re || "").trim().replace(/^#/, "");
      if (!/^e[0-9]+$/.test(cand)) return json({ error: "invalid entry_id" }, 400);
      const hit = entries.find((e) => e.id === cand) || earlierEntries.find((e) => e.id === cand);
      if (!hit) return json({ error: "找不到这条消息" }, 404);
      const remove = !!(reqBody.off || reqBody.remove || reqBody.reset);
      const rawKind = String(reqBody.kind || "").trim().toLowerCase();
      const kind = rawKind === "clap" || rawKind === "downvote" || rawKind === "ack" || rawKind === "watching" || rawKind === "approved" ? rawKind : "";
      if ((!remove && !kind) || (remove && rawKind && !kind)) return json({ error: "invalid reaction kind" }, 400);
      const isFb = kind === "clap" || kind === "downvote";
      if (isFb && hit.role !== "collie") return json({ error: kind === "clap" ? "只能给 Collie 的回复点赞" : "只能给 Collie 的回复点踩" }, 400);
      if (!isFb && hit.role !== "user" && hit.role !== "collie") return json({ error: "只能给主对话中的消息贴轻表态" }, 400);
      const by = isFb ? "you" : (String(reqBody.by || "").trim().toLowerCase() === "you" ? "you" : "collie");
      const curList = Array.isArray(hit.reactions) ? hit.reactions.map((r) => ({ ...r })) : [];
      if (!curList.some((r) => r.by === "you")) {
        const legClaps = Math.max(0, Math.min(50, Math.floor(Number(hit.claps) || 0)));
        if (legClaps > 0) curList.push({ kind: "clap", by: "you", count: legClaps });
        else if (hit.downvoted) curList.push({ kind: "downvote", by: "you" });
      }
      const existIdx = curList.findIndex((r) => r.by === by);
      let changed = false;
      const nowIso = new Date().toISOString();
      if (remove) {
        if (existIdx >= 0 && (!kind || curList[existIdx].kind === kind)) {
          curList.splice(existIdx, 1);
          changed = true;
        }
      } else if (kind === "clap") {
        const curCount = existIdx >= 0 && curList[existIdx].kind === "clap" ? Math.max(0, Math.min(50, Math.floor(Number(curList[existIdx].count) || 0))) : 0;
        let nextCount = curCount;
        if (typeof reqBody.count === "number") {
          if (reqBody.count < 0) return json({ error: "claps must be >= 0" }, 400);
          nextCount = Math.max(0, Math.min(50, Math.floor(reqBody.count)));
        } else if (typeof reqBody.delta === "number") {
          nextCount = Math.max(0, Math.min(50, curCount + Math.trunc(reqBody.delta)));
        } else if (reqBody.toggle) {
          nextCount = curCount > 0 ? 0 : 1;
        } else {
          nextCount = Math.max(0, Math.min(50, curCount + 1));
        }
        if (nextCount <= 0) {
          if (existIdx >= 0 && curList[existIdx].kind === "clap") {
            curList.splice(existIdx, 1);
            changed = true;
          }
        } else if (existIdx < 0 || curList[existIdx].kind !== "clap" || curList[existIdx].count !== nextCount) {
          const rec = { kind: "clap", by: "you", count: nextCount, at: nowIso };
          if (existIdx >= 0) curList[existIdx] = rec;
          else curList.push(rec);
          changed = true;
        }
      } else if (reqBody.toggle && existIdx >= 0 && curList[existIdx].kind === kind) {
        curList.splice(existIdx, 1);
        changed = true;
      } else {
        const note = typeof reqBody.note === "string" ? reqBody.note.replace(/\s+/g, " ").trim() : "";
        if (existIdx < 0 || curList[existIdx].kind !== kind || (curList[existIdx].note || "") !== note) {
          const rec = note ? { kind, by, note, at: nowIso } : { kind, by, at: nowIso };
          if (existIdx >= 0) curList[existIdx] = rec;
          else curList.push(rec);
          changed = true;
        }
      }
      curList.sort((a, b) => (a.by === "collie" ? 0 : 1) - (b.by === "collie" ? 0 : 1));
      if (changed) {
        if (curList.length) hit.reactions = curList;
        else delete hit.reactions;
        delete hit.claps;
        delete hit.downvoted;
        pushAll();
      }
      const clapRec = curList.find((r) => r.by === "you" && r.kind === "clap");
      const claps = clapRec ? clapRec.count : 0;
      const downvoted = curList.some((r) => r.by === "you" && r.kind === "downvote");
      return json({ ok: true, entry_id: cand, reactions: curList, silent_ack: !!hit.silent_ack, claps, downvoted, max: 50, changed });
    };
    if (p === "/api/super/react" && method === "POST") {
      return applyDemoReaction(body);
    }
    if (p === "/api/chat/clap" && method === "POST") {
      const req = { entry_id: body.entry_id || body.id, kind: "clap", by: "you" };
      if (body.reset) req.remove = true;
      else if (typeof body.claps === "number") req.count = body.claps;
      else req.delta = typeof body.delta === "number" ? body.delta : 1;
      return applyDemoReaction(req);
    }
    if (p === "/api/chat/downvote" && method === "POST") {
      const req = { entry_id: body.entry_id || body.id, kind: "downvote", by: "you" };
      if (typeof body.downvoted === "boolean") {
        if (!body.downvoted) req.remove = true;
      } else {
        req.toggle = true;
      }
      return applyDemoReaction(req);
    }
    if (p === "/api/super/dismiss") {
      if (body.id) {
        const ent = entries.find((e) => e.id === body.id) || earlierEntries.find((e) => e.id === body.id);
        if (!ent || ent.options?.length || ent.check) dismissed.add(body.id);
        if (ent && ent.role === "collie" && ent.options?.length && (!ent.pick || ent.pick.state === "receded")) {
          ent.pick = { state: "dismissed", at: new Date().toISOString() };
        }
      }
      pushAll();
      return json({ ok: true });
    }
    if (p === "/api/super/dismiss-all") {
      const targets = Array.isArray(body.ids) && body.ids.length ? body.ids : computePending().map((x) => x.id);
      const done = [];
      const nowIso = new Date().toISOString();
      for (const id of targets) {
        if (!id) continue;
        let changed = false;
        const ent = entries.find((e) => e.id === id) || earlierEntries.find((e) => e.id === id);
        if ((!ent || ent.options?.length || ent.check) && !dismissed.has(id)) {
          dismissed.add(id);
          changed = true;
        }
        if (ent && ent.role === "collie" && ent.options?.length && (!ent.pick || ent.pick.state === "receded")) {
          ent.pick = { state: "dismissed", at: nowIso };
          changed = true;
        }
        if (changed) done.push(id);
      }
      pushAll();
      return json({ ok: true, dismissed: done, count: done.length });
    }
    if (p === "/api/super/pin") {
      const on = typeof body.pinned === "boolean" ? body.pinned : !!body.on;
      const idx = pinnedIds.indexOf(body.id);
      if (on && body.id && idx < 0) pinnedIds.push(body.id);
      else if (!on && idx >= 0) pinnedIds.splice(idx, 1);
      pushAll();
      return json({ ok: true, pinned: on, on });
    }
    if (p === "/api/super/topics/pin") {
      const on = typeof body.pinned === "boolean" ? body.pinned : !!body.on;
      const topic = String(body.topic || "").trim();
      if (!topic) return json({ error: "topic is required" }, 400);
      const norm = topic.toLowerCase();
      if (on) {
        const idx = pinnedTopics.findIndex((t) => String(t || "").trim().toLowerCase() === norm);
        if (idx < 0) pinnedTopics.push(topic);
      } else {
        for (let i = pinnedTopics.length - 1; i >= 0; i--) {
          if (String(pinnedTopics[i] || "").trim().toLowerCase() === norm) pinnedTopics.splice(i, 1);
        }
      }
      pushAll();
      return json({ ok: true, topic, pinned: on, pinned_topics: [...pinnedTopics] });
    }
    if (p === "/api/super/topics/view") {
      const id = (q.get("entry") || "").trim();
      const titleLow = (q.get("topic") || "").trim().toLowerCase();
      const topic = demoTopics(computePending()).find((t) =>
        (id && (t.root_id === id || t.entry_ids.includes(id))) ||
        (titleLow && (String(t.topic || "").trim().toLowerCase() === titleLow || String(t.title || "").trim().toLowerCase() === titleLow))
      );
      if (!topic) return json({ error: "topic not found" }, 404);
      const messages = new Map([...earlierEntries, ...entries].map((e) => [e.id, e]));
      return json({ topic, entries: topic.entry_ids.map((key) => messages.get(key)).filter(Boolean) });
    }
    if (p === "/api/super/earlier") { // earlier history pages, anchor window, after pagination, + legacy `until`
      const allPool = [...earlierEntries, ...entries];
      if (q.has("anchor")) {
        const anchorN = idN(q.get("anchor"));
        if (anchorN <= 0) return json({ error: "anchor?" }, 400);
        const win = Math.min(200, Math.max(1, parseInt(q.get("win") || "120", 10) || 120));
        const olderAll = allPool.filter((e) => idN(e.id) < anchorN);
        const newerAll = allPool.filter((e) => idN(e.id) >= anchorN);
        const hasOlder = olderAll.length > win;
        const olderSlice = hasOlder ? olderAll.slice(olderAll.length - win) : olderAll;
        const hasAnchor = newerAll.length > 0 && idN(newerAll[0].id) === anchorN;
        const wantNewer = hasAnchor ? win + 1 : win;
        const hasNewer = newerAll.length > wantNewer;
        const newerSlice = hasNewer ? newerAll.slice(0, wantNewer) : newerAll;
        const out = [...olderSlice, ...newerSlice];
        return json({
          entries: out,
          more: hasOlder,
          has_older: hasOlder,
          has_newer: hasNewer,
          oldest_id: out[0]?.id || "",
          newest_id: out[out.length - 1]?.id || "",
        });
      }
      if (q.has("after")) {
        const afterN = idN(q.get("after"));
        if (afterN <= 0) return json({ error: "after?" }, 400);
        const lim = Math.min(200, Math.max(1, parseInt(q.get("limit") || "80", 10) || 80));
        const pool = allPool.filter((e) => idN(e.id) > afterN);
        const hasNewer = pool.length > lim;
        const slice = hasNewer ? pool.slice(0, lim) : pool;
        return json({
          entries: slice,
          more: hasNewer,
          has_newer: hasNewer,
          oldest_id: slice[0]?.id || "",
          newest_id: slice[slice.length - 1]?.id || "",
        });
      }
      const beforeN = idN(q.get("before")), untilN = idN(q.get("until"));
      const pool = earlierEntries.filter((e) => idN(e.id) < beforeN);
      if (!pool.length) return json({ more: false, has_older: false, entries: [], oldest_id: "", newest_id: "" });
      const pageSize = Math.min(200, Math.max(1, parseInt(q.get("limit") || "4", 10) || 4));
      let slice;
      if (untilN > 0 && untilN < beforeN) {
        const idx = pool.findIndex((e) => idN(e.id) >= untilN);
        const start = idx < 0 ? 0 : Math.max(0, idx - 2);
        slice = pool.slice(start);
        return json({ more: start > 0, has_older: start > 0, entries: slice, oldest_id: slice[0]?.id || "", newest_id: slice[slice.length - 1]?.id || "" });
      }
      const start = Math.max(0, pool.length - pageSize);
      slice = pool.slice(start);
      return json({ more: start > 0, has_older: start > 0, entries: slice, oldest_id: slice[0]?.id || "", newest_id: slice[slice.length - 1]?.id || "" });
    }
    if (p === "/api/super/search") {
      const idN = (id) => parseInt(String(id || "").replace(/^[a-z]+/i, ""), 10) || 0;
      const rawQ = (q.get("q") || "").trim();
      const roleFilter = (q.get("role") || "").trim().toLowerCase();
      const lim = Math.min(50, Math.max(1, parseInt(q.get("limit") || "30", 10) || 30));
      const decodeCursor = (raw) => {
        const s = String(raw || "").trim();
        if (!s) return 0;
        try {
          const dec = atob(s.replace(/-/g, "+").replace(/_/g, "/"));
          if (dec.startsWith("o:")) {
            const n = parseInt(dec.slice(2), 10);
            if (n > 0) return n;
          }
        } catch (_e) {}
        const n = parseInt(s, 10);
        return n > 0 ? n : 0;
      };
      const encodeCursor = (off) => (off > 0 ? btoa("o:" + off).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "") : "");
      const off = decodeCursor(q.get("cursor") || "");
      const all = [...earlierEntries, ...entries].filter((e) => e.role === "user" || e.role === "collie");
      const cleanAttachName = (p) => {
        const base = String(p || "").trim().replace(/[?#].*$/, "").replace(/[\\/]+$/, "").split(/[\\/]/).pop() || "";
        return base.replace(/^[0-9a-f]{6}-(?=.+)/i, "").trim() || base;
      };
      const cleanOne = (e, withLinks) => {
        let t = String(e.text || "");
        const pickIdx = t.indexOf("\n\n[The human picked");
        if (pickIdx >= 0) t = t.slice(0, pickIdx);
        const attNames = [];
        const mlIdx = Math.max(t.lastIndexOf("附件：\n"), t.lastIndexOf("附件:\n"));
        if (mlIdx >= 0 && (mlIdx === 0 || t[mlIdx - 1] === "\n")) {
          const after = t.slice(mlIdx + 4).split("\n").map((l) => l.replace(/^[ \t]*[-•]\s+/, "").trim()).filter(Boolean);
          if (after.length) {
            t = t.slice(0, mlIdx).trimEnd();
            for (const p of after) {
              const name = cleanAttachName(p);
              if (name && !attNames.includes(name)) attNames.push(name);
            }
          }
        }
        t = t.replace(/\s*📎\s*/g, " ")
          .replace(/(?:~\/|[a-z]:\\|\/)[^\s"'`<>\]\)]*?[\\/]\.collie[\\/](?:uploads|images)[\\/][^\s"'`<>\]\)]+/gi, (m) => cleanAttachName(m))
          .replace(/```[^\n`]*\n?([\s\S]*?)(?:```|$)/g, " $1 ");
        if (!withLinks) t = t.replace(/\[image:[^\]]+\]/gi, " ").replace(/\[([^\]\n]+)\]\([^)\n]+\)/g, "$1");
        else t = t.replace(/\[([^\]\n]+)\]\(([^)\n]+)\)/g, "$1 ($2)") + (e.options?.length ? " " + e.options.join(" / ") : "");
        let out = t.split("\n").map((l) => l.replace(/^\s*(?:[#>*•]+|-\s)\s*/, "").replace(/\*\*|__|`/g, "").trim()).filter(Boolean).join(" ").replace(/\s+/g, " ").trim();
        if (attNames.length) {
          const attTxt = "附件：" + attNames.join("、");
          out = out ? `${out} ${attTxt}` : attTxt;
        }
        return out;
      };
      if (!rawQ) {
        if (roleFilter === "user") {
          const ordered = all.slice().sort((a, b) => idN(a.id) - idN(b.id));
          const directRe = new Map();
          const directOrigin = new Map();
          const collieAt = new Map();
          const normTopic = (s) => String(s || "").trim().toLowerCase();
          const cleanReply = (c) => {
            const raw = cleanOne(c, false);
            return raw.length > 120 ? raw.slice(0, 120).trimEnd() + "…" : raw;
          };
          ordered.forEach((entry, idx) => {
            if (entry.role !== "collie" || entry.tone === "peer-note" || entry.tone === "quota-switch" || entry.switch_options?.length) return;
            const snip = cleanReply(entry);
            if (!snip) return;
            const refId = String(entry.in_reply_to || entry.re?.entry || "").trim();
            const originId = !refId ? String(entry.turn_origin || "").trim() : "";
            const seqBlocked = !!(refId || originId || String(entry.ref || "").trim() || String(entry.re?.worker || "").trim() || String(entry.re?.who || "").trim() === "定时");
            const info = { idx, rawTopic: String(entry.topic || "").trim(), topic: normTopic(entry.topic), snippet: snip, seqBlocked };
            collieAt.set(idx, info);
            if (refId) directRe.set(refId, info);
            else if (originId) directOrigin.set(originId, info);
          });
          const replyByUserId = new Map();
          ordered.forEach((u, idx) => {
            if (u.role !== "user") return;
            const uTopic = normTopic(u.topic);
            let chosen = null;
            const dRe = directRe.get(u.id);
            const dOr = directOrigin.get(u.id);
            if (dRe && dRe.idx > idx) chosen = dRe;
            else if (dOr && dOr.idx > idx) chosen = dOr;
            else if (!u.silent_ack) {
              for (let j = idx + 1; j < ordered.length; j++) {
                const next = ordered[j];
                if (next.role === "user") {
                  if (u.in_place || !next.in_place) break;
                  continue;
                }
                if (next.role !== "collie") continue;
                const cand = collieAt.get(j);
                if (!cand || cand.seqBlocked) continue;
                if (uTopic && cand.topic && uTopic !== cand.topic) continue;
                chosen = cand;
                break;
              }
            }
            if (chosen) replyByUserId.set(u.id, { snippet: chosen.snippet, topic: chosen.rawTopic });
          });
          const mine = all.filter((e) => e.role === "user").sort((a, b) => idN(b.id) - idN(a.id));
          const page = mine.slice(off, off + lim).map((e) => {
            const matched = replyByUserId.get(e.id) || null;
            const topicStr = String(e.topic || "").trim() || matched?.topic || "";
            const rawSnip = cleanOne(e, false) || String(e.text || "").trim();
            const sn = rawSnip.length > 140 ? rawSnip.slice(0, 140).trimEnd() + "…" : rawSnip;
            const replySnip = matched?.snippet || "";
            return {
              id: e.id,
              role: "user",
              at: e.at,
              snippet: sn,
              ...(replySnip ? { reply_snippet: replySnip } : {}),
              kind: "entry",
              ...(topicStr ? { topic: topicStr, title: topicStr } : {}),
              ...(e.in_place && e.re?.entry ? { in_place: true, target_id: e.re.entry } : {}),
            };
          });
          const hasMore = off + page.length < mine.length;
          return json({
            query: "",
            scope: "chat",
            results: page,
            total: mine.length,
            has_more: hasMore,
            ...(hasMore ? { next_cursor: encodeCursor(off + page.length) } : {}),
          });
        }
        return json({ query: "", results: [], total: 0, has_more: false });
      }
      const terms = [...new Set(rawQ.toLowerCase().split(/\s+/).filter(Boolean))];
      const snipOf = (text) => {
        const low = text.toLowerCase();
        for (const tm of terms) if (!low.includes(tm)) return null;
        const i0 = low.indexOf(terms[0]);
        if (text.length <= 140) return text;
        let s = Math.max(0, i0 - 36), end = Math.min(text.length, s + 140);
        s = Math.max(0, end - 140);
        return (s > 0 ? "…" : "") + text.slice(s, end).trim() + (end < text.length ? "…" : "");
      };
      if (q.get("scope") === "topic") {
        const hits = [];
        const seen = new Set();
        for (const t of demoTopics(computePending())) {
          const label = String(t.topic || "").trim();
          if (!label) continue;
          const key = label.toLowerCase();
          if (seen.has(key)) continue;
          if (snipOf(label) === null) continue;
          seen.add(key);
          hits.push({
            id: label,
            kind: "topic",
            title: label,
            snippet: label,
            at: t.latest_at,
            thread: "chat:main",
            route: { scope: "topic", topic: label, entry: t.latest_id || t.root_id || "", thread: "chat:main" },
          });
        }
        hits.sort((a, b) => new Date(b.at) - new Date(a.at));
        return json({ query: rawQ, scope: "topic", results: hits.slice(0, lim), total: hits.length, has_more: hits.length > lim });
      }
      if (q.get("scope") === "worker") {
        const hits = [];
        for (const w of workers) {
          const title = w.label || w.name;
          const snippet = snipOf([title, w.name, w.task, w.note, w.last_report, w.last_error, w.cwd, w.kind].filter(Boolean).join(" "));
          if (snippet === null) continue;
          hits.push({
            id: w.name, kind: "worker", title, at: w.report_at || w.created_at, snippet,
            route: {
              scope: "worker", worker: w.name, status: w.status, ended: !!w.ended, session: w.session,
              machine: w.machine, created_at: w.created_at, ended_at: w.ended_at,
            },
          });
        }
        return json({ query: rawQ, scope: "worker", results: hits.slice(0, lim), total: hits.length, has_more: hits.length > lim });
      }
      if (q.get("scope") === "memory") {
        const hits = [];
        for (const f of memory.files || []) {
          const title = demoMemTitle(f.text) || f.name;
          const snippet = snipOf([title, f.name, f.text].filter(Boolean).join(" "));
          if (snippet === null) continue;
          hits.push({
            id: f.name, kind: "memory", title, at: f.mod, snippet,
            route: { scope: "memory", kind: "memory", rel: f.legacy ? f.name : "memory/" + f.name, path: f.name },
          });
        }
        for (const d of memory.dreams || []) {
          const title = demoMemTitle(d.text) || d.name;
          const snippet = snipOf([title, d.name, d.text].filter(Boolean).join(" "));
          if (snippet === null) continue;
          hits.push({
            id: "dreams/" + d.name, kind: "dream", title, at: d.mod, snippet,
            route: { scope: "memory", kind: "dream", rel: "dreams/" + d.name, path: "dreams/" + d.name },
          });
        }
        return json({ query: rawQ, scope: "memory", results: hits.slice(0, lim), total: hits.length, has_more: hits.length > lim });
      }
      const hits = [];
      for (const e of all) {
        if (roleFilter === "user" && e.role !== "user") continue;
        const topicStr = String(e.topic || "").trim();
        const sn = snipOf(cleanOne(e, false)) ?? snipOf(cleanOne(e, true)) ?? (topicStr && snipOf(topicStr) !== null ? (cleanOne(e, false) || topicStr) : null);
        if (sn !== null) {
          hits.push({
            id: e.id,
            role: e.role,
            at: e.at,
            snippet: sn,
            ...(topicStr ? { topic: topicStr } : {}),
            ...(e.in_place && e.re?.entry ? { in_place: true, target_id: e.re.entry } : {}),
          });
        }
      }
      hits.sort((a, b) => idN(b.id) - idN(a.id) || new Date(b.at) - new Date(a.at));
      const page = hits.slice(off, off + lim);
      const hasMore = off + page.length < hits.length;
      return json({
        query: rawQ,
        results: page,
        total: hits.length,
        has_more: hasMore,
        ...(hasMore ? { next_cursor: encodeCursor(off + page.length) } : {}),
      });
    }
    if (p === "/api/super/lark") return json({ ready: true, who: "Alex" });
    if (p === "/api/super/integrations") {
      return json({
        integrations: [demoFeishu, demoGitHub, demoGitCLI],
        summary: sup().integrations_summary,
        hook_key: settings.hook_key,
        notify: {
          notify_webhook: settings.settings.notify_webhook || "",
          notify_lark: !!settings.settings.notify_lark,
          notify_level: settings.settings.notify_level || "quiet",
        },
      });
    }
    if (p === "/api/super/plugins" && method === "GET") {
      return json({
        plugins: demoPlugins.map(demoPluginView),
        errors: [],
        summary: sup().plugins_summary,
        safe_auto_update: !!settings.settings.plugin_safe_auto_update,
      });
    }
    if (p === "/api/super/plugins/install/preview" && method === "POST") {
      const src = String(body.source || "").trim();
      if (!src || /^(?:http:\/\/|file:\/\/|ext::|git:\/\/|-)/i.test(src)) {
        return json({ error: "unsupported or insecure source protocol" }, 400);
      }
      const slug = src.replace(/\.git$/i, "").split(/[\\/]/).filter(Boolean).pop() || "local-webhook-relay";
      const id = slug.toLowerCase().replace(/[^a-z0-9_-]/g, "-").replace(/^-+|-+$/g, "").slice(0, 32) || "local-plugin";
      const tok = "demo-pv-" + Math.random().toString(36).slice(2, 10);
      const item = {
        id,
        name: id.split(/[-_]/).map((w) => (w ? w[0].toUpperCase() + w.slice(1) : "")).join(" "),
        subtitle: "本地声明式插件",
        description: `从 ${src} 预检的声明式本地插件清单（演示模式）。`,
        kind: "service",
        version: "0.1.0",
        icon: "plug",
        target_dir: `~/.collie/plugins/${id}`,
        already_installed: demoPlugins.some((x) => x.id === id),
        manifest_sha256: "demo-sha256",
        commands: {
          status_cmd: [`~/.collie/plugins/${id}/bin/ctl`, "status", "--json"],
          start_cmd: [`~/.collie/plugins/${id}/bin/ctl`, "start"],
          stop_cmd: [`~/.collie/plugins/${id}/bin/ctl`, "stop"],
        },
        config_schema: [{ key: "endpoint", label: "服务地址", type: "string", default: "http://127.0.0.1:9440" }],
      };
      demoPluginPreviewMap.set(tok, { source: src, ref: body.ref || "", items: [item] });
      return json({
        preview_token: tok,
        source_type: /^https:\/\//i.test(src) ? "git_https" : /^(?:ssh:\/\/|git@)/i.test(src) ? "git_ssh" : "local",
        resolved_ref: body.ref || "main",
        commit: "local directory",
        plugins: [item],
      });
    }
    if (p === "/api/super/plugins/install" && method === "POST") {
      const pv = demoPluginPreviewMap.get(body.preview_token);
      if (!pv) return json({ error: "preview_token expired" }, 400);
      demoPluginPreviewMap.delete(body.preview_token);
      const sel = new Set(Array.isArray(body.selected_ids) && body.selected_ids.length ? body.selected_ids : pv.items.map((x) => x.id));
      const added = [];
      for (const item of pv.items) {
        if (!sel.has(item.id)) continue;
        const created = {
          id: item.id, name: item.name, subtitle: item.subtitle, description: item.description,
          kind: item.kind, version: item.version, icon: item.icon, enabled: false, state: "disabled",
          raw_state: "stopped", summary: "已安装 · 尚未启动", error: "",
          install_dir: item.target_dir, source: pv.source, manager: "local command",
          config_path: `${item.target_dir}/config.json`, log_source: `${item.target_dir}/plugin.log`,
          capabilities: { start: true, stop: true, restart: true, check: true, logs: true, config: true, update: true, uninstall: true, toggle: true },
          config_schema: item.config_schema, _config: { endpoint: "http://127.0.0.1:9440" }, _secretSet: {},
          _logs: [`${new Date().toISOString()} INFO installed ${item.id} v${item.version}`],
        };
        const idx = demoPlugins.findIndex((x) => x.id === item.id);
        if (idx >= 0) demoPlugins[idx] = created; else demoPlugins.push(created);
        added.push(demoPluginView(created));
      }
      pushAll();
      return json({ ok: true, plugins: added });
    }
    const plugActM = /^\/api\/super\/plugins\/([^/]+)\/action$/.exec(p);
    if (plugActM && method === "POST") {
      const pid = decodeURIComponent(plugActM[1]);
      const item = demoPlugins.find((x) => x.id === pid);
      if (!item) return json({ error: "unknown plugin" }, 404);
      const act = String(body.action || "");
      if (act === "stop") { item.enabled = false; item.state = "disabled"; item.summary = "已停止"; }
      else { item.enabled = true; item.state = "connected"; item.error = ""; item.summary = "运行正常（演示模式）"; }
      item._logs.push(`${new Date().toISOString()} INFO action=${act} ok`);
      pushAll();
      return json({ ok: true, plugin: demoPluginView(item), output: "ok" });
    }
    const plugAutoM = /^\/api\/super\/plugins\/([^/]+)\/autostart$/.exec(p);
    if (plugAutoM && method === "POST") {
      const pid = decodeURIComponent(plugAutoM[1]);
      const item = demoPlugins.find((x) => x.id === pid);
      if (!item) return json({ error: "unknown plugin" }, 404);
      item.auto_start = !!body.auto_start;
      pushAll();
      return json({ ok: true, plugin: demoPluginView(item) });
    }
    const plugCfgM = /^\/api\/super\/plugins\/([^/]+)\/config$/.exec(p);
    if (plugCfgM) {
      const pid = decodeURIComponent(plugCfgM[1]);
      const item = demoPlugins.find((x) => x.id === pid);
      if (!item) return json({ error: "unknown plugin" }, 404);
      if (method === "GET") {
        return json({ schema: item.config_schema || [], values: item._config || {}, secret_set: item._secretSet || {}, config_path: item.config_path });
      }
      if (method === "POST") {
        item._config = { ...(item._config || {}), ...(body.values || {}) };
        for (const k of body.clear_secrets || []) item._secretSet[k] = false;
        for (const [k, v] of Object.entries(body.secrets || {})) { if (String(v).trim()) item._secretSet[k] = true; }
        item._logs.push(`${new Date().toISOString()} INFO config saved · secrets=[REDACTED]`);
        return json({ ok: true, schema: item.config_schema || [], values: item._config, secret_set: item._secretSet, config_path: item.config_path, plugin: demoPluginView(item) });
      }
    }
    const plugLogsM = /^\/api\/super\/plugins\/([^/]+)\/logs$/.exec(p);
    if (plugLogsM && method === "GET") {
      const pid = decodeURIComponent(plugLogsM[1]);
      const item = demoPlugins.find((x) => x.id === pid);
      if (!item) return json({ error: "unknown plugin" }, 404);
      return json({ lines: item._logs || [], source: item.log_source || "stdout", truncated: false, updated_at: new Date().toISOString() });
    }
    if (p === "/api/super/plugins/update" && method === "POST") {
      if (body.dry_run || !body.preview_token) {
        const tok = "demo-batch-upd-" + Math.random().toString(36).slice(2, 10);
        const items = demoPlugins.map((it) => {
          if (it.update_available && it.latest_version) {
            return {
              id: it.id,
              name: it.name,
              kind: it.kind,
              status: "update_available",
              has_update: true,
              current_version: it.version,
              latest_version: it.latest_version,
              source: it.source,
              diff: {
                has_changes: true,
                requires_confirmation: false,
                changes: [],
              },
            };
          }
          return {
            id: it.id,
            name: it.name,
            kind: it.kind,
            status: "up_to_date",
            has_update: false,
            current_version: it.version,
            latest_version: it.version,
            source: it.source,
          };
        });
        const avail = items.filter((x) => x.status === "update_available").length;
        const up = items.filter((x) => x.status === "up_to_date").length;
        return json({
          dry_run: true,
          preview_token: avail > 0 ? tok : "",
          requires_confirmation: false,
          items,
          errors: [],
          summary: { total: items.length, update_available: avail, updated: 0, up_to_date: up, skipped: 0, failed: 0 },
        });
      }
      const sel = new Set(Array.isArray(body.selected_ids) && body.selected_ids.length ? body.selected_ids : demoPlugins.filter((x) => x.update_available).map((x) => x.id));
      let updated = 0, up = 0;
      const items = demoPlugins.map((it) => {
        if (it.update_available && sel.has(it.id)) {
          const prev = it.version;
          it.version = it.latest_version || it.version;
          it.update_available = false;
          updated++;
          return { id: it.id, name: it.name, kind: it.kind, status: "updated", current_version: prev, latest_version: it.version, plugin: demoPluginView(it) };
        }
        up++;
        return { id: it.id, name: it.name, kind: it.kind, status: "up_to_date", current_version: it.version, latest_version: it.version };
      });
      pushAll();
      return json({
        dry_run: false,
        items,
        errors: [],
        summary: { total: items.length, update_available: 0, updated, up_to_date: up, skipped: 0, failed: 0 },
      });
    }
    const plugUpdM = /^\/api\/super\/plugins\/([^/]+)\/update$/.exec(p);
    if (plugUpdM && method === "POST") {
      const pid = decodeURIComponent(plugUpdM[1]);
      const item = demoPlugins.find((x) => x.id === pid);
      if (!item) return json({ error: "unknown plugin" }, 404);
      if (body.dry_run || !body.preview_token) {
        return json({ has_update: false, current_version: item.version, latest_version: item.version });
      }
      return json({ has_update: false, current_version: item.version, latest_version: item.version, plugin: demoPluginView(item) });
    }
    const plugDelM = /^\/api\/super\/plugins\/([^/]+)$/.exec(p);
    if (plugDelM && method === "DELETE") {
      const pid = decodeURIComponent(plugDelM[1]);
      demoPlugins = demoPlugins.filter((x) => x.id !== pid);
      pushAll();
      return json({ ok: true, id: pid });
    }
    if (p === "/api/super/integrations/feishu" && method === "POST") {
      if (body.clear_secret) {
        demoFeishu.secret_set = false;
      } else if (body.secrets?.app_secret) {
        demoFeishu.secret_set = true;
      }
      if (body.config) {
        const oid = String(body.config.allow_open_id || "").trim();
        const rawFb = Array.isArray(body.config.feedback_chat_ids)
          ? body.config.feedback_chat_ids.join(", ")
          : String(body.config.feedback_chat_ids ?? body.config.feedback_chat_id ?? "").trim();
        const fbList = rawFb ? rawFb.split(/[\s,，;；]+/).map((s) => s.trim()).filter(Boolean) : [];
        demoFeishu.config = {
          ...demoFeishu.config,
          ...body.config,
          allow_open_id: oid,
          allow_open_ids: oid ? oid.split(/[,\s]+/).filter(Boolean) : [],
          feedback_chat_ids: fbList,
          feedback_chat_id: fbList.join(", "),
        };
      }
      demoFeishu.configured = !!(demoFeishu.config.app_id && demoFeishu.secret_set);
      if (typeof body.enabled === "boolean") demoFeishu.enabled = body.enabled && demoFeishu.configured;
      demoFeishu.health = !demoFeishu.configured
        ? { state: "unconfigured", today_count: 0 }
        : !demoFeishu.enabled
          ? { state: "disabled", today_count: demoFeishu.health.today_count || 0 }
          : { state: "connected", detail: "长连接在线", last_ok_at: new Date().toISOString(), last_active_at: new Date().toISOString(), today_count: demoFeishu.health.today_count || 0 };
      pushAll();
      return json({ integration: demoFeishu, summary: sup().integrations_summary });
    }
    if (p === "/api/super/integrations/feishu/test" && method === "POST") {
      return json({ ok: true, latency_ms: 42, message: "已连通（42ms），验证卡片已发至飞书（演示模式）" });
    }
    if (p === "/api/super/integrations/feishu/probe") {
      return json({ ready: true, open_id: "ou_demo9a2f7c10", who: "Alex" });
    }
    if (p === "/api/super/integrations/feishu/pair" && method === "POST") {
      demoFeishu.extra.pairing = { active: !body.cancel, remaining_sec: 120 };
      return json({ ok: true, active: !body.cancel, message: "请在 2 分钟内用飞书给机器人发任意一条私信（演示模式）" });
    }
    if (p === "/api/super/integrations/feishu/onboard") {
      if (method === "DELETE") {
        demoFeishuOnboard = null;
        return json({ ok: true, state: "idle" });
      }
      if (method === "POST") {
        const region = body.region === "intl" ? "intl" : "cn";
        const mode = body.mode === "existing" ? "existing" : "create";
        const clientId = mode === "existing" ? String(body.client_id || "").trim() : "";
        const host = region === "intl" ? "open.larksuite.com" : "open.feishu.cn";
        const presets = demoFeishu.extra.onboard_presets;
        const avatarId = presets.avatars.some((a) => a.id === body.avatar) ? body.avatar : presets.default_avatar;
        const botName = mode === "create" ? (String(body.name || "").trim() || presets.default_name) : "";
        const botDesc = mode === "create" ? (String(body.desc || "").trim() || presets.default_desc) : "";
        const qp = new URLSearchParams({ user_code: "DEMO-2026", from: "sdk", tp: "sdk", source: "go-sdk/collie" });
        if (mode === "create") {
          qp.set("createOnly", "true");
          qp.set("name", botName);
          qp.set("desc", botDesc);
          const ordered = [presets.avatars.find((a) => a.id === avatarId), ...presets.avatars.filter((a) => a.id !== avatarId)].filter(Boolean);
          for (const av of ordered) qp.append("avatar", av.url);
        } else if (clientId) {
          qp.set("clientID", clientId);
        }
        demoFeishuOnboard = {
          session_id: "demo-ob-" + (++seq),
          state: "waiting",
          mode,
          region,
          client_id: clientId,
          ...(mode === "create" ? { name: botName, desc: botDesc, avatar: avatarId } : {}),
          url: `https://${host}/page/launcher?${qp.toString()}`,
          user_code: "DEMO-2026",
          qr_data_url: "demo-qr.png",
          expire_in: 600,
          expiresAtMs: Date.now() + 600000,
        };
        return json({ ...demoFeishuOnboard, remaining_sec: 600 });
      }
      if (!demoFeishuOnboard) return json({ state: "idle" });
      const rem = Math.max(0, Math.ceil((demoFeishuOnboard.expiresAtMs - Date.now()) / 1000));
      return json({ ...demoFeishuOnboard, remaining_sec: rem });
    }
    const demoForgeMap = { github: demoGitHub, "git-cli": demoGitCLI };
    const forgeMatch = p.match(/^\/api\/super\/integrations\/(github|git-cli)(?:\/(test|probe|sample))?$/);
    if (forgeMatch) {
      const target = demoForgeMap[forgeMatch[1]];
      const sub = forgeMatch[2] || "";
      const isGH = forgeMatch[1] === "github";
      const demoSamples = isGH ? [
        { kind: "pr", repo: "example-dev/collie #214", tag: "PR 评审", title: "@octo 请求复核「补充 SQLite 持久去重索引与单测」", at: ago(6), action: "按当前模式：Collie 自动调研 PR 改动与评审意见并给拍板选项，严禁擅自评论或合并" },
        { kind: "ci", repo: "example-dev/collie", tag: "CI 失败", title: "Go Test (main) · failure", at: ago(22), action: "按当前模式：Collie 自动拉取失败日志定位原因，给修复拍板选项（不擅自修改远端）" },
        { kind: "issue", repo: "example-dev/shop-api #58", tag: "Issue 新评论", title: "分页最后一页有重复数据，建议统一按游标翻页", at: ago(54), action: "按当前模式：Collie 结合上下文调研并拟好建议选项，严禁擅自评论" },
      ] : [
        { kind: "mr", repo: "team-core/service-api !821", tag: "指派给我评审", title: "feat(dedup): 新增幂等去重表定时清理与并发单测", at: ago(8), action: "按当前模式：Collie 自动调研 MR 改动与评审意见并给拍板选项，严禁擅自评论或合并" },
        { kind: "mention", repo: "team-core/service-api !821", tag: "评论 @我", title: "@alex 去重保留周期设为 30 天会不会导致 WAL 膨胀？", at: ago(19), action: "按当前模式：Collie 结合上下文调研并拟好建议选项，严禁擅自评论" },
        { kind: "ci", repo: "team-core/service-api", tag: "流水线失败", title: "unit_test · step #4 静态检查未通过", at: ago(41), action: "按当前模式：Collie 自动拉取失败日志定位原因，给修复拍板选项（不擅自修改远端）" },
      ];
      if (sub === "probe") {
        return json({ ready: true, user: "alex", repos: isGH ? ["example-dev/collie", "example-dev/shop-api", "example-dev/herdr"] : ["team-core/service-api", "team-core/web-console"] });
      }
      if (sub === "sample") {
        return json({ ok: true, samples: demoSamples });
      }
      if (sub === "test") {
        return json({
          ok: true,
          latency_ms: isGH ? 128 : 164,
          message: isGH ? "已连通 @alex（128ms），试拉到最近 3 条动态（剩余额度 4982/5000）" : "已连通 @alex（164ms），试拉到最近 3 条动态",
          detail: { user: "alex", samples: demoSamples },
        });
      }
      if (method === "POST") {
        if (body.clear_secret) target.secret_set = false;
        else if (body.secrets?.pat) target.secret_set = true;
        if (body.config) target.config = { ...target.config, ...body.config };
        target.configured = body.config?.configured !== false;
        if (typeof body.enabled === "boolean") target.enabled = body.enabled && target.configured;
        target.health = !target.configured
          ? { state: "unconfigured", today_count: 0 }
          : !target.enabled
            ? { state: "disabled", today_count: target.health.today_count || 0 }
            : { state: "connected", detail: "已连通 · @alex", last_ok_at: new Date().toISOString(), last_active_at: new Date().toISOString(), today_count: target.health.today_count || 0 };
        pushAll();
        return json({ integration: target, summary: sup().integrations_summary });
      }
    }
    if (p === "/api/super/notify/test" && method === "POST") {
      return json({ ok: true, message: "测试提醒已发送（演示模式 HTTP 200）" });
    }
    if (p === "/api/ui-prefs" && method === "GET") {
      return json(demoUIPrefsView());
    }
    if (p === "/api/ui-prefs" && method === "PATCH") {
      if (!body || typeof body !== "object" || Array.isArray(body)) {
        return json({ error: "invalid JSON body", code: "invalid_json" }, 400);
      }
      for (const k of Object.keys(body)) {
        if (!demoUIPrefsAllowedKeys.has(k)) {
          return json({ error: `unknown ui-prefs field "${k}"`, code: "unknown_field", field: k }, 400);
        }
      }
      const next = { ...demoUIPrefs };
      let touched = false;
      if (body.reset === true) {
        next.coat = "border-collie";
        next.phrase_pack = "collie";
        next.phrase_custom = "";
        next.delegate_decision_enabled = true;
        next.delegate_decision_label = "";
        next.composer_dispatch_bar_enabled = false;
        touched = true;
      }
      if (Object.prototype.hasOwnProperty.call(body, "coat")) {
        if (typeof body.coat !== "string" || !demoValidCoats.has(body.coat.trim())) {
          return json({ error: "invalid coat", code: "coat_invalid" }, 400);
        }
        next.coat = body.coat.trim();
        touched = true;
      }
      if (Object.prototype.hasOwnProperty.call(body, "phrase_pack")) {
        if (typeof body.phrase_pack !== "string" || !demoValidPhrasePacks.has(body.phrase_pack.trim())) {
          return json({ error: "invalid phrase_pack", code: "phrase_pack_invalid" }, 400);
        }
        next.phrase_pack = body.phrase_pack.trim();
        touched = true;
      }
      if (Object.prototype.hasOwnProperty.call(body, "phrase_custom")) {
        if (typeof body.phrase_custom !== "string") {
          return json({ error: "invalid phrase_custom", code: "phrase_custom_invalid" }, 400);
        }
        next.phrase_custom = demoCleanPhraseCustom(body.phrase_custom);
        touched = true;
      }
      if (Object.prototype.hasOwnProperty.call(body, "delegate_decision_enabled")) {
        if (typeof body.delegate_decision_enabled !== "boolean") {
          return json({ error: "invalid delegate_decision_enabled", code: "delegate_decision_enabled_invalid" }, 400);
        }
        next.delegate_decision_enabled = body.delegate_decision_enabled;
        touched = true;
      }
      if (Object.prototype.hasOwnProperty.call(body, "delegate_decision_label")) {
        if (typeof body.delegate_decision_label !== "string") {
          return json({ error: "invalid delegate_decision_label", code: "delegate_decision_label_invalid" }, 400);
        }
        const cleanLbl = demoCleanDelegateLabel(body.delegate_decision_label);
        if (Array.from(cleanLbl).length > 24) {
          return json({ error: "delegate_decision_label_invalid", code: "delegate_decision_label_invalid", max: 24 }, 400);
        }
        next.delegate_decision_label = cleanLbl;
        touched = true;
      }
      if (Object.prototype.hasOwnProperty.call(body, "composer_dispatch_bar_enabled")) {
        if (typeof body.composer_dispatch_bar_enabled !== "boolean") {
          return json({ error: "invalid composer_dispatch_bar_enabled", code: "composer_dispatch_bar_enabled_invalid" }, 400);
        }
        next.composer_dispatch_bar_enabled = body.composer_dispatch_bar_enabled;
        touched = true;
      }
      if (touched) {
        Object.assign(demoUIPrefs, next);
        demoUIPrefs.updated_at = Math.max(Date.now(), demoUIPrefs.updated_at + 1);
        settings.settings.delegate_decision_enabled = demoUIPrefs.delegate_decision_enabled;
        settings.settings.delegate_decision_label = demoUIPrefs.delegate_decision_label;
        pushAll();
      }
      return json(demoUIPrefsView());
    }
    if (p === "/api/identity" && method === "GET") {
      return json(demoIdentityView());
    }
    if (p === "/api/identity" && method === "POST") {
      if (body.reset === true) {
        demoIdentity.assistant_name = "";
        demoIdentity.assistant_avatar = "";
      }
      if (typeof body.assistant_name === "string") {
        const name = body.assistant_name.trim();
        const runes = Array.from(name).length;
        if (runes > demoIdentity.max_name_runes) {
          return json({ error: "assistant_name_invalid", message: "昵称过长", max: demoIdentity.max_name_runes }, 400);
        }
        demoIdentity.assistant_name = name;
      }
      if (typeof body.assistant_avatar === "string" && body.assistant_avatar !== "") {
        const av = body.assistant_avatar;
        const isData = demoAvatarDataRe.test(av);
        const isFixture = demoAvatarFixtureRe.test(av);
        if (!isData && !isFixture) {
          return json({ error: "assistant_avatar_invalid", message: "仅支持 PNG / JPEG / WebP 位图", max_bytes: demoIdentity.max_avatar_bytes }, 400);
        }
        if (isData) {
          const b64 = av.slice(av.indexOf(",") + 1);
          const decoded = Math.floor((b64.length * 3) / 4);
          if (decoded > demoIdentity.max_avatar_bytes) {
            return json({ error: "assistant_avatar_invalid", message: "头像超过 64KB", max_bytes: demoIdentity.max_avatar_bytes }, 400);
          }
        }
        demoIdentity.assistant_avatar = av;
      }
      demoIdentity.name = demoIdentity.assistant_name || demoIdentity.default_name;
      pushAll();
      return json(demoIdentityView());
    }
    if (p === "/api/super/peers" && method === "GET") {
      return json({
        hub_id: demoPeerHubID,
        hub_name: demoPeerHubName,
        hub_bio: demoPeerHubBio,
        hub_avatar: demoIdentity.assistant_avatar,
        enabled: demoPeersEnabled,
        addrs: ["http://192.168.1.20:7788", "http://100.64.0.18:7788"],
        peers: demoPeers,
        circles: buildDemoCircleViews(),
        blocklist: demoPeerBlocklist,
        blocked_count: demoPeerBlocklist.length,
        summary: sup().peers_summary,
      });
    }
    if (p === "/api/super/peers/circles" && method === "GET") {
      return json({ ok: true, circles: buildDemoCircleViews() });
    }
    if (p === "/api/super/peers/circles" && method === "POST") {
      const name = String(body.name || "").trim();
      const mids = Array.isArray(body.member_ids) ? [...new Set(body.member_ids.map((x) => String(x || "").trim()).filter(Boolean))] : [];
      if (!name || !mids.length) return json({ error: "圈子名称与成员不能为空" }, 400);
      const id = String(body.id || "").trim() || name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "") || ("circle-" + (demoCircles.length + 1));
      const nowIso = new Date().toISOString();
      demoCircles.push({ id, name, topic: String(body.topic || "").trim().replace(/^#+/, ""), member_ids: mids, created_at: nowIso, updated_at: nowIso });
      pushAll();
      return json({ ok: true, circle: buildDemoCircleViews().find((c) => c.id === id) });
    }
    const circleOneM = /^\/api\/super\/peers\/circles\/([^/]+)$/.exec(p);
    if (circleOneM) {
      const cid = decodeURIComponent(circleOneM[1]);
      const idx = demoCircles.findIndex((c) => c.id === cid);
      if (idx < 0) return json({ error: "not found" }, 404);
      if (method === "PATCH") {
        if (typeof body.name === "string" && body.name.trim()) demoCircles[idx].name = body.name.trim();
        if (typeof body.topic === "string") demoCircles[idx].topic = body.topic.trim().replace(/^#+/, "");
        if (Array.isArray(body.member_ids)) demoCircles[idx].member_ids = [...new Set(body.member_ids.map((x) => String(x || "").trim()).filter(Boolean))];
        demoCircles[idx].updated_at = new Date().toISOString();
        pushAll();
        return json({ ok: true, circle: buildDemoCircleViews()[idx] });
      }
      if (method === "DELETE") {
        demoCircles.splice(idx, 1);
        pushAll();
        return json({ ok: true });
      }
    }
    const bcRetryM = /^\/api\/super\/peer-broadcasts\/([^/]+)\/retry$/.exec(p);
    if (bcRetryM && method === "POST") {
      const bc = demoBroadcasts[decodeURIComponent(bcRetryM[1])];
      if (!bc) return json({ error: "not found" }, 404);
      let retried = 0;
      for (const r of bc.recipients) {
        if (r.status === "failed") { r.status = "delivered"; r.error = ""; retried++; }
      }
      bc.delivered_count = bc.recipients.filter((r) => r.status === "delivered").length;
      bc.queued_count = bc.recipients.filter((r) => r.status === "queued").length;
      bc.failed_count = bc.recipients.filter((r) => r.status === "failed").length;
      bc.retryable = bc.failed_count > 0;
      return json({ ok: true, broadcast_id: bc.broadcast_id, retried_count: retried, delivered_count: bc.delivered_count, queued_count: bc.queued_count, failed_count: bc.failed_count, recipients: bc.recipients });
    }
    const bcGetM = /^\/api\/super\/peer-broadcasts\/([^/]+)$/.exec(p);
    if (bcGetM && method === "GET") {
      const bc = demoBroadcasts[decodeURIComponent(bcGetM[1])];
      if (!bc) return json({ error: "not found" }, 404);
      return json({ ok: true, broadcast: bc });
    }
    if (p === "/api/super/peers/settings" && method === "POST") {
      if (typeof body.enabled === "boolean") demoPeersEnabled = body.enabled;
      if (typeof body.hub_name === "string" && body.hub_name.trim()) demoPeerHubName = body.hub_name.trim();
      if (typeof body.bio === "string") demoPeerHubBio = body.bio.trim().slice(0, 80);
      pushAll();
      return json({ ok: true, hub_name: demoPeerHubName, hub_bio: demoPeerHubBio, enabled: demoPeersEnabled, summary: sup().peers_summary });
    }
    if (p === "/api/super/peers/invite" && method === "POST") {
      const mode = body.mode || "advise";
      if (body.reset) demoPeerCardCode = "DEMO" + Math.random().toString(36).slice(2, 10) + Math.random().toString(36).slice(2, 12);
      const compact = { h: demoPeerHubID, n: demoPeerHubName, b: demoPeerHubBio, a: ["192.168.1.20:7788", "100.64.0.18:7788"], t: demoPeerCardCode };
      const bytes = new TextEncoder().encode(JSON.stringify(compact));
      let bin = "";
      bytes.forEach((b) => { bin += String.fromCharCode(b); });
      const b64 = btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
      const inv = "collie-peer://v2/" + b64;
      const joinUrl = "https://lihuanyu0w0.github.io/collie/join/#2." + b64;
      return json({ invite_code: inv, join_url: joinUrl, code: compact.t, hub_id: demoPeerHubID, hub_name: demoPeerHubName, hub_bio: demoPeerHubBio, mode, addrs: ["http://192.168.1.20:7788", "http://100.64.0.18:7788"], permanent: true });
    }
    if (p === "/api/super/peers/pair" && method === "POST") {
      const id = "peer-" + (demoPeers.length + 1);
      let parsedName = "";
      let parsedBio = "";
      let parsedHubId = "hub_demo_" + (demoPeers.length + 1);
      let parsedAddr = "http://192.168.1.88:7788";
      try {
        const raw = String(body.invite_code || "");
        const m = raw.match(/collie-peer:\/\/v2\/([A-Za-z0-9_-]+)/);
        if (m) {
          const b64 = m[1].replace(/-/g, "+").replace(/_/g, "/");
          const bin = atob(b64 + "=".repeat((4 - (b64.length % 4)) % 4));
          const bytes = new Uint8Array(bin.length);
          for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
          const obj = JSON.parse(new TextDecoder().decode(bytes));
          if (obj.n) parsedName = obj.n;
          if (obj.b) parsedBio = String(obj.b);
          if (obj.h) parsedHubId = obj.h;
          if (Array.isArray(obj.a) && obj.a[0]) parsedAddr = obj.a[0].includes("://") ? obj.a[0] : "http://" + obj.a[0];
        }
      } catch {}
      const np = { id, hub_id: parsedHubId, name: body.name || parsedName || (window.CollieI18n?.getLang?.() === "en" ? "New Pal" : "新狗友"), note: typeof body.note === "string" ? body.note : parsedBio, addrs: [parsedAddr], primary_addr: parsedAddr, mode: body.mode || "advise", status: "pending_outgoing", protocol_ver: 2, today_count: 0, created_at: new Date().toISOString(), updated_at: new Date().toISOString() };
      demoPeers.push(np);
      pushAll();
      return json({ ok: true, pending: true, peer: np });
    }
    const peerApproveM = /^\/api\/super\/peers\/([^/]+)\/approve$/.exec(p);
    if (peerApproveM && method === "POST") {
      const pid = decodeURIComponent(peerApproveM[1]);
      const target = demoPeers.find((x) => x.id === pid);
      if (!target) return json({ error: "not found" }, 404);
      if (body.mode) target.mode = body.mode;
      if (typeof body.name === "string" && body.name.trim()) target.name = body.name.trim();
      if (typeof body.note === "string") target.note = body.note.trim().slice(0, 120);
      target.status = "active";
      target.last_ok_at = new Date().toISOString();
      pushAll();
      return json({ ok: true, peer: target });
    }
    const peerRejectM = /^\/api\/super\/peers\/([^/]+)\/reject$/.exec(p);
    if (peerRejectM && method === "POST") {
      const pid = decodeURIComponent(peerRejectM[1]);
      const idx = demoPeers.findIndex((x) => x.id === pid);
      if (idx < 0) return json({ error: "not found" }, 404);
      const [rm] = demoPeers.splice(idx, 1);
      const block = !!body.block;
      if (block && rm) demoPeerBlocklist.push({ hub_id: rm.hub_id, name: rm.name, blocked_at: new Date().toISOString() });
      pushAll();
      return json({ ok: true, blocked: block });
    }
    const peerMsgsM = /^\/api\/super\/peers\/([^/]+)\/messages$/.exec(p);
    if (peerMsgsM && method === "GET") {
      const pid = decodeURIComponent(peerMsgsM[1]);
      const target = demoPeers.find((x) => x.id === pid) || null;
      const all = Array.isArray(demoPeerMessages[pid]) ? demoPeerMessages[pid] : [];
      const limit = Math.max(1, Math.min(200, Number(q.get("limit")) || 50));
      const before = String(q.get("before") || "").trim();
      const entryId = String(q.get("entry_id") || "").trim();
      const topicId = String(q.get("topic_id") || "").trim();
      let start = 0;
      if (before) {
        const bi = all.findIndex((m) => m.msg_id === before);
        start = bi >= 0 ? bi + 1 : all.length;
      }
      const slice = all.slice(start, start + limit);
      const hasMore = start + limit < all.length;
      let anchorMsgId = "";
      if (entryId) {
        const hit = all.find((m) => m.entry_id === entryId);
        if (hit) anchorMsgId = hit.msg_id;
      }
      if (!anchorMsgId && topicId) {
        const hit = all.find((m) => m.topic_id === topicId);
        if (hit) anchorMsgId = hit.msg_id;
      }
      return json({
        peer: target || undefined,
        messages: slice,
        total: all.length,
        has_more: hasMore,
        next_before: hasMore && slice.length ? slice[slice.length - 1].msg_id : "",
        anchor_msg_id: anchorMsgId,
      });
    }
    const peerPingM = /^\/api\/super\/peers\/([^/]+)\/ping$/.exec(p);
    if (peerPingM && method === "POST") {
      const pid = decodeURIComponent(peerPingM[1]);
      const target = demoPeers.find((x) => x.id === pid);
      return json({ ok: true, peer_id: pid, addr: target?.primary_addr || "http://192.168.1.42:7788", latency_ms: 12, remote_name: target?.name || "Sam 的 Collie", remote_version: "v0.4.14", protocol_ver: 2 });
    }
    const peerBlockDelM = /^\/api\/super\/peers\/blocklist\/([^/]+)$/.exec(p);
    if (peerBlockDelM && method === "DELETE") {
      const hid = decodeURIComponent(peerBlockDelM[1]);
      const idx = demoPeerBlocklist.findIndex((b) => b.hub_id === hid);
      if (idx >= 0) demoPeerBlocklist.splice(idx, 1);
      return json({ ok: true });
    }
    const peerOneM = /^\/api\/super\/peers\/([^/]+)$/.exec(p);
    if (peerOneM) {
      const pid = decodeURIComponent(peerOneM[1]);
      const idx = demoPeers.findIndex((x) => x.id === pid);
      if (idx < 0) return json({ error: "not found" }, 404);
      if (method === "PATCH") {
        if (body.mode) demoPeers[idx].mode = body.mode;
        if (body.status) demoPeers[idx].status = body.status;
        if (typeof body.name === "string" && body.name.trim()) demoPeers[idx].name = body.name.trim();
        if (typeof body.note === "string") demoPeers[idx].note = body.note.trim().slice(0, 120);
        if (typeof body.auto_approve_send === "boolean") demoPeers[idx].auto_approve_send = body.auto_approve_send;
        pushAll();
        return json({ ok: true, peer: demoPeers[idx], blocked: false });
      }
      if (method === "DELETE") {
        const [rm] = demoPeers.splice(idx, 1);
        const block = q.get("block") === "1";
        if (block && rm) demoPeerBlocklist.push({ hub_id: rm.hub_id, name: rm.name, blocked_at: new Date().toISOString() });
        pushAll();
        return json({ ok: true, blocked: block });
      }
    }
    if (p === "/api/super/triggers") return json({ triggers, threads });
    if (p === "/api/super/subscribe" && method === "POST") {
      const th = threads.find((x) => x.id === body.thread);
      if (th && body.worker) {
        if (body.off) th.subscribers = (th.subscribers || []).filter((w) => w !== body.worker);
        else if (!(th.subscribers || []).includes(body.worker)) (th.subscribers ||= []).push(body.worker);
      }
      return json({ thread: body.thread, subscribers: th?.subscribers || [] });
    }
    if (p === "/api/super/timers") {
      if (method === "POST") timers.push({ id: "tm" + (++seq), spec: body.spec, text: body.text, target: body.target, enabled: true, next_run: later(60), owner: "you" });
      const active = timers.filter((t) => t.enabled);
      const ended = timers.filter((t) => !t.enabled);
      const s = settings.settings || {};
      const mb = s.morning_brief || { enabled: true, at: "09:00" };
      const wr = s.weekly_review || { enabled: true, day: "mon", at: "09:00" };
      const sf = s.stale_follow || { enabled: true, at: "17:30" };
      const pc = s.proactive_checkin || { enabled: true, start_at: "09:00", end_at: "22:00", interval_hours: 4 };
      const dreamAt = s.dream_at || "04:00";
      const builtin_timers = [
        { id: "builtin:morning_brief", kind: "morning_brief", label: "每日晨报", builtin: true, enabled: !!mb.enabled, spec: "daily " + (mb.at || "09:00"), config: mb },
        { id: "builtin:weekly_review", kind: "weekly_review", label: "每周复盘", builtin: true, enabled: !!wr.enabled, spec: "weekly " + (wr.day || "mon") + " " + (wr.at || "09:00"), config: wr },
        { id: "builtin:stale_follow", kind: "stale_follow", label: "滞留事项轻提醒", builtin: true, enabled: !!sf.enabled, spec: "weekdays " + (sf.at || "17:30"), config: sf },
        { id: "builtin:proactive_checkin", kind: "proactive_checkin", label: "主动参谋", builtin: true, enabled: !!pc.enabled, spec: `window ${pc.start_at || "09:00"}-${pc.end_at || "22:00"} every ${pc.interval_hours || 4}h`, config: pc },
        { id: "builtin:dream", kind: "dream", label: "夜间记忆整理", builtin: true, enabled: dreamAt !== "off", spec: dreamAt === "off" ? "off" : "daily " + dreamAt },
      ];
      if (q.get("ended_only") === "1") {
        const off = Math.max(0, Number(q.get("ended_offset")) || 0);
        const lim = Math.max(1, Math.min(200, Number(q.get("ended_limit")) || 40));
        return json({ ended: ended.slice(off, off + lim), active_count: active.length, ended_count: ended.length, ended_offset: off, ended_limit: lim, ended_has_more: off + lim < ended.length });
      }
      if (q.has("ended_limit")) {
        const lim = Math.max(0, Math.min(200, Number(q.get("ended_limit")) || 0));
        return json({ timers: [...active, ...ended.slice(0, lim)], builtin_timers, active_count: active.length, ended_count: ended.length, ended_has_more: lim < ended.length });
      }
      return json({ timers, builtin_timers });
    }
    const delTimerM = /^\/api\/super\/timers\/([^/]+)\/delete$/.exec(p);
    if (delTimerM && method === "POST") {
      const idx = timers.findIndex((t) => t.id === delTimerM[1]);
      if (idx >= 0) timers.splice(idx, 1);
      return json({ ok: true });
    }
    if (p === "/api/super/memory/file") {
      const reqPath = q.get("path") || "";
      if (reqPath.startsWith("dreams/")) {
        const name = reqPath.slice("dreams/".length);
        const d = (memory.dreams || []).find((x) => x.name === name);
        return d ? json({ file: d }) : json({ error: "not found" }, 404);
      }
      const f = (memory.files || []).find((x) => x.name === reqPath);
      return f ? json({ file: f }) : json({ error: "not found" }, 404);
    }
    const demoMemInline = (s) => String(s || "").replace(/\[([^\]\n]+)\]\((?:[^()\n]|\([^()\n]*\))+\)/g, "$1").replace(/`|\*\*|__|~~/g, "").replace(/\s+/g, " ").trim();
    const demoMemTitle = (t) => {
      for (const raw of String(t || "").replace(/^\uFEFF/, "").replace(/\r\n?/g, "\n").split("\n")) {
        const s = raw.trim();
        if (!s) continue;
        const m = /^#{1,2}[ \t]+(.+)$/.exec(s);
        return m ? demoMemInline(m[1].replace(/\s+#+\s*$/, "")) : "";
      }
      return "";
    };
    const demoMemPreview = (t) => {
      let stub = "";
      for (const raw of String(t || "").replace(/^\uFEFF/, "").replace(/\r\n?/g, "\n").split("\n")) {
        const s = raw.trim();
        if (!s || /^#/.test(s) || /^[-*_]{3,}$/.test(s)) continue;
        const line = demoMemInline(s.replace(/^[>*\-+\s]+/, "").replace(/^\d+[.)]\s+/, "").replace(/^\[[ xX]\]\s*/, ""));
        if (!line) continue;
        if (/[:：]$/.test(line) && Array.from(line).length <= 24) { if (!stub) stub = line; continue; }
        return line;
      }
      return stub;
    };
    if (p === "/api/super/memory/done") {
      const done = (memory.files || []).filter((x) => x.name.startsWith("tasks/done/")).sort((a, b) => new Date(b.mod) - new Date(a.mod));
      const off = Math.max(0, Number(q.get("offset")) || 0);
      const lim = Math.max(1, Math.min(200, Number(q.get("limit")) || 60));
      const slice = done.slice(off, off + lim).map((f) => ({ name: f.name, text: "", title: demoMemTitle(f.text), preview: demoMemPreview(f.text), summary_only: true, size: f.size, mod: f.mod }));
      return json({ files: slice, total: done.length, offset: off, limit: lim, has_more: off + lim < done.length });
    }
    if (p === "/api/super/memory/search") {
      const terms = (q.get("q") || "").trim().toLowerCase().split(/\s+/).filter(Boolean);
      const lim = Math.max(1, Math.min(200, Number(q.get("limit")) || 60));
      const hitOf = (txt) => {
        const low = String(txt || "").toLowerCase();
        if (!terms.length || !terms.every((t) => low.includes(t))) return 0;
        return terms.reduce((s, t) => s + Math.max(1, low.split(t).length - 1), 0);
      };
      let totalHits = 0;
      const mFiles = (memory.files || []).filter((f) => { const h = hitOf(f.name + "\n" + f.text); if (h) totalHits += h; return h > 0; });
      const mDreams = (memory.dreams || []).filter((d) => { const h = hitOf("dreams/" + d.name + "\n" + d.text); if (h) totalHits += h; return h > 0; });
      return json({ query: q.get("q") || "", files: mFiles.slice(0, lim), dreams: mDreams.slice(0, lim), total_files: mFiles.length + mDreams.length, total_hits: totalHits, truncated: mFiles.length + mDreams.length > lim });
    }
    if (p === "/api/super/memory/task-state" && method === "POST") {
      const srcPath = String(body.path || "").trim();
      const target = String(body.state || "").trim().toLowerCase();
      const mActive = /^tasks\/([^/]+\.md)$/.exec(srcPath);
      const mDone = /^tasks\/done\/([^/]+\.md)$/.exec(srcPath);
      const base = (mActive && mActive[1]) || (mDone && mDone[1]) || "";
      if (!base || /^index\.md$/i.test(base) || (target !== "active" && target !== "done")) {
        return json({ error: "invalid task state request" }, 400);
      }
      const f = (memory.files || []).find((x) => x.name === srcPath);
      if (!f) return json({ error: "task file not found" }, 404);
      const curState = mDone ? "done" : "active";
      if (curState === target) {
        return json({ ok: true, from: srcPath, path: srcPath, state: target, changed: false, renamed: false });
      }
      const dstPrefix = target === "done" ? "tasks/done/" : "tasks/";
      const stem = base.replace(/\.md$/, "");
      let candBase = base;
      for (let n = 2; (memory.files || []).some((x) => x.name === dstPrefix + candBase); n++) {
        candBase = `${stem}-${n}.md`;
      }
      const dstPath = dstPrefix + candBase;
      f.name = dstPath;
      f.mod = new Date().toISOString();
      memory._demoVer = (Number(memory._demoVer) || 1) + 1;
      memory.up_front = memory.files.filter((x) => x.name === "instructions.md" || x.name === "notes/index.md" || /^tasks\/[^/]+\.md$/.test(x.name)).reduce((s, x) => s + x.size, 0);
      memory.loaded = memory.up_front + (memory.messages || 0);
      return json({ ok: true, from: srcPath, path: dstPath, state: target, changed: true, renamed: candBase !== base });
    }
    if (p === "/api/super/memory") {
      if (method === "POST" && body.path) {
        const f = memory.files.find((x) => x.name === body.path);
        if (f) { f.text = body.text; f.size = new Blob([body.text]).size; f.mod = new Date().toISOString(); }
        memory._demoVer = (Number(memory._demoVer) || 1) + 1;
        memory.up_front = memory.files.filter((x) => x.name === "instructions.md" || x.name === "notes/index.md" || /^tasks\/[^/]+\.md$/.test(x.name)).reduce((s, x) => s + x.size, 0);
        memory.messages = memory.files.filter((x) => x.name === "messages.md").reduce((s, x) => s + x.size, 0);
        memory.loaded = memory.up_front + memory.messages;
      }
      const demoVersion = "demo-v" + (Number(memory._demoVer) || 1);
      if (q.get("summary") === "1") {
        const includeDone = q.get("include_done") !== "0";
        const isUpFront = (n) => n === "instructions.md" || n === "notes/index.md" || n === "messages.md" || /^tasks\/[^/]+\.md$/.test(n);
        const doneCount = (memory.files || []).filter((f) => f.name.startsWith("tasks/done/")).length;
        const files = (memory.files || []).filter((f) => includeDone || !f.name.startsWith("tasks/done/")).map((f) => (
          isUpFront(f.name) || f.legacy ? { ...f, title: demoMemTitle(f.text) } : { name: f.name, text: "", title: demoMemTitle(f.text), preview: demoMemPreview(f.text), summary_only: true, size: f.size, mod: f.mod }
        ));
        const dreams = (memory.dreams || []).map((d, i) => (
          i === 0 ? d : { name: d.name, text: "", title: demoMemTitle(d.text), preview: demoMemPreview(d.text), summary_only: true, size: d.size, mod: d.mod }
        ));
        return json({ ...memory, files, dreams, done_count: doneCount, summary_mode: true, version: demoVersion });
      }
      return json({ ...memory, version: demoVersion });
    }
    if (p === "/api/memory/export" && method === "GET") {
      const enc = new TextEncoder();
      const crcTable = new Uint32Array(256);
      for (let n = 0; n < 256; n++) { let c = n; for (let k = 0; k < 8; k++) c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1); crcTable[n] = c >>> 0; }
      const crc32 = (u8) => { let c = 0xffffffff; for (let i = 0; i < u8.length; i++) c = crcTable[(c ^ u8[i]) & 0xff] ^ (c >>> 8); return (c ^ 0xffffffff) >>> 0; };
      const parts = [], central = [];
      let offset = 0;
      const mdFiles = memory.files.filter((f) => !f.legacy && /\.md$/.test(f.name));
      for (const f of mdFiles) {
        const nameB = enc.encode(f.name), dataB = enc.encode(f.text || ""), crc = crc32(dataB);
        const lh = new ArrayBuffer(30), lv = new DataView(lh);
        lv.setUint32(0, 0x04034b50, true); lv.setUint16(4, 20, true); lv.setUint16(6, 0x0800, true);
        lv.setUint32(14, crc, true); lv.setUint32(18, dataB.length, true); lv.setUint32(22, dataB.length, true); lv.setUint16(26, nameB.length, true);
        const ch = new ArrayBuffer(46), cv = new DataView(ch);
        cv.setUint32(0, 0x02014b50, true); cv.setUint16(4, 20, true); cv.setUint16(6, 20, true); cv.setUint16(8, 0x0800, true);
        cv.setUint32(16, crc, true); cv.setUint32(20, dataB.length, true); cv.setUint32(24, dataB.length, true); cv.setUint16(28, nameB.length, true); cv.setUint32(42, offset, true);
        parts.push(new Uint8Array(lh), nameB, dataB);
        central.push(new Uint8Array(ch), nameB);
        offset += 30 + nameB.length + dataB.length;
      }
      const cdSize = central.reduce((s, b) => s + b.length, 0);
      const eocd = new ArrayBuffer(22), ev = new DataView(eocd);
      ev.setUint32(0, 0x06054b50, true); ev.setUint16(8, mdFiles.length, true); ev.setUint16(10, mdFiles.length, true);
      ev.setUint32(12, cdSize, true); ev.setUint32(16, offset, true);
      const blob = new Blob([...parts, ...central, new Uint8Array(eocd)], { type: "application/zip" });
      const d = new Date(), pad = (n) => String(n).padStart(2, "0");
      const stamp = `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}-${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
      return new Response(blob, {
        status: 200,
        headers: {
          "Content-Type": "application/zip",
          "Content-Disposition": `attachment; filename="collie-memory-${stamp}.zip"`,
          "X-Memory-Files": String(mdFiles.length),
        },
      });
    }
    if (p === "/api/memory/import" && method === "POST") {
      const mode = (q.get("mode") || (init.body instanceof FormData ? init.body.get("mode") : "") || "merge").toString();
      const file = init.body instanceof FormData ? init.body.get("file") : null;
      if (!file || typeof file.arrayBuffer !== "function") return json({ error: "请选择要导入的 .zip 文件" }, 400);
      const buf = new Uint8Array(await file.arrayBuffer());
      if (buf.length < 4 || buf[0] !== 0x50 || buf[1] !== 0x4b) return json({ error: "无效的 .zip 压缩包" }, 400);
      const d = new Date(), pad = (n) => String(n).padStart(2, "0");
      const stamp = `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}-${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
      return json({ ok: true, mode: mode === "replace" ? "replace" : "merge", imported: memory.files.length, backup: `pre-import-${stamp}.zip` });
    }
    if (p === "/api/uploads" && method === "POST") {
      return json(saveDemoUpload(q.get("name"), init.body));
    }
    if (p === "/api/super/say") {
      const inPlace = !!body.in_place && !!body.re && !body.pick;
      return json({ ok: true, entry: collieSay(body.text || "", body.re, body.client_msg_id, !!body.pick, inPlace), ...(body.pick ? { picked: true } : {}), ...(inPlace ? { in_place: true } : {}) });
    }
    if (p === "/api/super/resend" && method === "POST") {
      return json({ ok: true, entry_id: body.entry_id || "", state: "queued" });
    }
    if (p === "/api/super/ask-reply" && method === "POST") {
      const id = String(body.entry_id || "");
      const ent = entries.find((e) => e && e.id === id);
      if (ent && ent.silent_ack) ent.silent_ack = false;
      return json({ ok: true, entry_id: id, state: "queued" });
    }
    if (p.startsWith("/api/super/worker/")) {
      const wn = decodeURIComponent(p.slice("/api/super/worker/".length));
      const wk = workers.find((x) => x.name === wn);
      if (!wk) return json({ error: "unknown worker" }, 404);
      const h = history.find((x) => (wk.session && x.session === wk.session) || x.name === wn) || null;
      return json({ worker: wk, ...(h ? { history: h } : {}) });
    }
    if (p === "/api/external") return json({ sessions: external });
    if (p === "/api/history") return json({ sessions: history });
    if (p === "/api/hubs") {
      if (method === "POST" && Array.isArray(body.hubs)) demoHubs = body.hubs;
      return json({ hubs: demoHubs });
    }
    if (p === "/api/hubs/register" && method === "POST") {
      const h = { key: body.key || ("h_" + Math.random().toString(36).slice(2, 6)), name: body.name || "Remote Hub", url: body.url || "", token: body.token || "" };
      if (h.url && !demoHubs.some((x) => x.url === h.url)) demoHubs.push(h);
      return json({ ok: true, existed: false, hub: { key: h.key, name: h.name, url: h.url } });
    }
    if (p === "/api/version") return json({
      version: "v0.4.14", latest: "v0.4.14", outdated: null,
      capabilities: ["external_quote"],
      auto_update: settings.settings.auto_update !== false,
      machines: machines.map((x) => ({ id: x.id, name: x.name, version: x.version, local: !!x.local, online: !!x.online, outdated: false })),
      ...(q.get("refresh") === "1" ? { check_status: "ok" } : {}),
    });
    if (p === "/api/update/cancel" && method === "POST") return json({ ok: true, canceled: true });
    if (p === "/api/local-app") return json({ url: "" });
    if (p === "/api/models") { const k = q.get("kind") === "antigravity" ? "agy" : q.get("kind"); return json(models[k] || { models: [], efforts: [] }); }
    if (p === "/api/agent-plugins") return json({ dir: "~/.collie/agents", plugins: [], errors: [] });
    if (p === "/api/quota") return json(demoQuota(q.get("machine") === "all"));
    if (p === "/api/quota/refresh" && method === "POST") {
      if (!demoQuotaLastManual || Date.now() - demoQuotaLastManual >= 30000) {
        demoQuotaUpdatedAt = new Date().toISOString();
        demoQuotaLastManual = Date.now();
      }
      const snap = demoQuota(q.get("machine") === "all");
      const sseSnap = demoQuota(false);
      for (const s of streams) { if (s.path === "/api/events") s.emit("quota", sseSnap); }
      return json(snap);
    }
    if (p === "/api/file") {
      const fp = q.get("path") || "", mach = q.get("machine") || "", dl = q.get("download") === "1";
      const dlHead = (name) => dl ? { "Content-Disposition": `attachment; filename="${name}"` } : {};
      if (demoUploads.has(fp)) {
        const up = demoUploads.get(fp);
        const isImg = /\.(png|jpe?g|gif|webp|bmp|svg|avif)$/i.test(up.name);
        const isVid = /\.(mp4|mov|webm|m4v)$/i.test(up.name);
        const as = q.get("as") || "";
        if (!dl && as === "video" && isVid) {
          const ext = (up.name.split(".").pop() || "").toLowerCase();
          const ct = ext === "mov" ? "video/quicktime" : ext === "webm" ? "video/webm" : "video/mp4";
          return new Response(up.blob, { headers: { "Content-Type": ct, "Accept-Ranges": "bytes", "X-File-Kind": "video", "X-File-Size": String(up.size), "X-File-Path": encodeURIComponent(fp) } });
        }
        return new Response(up.blob, { headers: { "X-File-Kind": dl ? "download" : (isImg ? "image" : "text"), "X-File-Size": String(up.size), "X-File-Path": encodeURIComponent(fp), ...dlHead(up.name) } });
      }
      const demoImgs = [
        [/a1b2c3-ci-failure\.png$/i, "../img/screen.png", ""],
        [/d4e5f6-query-plan\.png$/i, "../img/agent-light.png", ""],
        [/images\/0d3a9e5c71b2f4e8a6c1\.png$/i, "../img/hero-dark.png", "macbook"],
        [/preview-dark\.png$/i, "../img/hero-dark.png", "macbook"],
        [/preview-light\.png$/i, "../img/hero-light.png", "macbook"],
        [/architecture\.svg$/i, isEn() ? "../img/architecture-en-light.svg" : "../img/architecture-light.svg", "macbook"],
        [/uploads\/.*\.png$/i, "../img/hero-dark.png", ""],
      ];
      const hitImg = demoImgs.find(([re, , wantM]) => re.test(fp) && (!wantM || mach === wantM));
      if (hitImg) {
        const b = await (await realFetch(new URL(hitImg[1], location.href))).blob();
        return new Response(b, { headers: { "X-File-Kind": dl ? "download" : "image", "X-File-Size": String(b.size), "X-File-Path": encodeURIComponent(fp), ...dlHead(fp.split("/").pop() || "image.png") } });
      }
      if (/bench-pagination\.html$/i.test(fp)) {
        let html = await (await realFetch(new URL("bench-pagination.html", location.href))).text();
        if (isEn()) html = html.replace(/<html\s+lang="zh-CN">/i, '<html lang="en">');
        const isHtml = !dl && q.get("as") === "html";
        return new Response(html, { headers: { "Content-Type": isHtml ? "text/html; charset=utf-8" : "application/octet-stream", "X-File-Kind": dl ? "download" : (isHtml ? "html" : "text"), "X-File-Size": String(new Blob([html]).size), "X-File-Path": encodeURIComponent("~/code/shop-api/bench-pagination.html"), ...dlHead("bench-pagination.html") } });
      }
      if (!mach && /orders-benchmark\.csv$/i.test(fp)) {
        return new Response(ordersBenchmarkCsv, { headers: { "X-File-Kind": dl ? "download" : "text", "X-File-Size": String(new Blob([ordersBenchmarkCsv]).size), "X-File-Path": encodeURIComponent("~/code/shop-api/docs/orders-benchmark.csv"), ...dlHead("orders-benchmark.csv") } });
      }
      if (!mach && /perf-audit-v1\.4\.md$/.test(fp)) {
        return new Response(perfAuditMd, { headers: { "X-File-Kind": dl ? "download" : "text", "X-File-Size": String(new Blob([perfAuditMd]).size), "X-File-Path": encodeURIComponent("~/code/shop-api/docs/perf-audit-v1.4.md"), ...dlHead("perf-audit-v1.4.md") } });
      }
      if (mach === "macbook" && /CHANGELOG\.md$/.test(fp)) {
        return new Response(changelog, { headers: { "X-File-Kind": dl ? "download" : "text", "X-File-Size": String(new Blob([changelog]).size), "X-File-Path": encodeURIComponent("~/code/shop-web/CHANGELOG.md"), ...dlHead("CHANGELOG.md") } });
      }
      if (!mach && /(?:internal\/orders\/)?list\.go$/.test(fp)) {
        return new Response(ordersListGo, { headers: { "X-File-Kind": dl ? "download" : "text", "X-File-Size": String(new Blob([ordersListGo]).size), "X-File-Path": encodeURIComponent("~/code/shop-api/internal/orders/list.go"), ...dlHead("list.go") } });
      }
      const memTaskM = /^(?:~|\/home\/alex)\/\.collie\/router\/memory\/(tasks\/[^/]+\.md|okr(?:-done)?\.md)$/.exec(fp);
      if (!mach && memTaskM) {
        if (memTaskM[1] === "okr.md" || memTaskM[1] === "okr-done.md") {
          const txt = memTaskM[1] === "okr.md" ? demoOKRMd : demoOKRDoneMd;
          return new Response(txt, { headers: { "X-File-Kind": dl ? "download" : "text", "X-File-Size": String(new Blob([txt]).size), "X-File-Path": encodeURIComponent("~/.collie/router/memory/" + memTaskM[1]), ...dlHead(memTaskM[1]) } });
        }
        const mf = (memory.files || []).find((x) => x.name === memTaskM[1]);
        if (mf) {
          const txt = mf.text || "";
          const name = memTaskM[1].split("/").pop() || "task.md";
          return new Response(txt, { headers: { "X-File-Kind": dl ? "download" : "text", "X-File-Size": String(new Blob([txt]).size), "X-File-Path": encodeURIComponent("~/.collie/router/memory/" + memTaskM[1]), ...dlHead(name) } });
        }
      }
      return json({ error: "找不到这个文件" }, 404);
    }
    if (p === "/api/dirs") {
      const mach = q.get("machine") || "";
      const isMac = mach === "macbook";
      const home = isMac ? "/Users/alex" : "/home/alex";
      const tree = isMac ? {
        "/Users/alex": ["agent-workspace", "code", "Desktop", "Documents", ".config"],
        "/Users/alex/agent-workspace": ["collie", "shop-web"],
        "/Users/alex/code": ["shop-web", "notes", "design-system", ".cache"],
        "/Users/alex/code/shop-web": ["src", "public", "tests"],
        "/Users/alex/code/notes": ["2026", "drafts"],
        "/Users/alex/code/design-system": ["tokens", "components"],
        "/Users/alex/.config": ["collie", "herdr"],
      } : {
        "/home/alex": ["agent-workspace", "code", "logs", ".collie", ".config"],
        "/home/alex/agent-workspace": ["collie", "shop-api", "bench"],
        "/home/alex/code": ["shop-api", "migrations", "scripts", ".git"],
        "/home/alex/code/shop-api": ["cmd", "internal", "docs"],
        "/home/alex/code/shop-api/internal": ["orders", "payments", "auth"],
        "/home/alex/code/shop-api/docs": ["rfcs", "runbooks"],
        "/home/alex/.collie": ["router", "transcripts"],
        "/home/alex/.config": ["herdr"],
      };
      const recent = isMac ? [
        { path: "/Users/alex", display: "~", label: "主目录" },
        { path: "/Users/alex/agent-workspace", display: "~/agent-workspace", label: "工作区" },
        { path: "/Users/alex/code/shop-web", display: "~/code/shop-web" },
        { path: "/Users/alex/code/notes", display: "~/code/notes" },
      ] : [
        { path: "/home/alex", display: "~", label: "主目录" },
        { path: "/home/alex/agent-workspace", display: "~/agent-workspace", label: "工作区" },
        { path: "/home/alex/code/shop-api", display: "~/code/shop-api" },
        { path: "/home/alex/code", display: "~/code" },
      ];
      const toDisp = (fp) => fp === home ? "~" : fp.startsWith(home + "/") ? "~" + fp.slice(home.length) : fp;
      const raw = (q.get("path") || "").trim();
      const hiddenParam = q.get("hidden") === "1";
      const trailingSlash = raw.endsWith("/");
      const norm = (s) => {
        const exp = !s || s === "~" ? home : s.startsWith("~/") ? home + "/" + s.slice(2) : s.startsWith("/") ? s : home + "/" + s;
        const parts = [];
        for (const seg of exp.split("/")) {
          if (!seg || seg === ".") continue;
          if (seg === "..") parts.pop(); else parts.push(seg);
        }
        return "/" + parts.join("/");
      };
      const target = norm(raw);
      const exists = Object.prototype.hasOwnProperty.call(tree, target);
      const parentOf = (fp) => fp === "/" ? "" : (fp.slice(0, fp.lastIndexOf("/")) || "/");
      let browse = target, prefix = "", wantHidden = hiddenParam || raw === "." || raw.endsWith("/.");
      if (!exists) {
        const par = parentOf(target);
        if (!trailingSlash && Object.prototype.hasOwnProperty.call(tree, par)) {
          browse = par;
          prefix = target.slice(target.lastIndexOf("/") + 1);
          if (prefix.startsWith(".")) wantHidden = true;
        } else {
          let anc = par;
          while (anc && !Object.prototype.hasOwnProperty.call(tree, anc)) anc = parentOf(anc);
          browse = anc || home;
        }
      }
      const dirs = (tree[browse] || [])
        .filter((d) => (wantHidden || !d.startsWith(".")) && (!prefix || d.toLowerCase().startsWith(prefix.toLowerCase())))
        .sort((a, b) => a.toLowerCase().localeCompare(b.toLowerCase()));
      const par = parentOf(browse);
      return json({
        machine: mach || undefined, home, path: target, display: toDisp(target),
        browse_path: browse, browse_display: toDisp(browse),
        parent: par, parent_display: par ? toDisp(par) : "",
        prefix, exists, hidden: wantHidden, dirs, recent,
        note: !exists && !dirs.length ? "路径暂不存在，仍可直接手输使用" : "",
      });
    }
    if (p === "/api/devices") return json({
      devices: [
        { id: "macbook", kind: "machine", name: "macbook", alias: deviceAliases.macbook || "", os: "darwin/arm64", online: true, home: "/Users/alex", version: "v0.4.14", agents: ["claude", "codex"], created_at: ago(60 * 24 * 3), last_seen: ago(0) },
        { id: "iphone", kind: "browser", name: "iPhone · Safari", alias: deviceAliases.iphone || "", current: false, created_at: ago(60 * 24 * 3), last_seen: ago(12) },
        { id: "chrome", kind: "browser", name: "Mac · Chrome", alias: deviceAliases.chrome || "", current: true, created_at: ago(60 * 24 * 2), last_seen: ago(0) },
      ],
      hub: { name: "devbox", alias: deviceAliases[""] || "", home: "/home/alex", herdr: true, version: "v0.4.14", agents: ["claude", "codex", "agy"] }, addresses: ["http://192.168.1.20:7788"], latest: "v0.4.14",
      auto_update: settings.settings.auto_update !== false,
    });
    if (p === "/api/machine/rename" && method === "POST") {
      const id = String(body.id || "");
      if (!Object.prototype.hasOwnProperty.call(deviceAliases, id)) return json({ error: "machine not found" }, 404);
      deviceAliases[id] = demoNormalizeAlias(body.alias);
      const m = machines.find((x) => x.id === id);
      if (m) m.alias = deviceAliases[id] || undefined;
      return json({ ok: true, id, alias: deviceAliases[id] });
    }
    if ((m = /^\/api\/devices\/([^/]+)\/rename$/.exec(p)) && method === "POST") {
      const id = decodeURIComponent(m[1]);
      if (!Object.prototype.hasOwnProperty.call(deviceAliases, id)) return json({ error: "not found" }, 404);
      deviceAliases[id] = demoNormalizeAlias(body.alias);
      return json({ ok: true, id, alias: deviceAliases[id] });
    }
    if (p === "/api/pair/new") return json({ code: "DEMO2026", expires: new Date(Date.now() + 600000).toISOString(), kind: body.kind });
    if ((m = /^\/api\/panes\/([^/]+)\/ask$/.exec(p))) { const id = decodeURIComponent(m[1]); return json(approvals[id] && agents.find((a) => a.pane_id === id)?.status === "blocked" ? { asking: true, approval: approvals[id] } : { asking: false }); }
    if ((m = /^\/api\/panes\/([^/]+)\/(keys|text)$/.exec(p))) {
      const id = decodeURIComponent(m[1]);
      if (approvals[id]) answerApproval(id); else if (m[2] === "text" && body.text) promptPane(id, body.text);
      return json({ ok: true });
    }
    if ((m = /^\/api\/agents\/([^/]+)\/prompt$/.exec(p))) {
      const t = decodeURIComponent(m[1]), id = agents.find((a) => a.pane_id === t || a.name === t)?.pane_id || t;
      promptPane(id, body.text || body.prompt || ""); return json({ ok: true });
    }
    if ((m = /^\/api\/panes\/([^/]+)\/(earlier|last)$/.exec(p))) return json({ messages: [], earlier: 0, text: "" });
    if (p === "/api/super/stop" && method === "POST") {
      const wn = String(body.worker || "").trim();
      const w = workers.find((x) => x.name === wn);
      if (w) {
        w.ended = true; w.stopped = true; w.status = "gone"; w.pane_id = ""; w.workspace_id = "";
      }
      for (let i = agents.length - 1; i >= 0; i--) {
        if (agents[i].name === wn) agents.splice(i, 1);
      }
      pushAll();
      return json({ ok: true });
    }
    if ((m = /^\/api\/workspaces\/([^/]+)\/close$/.exec(p)) && method === "POST") {
      const wid = decodeURIComponent(m[1]);
      for (let i = agents.length - 1; i >= 0; i--) {
        if (agents[i].workspace_id === wid) agents.splice(i, 1);
      }
      for (let i = shells.length - 1; i >= 0; i--) {
        if (shells[i].workspace_id === wid) shells.splice(i, 1);
      }
      pushAll();
      return json({ ok: true });
    }
    if (p === "/api/agents" && method === "POST") {
      const n = agents.length + 10, pane = `w${n}:p1${body.machine ? "@" + body.machine : ""}`;
      const kind = body.kind === "antigravity" ? "agy" : body.kind;
      agents.push(agent({ pane_id: pane, workspace_id: pane.split(":")[0], name: body.name || `${kind}-${n}`, kind, status: body.prompt ? "working" : "idle", cwd: (body.cwd || "~/code").replace(/^~/, body.machine ? "/Users/alex" : "/home/alex"), created_at: new Date().toISOString(), run: [body.model || "", body.effort || ""] }));
      chats[pane] = [];
      if (body.prompt) promptPane(pane, body.prompt); else pushAll();
      return json({ pane_id: pane, workspace_id: pane.split(":")[0] });
    }
    if (method === "POST") return json({ ok: true });
    return json({});
  };

  // ───────────────────────────── bilingual demo overlay (en / zh)
  const zhSnapshot = {
    entries: entries.map((e) => ({ ...e, re: e.re ? { ...e.re } : undefined, options: e.options ? [...e.options] : undefined, pick: e.pick ? { ...e.pick } : undefined })),
    earlierEntries: earlierEntries.map((e) => ({ ...e })),
    demoTopicSeeds: demoTopicSeeds.map((t) => ({ ...t })),
    agents: agents.map((a) => ({ label: a.label, topic: a.topic })),
    workers: workers.map((w) => ({ label: w.label, task: w.task, last_report: w.last_report })),
    demoPeers: demoPeers.map((p) => ({ name: p.name, note: p.note })),
    demoPeerMessages: JSON.parse(JSON.stringify(demoPeerMessages)),
    demoPeerHubName,
    demoPeerHubBio,
    demoIdentityName: demoIdentity.name,
    demoIdentityAssistant: demoIdentity.assistant_name,
    demoFeishu: { name: demoFeishu.name, subtitle: demoFeishu.subtitle, description: demoFeishu.description, detail: demoFeishu.health.detail },
    demoGitHub: { subtitle: demoGitHub.subtitle, description: demoGitHub.description, detail: demoGitHub.health.detail },
    demoGitCLI: { name: demoGitCLI.name, subtitle: demoGitCLI.subtitle, description: demoGitCLI.description },
    demoPlugins: demoPlugins.map((p) => ({ subtitle: p.subtitle, description: p.description, summary: p.summary })),
    external: external.map((x) => ({ app: x.app, title: x.title })),
    history: history.map((h) => ({ topic: h.topic })),
    timers: timers.map((t) => ({ text: t.text })),
    memoryDreams: memory.dreams.map((d) => ({ text: d.text })),
    memoryFiles: memory.files.map((f) => ({ text: f.text })),
    chatW2: chats["w2:p1@macbook"].map((m) => ({ ...m })),
    chatW5: chats["w5:p1"].map((m) => ({ ...m })),
  };
  const enTopicMap = {
    "优惠券空值校验": "Coupon validation",
    "订单分页测试": "Orders pagination",
    "首页首屏性能": "Homepage LCP",
    "v1.4 发布说明": "v1.4 release notes",
    "旧回滚脚本处理": "Legacy migrations",
    "测试环境证书续签": "Staging cert renewal",
    "游标排序评审": "Cursor sort PR #58",
    "发布清单提醒": "Release checklist",
  };
  const enEarlierText = {
    e62: "Check the stack trace for SCHEMA_AND_ID validation errors on the coupon endpoint in shop-api — did last week's migration break it?",
    e63: "Found it: `coupon_validator.go` skipped the default `SCHEMA_AND_ID` fallback on empty carts, returning 400 for older clients. Added the fallback and unit tests in `~/code/shop-api/internal/coupons/validator.go`.",
    e64: "coupon-fix reported: fixed SCHEMA_AND_ID empty-cart fallback and added unit tests.",
    e68: "Should we rename the checkout cache TTL config? Also run a load-test baseline while you're there.",
    e69: "Yes — renamed `cart.ttl` to `cart.expire_after` (keeping the old key for one release). The 1,020-concurrency benchmark finished: P99 dropped from 142ms to 89ms. Full charts on [Metrics Dashboard](https://metrics.example.com/shop-api/run-1020).",
    e74: "Product thumbnails above the fold feel slow — have Claude on macbook switch below-the-fold cards to lazy loading.",
    e75: "Merged: kept high fetch priority on the hero banner and added `loading=\"lazy\"` to below-the-fold cards, cutting initial payload by ~30%.",
    e80: "Remind me tomorrow morning to review the v1.4 release checklist.",
    e81: "Got it — I'll ping you at 09:00 tomorrow.",
  };
  const enEntryOverlay = new Map([
    [eOrderAsk.id, { text: "The orders pagination test is flaking again — please investigate. Also draft the v1.4 release notes.\n\nAttachments:\n/home/alex/.collie/uploads/20261215/a1b2c3-ci-failure.png\n/home/alex/.collie/uploads/20261215/d4e5f6-query-plan.png" }],
    [eParallelReply.id, { text: "On it, running two tracks in parallel:\n\n- **fix-flaky-test** (Codex · devbox) — diagnose flaky `TestOrdersPagination`\n- **release-notes** (Claude · macbook) — summarize commits since v1.3\n\nI'll report back as each finishes." }],
    [eSpawnFix.id, { text: "Spawned fix-flaky-test (codex · devbox)" }],
    [eSpawnRel.id, { text: "Spawned release-notes (claude · macbook)" }],
    [eHomeAsk.id, { text: "Also the mobile homepage first paint feels sluggish — check it when pagination wraps up." }],
    [eMigOpt.id, { text: "Quick call: `shop-api/migrations` is tidied (41 → 33 files). What should I do with the 3 legacy rollback scripts that never ran in prod?", options: ["Move to archive", "Delete them"], pick: { state: "picked", text: "Move to archive", at: eMigOpt.pick.at } }],
    [eMigDone.id, { text: "Moved the 3 unused rollback scripts into `migrations/archive/` and verified clean migration from an empty DB (all 33 files green).", re: { entry: eMigOpt.id, who: "You picked", text: "\"Move to archive\"" } }],
    [eRelEv.id, { text: "release-notes reported: CHANGELOG updated — 6 changes, 2 upgrade notes." }],
    [eFixEv.id, { text: "fix-flaky-test reported: fixed TestOrdersPagination tie-break ordering and ran 200-iter stress test." }],
    [eRelOpt.id, { text: "Release notes are ready: 6 changes, flagging **config rename** and **Node 22 minimum**. Want me to open the PR? Upgrade guide lives at https://docs.example.com/shop-web/upgrade-guide-v1-4#node-22 (section 2). File: ~/code/shop-web/CHANGELOG.md\n\nAttached light/dark theme checks and diagram: ~/code/shop-web/docs/preview-dark.png , ~/code/shop-web/docs/preview-light.png , ~/code/shop-web/docs/architecture.svg\n\nPagination stress tests are finishing up; homepage LCP is queued next.", re: { entry: eRelEv.id, worker: "release-notes", who: "release-notes", text: "CHANGELOG updated — 6 changes, 2 upgrade notes." }, options: ["Open PR", "Review diff first", "Skip"] }],
    [eFixReport.id, { text: "**fix-flaky-test** found the root cause: same-second orders sorted only by `created_at` had unstable tie ordering. Added `id DESC` in `~/code/shop-api/internal/orders/list.go:362-385` — compared to [bench baseline](#e69), P99 dropped from 142ms to 28.5ms:\n\n```go\nconst listSQL = `\n\tSELECT id, user_id, status, total_cents, created_at\n\tFROM orders\n\tWHERE user_id = $1\n\tORDER BY created_at DESC, id DESC\n\tLIMIT $2 OFFSET $3`\n```\n\n200-run benchmark chart: `~/code/shop-api/bench-pagination.html`, raw percentiles CSV: `~/code/shop-api/docs/orders-benchmark.csv`, full audit: `~/code/shop-api/docs/perf-audit-v1.4.md`, live metrics: `https://metrics.example.com/shop-api/run-1020`.", re: { entry: eParallelReply.id, who: "Collie", text: "On it, running two tracks in parallel: fix-flaky-test & release-notes" } }],
    [eIdxWindow.id, { text: "Schedule the composite `orders` index for tonight at 23:00 using `CREATE INDEX CONCURRENTLY` so we don't lock writes.", re: { entry: eFixReport.id, who: "Collie", text: "fix-flaky-test found the root cause: same-second orders sorted only by created_at." } }],
    [eIdxReply.id, { text: "Scheduled for 23:00 tonight with `CREATE INDEX CONCURRENTLY`, followed by an automated 200-run pagination regression check.", re: { entry: eIdxWindow.id, who: "You", text: "Schedule the composite orders index for tonight at 23:00 using CONCURRENTLY." } }],
    [eKeepOldIdx.id, { text: "Keep the old single-column index for 3 days to watch slow queries; drop it once P99 holds under 30ms.", re: { entry: eFixReport.id, who: "Collie", text: "fix-flaky-test found the root cause: same-second orders sorted only by created_at." } }],
    [eHomeReply.id, { text: `Noted [homepage feedback](#${eHomeAsk.id}) — right after the index rollout, I'll capture mobile LCP and waterfall traces before splitting fixes.`, re: { entry: eHomeAsk.id, who: "You", text: "Also the mobile homepage first paint feels sluggish — check it when pagination wraps up." } }],
    [eHomeConfirm.id, { text: "Sounds good — prioritize mobile first paint; desktop feels fine already.", re: { entry: eHomeReply.id, who: "Collie", text: "Noted homepage feedback — I'll capture mobile LCP and waterfall traces first." } }],
    [eCertCheck.id, { text: "Patrol flagged 1 offline todo: the staging TLS certificate expires tomorrow. Renew it in the console when you have a minute (tap Done here — no reply needed)." }],
    [eExtReviewAsk.id, { text: "Check if this review comment aligns with our pagination fix so we can ship both together.", source_label: "Lark · Backend Reviews", re: { who: "Maya", text: "On shop-api #58, switching the cursor key from created_at to composite (created_at, id) with boundary-page tests avoids skips under concurrent writes." } }],
    [eSpawnReview.id, { text: "Spawned review-auth (codex · devbox)" }],
    [eReviewOpt.id, { text: `Decision needed on **shop-api #58** cursor review: reusing the \`(created_at, id)\` tie-break from [pagination root cause](#${eFixReport.id}) plus boundary tests looks clean. How should we proceed?`, options: ["Apply suggestion", "Keep as is"] }],
    [eSpawnUx.id, { text: "Spawned ux-polish (claude · macbook)" }],
    [demoPeerOutEv.id, { text: "Notified Sam's Collie: composite orders index scheduled for tonight's 23:00 window" }],
    [demoPeerAckEv.id, { text: "Sam's Collie ack: got it, I'll switch checkout alerts to the new index panel before deploy" }],
    [eUxEv.id, { text: "ux-polish reported: onboarding chips aligned with hairline borders; light/dark 390 & 1440 checks green." }],
  ]);
  const enAgents = [
    {},
    { topic: "Add dark mode to homepage" },
    { topic: "Fix /orders pagination edge case" },
    { topic: "Tidy SQL migration scripts" },
    { label: "orders-flaky" },
    { label: "v1.4-notes" },
    { label: "pr-58-review", topic: "Review composite cursor sort on #58" },
    { label: "ux-polish", topic: "Align mobile onboarding pills" },
  ];
  const enWorkers = [
    { label: "orders-flaky", task: "Diagnose and fix flaky TestOrdersPagination" },
    { label: "v1.4-notes", task: "Draft v1.4 release notes from v1.3..main", last_report: "CHANGELOG updated: 6 changes, 2 upgrade notes." },
    { label: "pr-58-review", task: "Review shop-api #58 composite cursor ordering suggestion" },
    { label: "ux-polish", task: "Polish mobile onboarding pills across light/dark themes", last_report: "Hairline centered pills verified across light/dark 390 & 1440." },
  ];
  const enPeers = [
    { name: "Sam's Collie", note: "Clear summaries first · Checkout & backend services" },
    { name: "Lin's Collie", note: "Frontend performance & design systems" },
    { name: "Zhou's Collie", note: "On-call debugging · Go / Distributed / Observability" },
  ];
  const enPeerMessages = {
    sam: [
      { ...demoPeerMessages.sam[0], subject: "Got it — switching checkout alerts to the new index panel tonight", title: "Got it — switching checkout alerts to the new index panel tonight", body: "Got it — switching checkout alerts to the new index panel before the 23:00 rollout." },
      { ...demoPeerMessages.sam[1], subject: "Composite orders index scheduled for tonight 23:00", title: "Composite orders index scheduled for tonight 23:00", body: "The shop-api (created_at, id) composite index is scheduled for 23:00 using CONCURRENTLY; old single-column index stays 3 days for observation. No API changes." },
      { ...demoPeerMessages.sam[2], subject: "Confirmed downstream billing depends on stable cursor order", title: "Confirmed downstream billing depends on stable cursor order", body: "Checked the nightly billing job: it reads pages strictly by cursor without re-deduping. Adding id DESC eliminates cross-page duplicates cleanly." },
      { ...demoPeerMessages.sam[3], subject: "Does billing rely on same-second ordering on /api/orders?", title: "Does billing rely on same-second ordering on /api/orders?", body: "We're adding id DESC as a tie-breaker to /api/orders — does downstream billing assume a single-column cursor?" },
      { ...demoPeerMessages.sam[4], subject: "Added Node 22 requirement to the v1.4 upgrade guide", title: "Added Node 22 requirement to the v1.4 upgrade guide", body: "Updated section 2 of the team upgrade doc with the Node 22 floor and config rename." },
    ],
    lin: [
      { ...demoPeerMessages.lin[0], subject: "Below-the-fold homepage images now lazy-loaded", title: "Below-the-fold homepage images now lazy-loaded", body: "Canary rollout shaved ~280ms off mobile LCP; I'll share the before/after breakdown after tonight's release." },
    ],
  };
  let appliedLang = "zh";
  function syncDemoLocale(lang) {
    const next = lang === "en" ? "en" : "zh";
    if (next === appliedLang) return;
    appliedLang = next;
    if (next === "en") {
      earlierEntries.forEach((e) => {
        if (enEarlierText[e.id]) e.text = enEarlierText[e.id];
        if (e.topic && enTopicMap[e.topic]) e.topic = enTopicMap[e.topic];
      });
      entries.forEach((e) => {
        const ov = enEntryOverlay.get(e.id);
        if (ov) Object.assign(e, ov);
        if (e.topic && enTopicMap[e.topic]) e.topic = enTopicMap[e.topic];
      });
      demoTopicSeeds.forEach((t, idx) => {
        const zhTitle = zhSnapshot.demoTopicSeeds[idx]?.title || t.title;
        if (enTopicMap[zhTitle]) t.title = enTopicMap[zhTitle];
      });
      agents.forEach((a, idx) => {
        if (enAgents[idx]?.label !== undefined) a.label = enAgents[idx].label;
        if (enAgents[idx]?.topic !== undefined) a.topic = enAgents[idx].topic;
      });
      workers.forEach((w, idx) => {
        if (enWorkers[idx]?.label !== undefined) w.label = enWorkers[idx].label;
        if (enWorkers[idx]?.task !== undefined) w.task = enWorkers[idx].task;
        if (enWorkers[idx]?.last_report !== undefined) w.last_report = enWorkers[idx].last_report;
      });
      demoPeers.forEach((p, idx) => { if (enPeers[idx]) { p.name = enPeers[idx].name; p.note = enPeers[idx].note; } });
      demoPeerMessages.sam = enPeerMessages.sam;
      demoPeerMessages.lin = enPeerMessages.lin;
      demoPeerHubName = "Alex's Collie";
      demoPeerHubBio = "Border collie herding parallel coding agents · 3-line briefs & one-tap decisions";
      demoIdentity.name = "Collie";
      demoIdentity.assistant_name = "";
      demoFeishu.name = "Feishu / Lark";
      demoFeishu.subtitle = "Zero-public-IP WebSocket · Two-way cards";
      demoFeishu.description = "Delegate in DMs or @Collie in group chats with synced one-tap decision cards.";
      demoFeishu.health.detail = "WebSocket connected";
      demoGitHub.subtitle = "PRs · Issues · CI auto-tracking";
      demoGitHub.description = "Zero-public-IP incremental polling for watched repos and @mentions — notify, advise, or dispatch workers.";
      demoGitHub.health.detail = "Connected · @alex";
      demoGitCLI.name = "Custom Git CLI";
      demoGitCLI.subtitle = "MR reviews · @mentions · CI status";
      demoGitCLI.description = "Declarative ~/.collie/providers/*.json CLI adapter reusing local auth with zero public webhooks.";
      demoPlugins[0].subtitle = "Read-only bridge · Forwards to main chat";
      demoPlugins[0].description = "Polls external channels via local session and forwards prefix commands with structured quotes.";
      demoPlugins[0].summary = "PID 41820 · up 3d";
      demoPlugins[1].subtitle = "PR reviews · @mentions · Message actions";
      demoPlugins[1].description = "Reuses local CLI auth to track reviews and expose read-only review-check badges right on chat messages.";
      demoPlugins[1].summary = "Polled 1m ago · 2 repos";
      remoteHomeAgents[0].topic = "Tidy weekend reading notes";
      const enExt = [
        { app: "iTerm", title: "Weekly status draft" },
        { app: "Claude Desktop", title: "Consolidate cart store" },
      ];
      external.forEach((x, idx) => { if (enExt[idx]) Object.assign(x, enExt[idx]); });
      const enHist = [
        "Upgrade Go to 1.25",
        "Lazy-load product thumbnails",
        "Stream CSV order exports",
        "Align checkout skeleton cards",
        "Dry-run migration rollbacks",
        "Coupon fallback unit tests",
        "Dark mode contrast check",
        "Pin benchmark baseline script",
      ];
      history.forEach((h, idx) => { if (enHist[idx]) h.topic = enHist[idx]; });
      const enTimers = [
        "Check active task progress; flag any blockers",
        "Check if fix-flaky-test finished stress run",
        "Patrol open branch tests and stalls",
        "Summarize completed agent tasks for the day",
      ];
      timers.forEach((t, idx) => { if (enTimers[idx]) t.text = enTimers[idx]; });
      const enDreams = [
        "Captured pagination tie-break pitfall from fix-flaky-test into shop-api.md; merged two duplicate notes and noted two recurring habits\n\n- shop-api.md: same-second orders need id DESC tie-breaker\n- agents.md: Codex on devbox runs shop-api tests more reliably\n- instructions.md: added 2 inferred habits (marked `(inferred)`) for quick review\n- Archived completed task: moved dark-mode-fix.md to tasks/done/",
        "Archived CI cache speedup task and trimmed stale versions from notes/machines.md\n\n- tasks/done/ci-cache.md: build time cut from 9m to 4m\n- notes/machines.md: updated tool inventory on devbox & macbook",
      ];
      memory.dreams.forEach((d, idx) => { if (enDreams[idx]) d.text = enDreams[idx]; });
      const enMemByName = {
        "okr.md": "# Active Objectives\n\n## Ship shop-api & shop-web v1.4 stable\n- [x] Summarize 27 commits since v1.3 into release notes and migration callouts\n- [ ] Fix flaky same-second ordering on /orders cursor pagination and pass 200-run stress test\n- [ ] Merge migration cleanup branch and tag both repos\n\n## Mobile first-paint & light/dark polish\n- [x] Verify homepage dark-mode contrast and focus rings\n- [ ] Bring mobile 390×844 throttled LCP under 1.5s",
        "instructions.md": "# Your Rules\n- Keep release notes concise, one sentence per item\n- Run backend tests on devbox; UI tasks on macbook\n- Always ask before touching production databases\n- (inferred) Lead API debugging replies with root cause and repro command\n- (inferred) Verify unit tests plus light/dark screenshots before opening PRs",
        "tasks/v1.4-release.md": "# v1.4 Release\nGoal: Draft release notes across 27 commits (calling out config rename and Node 22 floor), fix flaky same-second ordering on /orders (fix-flaky-test), and open PRs once green.\n- [x] Release notes (release-notes)\n- [ ] Pagination flake fix (fix-flaky-test)\n- [ ] Open PRs",
        "tasks/mobile-lcp.md": "# Mobile homepage LCP & waterfall\n- **Status**: Queued behind `/orders` composite index rollout\n- **Goal**: Trim critical request chain on 390×844 mobile below 1.5s LCP\n- [ ] Capture throttled 390×844 waterfall\n- [ ] Audit render-blocking fonts and scripts\n- [ ] Publish before/after comparison",
        "notes/index.md": "# Notes Index\n- shop-api.md: orders service, test commands, pagination tie-break\n- shop-web.md: frontend dev server & changelog structure\n- agents.md: which engine works best on which machine\n- machines.md: devbox and macbook installed tooling",
        "notes/shop-api.md": "# shop-api\n- Repo ~/code/shop-api (devbox), Go 1.25, run `make test`\n- Pagination flake: same-second rows need `id DESC` tie-breaker\n- Local DB via docker: `make db` / `make db-down`",
      };
      memory.files.forEach((f) => { if (enMemByName[f.name]) f.text = enMemByName[f.name]; });
      chats["w2:p1@macbook"] = [
        { kind: "user", text: "[image:~/.collie/images/0d3a9e5c71b2f4e8a6c1.png]\nAdd dark mode to the homepage: follow system preference, add a top-right toggle, and persist user choice. Match this palette." },
        { kind: "assistant", text: "Let me inspect how the current styles are structured." },
        tool("Read", "src/styles/theme.css", "48 lines"),
        tool("Grep", "color: #", "src/components/Header.tsx:12\nsrc/components/Card.tsx:31\nsrc/pages/Home.tsx:77"),
        tool("Read", "src/components/Header.tsx", "64 lines"),
        { kind: "assistant", text: "Most colors already use CSS variables — only three hardcoded literals remain. Plan:\n\n1. Add `[data-theme=dark]` tokens in `theme.css` backed by `prefers-color-scheme: dark`\n2. Swap the three hardcoded colors to semantic tokens\n3. Add a monochrome toggle button in Header persisted to `localStorage`" },
        tool("Edit", "src/styles/theme.css", "+31 −2"),
        tool("Edit", "src/components/Card.tsx", "+1 −1"),
        tool("Edit", "src/pages/Home.tsx", "+2 −2"),
      ];
      chats["w5:p1"][0] = { ...chats["w5:p1"][0], text: "[collie] Diagnose and fix flaky TestOrdersPagination. Run collie report when done." };
      chats["w5:p1"][1] = { ...chats["w5:p1"][1], summary: "Reproduce flake with -count=50 and check sort tie-breaker", text: "Run TestOrdersPagination with -count=50 to reproduce the intermittent failure and inspect ordering keys in internal/orders/list.go." };
      chats["w5:p1"][4] = { ...chats["w5:p1"][4], summary: "Root cause: sorting only by created_at drops tie order", text: "Failed 3/50 runs: rows inserted within the same second have non-deterministic order under ORDER BY created_at DESC. Adding id DESC fixes pagination determinism." };
      chats["w5:p1"][5] = { ...chats["w5:p1"][5], text: "Failed 3 out of 50 runs. Orders inserted within the same second aren't deterministically ordered by `created_at` alone — adding `id DESC` as a secondary sort key." };
      chats["w5:p1"][8] = { ...chats["w5:p1"][8], text: "Fixed `TestOrdersPagination` flake:\n\n- **Root cause**: same-second orders sorted only by `created_at DESC` drifted across page boundaries\n- **Fix**: added `id DESC` tie-breaker in `internal/orders/list.go`\n- **Verified**: `go test -run TestOrdersPagination -count=100` passed 100/100" };
      chats["w5:p1"][9] = { ...chats["w5:p1"][9], text: "Add a `-race` concurrent pagination stress test and run 200 iterations across `internal/orders`." };
      chats["w5:p1"][10] = { ...chats["w5:p1"][10], summary: "Inspect PageCache concurrent read/evict paths", text: "Check internal/orders/cache.go and design a 16-goroutine concurrent read/write pagination test." };
      chats["w5:p1"][13] = { ...chats["w5:p1"][13], summary: "Caught slice data race in PageCache.Get; return defensive copy", text: "`-race` caught PageCache.Get returning the shared backing slice. Cloning before unlocking resolves the race cleanly." };
    } else {
      earlierEntries.forEach((e, idx) => Object.assign(e, zhSnapshot.earlierEntries[idx]));
      entries.forEach((e, idx) => { if (zhSnapshot.entries[idx]) Object.assign(e, zhSnapshot.entries[idx]); });
      demoTopicSeeds.forEach((t, idx) => { if (zhSnapshot.demoTopicSeeds[idx]) t.title = zhSnapshot.demoTopicSeeds[idx].title; });
      agents.forEach((a, idx) => { if (zhSnapshot.agents[idx]) { a.label = zhSnapshot.agents[idx].label; a.topic = zhSnapshot.agents[idx].topic; } });
      workers.forEach((w, idx) => { if (zhSnapshot.workers[idx]) Object.assign(w, zhSnapshot.workers[idx]); });
      demoPeers.forEach((p, idx) => { if (zhSnapshot.demoPeers[idx]) Object.assign(p, zhSnapshot.demoPeers[idx]); });
      Object.assign(demoPeerMessages, JSON.parse(JSON.stringify(zhSnapshot.demoPeerMessages)));
      demoPeerHubName = zhSnapshot.demoPeerHubName;
      demoPeerHubBio = zhSnapshot.demoPeerHubBio;
      demoIdentity.name = zhSnapshot.demoIdentityName;
      demoIdentity.assistant_name = zhSnapshot.demoIdentityAssistant;
      demoFeishu.name = zhSnapshot.demoFeishu.name;
      demoFeishu.subtitle = zhSnapshot.demoFeishu.subtitle;
      demoFeishu.description = zhSnapshot.demoFeishu.description;
      demoFeishu.health.detail = zhSnapshot.demoFeishu.detail;
      demoGitHub.subtitle = zhSnapshot.demoGitHub.subtitle;
      demoGitHub.description = zhSnapshot.demoGitHub.description;
      demoGitHub.health.detail = zhSnapshot.demoGitHub.detail;
      demoGitCLI.name = zhSnapshot.demoGitCLI.name;
      demoGitCLI.subtitle = zhSnapshot.demoGitCLI.subtitle;
      demoGitCLI.description = zhSnapshot.demoGitCLI.description;
      demoPlugins.forEach((p, idx) => { if (zhSnapshot.demoPlugins[idx]) Object.assign(p, zhSnapshot.demoPlugins[idx]); });
      remoteHomeAgents[0].topic = "整理周末阅读笔记";
      external.forEach((x, idx) => { if (zhSnapshot.external[idx]) Object.assign(x, zhSnapshot.external[idx]); });
      history.forEach((h, idx) => { if (zhSnapshot.history[idx]) h.topic = zhSnapshot.history[idx].topic; });
      timers.forEach((t, idx) => { if (zhSnapshot.timers[idx]) t.text = zhSnapshot.timers[idx].text; });
      memory.dreams.forEach((d, idx) => { if (zhSnapshot.memoryDreams[idx]) d.text = zhSnapshot.memoryDreams[idx].text; });
      memory.files.forEach((f, idx) => { if (zhSnapshot.memoryFiles[idx]) f.text = zhSnapshot.memoryFiles[idx].text; });
      chats["w2:p1@macbook"] = zhSnapshot.chatW2.map((m) => ({ ...m }));
      chats["w5:p1"] = zhSnapshot.chatW5.map((m) => ({ ...m }));
    }
    pushAll();
    try {
      document.querySelectorAll("iframe.rv-frame, iframe").forEach((f) => {
        try { f.contentWindow?.postMessage({ type: "collie:demo-lang", lang: en ? "en" : "zh" }, "*"); } catch {}
      });
    } catch {}
  }
  if (isEn()) syncDemoLocale("en");
  try { window.CollieI18n?.onChange?.((lang) => syncDemoLocale(lang)); } catch {}

  // The demo opens light unless this visitor picked a theme in 偏好设置 or ?theme=.
  try {
    const qt = new URLSearchParams(location.search || "").get("theme");
    if (qt === "light" || qt === "dark") {
      localStorage.setItem("collie.theme", JSON.stringify(qt));
      document.documentElement.dataset.theme = qt;
    } else if (localStorage.getItem("collie.theme") === null) {
      localStorage.setItem("collie.theme", JSON.stringify("light"));
      document.documentElement.dataset.theme = "light";
    }
  } catch {}

  // Keep demo visitors inside the sandbox if they click a simulated remote Hub.
  try {
    addEventListener("DOMContentLoaded", () => {
      document.addEventListener("click", (ev) => {
        const link = ev.target?.closest?.("#hub-switch-pop a[data-hub-switch]");
        if (!link) return;
        ev.preventDefault();
        ev.stopPropagation();
        const pop = document.getElementById("hub-switch-pop");
        if (pop) { try { pop.hidePopover?.(); } catch {} pop.classList.remove("is-open"); pop.hidden = true; }
      }, true);
    });
  } catch {}

  // A demo has nothing to notify about: never ask for the permission.
  try { if (window.Notification) Object.defineProperty(Notification, "permission", { get: () => "denied" }); Notification.requestPermission = async () => "denied"; } catch {}

  // ───────────────────────────── a quiet badge: this is a demo
  if (!/[?&]clean\b/.test(location.search)) {
    addEventListener("DOMContentLoaded", () => {
      const b = document.createElement("a");
      b.href = "../"; b.className = "demo-badge";
      const syncDemoBadge = () => {
        b.textContent = window.CollieI18n ? window.CollieI18n.t("demo.badge", null, "演示 · 数据是虚构的 · 返回主页") : "演示 · 数据是虚构的 · 返回主页";
        document.title = window.CollieI18n ? window.CollieI18n.t("demo.title", null, "Collie 演示") : "Collie 演示";
      };
      syncDemoBadge();
      window.CollieI18n?.onChange?.(syncDemoBadge);
      document.body.append(b);
    });
  }
})();
