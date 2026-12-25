package collie

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func stubMemGuardGlobals(t *testing.T) {
	t.Helper()
	origGOOS := memGuardGOOS
	origProc := memGuardProcRoot
	origCgroup := memGuardCgroupRoot
	origEnv := memGuardGetenv
	origReadHost := memGuardReadHostMemory
	origReadRSS := memGuardReadTreeRSS
	origRunCmd := memGuardRunCmd
	origSelf := memGuardSelfPID
	origUID := herdrGetUID
	memGuardCgroupRoot = filepath.Join(t.TempDir(), "no-cgroup")
	t.Cleanup(func() {
		memGuardGOOS = origGOOS
		memGuardProcRoot = origProc
		memGuardCgroupRoot = origCgroup
		memGuardGetenv = origEnv
		memGuardReadHostMemory = origReadHost
		memGuardReadTreeRSS = origReadRSS
		memGuardRunCmd = origRunCmd
		memGuardSelfPID = origSelf
		herdrGetUID = origUID
	})
}

func TestReadHostMemoryCrossPlatform(t *testing.T) {
	t.Run("linux_meminfo_and_psi", func(t *testing.T) {
		stubMemGuardGlobals(t)
		proc := t.TempDir()
		memGuardGOOS = "linux"
		memGuardProcRoot = proc

		meminfo := strings.Join([]string{
			"MemTotal:       67108864 kB",
			"MemFree:         2097152 kB",
			"MemAvailable:   16777216 kB",
			"SwapTotal:       8388608 kB",
			"SwapFree:        4194304 kB",
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(proc, "meminfo"), []byte(meminfo), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(proc, "pressure"), 0o755); err != nil {
			t.Fatal(err)
		}
		psi := "some avg10=12.50 avg60=3.10 avg300=1.00 total=999\nfull avg10=2.25 avg60=0.50 avg300=0.10 total=100\n"
		if err := os.WriteFile(filepath.Join(proc, "pressure", "memory"), []byte(psi), 0o600); err != nil {
			t.Fatal(err)
		}

		s, ok := readHostMemory()
		if !ok {
			t.Fatal("readHostMemory() = false on linux, want true")
		}
		if s.TotalBytes != 64*herdrGiB || s.AvailableBytes != 16*herdrGiB ||
			s.SwapTotalBytes != 8*herdrGiB || s.SwapFreeBytes != 4*herdrGiB ||
			s.PSISomeAvg10 != 12.50 || s.PSIFullAvg10 != 2.25 || s.OS != "linux" {
			t.Fatalf("unexpected linux sample: %+v", s)
		}

		// Missing PSI file must still succeed (PSI is optional).
		_ = os.Remove(filepath.Join(proc, "pressure", "memory"))
		s2, ok2 := readHostMemory()
		if !ok2 || s2.TotalBytes != 64*herdrGiB || s2.PSISomeAvg10 != 0 {
			t.Fatalf("linux without PSI failed: ok=%v sample=%+v", ok2, s2)
		}

		// Fallback without MemAvailable sums MemFree + Buffers + Cached.
		fallbackRaw := "MemTotal: 16777216 kB\nMemFree: 1048576 kB\nBuffers: 1048576 kB\nCached: 2097152 kB\n"
		sf, okf := parseLinuxMemInfo(fallbackRaw)
		if !okf || sf.TotalBytes != 16*herdrGiB || sf.AvailableBytes != 4*herdrGiB {
			t.Fatalf("fallback parseLinuxMemInfo = (%+v, %v)", sf, okf)
		}
	})

	t.Run("darwin_sysctl_and_vm_stat_zero_cgo", func(t *testing.T) {
		stubMemGuardGlobals(t)
		memGuardGOOS = "darwin"
		memGuardRunCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			switch name {
			case "sysctl":
				return []byte(strconv.FormatUint(32*herdrGiB, 10) + "\n"), nil
			case "vm_stat":
				// 16384-byte pages (Apple Silicon): free 131072 (2 GiB) + inactive 131072 (2 GiB)
				// + spec 65536 (1 GiB) + purgeable 65536 (1 GiB) = 6 GiB
				return []byte(strings.Join([]string{
					"Mach Virtual Memory Statistics: (page size of 16384 bytes)",
					"Pages free:                              131072.",
					"Pages active:                            500000.",
					"Pages inactive:                          131072.",
					"Pages speculative:                        65536.",
					"Pages wired down:                        200000.",
					"Pages purgeable:                          65536.",
				}, "\n")), nil
			default:
				return nil, errors.New("unexpected command")
			}
		}
		s, ok := readHostMemory()
		if !ok {
			t.Fatal("readHostMemory() = false on darwin, want true")
		}
		if s.TotalBytes != 32*herdrGiB || s.AvailableBytes != 6*herdrGiB || s.OS != "darwin" {
			t.Fatalf("unexpected darwin sample: %+v", s)
		}

		// 16 GiB macOS with purgeable cache stays Normal instead of false Warning.
		raw16 := strings.Join([]string{
			"Mach Virtual Memory Statistics: (page size of 16384 bytes)",
			"Pages free:                               16384.", // 256 MiB
			"Pages inactive:                           65536.", // 1.0 GiB
			"Pages speculative:                         8192.", // 128 MiB
			"Pages purgeable:                          65536.", // 1.0 GiB -> total 2.375 GiB (14.8%)
		}, "\n")
		s16, ok := parseDarwinVMStat(raw16, 16*herdrGiB)
		if !ok || s16.AvailableBytes != (256+1024+128+1024)*herdrMiB {
			t.Fatalf("16 GiB darwin vm_stat with purgeable unexpected: ok=%v sample=%+v", ok, s16)
		}
		th16, _ := calcMemThresholds(16*herdrGiB, "")
		if cand := classifyMemCandidate(memLevelNormal, s16.AvailableBytes, th16); cand != memLevelNormal {
			t.Fatalf("16 GiB darwin sample with purgeable (%s) classified as %s, want normal", formatBytesIEC(s16.AvailableBytes), cand)
		}

		// Sum exceeding total physical RAM (and huge overflow values) must clamp cleanly to memTotal.
		rawExceed := strings.Join([]string{
			"Mach Virtual Memory Statistics: (page size of 16384 bytes)",
			"Pages free:                              600000.",
			"Pages inactive:                          600000.",
			"Pages purgeable:                         400000.",
		}, "\n")
		sClamp, ok := parseDarwinVMStat(rawExceed, 16*herdrGiB)
		if !ok || sClamp.AvailableBytes != 16*herdrGiB {
			t.Fatalf("exceeded vm_stat did not clamp to memTotal: ok=%v sample=%+v", ok, sClamp)
		}
		rawOverflow := "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages purgeable: " + strconv.FormatUint(math.MaxUint64, 10) + ".\n"
		sOverflow, ok := parseDarwinVMStat(rawOverflow, 16*herdrGiB)
		if !ok || sOverflow.AvailableBytes != 16*herdrGiB {
			t.Fatalf("overflow vm_stat did not clamp to memTotal: ok=%v sample=%+v", ok, sOverflow)
		}
		if _, ok := parseDarwinVMStat("Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages wired down: 1000.\n", 16*herdrGiB); ok {
			t.Fatal("vm_stat without any reclaimable page counts should fail open")
		}
	})
}

