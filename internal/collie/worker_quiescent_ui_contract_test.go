package collie

import (
	"path/filepath"
	"testing"
)

// TestWebNotebookQuiescentWorkerStateContract verifies the layer-3 UI
// distinction: genuinely running states spin, while parked waiting/idle/done
// workers render a calm static marker. It executes the real helper functions
// extracted from web/js/16-notebook.js and checks the wiring/CSS contracts.
func TestWebNotebookQuiescentWorkerStateContract(t *testing.T) {
	t.Parallel()
	requireNode(t)

	rootDir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("abs root: %v", err)
	}

	script := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const rootDir = process.argv[1];
const nbSrc = fs.readFileSync(path.join(rootDir, "web", "js", "16-notebook.js"), "utf8");
const threadsSrc = fs.readFileSync(path.join(rootDir, "web", "js", "17a-notebook-threads.js"), "utf8");
const cssSrc = fs.readFileSync(path.join(rootDir, "web", "css", "03-responsive-views-pickers.css"), "utf8");

function extractFunction(src, name) {
  const start = src.indexOf("function " + name + "(");
  assert.ok(start >= 0, "missing function " + name);
  const brace = src.indexOf("{", start);
  let depth = 0;
  for (let i = brace; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error("unbalanced function " + name);
}

const sandbox = {
  workerStatus: (w) => (w && w.status) || "",
  tx: (_key, fallback) => fallback,
};
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
const defs = ["isWorkerStuckStatus", "isWorkerRunningStatus", "isWorkerQuiescentStatus", "workerStateLabel"]
  .map((n) => extractFunction(nbSrc, n)).join("\n");
vm.runInContext(defs + "\nthis.isWorkerRunningStatus=isWorkerRunningStatus;this.isWorkerQuiescentStatus=isWorkerQuiescentStatus;this.workerStateLabel=workerStateLabel;", sandbox);

const running = ["working", "starting", "retrying"];
for (const st of running) {
  assert.equal(sandbox.isWorkerRunningStatus({ status: st }), true, st + " should be running");
  assert.equal(sandbox.isWorkerQuiescentStatus({ status: st }), false, st + " should not be quiescent");
}
const parked = ["waiting", "idle", "done"];
for (const st of parked) {
  assert.equal(sandbox.isWorkerRunningStatus({ status: st }), false, st + " must not spin");
  assert.equal(sandbox.isWorkerQuiescentStatus({ status: st }), true, st + " is quiescent");
}
assert.equal(sandbox.isWorkerRunningStatus({ status: "blocked" }), false);
assert.equal(sandbox.isWorkerRunningStatus({ status: "error" }), false);
assert.equal(sandbox.isWorkerRunningStatus({ status: "done", ended: true }), false);
assert.equal(sandbox.workerStateLabel({ status: "waiting" }), "空闲");
assert.equal(sandbox.workerStateLabel({ status: "done" }), "已完成");
assert.equal(sandbox.workerStateLabel({ status: "working" }), "运行中");
assert.equal(sandbox.workerStateLabel({ status: "blocked" }), "卡住");

// 17a must classify the topic row and the worker sub-row with the helpers,
// prioritizing stuck > running > quiescent when a topic mixes worker states.
assert.ok(threadsSrc.includes("isWorkerRunningStatus(w)"), "topic row must detect running workers");
assert.ok(threadsSrc.includes("hasQuiescentWorker"), "row must carry quiescent flag");
assert.ok(threadsSrc.includes('"is-worker is-quiescent"'), "topic dot must use is-quiescent for parked-only workers");
assert.ok(threadsSrc.includes("activeWorkers.find(isWorkerRunningStatus)"), "primary worker sub-row must prefer running over quiescent");
assert.ok(threadsSrc.includes("isWorkerQuiescentStatus(pw)"), "worker sub-row must detect quiescent state");
assert.ok(threadsSrc.includes("is-quiescent"), "worker sub-row must add is-quiescent class");

// CSS must stop the spin for quiescent dots and keep a calm static ring.
const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
const qRule = cssSrc.match(new RegExp("(?:^|\\n)" + esc(".th-pop-dot.is-worker.is-quiescent") + "\\s*\\{([^}]*)\\}"));
assert.ok(qRule, "missing quiescent dot rule");
assert.ok(qRule[1].includes("var(--ok)"), "quiescent ring should use the calm ok token");
const qAfter = cssSrc.match(new RegExp("(?:^|\\n)" + esc(".th-pop-dot.is-worker.is-quiescent::after") + "\\s*\\{([^}]*)\\}"));
assert.ok(qAfter && qAfter[1].includes("display: none"), "quiescent spinner must be hidden");
`
	out, err := runNodeScript(t, script, rootDir)
	if err != nil {
		t.Fatalf("node contract failed: %v\n%s", err, out)
	}
}