func TestMemGuardThresholdsHysteresisAndConfirmation(t *testing.T) {
	t.Parallel()
	// 1) Threshold calculation across small (6–16 GiB), large (>=32 GiB), and COLLIE_MEM_WARN_PCT overrides.
	// Every host size must maintain strict ordering: 0 < CritEnter < CritExit <= WarnEnter < WarnExit < Total.
	for _, hostGiB := range []uint64{4, 6, 8, 10, 12, 13, 16, 20, 24, 32, 64, 128, 256} {
		for _, env := range []string{"", "1%", "5%", "10%", "25%", "95%"} {
			total := hostGiB * herdrGiB
			th, ok := calcMemThresholds(total, env)
			if !ok {
				t.Fatalf("calcMemThresholds(%dG, %q) = false", hostGiB, env)
			}
			if !(0 < th.CritEnter && th.CritEnter < th.CritExit && th.CritExit <= th.WarnEnter && th.WarnEnter < th.WarnExit && th.WarnExit < total) {
				t.Fatalf("ordering violated for %dG env=%q: %+v", hostGiB, env, th)
			}
		}
	}
	// 16 GiB desktop host: relaxed 10% WarnEnter (~1.6 GiB) / ~13.1% WarnExit (~2.1 GiB)
	// avoids chronic false positives under browser + IM while retaining 1 GiB Critical floor.
	th16, ok := calcMemThresholds(16*herdrGiB, "")
	if !ok || th16.WarnEnter != pctBytes(16*herdrGiB, 10.0) ||
		th16.WarnExit != th16.WarnEnter+memHysteresisMinGap ||
		th16.CritEnter != 1*herdrGiB ||
		th16.CritExit <= th16.CritEnter || th16.CritExit > th16.WarnEnter {
		t.Fatalf("16 GiB desktop thresholds unexpected: %+v (ok=%v)", th16, ok)
	}
	// 12 GiB desktop host: WarnEnter=1.5 GiB floor, CritEnter=1 GiB strictly below WarnEnter.
	th12, _ := calcMemThresholds(12*herdrGiB, "")
	if th12.WarnEnter != memWarnFloorDesktop || th12.CritEnter != 1*herdrGiB || th12.CritEnter >= th12.WarnEnter {
		t.Fatalf("12 GiB small-host separation mismatch: %+v", th12)
	}
	// 24 GiB (>16 GiB) and 256 GiB hosts keep unchanged 15% warn / 19% warnExit / 8% crit / 12% critExit.
	th24, _ := calcMemThresholds(24*herdrGiB, "")
	if th24.WarnEnter != pctBytes(24*herdrGiB, 15.0) ||
		th24.WarnExit != pctBytes(24*herdrGiB, 19.0) ||
		th24.CritEnter != 2*herdrGiB ||
		th24.CritExit != pctBytes(24*herdrGiB, 12.0) {
		t.Fatalf("24 GiB thresholds unexpected: %+v", th24)
	}
	th256, _ := calcMemThresholds(256*herdrGiB, "")
	if th256.WarnEnter != pctBytes(256*herdrGiB, 15.0) ||
		th256.CritEnter != pctBytes(256*herdrGiB, 8.0) ||
		th256.CritExit != pctBytes(256*herdrGiB, 12.0) {
		t.Fatalf("256 GiB thresholds unexpected: %+v", th256)
	}
	thOverride, _ := calcMemThresholds(100*herdrGiB, "25%")
	if thOverride.WarnEnter != 25*herdrGiB {
		t.Fatalf("COLLIE_MEM_WARN_PCT=25%% got WarnEnter=%s, want 25 GiB", formatBytesIEC(thOverride.WarnEnter))
	}

	// 16 GiB recovery from Critical at ~1.8 GiB (>= CritExit 1.44G, > WarnEnter 1.60G, < WarnExit 2.10G)
	// MUST step down into Warning rather than skipping WarnExit straight to Normal!
	st16 := &machineMemState{}
	t0 := time.Now()
	s16 := func(mib uint64) HostMemorySample {
		return HostMemorySample{TotalBytes: 16 * herdrGiB, AvailableBytes: mib * herdrMiB}
	}
	// Typical 16 GiB desktop headroom (2.2 GiB = 13.75%) stays Normal.
	st16.recordSample(s16(2250), t0, "")
	if _, lvl, _ := st16.recordSample(s16(2250), t0.Add(15*time.Second), ""); lvl != memLevelNormal {
		t.Fatalf("16G at 2.2 GiB should stay normal, got %s", lvl)
	}
	st16.recordSample(s16(800), t0.Add(30*time.Second), "")
	if _, lvl, _ := st16.recordSample(s16(800), t0.Add(45*time.Second), ""); lvl != memLevelCritical {
		t.Fatalf("16G critical setup (<1 GiB) got %s, want critical", lvl)
	}
	st16.recordSample(s16(1843), t0.Add(60*time.Second), "") // ~1.8 GiB
	if _, lvl, _ := st16.recordSample(s16(1843), t0.Add(75*time.Second), ""); lvl != memLevelWarning {
		t.Fatalf("16G recovery at 1.8 GiB skipped WarnExit hysteresis: got %s, want warning", lvl)
	}
	st16.recordSample(s16(2300), t0.Add(90*time.Second), "") // ~2.25 GiB >= WarnExit (2.10 GiB)
	if _, lvl, _ := st16.recordSample(s16(2300), t0.Add(105*time.Second), ""); lvl != memLevelNormal {
		t.Fatalf("16G recovery at 2.25 GiB got %s, want normal", lvl)
	}

	// 2) State machine: 2-sample confirmation, spike rejection, Warning->Critical, and hysteresis.
	now := time.Now()
	total := 100 * herdrGiB
	sample := func(availGiB uint64) HostMemorySample {
		return HostMemorySample{TotalBytes: total, AvailableBytes: availGiB * herdrGiB}
	}
	st := &machineMemState{}

	// Single-sample Warning spike followed by Normal -> stays Normal.
	_, lvl, _ := st.recordSample(sample(13), now, "")
	if lvl != memLevelNormal {
		t.Fatalf("single warning sample should stay normal, got %s", lvl)
	}
	_, lvl, _ = st.recordSample(sample(30), now.Add(15*time.Second), "")
	if lvl != memLevelNormal {
		t.Fatalf("recovery after spike should stay normal, got %s", lvl)
	}

	// 2 consecutive Warning samples -> enters Warning.
	st.recordSample(sample(13), now.Add(30*time.Second), "")
	_, lvl, changed := st.recordSample(sample(12), now.Add(45*time.Second), "")
	if lvl != memLevelWarning || !changed {
		t.Fatalf("2nd warning sample got (%s, changed=%v), want (warning, true)", lvl, changed)
	}

	// Warning hysteresis: at 16 GiB (above 15% enter, below 19% exit) stays Warning.
	_, lvl, _ = st.recordSample(sample(16), now.Add(60*time.Second), "")
	_, lvl2, _ := st.recordSample(sample(17), now.Add(75*time.Second), "")
	if lvl != memLevelWarning || lvl2 != memLevelWarning {
		t.Fatalf("warning hysteresis failed: %s / %s", lvl, lvl2)
	}

	// 2 consecutive Critical samples (<8%) -> enters Critical.
	_, lvl, _ = st.recordSample(sample(6), now.Add(90*time.Second), "")
	if lvl != memLevelWarning {
		t.Fatalf("1st critical sample must not jump immediately, got %s", lvl)
	}
	_, lvl, changed = st.recordSample(sample(5), now.Add(105*time.Second), "")
	if lvl != memLevelCritical || !changed {
		t.Fatalf("2nd critical sample got (%s, changed=%v), want (critical, true)", lvl, changed)
	}

	// Critical hysteresis: at 10% (above 8% enter, below 12% exit) stays Critical indefinitely.
	for i := 0; i < 4; i++ {
		_, lvl, _ = st.recordSample(sample(10), now.Add(time.Duration(120+15*i)*time.Second), "")
		if lvl != memLevelCritical {
			t.Fatalf("critical hysteresis broke at 10%% (iter %d): got %s", i, lvl)
		}
	}

	// Recovery to 13% (>=12% crit exit, <15% warn enter): needs 2 samples to step down to Warning.
	_, lvl, _ = st.recordSample(sample(13), now.Add(200*time.Second), "")
	if lvl != memLevelCritical {
		t.Fatalf("1st recovery sample should still hold critical, got %s", lvl)
	}
	_, lvl, _ = st.recordSample(sample(13), now.Add(215*time.Second), "")
	if lvl != memLevelWarning {
		t.Fatalf("2nd recovery sample (13%%) should step down to warning, got %s", lvl)
	}

	// Recovery to 25% (>=19% warn exit): 2 samples return to Normal.
	st.recordSample(sample(25), now.Add(230*time.Second), "")
	_, lvl, _ = st.recordSample(sample(25), now.Add(245*time.Second), "")
	if lvl != memLevelNormal {
		t.Fatalf("2nd full-recovery sample should return to normal, got %s", lvl)
	}

	// Fast escalation: Normal -> Warning(1) -> Critical(2) promotes Warning immediately & Critical on 3rd.
	st2 := &machineMemState{}
	_, lvl, _ = st2.recordSample(sample(13), now, "")
	if lvl != memLevelNormal {
		t.Fatalf("sample 1 want normal, got %s", lvl)
	}
	_, lvl, _ = st2.recordSample(sample(6), now.Add(15*time.Second), "")
	if lvl != memLevelWarning {
		t.Fatalf("Normal->Warn->Crit sample 2 should confirm warning, got %s", lvl)
	}
	_, lvl, _ = st2.recordSample(sample(6), now.Add(30*time.Second), "")
	if lvl != memLevelCritical {
		t.Fatalf("sample 3 critical should confirm critical, got %s", lvl)
	}
}

func TestMemGuardNodeEndpointAndRemoteCacheFailOpen(t *testing.T) {
	stubMemGuardGlobals(t)
	memGuardReadHostMemory = func() (HostMemorySample, bool) {
		return HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 32 * herdrGiB, OS: "linux"}, true
	}
	memGuardReadTreeRSS = func(pids []int) map[int]uint64 {
		out := map[int]uint64{}
		for _, p := range pids {
			out[p] = uint64(p) * herdrMiB
		}
		return out
	}

	nodeSrv := &Server{}
	nodeTS := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeTS.Close()

	// 1) GET /api/node/memory + optional ?pids=...
	resp, err := http.Get(nodeTS.URL + "/api/node/memory?pids=100,250,bad,-1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/node/memory status=%d, want 200", resp.StatusCode)
	}
	var body nodeMemoryResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.TotalBytes != 64*herdrGiB || body.AvailableBytes != 32*herdrGiB || body.TreeRSS[100] != 100*herdrMiB || body.TreeRSS[250] != 250*herdrMiB {
		t.Fatalf("unexpected /api/node/memory response: %+v", body)
	}

	// 2) Hub remote fetch via tunnel client + never holding lock during slow HTTP (fail-open).
	blockCh := make(chan struct{})
	inHandler := make(chan struct{}, 1)
	slowTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case inHandler <- struct{}{}:
		default:
		}
		select {
		case <-blockCh:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer slowTS.Close()
	defer close(blockCh)

	redirectClient := &http.Client{
		Transport: memGuardRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			cp := req.Clone(req.Context())
			cp.URL.Scheme = "http"
			cp.URL.Host = strings.TrimPrefix(slowTS.URL, "http://")
			return http.DefaultTransport.RoundTrip(cp)
		}),
	}

	_, sp := newWorkerGCTestEnv(t, &gcMockNode{}, map[string]*gcMockNode{"remote-a": {}})
	sp.s.herdr.remote["remote-a"].client = redirectClient

	// First check on uncached remote-a triggers async fetch and immediately fails open without blocking.
	start := time.Now()
	if err := sp.checkMachineMemoryForSpawn(sp.s.herdr.remote["remote-a"]); err != nil {
		t.Fatalf("uncached remote check must fail open, got: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("checkMachineMemoryForSpawn blocked for %v while remote HTTP was in flight", elapsed)
	}
	// While slow HTTP is in-flight, a second check must ALSO return immediately (no lock held over HTTP).
	select {
	case <-inHandler:
	case <-time.After(2 * time.Second):
		t.Fatal("background remote memory fetch never reached handler")
	}
	start2 := time.Now()
	if err := sp.checkMachineMemoryForSpawn(sp.s.herdr.remote["remote-a"]); err != nil {
		t.Fatalf("concurrent check during slow HTTP must fail open, got: %v", err)
	}
	if elapsed := time.Since(start2); elapsed > 200*time.Millisecond {
		t.Fatalf("concurrent check blocked on lock during HTTP (%v)", elapsed)
	}
}

type memGuardRoundTripFunc func(*http.Request) (*http.Response, error)

func (f memGuardRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMemGuardSpawnCircuitBreaker(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	local := &gcMockNode{}
	remote := &gcMockNode{}
	_, sp := newWorkerGCTestEnv(t, local, map[string]*gcMockNode{"box2": remote})
	sp.nowFn = func() time.Time { return now }

	// Drive local machine into confirmed Critical (2 consecutive samples < 8%).
	critSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 3 * herdrGiB}
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return critSample, true }
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now)
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(15*time.Second))
	sp.nowFn = func() time.Time { return now.Add(20 * time.Second) }

	// Spawn targeting local ("") must be circuit-broken with clear actionable error.
	if _, _, err := sp.SpawnWithTopic("claude", sp.dir, "heavy job", mainThread, "wk-blocked", "", routerName, "", "", "", false, "", "", ""); err == nil {
		t.Fatal("expected SpawnWithTopic on Critical machine to be circuit-broken")
	} else if !strings.Contains(err.Error(), "memory critical") || !strings.Contains(err.Error(), "collie stop") {
		t.Fatalf("unexpected circuit-breaker error message: %v", err)
	}

	// Healthy peer machine "box2" must still allow spawns normally.
	w, started, err := sp.SpawnWithTopic("claude", sp.dir, "ok job", mainThread, "wk-box2", "", routerName, "box2", "", "", false, "", "", "")
	if err != nil {
		t.Fatalf("healthy peer machine spawn failed: %v", err)
	}
	if w.Machine != "box2" {
		t.Fatalf("spawned machine = %q, want box2", w.Machine)
	}
	<-started

	// Recover local machine with 2 samples >= 12% -> circuit breaker re-opens.
	okSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 20 * herdrGiB}
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return okSample, true }
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(35*time.Second))
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(50*time.Second))
	sp.nowFn = func() time.Time { return now.Add(55 * time.Second) }

	w2, started2, err := sp.SpawnWithTopic("claude", sp.dir, "recovered job", mainThread, "wk-ok", "", routerName, "", "", "", false, "", "", "")
	if err != nil {
		t.Fatalf("spawn after recovery failed: %v", err)
	}
	if w2.Name != "wk-ok" {
		t.Fatalf("unexpected recovered worker: %+v", w2)
	}
	<-started2
}

func newRSSMockConn(base *gcMockNode, shellPIDs map[string]int) *herdrConn {
	var mu sync.Mutex
	return &herdrConn{
		dial: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				line, err := bufio.NewReader(c2).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				_ = json.Unmarshal(line, &req)
				var res any
				var herr error
				if req.Method == "pane.process_info" {
					pidStr, _ := req.Params["pane_id"].(string)
					mu.Lock()
					spid := shellPIDs[pidStr]
					mu.Unlock()
					res = map[string]any{"process_info": map[string]any{"pane_id": pidStr, "shell_pid": spid}}
				} else {
					res, herr = base.handle(req.Method, req.Params)
				}
				env := map[string]any{"id": req.ID}
				if herr != nil {
					if he, ok := herr.(*HerdrError); ok {
						env["error"] = he
					} else {
						return
					}
				} else {
					env["result"] = res
				}
				b, _ := json.Marshal(env)
				_, _ = c2.Write(append(b, '\n'))
			}()
			return c1, nil
		},
	}
}

func TestMemGuardWarningAndCriticalEndToEnd(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	mkTime := func(d time.Duration) *time.Time { ts := now.Add(-d); return &ts }

	local := &gcMockNode{panes: []gcMockPane{
		{name: "wk-1", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s1", screen: "> "},
		{name: "wk-2", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "done", sess: "s2", screen: "> "},
		{name: "wk-3", paneID: "w3:p1", wsID: "w3", kind: "claude", status: "idle", sess: "s3", screen: "> "},
		{name: "wk-45s", paneID: "w4:p1", wsID: "w4", kind: "claude", status: "idle", sess: "s4", screen: "> "},
		{name: "wk-busy", paneID: "w5:p1", wsID: "w5", kind: "claude", status: "working", sess: "s5", screen: "Working"},
	}}
	_, sp := newWorkerGCTestEnv(t, local, nil)
	pid1 := startTestIdleShellPID(t)
	pid2 := startTestIdleShellPID(t)
	pid3 := startTestIdleShellPID(t)
	pid4 := startTestIdleShellPID(t)
	pid5 := startTestIdleShellPID(t)
	sp.s.herdr.local.conn = newRSSMockConn(local, map[string]int{
		"w1:p1": pid1, "w2:p1": pid2, "w3:p1": pid3, "w4:p1": pid4, "w5:p1": pid5,
	})
	sp.st.Settings.NotifyWebhook = "http://127.0.0.1:1/noop"
	sp.st.Workers = map[string]*Worker{
		"wk-1":    {Name: "wk-1", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: "collie", CreatedAt: now.Add(-15 * time.Minute), Status: "idle", IdleSince: mkTime(5 * time.Minute), Session: "s1"},
		"wk-2":    {Name: "wk-2", Kind: "claude", PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: "collie", CreatedAt: now.Add(-15 * time.Minute), Status: "done", IdleSince: mkTime(4 * time.Minute), Session: "s2"},
		"wk-3":    {Name: "wk-3", Kind: "claude", PaneID: "w3:p1", WorkspaceID: "w3", CreatedBy: "collie", CreatedAt: now.Add(-15 * time.Minute), Status: "idle", IdleSince: mkTime(3 * time.Minute), Session: "s3"},
		"wk-45s":  {Name: "wk-45s", Kind: "claude", PaneID: "w4:p1", WorkspaceID: "w4", CreatedBy: "collie", CreatedAt: now.Add(-15 * time.Minute), Status: "idle", IdleSince: mkTime(45 * time.Second), Session: "s4"},
		"wk-busy": {Name: "wk-busy", Kind: "claude", PaneID: "w5:p1", WorkspaceID: "w5", CreatedBy: "collie", CreatedAt: now.Add(-15 * time.Minute), Status: "working", Session: "s5"},
	}

	ctx := context.Background()
	live, answered, _ := sp.liveAgentsWithStatus(ctx)

	// 1) Warning (2 consecutive samples at 12% of 64 GiB): hibernates ALL 3 idle >=2m workers
	//    (skipping max-2 cap), keeps wk-45s (<2m) & wk-busy, emits 1 alert + 1 router hint.
	warnSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 7 * herdrGiB}
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return warnSample, true }
	sp.memGuard.readTreeRSSFn = func(pids []int) map[int]uint64 {
		return map[int]uint64{pid4: 2 * herdrGiB, pid5: 9 * herdrGiB}
	}
	sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now)
	sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now.Add(15*time.Second))

	waitIdle := func(names ...string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			allDone := !sp.gc.running
			for _, n := range names {
				if !sp.st.Workers[n].Ended {
					allDone = false
				}
			}
			sp.mu.Unlock()
			if allDone {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for emergency GC of %v", names)
	}
	waitIdle("wk-1", "wk-2", "wk-3")
	if sp.st.Workers["wk-45s"].Ended || sp.st.Workers["wk-busy"].Ended {
		t.Fatalf("warning 2m GC touched wrong workers: wk-45s=%v wk-busy=%v", sp.st.Workers["wk-45s"].Ended, sp.st.Workers["wk-busy"].Ended)
	}

	// Repeat Warning within 15m cooldown must NOT emit duplicate alert or trigger.
	sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now.Add(30*time.Second))
	sp.mu.Lock()
	warnEntries, warnTrigs := 0, 0
	for _, e := range sp.st.Entries {
		if e.Ref == memGuardRef {
			warnEntries++
		}
	}
	for _, tr := range sp.st.Triggers {
		if tr.From == memGuardRef {
			warnTrigs++
		}
	}
	sp.mu.Unlock()
	if warnEntries != 1 || warnTrigs != 1 {
		t.Fatalf("warning alert/cooldown mismatch: entries=%d trigs=%d, want 1/1", warnEntries, warnTrigs)
	}

	// 2) Critical (2 consecutive samples at 4 GiB / 64 GiB = 6.25%):
	//    hibernates wk-45s (>=30s), keeps wk-busy, emits high-priority alert with avail/total + Top Worker RSS!
	live2, answered2, _ := sp.liveAgentsWithStatus(ctx)
	critSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 4 * herdrGiB}
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return critSample, true }
	sp.evaluateMachineMemory(ctx, "", "hub", live2, answered2, now.Add(45*time.Second))
	sp.evaluateMachineMemory(ctx, "", "hub", live2, answered2, now.Add(60*time.Second))
	waitIdle("wk-45s")
	if sp.st.Workers["wk-busy"].Ended {
		t.Fatal("working worker below hard RSS must not be stopped by emergency GC")
	}

	sp.mu.Lock()
	var critEntry *Entry
	for _, e := range sp.st.Entries {
		if e.Ref == memGuardRef && e.Tone == "error" && e.Check {
			critEntry = e
		}
	}
	sp.mu.Unlock()
	if critEntry == nil {
		t.Fatal("expected high-priority Critical alert entry (tone=error, check=true)")
	}
	if !strings.Contains(critEntry.Text, "4.0 GiB / 64.0 GiB") || !strings.Contains(critEntry.Text, "wk-busy 9.0 GiB") {
		t.Fatalf("critical alert missing avail/total or Top Worker RSS summary: %q", critEntry.Text)
	}
}

func TestMemGuardProcessTreeRSSAndRunawayStop(t *testing.T) {
	resetHistoryForTest(t)

	// 1) Linux /proc multi-level tree aggregation.
	t.Run("linux_proc_tree_rss", func(t *testing.T) {
		stubMemGuardGlobals(t)
		proc := t.TempDir()
		memGuardGOOS = "linux"
		memGuardProcRoot = proc
		mk := func(pid, ppid int, rssKB int) {
			d := filepath.Join(proc, strconv.Itoa(pid))
			_ = os.MkdirAll(d, 0o755)
			body := "Name:\tp\nPPid:\t" + strconv.Itoa(ppid) + "\nVmRSS:\t" + strconv.Itoa(rssKB) + " kB\n"
			_ = os.WriteFile(filepath.Join(d, "status"), []byte(body), 0o600)
		}
		mk(100, 1, 1024)   // worker-a shell: 1 MiB
		mk(101, 100, 4096) // worker-a agent: 4 MiB
		mk(102, 101, 8192) // worker-a child: 8 MiB -> total 13 MiB
		mk(200, 1, 2048)   // unrelated process: 2 MiB
		got := readProcessTreeRSSMap([]int{100})
		if got[100] != 13*herdrMiB {
			t.Fatalf("linux tree RSS = %d, want %d", got[100], 13*herdrMiB)
		}
	})

	// 2) macOS ps process tree aggregation (plus cycle safety).
	t.Run("darwin_ps_tree_rss", func(t *testing.T) {
		ch, rss := parsePSProcessTree("  500 1 2048\n  501 500 10240\n  502 501 4096\n  600 1 9999\n")
		got := aggregateTreeRSS([]int{500}, ch, rss)
		if got[500] != 16*herdrMiB {
			t.Fatalf("darwin tree RSS = %d, want %d", got[500], 16*herdrMiB)
		}
	})

	// 3) Soft warn only vs Hard stop (Critical + hard threshold, and explicit COLLIE_WORKER_RSS_MAX).
	t.Run("soft_warn_vs_hard_stop_rules", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		local := &gcMockNode{panes: []gcMockPane{
			{name: "wk-big", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "sess-big", screen: "Working"},
			{name: "wk-manual", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "working", sess: "sess-man", screen: "Working"},
		}}
		srv, sp := newWorkerGCTestEnv(t, local, nil)
		sp.s.herdr.local.conn = newRSSMockConn(local, map[string]int{"w1:p1": 1001, "w2:p1": 1002})
		sp.memGuard.rssNormalInt = -1
		sp.st.Workers = map[string]*Worker{
			"wk-big":    {Name: "wk-big", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: "collie", CreatedAt: now.Add(-10 * time.Minute), Status: "working", Session: "sess-big"},
			"wk-manual": {Name: "wk-manual", Kind: "claude", PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: "you", CreatedAt: now.Add(-10 * time.Minute), Status: "working", Session: "sess-man"},
		}
		ctx := context.Background()
		live, answered, _ := sp.liveAgentsWithStatus(ctx)

		// 64 GiB host: soft = min(30%=19.2G, 48G) = 19.2G; hard = min(50%=32G, 64G) = 32G.
		// Host is Normal (avail 40 GiB), wk-big uses 35 GiB (> soft & > default hard, but host NOT Critical!).
		// Must ONLY emit soft warning, MUST NOT stop wk-big!
		normalSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 40 * herdrGiB}
		sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return normalSample, true }
		sp.memGuard.readTreeRSSFn = func(pids []int) map[int]uint64 {
			return map[int]uint64{1001: 35 * herdrGiB, 1002: 35 * herdrGiB}
		}
		sp.memGuard.getenvFn = func(string) string { return "" }
		sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now)
		if sp.st.Workers["wk-big"].Stopped || sp.st.Workers["wk-manual"].Stopped {
			t.Fatal("default hard RSS threshold must NOT stop workers while host is Normal")
		}
		sp.mu.Lock()
		softCount := 0
		for _, e := range sp.st.Entries {
			if e.Ref == memGuardRef && strings.Contains(e.Text, "仅告警未自动停止") {
				softCount++
			}
		}
		sp.mu.Unlock()
		if softCount == 0 {
			t.Fatal("expected soft RSS warning entry while host is Normal")
		}

		// Now drive host to Critical (2 samples at 3 GiB / 64 GiB):
		// Cycle 1 in Critical arms streak=1 (must NOT stop on single RSS cycle);
		// Cycle 2 in Critical confirms streak=2 -> wk-big (managed) MUST be auto-stopped & archived,
		// while wk-manual (manual CreatedBy="you") MUST remain untouched!
		critSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 3 * herdrGiB}
		sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return critSample, true }
		sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now.Add(15*time.Second)) // host crit sample 1 (still normal)
		sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now.Add(30*time.Second)) // host crit sample 2 -> Critical, RSS hard streak=1
		if sp.st.Workers["wk-big"].Stopped {
			t.Fatal("single RSS cycle over hard threshold must NOT stop worker yet (requires 2 consecutive cycles)")
		}
		sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now.Add(45*time.Second)) // RSS hard streak=2 -> stop!
		if !sp.st.Workers["wk-big"].Stopped || !sp.st.Workers["wk-big"].Ended {
			t.Fatalf("expected runaway managed worker wk-big to be auto-stopped after 2nd RSS cycle in Critical: %+v", sp.st.Workers["wk-big"])
		}
		if sp.st.Workers["wk-manual"].Stopped {
			t.Fatal("manual worker wk-manual must NOT be auto-stopped by RSS guard")
		}
		if e := srv.findEndedByName("wk-big"); e == nil || e.Session != "sess-big" {
			t.Fatalf("runaway worker wk-big was not archived before stopping: %+v", e)
		}

		// Explicit COLLIE_WORKER_RSS_MAX also requires 2 consecutive RSS cycles and stops even while host is Normal.
		local2 := &gcMockNode{panes: []gcMockPane{
			{name: "wk-cap", paneID: "w9:p1", wsID: "w9", kind: "claude", status: "working", sess: "sess-cap", screen: "Working"},
		}}
		srv2, sp2 := newWorkerGCTestEnv(t, local2, nil)
		sp2.s.herdr.local.conn = newRSSMockConn(local2, map[string]int{"w9:p1": 2001})
		sp2.memGuard.rssNormalInt = -1
		sp2.st.Workers = map[string]*Worker{
			"wk-cap": {Name: "wk-cap", Kind: "claude", PaneID: "w9:p1", WorkspaceID: "w9", CreatedBy: "collie", CreatedAt: now.Add(-5 * time.Minute), Status: "working", Session: "sess-cap"},
		}
		sp2.memGuard.readHostFn = func() (HostMemorySample, bool) { return normalSample, true }
		sp2.memGuard.readTreeRSSFn = func(pids []int) map[int]uint64 { return map[int]uint64{2001: 12 * herdrGiB} }
		sp2.memGuard.getenvFn = func(k string) string {
			if k == workerRSSMaxEnv {
				return "10G"
			}
			return ""
		}
		liveCap, ansCap, _ := sp2.liveAgentsWithStatus(ctx)
		sp2.evaluateMachineMemory(ctx, "", "hub", liveCap, ansCap, now) // streak=1
		if sp2.st.Workers["wk-cap"].Stopped {
			t.Fatal("explicit COLLIE_WORKER_RSS_MAX must require 2 consecutive RSS cycles")
		}
		sp2.evaluateMachineMemory(ctx, "", "hub", liveCap, ansCap, now.Add(15*time.Second)) // streak=2
		if !sp2.st.Workers["wk-cap"].Stopped || srv2.findEndedByName("wk-cap") == nil {
			t.Fatalf("explicit COLLIE_WORKER_RSS_MAX did not stop & archive wk-cap on 2nd cycle: %+v", sp2.st.Workers["wk-cap"])
		}
	})
}

// TestMemGuardStaleFailureFailOpen verifies P1-1: repeated sampling failures
// after Critical update lastAttemptAt (throttling retries) WITHOUT refreshing
// fetchedAt, clear pending confirmation streaks, and strictly fall back to
// fail-open Normal once staleTTL (>60s) elapses so spawns are never wedged.
func TestMemGuardStaleFailureFailOpen(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	_, sp := newWorkerGCTestEnv(t, &gcMockNode{}, nil)
	sp.nowFn = func() time.Time { return now }

	critSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 3 * herdrGiB}
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return critSample, true }
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now)
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(15*time.Second))

	// Confirm Critical breaker is active right after 2nd sample (fetchedAt = now+15s).
	sp.nowFn = func() time.Time { return now.Add(20 * time.Second) }
	if _, _, err := sp.SpawnWithTopic("claude", sp.dir, "blocked", mainThread, "wk-c1", "", routerName, "", "", "", false, "", "", ""); err == nil {
		t.Fatal("expected spawn to be circuit-broken immediately after Critical")
	}

	// Now all subsequent probes fail every 15s (t+30s, t+45s, t+60s, t+75s, t+90s).
	// fetchedAt MUST remain now+15s; once t > now+75s (>60s staleTTL), breaker MUST fail open!
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return HostMemorySample{}, false }
	for _, off := range []time.Duration{30, 45, 60, 75} {
		sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(off*time.Second))
	}
	// At now+75s: age since fetchedAt (now+15s) == 60s (still <= staleTTL).
	sp.memGuard.mu.Lock()
	st := sp.memGuard.entryLocked("")
	if !st.fetchedAt.Equal(now.Add(15 * time.Second)) {
		sp.memGuard.mu.Unlock()
		t.Fatalf("recordSampleFailure corrupted fetchedAt = %v, want %v", st.fetchedAt, now.Add(15*time.Second))
	}
	if !st.lastAttemptAt.Equal(now.Add(75 * time.Second)) {
		sp.memGuard.mu.Unlock()
		t.Fatalf("lastAttemptAt = %v, want %v", st.lastAttemptAt, now.Add(75*time.Second))
	}
	sp.memGuard.mu.Unlock()

	// At now+80s (>60s since last successful sample): failure expires stale Critical -> fail-open!
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(80*time.Second))
	sp.memGuard.mu.Lock()
	if st.valid || st.level != memLevelNormal || st.pendingStreak != 0 {
		sp.memGuard.mu.Unlock()
		t.Fatalf("stale failure did not expire Critical: valid=%v level=%s streak=%d", st.valid, st.level, st.pendingStreak)
	}
	sp.memGuard.mu.Unlock()

	sp.nowFn = func() time.Time { return now.Add(82 * time.Second) }
	w, started, err := sp.SpawnWithTopic("claude", sp.dir, "fail-open", mainThread, "wk-open", "", routerName, "", "", "", false, "", "", "")
	if err != nil {
		t.Fatalf("spawn after >60s probe failures must fail open, got: %v", err)
	}
	if w.Name != "wk-open" {
		t.Fatalf("unexpected worker: %+v", w)
	}
	<-started

	// Also verify a single failure resets an unconfirmed pending streak.
	st2 := &machineMemState{}
	st2.recordSample(critSample, now, "")
	if st2.pendingStreak != 1 {
		t.Fatalf("expected pendingStreak=1, got %d", st2.pendingStreak)
	}
	st2.recordSampleFailure(now.Add(15*time.Second), memStaleTTL)
	if st2.pendingStreak != 0 || st2.level != memLevelNormal {
		t.Fatalf("failure did not clear pending streak: level=%s streak=%d", st2.level, st2.pendingStreak)
	}
}

// TestMemGuardLocalCgroupV2ScopeLinkage verifies P1-6: when a local cgroup v2
// memory.max budget (self or herdr server scope) is tighter than host RAM,
// readHostMemory computes effective availability from memory.max - memory.current
// so watermarks trip before kernel OOM-kills inside the scope; max="max" leaves
// host RAM unchanged.
func TestMemGuardLocalCgroupV2ScopeLinkage(t *testing.T) {
	stubMemGuardGlobals(t)
	proc := t.TempDir()
	cg := t.TempDir()
	memGuardGOOS = "linux"
	memGuardProcRoot = proc
	memGuardCgroupRoot = cg
	herdrGetUID = func() int { return 1000 }
	memGuardSelfPID = func() int { return 500 }

	// 16 GiB host with 3.5 GiB host available (21.9% -> would look Normal on host alone).
	meminfo := "MemTotal: 16777216 kB\nMemAvailable: 3670016 kB\n"
	if err := os.WriteFile(filepath.Join(proc, "meminfo"), []byte(meminfo), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "cgroup.controllers"), []byte("cpu memory pids\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Self (collie-hub) is in collie-hub.service with memory.max="max".
	selfCGDir := filepath.Join(cg, "user.slice", "user-1000.slice", "user@1000.service", "app.slice", "collie-hub.service")
	if err := os.MkdirAll(selfCGDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(selfCGDir, "memory.max"), []byte("max\n"), 0o600)
	_ = os.WriteFile(filepath.Join(selfCGDir, "memory.current"), []byte("104857600\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(proc, "self"), 0o755)
	_ = os.WriteFile(filepath.Join(proc, "self", "cgroup"), []byte("0::/user.slice/user-1000.slice/user@1000.service/app.slice/collie-hub.service\n"), 0o600)

	// Without a herdr scope limit (only memory.max=max), host sample is untouched.
	sNoLim, ok := readHostMemory()
	if !ok || sNoLim.TotalBytes != 16*herdrGiB || sNoLim.AvailableBytes != 3584*herdrMiB || sNoLim.CgroupLimitBytes != 0 {
		t.Fatalf("max=max cgroup should leave host sample untouched: ok=%v s=%+v", ok, sNoLim)
	}

	// Now simulate `herdr server` (PID 888) running in a transient scope with
	// memory.max = 12.8 GiB (13107 MiB) and memory.current = 12.1 GiB (12390 MiB) -> 717 MiB headroom!
	scopeDir := filepath.Join(cg, "user.slice", "user-1000.slice", "user@1000.service", "app.slice", "run-herdr.scope")
	if err := os.MkdirAll(scopeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scopeMax := uint64(13107) * herdrMiB
	scopeCur := uint64(12390) * herdrMiB
	_ = os.WriteFile(filepath.Join(scopeDir, "memory.max"), []byte(strconv.FormatUint(scopeMax, 10)+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(scopeDir, "memory.current"), []byte(strconv.FormatUint(scopeCur, 10)+"\n"), 0o600)
	herdrProcDir := filepath.Join(proc, "888")
	_ = os.MkdirAll(herdrProcDir, 0o755)
	_ = os.WriteFile(filepath.Join(herdrProcDir, "cmdline"), []byte("/usr/local/bin/herdr\x00server\x00"), 0o600)
	_ = os.WriteFile(filepath.Join(herdrProcDir, "status"), []byte("Name:\therdr\nUid:\t1000\t1000\t1000\t1000\n"), 0o600)
	_ = os.WriteFile(filepath.Join(herdrProcDir, "cgroup"), []byte("0::/user.slice/user-1000.slice/user@1000.service/app.slice/run-herdr.scope\n"), 0o600)

	sScoped, ok := readHostMemory()
	if !ok {
		t.Fatal("readHostMemory() = false with cgroup v2 scope")
	}
	wantAvail := scopeMax - scopeCur
	if sScoped.TotalBytes != scopeMax || sScoped.AvailableBytes != wantAvail || sScoped.HostTotalBytes != 16*herdrGiB || sScoped.CgroupLimitBytes != scopeMax {
		t.Fatalf("cgroup v2 scope linkage mismatch: %+v (want total=%d avail=%d)", sScoped, scopeMax, wantAvail)
	}
	// Verify this sample trips Critical in the watermark state machine!
	th, _ := calcMemThresholds(sScoped.TotalBytes, "")
	if cand := classifyMemCandidate(memLevelNormal, sScoped.AvailableBytes, th); cand != memLevelCritical {
		t.Fatalf("near-full herdr scope (avail=%s / %s) classified as %s, want critical", formatBytesIEC(sScoped.AvailableBytes), formatBytesIEC(sScoped.TotalBytes), cand)
	}
}

// TestMemGuardCrossMachineReboundPIDGuardAndRotation verifies P1-2 (no cross-machine
// or rebound pane PID mixup, live ShellPID re-check before stop) and P2-3 (32-PID
// rotating cursor covers >32 workers on remote nodes).
func TestMemGuardCrossMachineReboundPIDGuardAndRotation(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)

	// 1) Cross-machine/rebound guard: if global live map has a different pane (e.g.
	//    same-name agent on another machine), collectMachineWorkerRSS must skip it
	//    rather than querying the wrong machine's pane or sending its PID.
	local := &gcMockNode{panes: []gcMockPane{
		{name: "dup-wk", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s1"},
	}}
	_, sp := newWorkerGCTestEnv(t, local, nil)
	sp.s.herdr.local.conn = newRSSMockConn(local, map[string]int{"w1:p1": 7001})
	sp.memGuard.readTreeRSSFn = func(pids []int) map[int]uint64 { return map[int]uint64{7001: 40 * herdrGiB} }
	sp.st.Workers = map[string]*Worker{
		"dup-wk": {Name: "dup-wk", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: "collie", CreatedAt: now.Add(-5 * time.Minute), Status: "working", Session: "s1"},
	}
	// Global live map reports dup-wk on remote machine "mac" -> mismatch must be skipped!
	conflictingLive := map[string]liveAgent{"dup-wk": {Name: "dup-wk", Pane: "m9:p1@mac", Status: "working"}}
	if got := sp.collectMachineWorkerRSS(context.Background(), "", conflictingLive, now); len(got) != 0 {
		t.Fatalf("conflicting cross-machine live entry should be skipped, got %+v", got)
	}

	// Pre-stop ShellPID drift guard: if live ShellPID changed since sampling, stopRunawayWorker must abort!
	sp.s.herdr.local.conn = newRSSMockConn(local, map[string]int{"w1:p1": 7999})
	wsDrift := workerRSSStat{
		Name: "dup-wk", Machine: "", PaneID: "w1:p1", WorkspaceID: "w1",
		Worker: sp.st.Workers["dup-wk"], CreatedAt: sp.st.Workers["dup-wk"].CreatedAt,
		SampledAt: now, Managed: true, ShellPID: 7001, RSSBytes: 40 * herdrGiB,
	}
	if stopped, _ := sp.stopRunawayWorker(context.Background(), wsDrift, now); stopped {
		t.Fatal("stopRunawayWorker must abort when live ShellPID no longer matches sampled PID")
	}

	// 2) Remote 32-PID rotation: 40 live workers on remote node "box" must all be covered across 2 cycles.
	remote := &gcMockNode{}
	pids := map[string]int{}
	workers := map[string]*Worker{}
	for i := 0; i < 40; i++ {
		name := "rw-" + strconv.Itoa(100+i)
		wsID := "rws-" + strconv.Itoa(i)
		paneID := wsID + ":p1"
		remote.panes = append(remote.panes, gcMockPane{name: name, paneID: paneID, wsID: wsID, kind: "claude", status: "working", sess: "s"})
		pids[paneID] = 3000 + i
		workers[name] = &Worker{
			Name: name, Kind: "claude", Machine: "box",
			PaneID: paneID + "@box", WorkspaceID: wsID + "@box",
			CreatedBy: "collie", CreatedAt: now.Add(-5 * time.Minute), Status: "working", Session: "s",
		}
	}
	_, spRot := newWorkerGCTestEnv(t, &gcMockNode{}, map[string]*gcMockNode{"box": remote})
	spRot.s.herdr.remote["box"].conn = newRSSMockConn(remote, pids)
	spRot.st.Workers = workers

	stubMemGuardGlobals(t)
	memGuardReadHostMemory = func() (HostMemorySample, bool) {
		return HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 32 * herdrGiB}, true
	}
	memGuardReadTreeRSS = func(reqPIDs []int) map[int]uint64 {
		out := map[int]uint64{}
		for _, p := range reqPIDs {
			out[p] = 100 * herdrMiB
		}
		return out
	}
	nodeTS := httptest.NewServer((&Server{}).NodeRoutes())
	defer nodeTS.Close()
	spRot.s.herdr.remote["box"].client = &http.Client{
		Transport: memGuardRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			cp := req.Clone(req.Context())
			cp.URL.Scheme = "http"
			cp.URL.Host = strings.TrimPrefix(nodeTS.URL, "http://")
			return http.DefaultTransport.RoundTrip(cp)
		}),
	}

	seen := map[string]bool{}
	batch1 := spRot.collectMachineWorkerRSS(context.Background(), "box", nil, now)
	batch2 := spRot.collectMachineWorkerRSS(context.Background(), "box", nil, now.Add(15*time.Second))
	if len(batch1) != memMaxNodeQueryPIDs || len(batch2) != memMaxNodeQueryPIDs {
		t.Fatalf("expected two rotated batches of %d, got %d and %d", memMaxNodeQueryPIDs, len(batch1), len(batch2))
	}
	for _, s := range append(batch1, batch2...) {
		seen[s.Name] = true
	}
	if len(seen) != 40 {
		t.Fatalf("rotating cursor covered %d/40 workers across 2 cycles, want 40", len(seen))
	}
}

// TestMemGuardHardStopSafetyBoundariesAndArchiveWording verifies P1-3:
// protected windows (Paused/Handover/Dream/HubUpdating), GC closing mutex,
// split-pane workspace safety, single-workspace close (preserving WorkspaceHistory),
// and honest alert wording when Session is empty (cannot --resume).
func TestMemGuardHardStopSafetyBoundariesAndArchiveWording(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)

	// 1) Protected windows & GC closing mutex block stopRunawayWorker.
	local := &gcMockNode{panes: []gcMockPane{
		{name: "wk-prot", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s1"},
	}}
	_, sp := newWorkerGCTestEnv(t, local, nil)
	sp.s.herdr.local.conn = newRSSMockConn(local, map[string]int{"w1:p1": 4001})
	w := &Worker{
		Name: "wk-prot", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1",
		WorkspaceHistory: []string{"ws-historical", "w1"},
		CreatedBy:        "collie", CreatedAt: now.Add(-10 * time.Minute), Status: "working", Session: "s1",
	}
	sp.st.Workers = map[string]*Worker{"wk-prot": w}
	ws := workerRSSStat{Name: "wk-prot", PaneID: "w1:p1", WorkspaceID: "w1", Worker: w, CreatedAt: w.CreatedAt, SampledAt: now, Managed: true, ShellPID: 4001, RSSBytes: 40 * herdrGiB}

	// Paused
	sp.st.Settings.Paused = true
	if stopped, _ := sp.stopRunawayWorker(context.Background(), ws, now); stopped {
		t.Fatal("must not stop runaway worker while Hub is Paused")
	}
	sp.st.Settings.Paused = false

	// Handover
	sp.handover = &handover{}
	if stopped, _ := sp.stopRunawayWorker(context.Background(), ws, now); stopped {
		t.Fatal("must not stop runaway worker during Handover")
	}
	sp.handover = nil

	// Dream
	sp.dream = &dreamRun{}
	if stopped, _ := sp.stopRunawayWorker(context.Background(), ws, now); stopped {
		t.Fatal("must not stop runaway worker during Dream")
	}
	sp.dream = nil

	// HubUpdating
	sp.hubUpdating = true
	if stopped, _ := sp.stopRunawayWorker(context.Background(), ws, now); stopped {
		t.Fatal("must not stop runaway worker during HubUpdating")
	}
	sp.hubUpdating = false

	// GC closing mutex
	sp.gc.closing = map[string]*Worker{"wk-prot": w}
	if stopped, _ := sp.stopRunawayWorker(context.Background(), ws, now); stopped {
		t.Fatal("must not stop runaway worker while worker_gc is already closing it")
	}
	sp.gc.closing = nil

	// Split-pane workspace veto
	local.panes = append(local.panes, gcMockPane{name: "user-shell", paneID: "w1:p2", wsID: "w1", kind: "", status: "idle"})
	if stopped, _ := sp.stopRunawayWorker(context.Background(), ws, now); stopped {
		t.Fatal("must not close a split-pane workspace shared with another pane")
	}
	local.panes = local.panes[:1]

	// Unblocked: closes ONLY target "w1" and does NOT touch "ws-historical"!
	stopped, archived := sp.stopRunawayWorker(context.Background(), ws, now)
	if !stopped || !archived {
		t.Fatalf("expected stopRunawayWorker=(true, true), got (%v, %v)", stopped, archived)
	}
	local.mu.Lock()
	closed := append([]string(nil), local.closedWS...)
	local.mu.Unlock()
	if len(closed) != 1 || closed[0] != "w1" {
		t.Fatalf("must close ONLY target workspace w1 (never WorkspaceHistory), closed=%v", closed)
	}

	// 2) Empty Session must NOT falsely claim archived / resumable!
	localNoSess := &gcMockNode{panes: []gcMockPane{
		{name: "wk-nosess", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "working", sess: ""},
	}}
	_, spNS := newWorkerGCTestEnv(t, localNoSess, nil)
	spNS.s.herdr.local.conn = newRSSMockConn(localNoSess, map[string]int{"w2:p1": 4002})
	spNS.memGuard.rssNormalInt = -1
	spNS.memGuard.readHostFn = func() (HostMemorySample, bool) {
		return HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 40 * herdrGiB}, true
	}
	spNS.memGuard.readTreeRSSFn = func(pids []int) map[int]uint64 { return map[int]uint64{4002: 12 * herdrGiB} }
	spNS.memGuard.getenvFn = func(k string) string {
		if k == workerRSSMaxEnv {
			return "10G"
		}
		return ""
	}
	spNS.st.Workers = map[string]*Worker{
		"wk-nosess": {Name: "wk-nosess", Kind: "claude", PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: "collie", CreatedAt: now.Add(-5 * time.Minute), Status: "working", Session: ""},
	}
	liveNS, ansNS, _ := spNS.liveAgentsWithStatus(context.Background())
	spNS.evaluateMachineMemory(context.Background(), "", "hub", liveNS, ansNS, now)
	spNS.evaluateMachineMemory(context.Background(), "", "hub", liveNS, ansNS, now.Add(15*time.Second))
	if !spNS.st.Workers["wk-nosess"].Stopped {
		t.Fatal("expected sessionless runaway worker to be stopped on 2nd cycle")
	}
	spNS.mu.Lock()
	var stopMsg string
	for _, e := range spNS.st.Entries {
		if e.Ref == memGuardRef && e.Tone == "error" {
			stopMsg = e.Text
		}
	}
	spNS.mu.Unlock()
	if !strings.Contains(stopMsg, "Session 为空") || strings.Contains(stopMsg, "已自动归档停止") {
		t.Fatalf("empty-session hard stop must not claim archived/resumable: %q", stopMsg)
	}
}

// TestMemGuardP2HygieneAndRetroactiveOOMAdj covers P2-2 (memGuardRef whitelist +
// level-transition-only Router wake), P2-4 (missing MemAvailable+MemFree fail-open),
// and P2-5 (retroactive Linux oom_score_adj=+500 for pre-existing managed workers).
func TestMemGuardP2HygieneAndRetroactiveOOMAdj(t *testing.T) {
	// P2-2a: system ref whitelist
	if isWorkerEntryRef(memGuardRef) {
		t.Fatal("memGuardRef must NOT be treated as a worker entry ref")
	}
	if !isIgnoredThreadWorkerName(memGuardRef) {
		t.Fatal("memGuardRef must be in isIgnoredThreadWorkerName")
	}

	// P2-4: missing MemAvailable AND MemFree -> strict fail-open (never 0 available).
	if s, ok := parseLinuxMemInfo("MemTotal: 67108864 kB\nSwapTotal: 0 kB\n"); ok {
		t.Fatalf("missing MemAvailable+MemFree must fail open, got %+v", s)
	}
	if s, ok := parseLinuxMemInfo("MemAvailable: 1024 kB\n"); ok {
		t.Fatalf("missing MemTotal must fail open, got %+v", s)
	}

	// P2-2b: sustained Critical across >15m refreshes human alert WITHOUT re-waking Router,
	// while sustained Warning with 0 eligible workers stays completely silent.
	now := time.Now().UTC().Truncate(time.Second)
	_, sp := newWorkerGCTestEnv(t, &gcMockNode{}, nil)
	warnSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 7 * herdrGiB}
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return warnSample, true }
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now)
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(15*time.Second))
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(20*time.Minute))
	sp.mu.Lock()
	warnEntries, warnTrigs := 0, 0
	for _, e := range sp.st.Entries {
		if e.Ref == memGuardRef {
			warnEntries++
		}
	}
	for _, tr := range sp.st.Triggers {
		if tr.From == memGuardRef {
			warnTrigs++
		}
	}
	sp.mu.Unlock()
	if warnEntries != 0 || warnTrigs != 0 {
		t.Fatalf("sustained Warning with 0 workers must stay silent, got entries=%d trigs=%d", warnEntries, warnTrigs)
	}
	// Escalating to Critical with 0 workers alerts on transition & refreshes after 15m without re-waking Router.
	critSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 3 * herdrGiB}
	sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return critSample, true }
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(21*time.Minute))
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(21*time.Minute+15*time.Second))
	sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(40*time.Minute))
	sp.mu.Lock()
	entries, trigs := 0, 0
	for _, e := range sp.st.Entries {
		if e.Ref == memGuardRef {
			entries++
		}
	}
	for _, tr := range sp.st.Triggers {
		if tr.From == memGuardRef {
			trigs++
		}
	}
	sp.mu.Unlock()
	if entries != 2 || trigs != 1 {
		t.Fatalf("sustained Critical expected 2 human alerts & 1 Router hint, got entries=%d trigs=%d", entries, trigs)
	}

	// P2-5: retroactive oom_score_adj=+500 for pre-existing local Linux managed workers only.
	stubMemGuardGlobals(t)
	proc := t.TempDir()
	memGuardGOOS = "linux"
	memGuardProcRoot = proc
	memGuardSelfPID = func() int { return 9999 }
	mkProc := func(pid, ppid, adj int) {
		d := filepath.Join(proc, strconv.Itoa(pid))
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "status"), []byte("Name:\tp\nPPid:\t"+strconv.Itoa(ppid)+"\nVmRSS:\t2048 kB\n"), 0o600)
		_ = os.WriteFile(filepath.Join(d, "oom_score_adj"), []byte(strconv.Itoa(adj)+"\n"), 0o600)
	}
	readAdj := func(pid int) int {
		b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "oom_score_adj"))
		if err != nil {
			t.Fatal(err)
		}
		v, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return v
	}
	mkProc(6001, 1, 0)    // pre-existing managed worker shell
	mkProc(6002, 6001, 0) // its child
	mkProc(6003, 1, 0)    // pre-existing manual worker shell

	local := &gcMockNode{panes: []gcMockPane{
		{name: "wk-pre", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s1"},
		{name: "wk-man", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "idle", sess: "s2"},
	}}
	_, spAdj := newWorkerGCTestEnv(t, local, nil)
	spAdj.s.herdr.local.conn = newRSSMockConn(local, map[string]int{"w1:p1": 6001, "w2:p1": 6003})
	spAdj.st.Workers = map[string]*Worker{
		"wk-pre": {Name: "wk-pre", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: "collie", CreatedAt: now.Add(-10 * time.Minute), Status: "idle", Session: "s1"},
		"wk-man": {Name: "wk-man", Kind: "claude", PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: "you", CreatedAt: now.Add(-10 * time.Minute), Status: "idle", Session: "s2"},
	}
	stats := spAdj.collectMachineWorkerRSS(context.Background(), "", nil, now)
	if len(stats) != 2 {
		t.Fatalf("expected 2 RSS stats, got %d", len(stats))
	}
	if readAdj(6001) != workerOOMScoreAdj || readAdj(6002) != workerOOMScoreAdj {
		t.Fatalf("pre-existing managed worker tree not retroactively raised: shell=%d child=%d", readAdj(6001), readAdj(6002))
	}
	if readAdj(6003) != 0 {
		t.Fatalf("manual worker oom_score_adj must remain 0, got %d", readAdj(6003))
	}
}

func TestMemGuardWarningSilenceCooldownAndCritical(t *testing.T) {
	resetHistoryForTest(t)

	countAlerts := func(sp *Super) (entries, notifies, trigs int) {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		for _, e := range sp.st.Entries {
			if e.Ref == memGuardRef {
				entries++
			}
		}
		notifies = len(sp.notifyBuf)
		for _, tr := range sp.st.Triggers {
			if tr.From == memGuardRef {
				trigs++
			}
		}
		return entries, notifies, trigs
	}

	waitHibernated := func(t *testing.T, sp *Super, name string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			done := !sp.gc.running && sp.st.Workers[name] != nil && sp.st.Workers[name].Ended
			sp.mu.Unlock()
			if done {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for emergency GC of %s", name)
	}

	t.Run("warning_zero_workers_silent_until_actual_hibernation", func(t *testing.T) {
		// Anchor simulated timestamps in the past so maybeRunEmergencyWorkerGC's
		// background hibernateWorker(time.Now()) re-verification sees idle >=2m.
		now := time.Now().UTC().Truncate(time.Second).Add(-6 * time.Hour)
		local := &gcMockNode{panes: []gcMockPane{
			{name: "wk-busy", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s1", screen: "Working"},
		}}
		_, sp := newWorkerGCTestEnv(t, local, nil)
		sp.st.Settings.NotifyWebhook = "http://127.0.0.1:1/noop"
		sp.st.Workers = map[string]*Worker{
			"wk-busy": {Name: "wk-busy", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: "collie", CreatedAt: now.Add(-10 * time.Minute), Status: "working", Session: "s1"},
		}
		ctx := context.Background()
		live, answered, _ := sp.liveAgentsWithStatus(ctx)

		// 16 GiB host drops to 1.4 GiB (<10% WarnEnter=1.6 GiB, >1.0 GiB CritEnter).
		warn16 := HostMemorySample{TotalBytes: 16 * herdrGiB, AvailableBytes: 1433 * herdrMiB}
		sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return warn16, true }

		// Enter Warning and stay in Warning for 4 hours with 0 eligible idle workers: must stay 100% silent.
		for _, off := range []time.Duration{0, 15 * time.Second, 15 * time.Minute, 30 * time.Minute, 2 * time.Hour, 4 * time.Hour} {
			sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now.Add(off))
		}
		if e, n, tr := countAlerts(sp); e != 0 || n != 0 || tr != 0 {
			t.Fatalf("Warning with n==0 must stay completely silent, got entries=%d notifies=%d trigs=%d", e, n, tr)
		}

		// Once wk-busy becomes idle >=2m during the same Warning episode, emergency GC selects 1 worker
		// and emits 1 chat alert + 1 notification + 1 Router hint (no missed transition notice).
		idleAt := now.Add(4*time.Hour + 1*time.Minute)
		local.mu.Lock()
		local.panes[0].status = "idle"
		local.panes[0].screen = "> "
		local.mu.Unlock()
		sp.mu.Lock()
		sp.st.Workers["wk-busy"].Status = "idle"
		sp.st.Workers["wk-busy"].IdleSince = &idleAt
		sp.mu.Unlock()

		live2, answered2, _ := sp.liveAgentsWithStatus(ctx)
		sp.evaluateMachineMemory(ctx, "", "hub", live2, answered2, now.Add(4*time.Hour+5*time.Minute))
		waitHibernated(t, sp, "wk-busy")
		if e, n, tr := countAlerts(sp); e != 1 || n != 1 || tr != 1 {
			t.Fatalf("first actual hibernation in Warning got entries=%d notifies=%d trigs=%d, want 1/1/1", e, n, tr)
		}
	})

	t.Run("sustained_warning_no_15m_spam_uses_2h_cooldown_and_transitions", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second).Add(-6 * time.Hour)
		local := &gcMockNode{}
		_, sp := newWorkerGCTestEnv(t, local, nil)
		sp.st.Settings.NotifyWebhook = "http://127.0.0.1:1/noop"
		sp.st.Workers = map[string]*Worker{}
		ctx := context.Background()

		addIdleWorker := func(name, wsID string, evalAt time.Time) {
			paneID := wsID + ":p1"
			idleAt := evalAt.Add(-5 * time.Minute)
			local.mu.Lock()
			local.panes = append(local.panes, gcMockPane{
				name: name, paneID: paneID, wsID: wsID, kind: "claude", status: "idle", sess: "sess-" + name, screen: "> ",
			})
			local.mu.Unlock()
			sp.mu.Lock()
			sp.st.Workers[name] = &Worker{
				Name: name, Kind: "claude", PaneID: paneID, WorkspaceID: wsID,
				CreatedBy: "collie", CreatedAt: evalAt.Add(-15 * time.Minute),
				Status: "idle", IdleSince: &idleAt, Session: "sess-" + name,
			}
			sp.mu.Unlock()
		}

		warnSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 7 * herdrGiB}
		okSample := HostMemorySample{TotalBytes: 64 * herdrGiB, AvailableBytes: 24 * herdrGiB}
		sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return warnSample, true }

		// 1) Enter Warning at t+15s with wk-1 idle >=2m -> hibernates wk-1, emits 1 alert + 1 Router hint.
		addIdleWorker("wk-1", "w1", now.Add(15*time.Second))
		live, answered, _ := sp.liveAgentsWithStatus(ctx)
		sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now)
		sp.evaluateMachineMemory(ctx, "", "hub", live, answered, now.Add(15*time.Second))
		waitHibernated(t, sp, "wk-1")
		if e, _, tr := countAlerts(sp); e != 1 || tr != 1 {
			t.Fatalf("initial Warning transition got entries=%d trigs=%d, want 1/1", e, tr)
		}

		// 2) Sustained Warning at +20m and +1h50m (well past old 15m cooldown, still < 2h):
		//    emergency GC still hibernates wk-2 & wk-3, but chat alerts stay at 1 (no 15m spam!).
		for idx, off := range []time.Duration{20 * time.Minute, 110 * time.Minute} {
			name := "wk-" + strconv.Itoa(idx+2)
			ws := "w" + strconv.Itoa(idx+2)
			ts := now.Add(off)
			addIdleWorker(name, ws, ts)
			lv, ans, _ := sp.liveAgentsWithStatus(ctx)
			sp.evaluateMachineMemory(ctx, "", "hub", lv, ans, ts)
			waitHibernated(t, sp, name)
		}
		if e, _, tr := countAlerts(sp); e != 1 || tr != 1 {
			t.Fatalf("sustained Warning within 2h cooldown spammed: entries=%d trigs=%d, want 1/1", e, tr)
		}

		// 3) Past 2h cooldown with 0 eligible workers -> still silent!
		lvEmpty, ansEmpty, _ := sp.liveAgentsWithStatus(ctx)
		sp.evaluateMachineMemory(ctx, "", "hub", lvEmpty, ansEmpty, now.Add(2*time.Hour+5*time.Minute))
		if e, _, tr := countAlerts(sp); e != 1 || tr != 1 {
			t.Fatalf("past 2h cooldown with n==0 must stay silent: entries=%d trigs=%d, want 1/1", e, tr)
		}

		// 4) Past 2h cooldown with newly idle wk-4 -> emits 1 human alert (entries=2), Router stays 1!
		t4 := now.Add(2*time.Hour + 6*time.Minute)
		addIdleWorker("wk-4", "w4", t4)
		lv4, ans4, _ := sp.liveAgentsWithStatus(ctx)
		sp.evaluateMachineMemory(ctx, "", "hub", lv4, ans4, t4)
		waitHibernated(t, sp, "wk-4")
		if e, _, tr := countAlerts(sp); e != 2 || tr != 1 {
			t.Fatalf("past 2h cooldown with n>0 got entries=%d trigs=%d, want 2/1", e, tr)
		}

		// 5) Recover to Normal (2 samples) then re-enter Warning (new transition) with wk-5 ->
		//    emits new alert (entries=3) + new Router hint (trigs=2).
		sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return okSample, true }
		sp.evaluateMachineMemory(ctx, "", "hub", lvEmpty, ansEmpty, now.Add(2*time.Hour+10*time.Minute))
		sp.evaluateMachineMemory(ctx, "", "hub", lvEmpty, ansEmpty, now.Add(2*time.Hour+11*time.Minute))

		t5 := now.Add(2*time.Hour + 15*time.Minute)
		addIdleWorker("wk-5", "w5", t5)
		lv5, ans5, _ := sp.liveAgentsWithStatus(ctx)
		sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return warnSample, true }
		sp.evaluateMachineMemory(ctx, "", "hub", lv5, ans5, t5.Add(-15*time.Second))
		sp.evaluateMachineMemory(ctx, "", "hub", lv5, ans5, t5)
		waitHibernated(t, sp, "wk-5")
		if e, _, tr := countAlerts(sp); e != 3 || tr != 2 {
			t.Fatalf("new Warning transition after recovery got entries=%d trigs=%d, want 3/2", e, tr)
		}
	})

	t.Run("critical_still_alerts_and_circuit_breaks_with_zero_workers_on_16g", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		_, sp := newWorkerGCTestEnv(t, &gcMockNode{}, nil)
		sp.nowFn = func() time.Time { return now.Add(20 * time.Second) }
		sp.st.Settings.NotifyWebhook = "http://127.0.0.1:1/noop"

		// 16 GiB desktop host drops to 800 MiB (< 1 GiB CritEnter) with 0 workers.
		crit16 := HostMemorySample{TotalBytes: 16 * herdrGiB, AvailableBytes: 800 * herdrMiB}
		sp.memGuard.readHostFn = func() (HostMemorySample, bool) { return crit16, true }
		sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now)
		sp.evaluateMachineMemory(context.Background(), "", "hub", nil, map[string]bool{"": true}, now.Add(15*time.Second))

		if e, _, tr := countAlerts(sp); e != 1 || tr != 1 {
			t.Fatalf("Critical with n==0 must still alert immediately: entries=%d trigs=%d, want 1/1", e, tr)
		}
		sp.mu.Lock()
		var critEntry *Entry
		for _, e := range sp.st.Entries {
			if e.Ref == memGuardRef && e.Tone == "error" && e.Check {
				critEntry = e
			}
		}
		sp.mu.Unlock()
		if critEntry == nil {
			t.Fatal("expected high-priority Critical alert entry (tone=error, check=true) on 16 GiB host")
		}
		if _, _, err := sp.SpawnWithTopic("claude", sp.dir, "blocked", mainThread, "wk-crit16", "", routerName, "", "", "", false, "", "", ""); err == nil {
			t.Fatal("expected SpawnWithTopic to be circuit-broken on Critical 16 GiB host")
		}
	})
}
