package collie

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// Property-based mutual-exclusion and consistency tests for terminal screen
// classifiers: screenLooksIdle, screenLooksActivelyWorking, hasBackground,
// hasClaudeBackgroundShell, screenAsks, screenLooksCodexReady,
// screenLooksCodexBooting, screenLooksLikeBareShell, screenHasActiveWork, and
// screenHasAgentUI.

type scPropResult struct {
	idle       bool
	working    bool
	bg         bool
	claudeBg   bool
	asks       bool
	codexReady bool
	codexBoot  bool
	bareShell  bool
	activeWork bool
	agentUI    bool
}

func scPropClassify(screen string) scPropResult {
	agentUI, _ := screenHasAgentUI(screen)
	return scPropResult{
		idle:       screenLooksIdle(screen),
		working:    screenLooksActivelyWorking(screen),
		bg:         hasBackground(screen),
		claudeBg:   hasClaudeBackgroundShell(screen),
		asks:       screenAsks(screen),
		codexReady: screenLooksCodexReady(screen),
		codexBoot:  screenLooksCodexBooting(screen),
		bareShell:  screenLooksLikeBareShell(screen),
		activeWork: screenHasActiveWork(screen),
		agentUI:    agentUI,
	}
}

func scPropAssertHardInvariants(t *testing.T, label, screen string, r scPropResult) {
	t.Helper()

	// 1. Empty / whitespace / pure border screens must never match any live state.
	if strings.TrimSpace(screen) == "" {
		if r.idle || r.working || r.bg || r.asks || r.codexReady || r.codexBoot || r.bareShell || r.activeWork || r.agentUI {
			t.Fatalf("%s: empty screen matched non-false classifier: %+v", label, r)
		}
	}

	// 2. Idle & asks mutual exclusion: idle MUST NEVER coincide with actively
	//    working, background tasks, an interactive approval/question dialog, or
	//    a bare shell; approval dialogs MUST NEVER coincide with actively working.
	if r.idle && r.working {
		t.Fatalf("%s: contradiction: screenLooksIdle && screenLooksActivelyWorking both true\nscreen:\n%q", label, screen)
	}
	if r.idle && r.bg {
		t.Fatalf("%s: contradiction: screenLooksIdle && hasBackground both true\nscreen:\n%q", label, screen)
	}
	if r.idle && r.asks {
		t.Fatalf("%s: contradiction: screenLooksIdle && screenAsks both true\nscreen:\n%q", label, screen)
	}
	if r.idle && r.bareShell {
		t.Fatalf("%s: contradiction: screenLooksIdle && screenLooksLikeBareShell both true\nscreen:\n%q", label, screen)
	}
	if r.asks && r.working {
		t.Fatalf("%s: contradiction: screenAsks && screenLooksActivelyWorking both true\nscreen:\n%q", label, screen)
	}

	// 3. Codex-ready mutual exclusion: ready MUST NEVER coincide with asks,
	//    working, background, bare shell, or booting.
	if r.codexReady && (r.asks || r.working || r.bg || r.bareShell || r.codexBoot) {
		t.Fatalf("%s: contradiction: screenLooksCodexReady conflicted with %+v\nscreen:\n%q", label, r, screen)
	}

	// 4. Bare-shell mutual exclusion: bare shell MUST NEVER coincide with any
	//    live agent UI / working / background / dialog signal.
	if r.bareShell && (r.working || r.bg || r.asks || r.activeWork || r.agentUI || r.codexReady) {
		t.Fatalf("%s: contradiction: screenLooksLikeBareShell conflicted with %+v\nscreen:\n%q", label, r, screen)
	}

	// 5. Monotonic hierarchy / subset implications.
	if r.claudeBg && !r.bg {
		t.Fatalf("%s: hierarchy violation: hasClaudeBackgroundShell=true but hasBackground=false\nscreen:\n%q", label, screen)
	}
	if r.bg && !r.activeWork {
		t.Fatalf("%s: hierarchy violation: hasBackground=true but screenHasActiveWork=false\nscreen:\n%q", label, screen)
	}
	if r.asks && !r.activeWork {
		t.Fatalf("%s: hierarchy violation: screenAsks=true but screenHasActiveWork=false\nscreen:\n%q", label, screen)
	}
	if r.working && !r.agentUI {
		t.Fatalf("%s: hierarchy violation: screenLooksActivelyWorking=true but screenHasAgentUI=false\nscreen:\n%q", label, screen)
	}
	if r.activeWork && !r.agentUI {
		t.Fatalf("%s: hierarchy violation: screenHasActiveWork=true but screenHasAgentUI=false\nscreen:\n%q", label, screen)
	}

	// 6. Structural consistency of screenAsks with parseApproval.
	if r.asks {
		a := parseApproval(screen)
		if a.idleBelow || a.after > maxBelowMenu {
			t.Fatalf("%s: screenAsks=true despite idleBelow=%v after=%d\nscreen:\n%q", label, a.idleBelow, a.after, screen)
		}
		if len(a.Choices) == 0 && !isFreeformApproval(a) {
			t.Fatalf("%s: screenAsks=true with 0 choices and non-freeform (freeform=%v hint=%q)\nscreen:\n%q", label, a.Freeform, a.Hint, screen)
		}
		if len(a.Choices) == 1 && !isSingleEnterContinueChoice(a) {
			t.Fatalf("%s: screenAsks=true with invalid choice count=%d (hint=%q)\nscreen:\n%q", label, len(a.Choices), a.Hint, screen)
		}
	}
}

// TestScreenClassifierPropertyMutualExclusion generates thousands of synthetic
// terminal screens (combinations of scrollback prose, spinners, completed
// summaries, prompts, footers, background indicators, approval menus, bare
// shells, and box borders) across fixed seeds and verifies mutual exclusion,
// hierarchy implications, canonical single-state purity, and border invariance.
func TestScreenClassifierPropertyMutualExclusion(t *testing.T) {
	t.Parallel()

	proseBlocks := []string{
		"● Updated parser and verified unit tests.",
		"⏺ Completed refactoring the state machine.",
		"Summary:\n1. First step done\n2. Second step done\n3. Ready for review",
		"Notes:\n  - checked timeout behavior\n  - no regressions found",
		"✻ Worked for 14s · done 5:11 AM",
		"✽ Churned for 2m",
		"Build output: 0 errors, 0 warnings.",
		"中文回复：已完成状态机检查，暂无异常。",
		"",
	}

	idlePromptBlocks := []string{
		"❯ ",
		"› ",
		"> ",
		"❯ Try \"edit <filepath> to...\"",
		"› Ask anything",
		"❯ auto mode: ready",
	}

	idleFooterBlocks := []string{
		"  ? for shortcuts",
		"  ⏸ manual mode on · ? for shortcuts",
		"  shift+tab to cycle · ? for shortcuts",
		"  bypass permissions on",
		"  accept edits on",
		"  plan mode on",
		"  85% context left",
		"  model · 72% left",
		"  ⏎ send",
	}

	workingBlocks := []string{
		"⠋ Thinking… (12s · esc to interrupt)",
		"⠹ Running tests… (34s · ctrl+c to cancel)",
		"✻ Analyzing codebase…",
		"◐ Searching files...",
		"• Executing build (4s · ↓ 1.2k tokens)",
		"· Compacting context…",
		"Working... (esc to interrupt)",
	}

	bgBlocks := []string{
		"  1 background task running",
		"  2 shells still running",
		"  · 1 shell · ↓ to manage",
		"  · 2 monitors · ↓ to manage",
		"  3 task(s) · ? for shortcuts",
		"  1 timer running",
		"  1 active timer",
		"  2 local agents",
		"? for shortcuts      Gemini Neon · high · 1 subagent · /agents",
		"? for shortcuts      Gemini Neon · high · 3 subagents · /agents",
	}

	dialogBlocks := []string{
		"Do you want to proceed?\n❯ 1. Yes\n  2. No\nEnter to confirm",
		"Choose action:\n  1. Approve once\n  2. Deny\nEnter to confirm · ↑/↓ to select",
		"Select option:\n❯ Allow in this session\n  Decline\n↑/↓ to navigate · Enter to select",
		"Do you trust this folder?\n❯ 1. Yes, I trust this folder\n  2. No, exit\nEnter to confirm · Esc to cancel",
		"Security notes:\nClaude can make mistakes.\nBeware of prompt injection.\nPress Enter to continue",
	}

	bareShellBlocks := []string{
		"user@devbox:~/workspace$ ",
		"root@host:/var/log# ",
		"bash: codex: command not found",
	}

	bootBlocks := []string{
		"Booting workspace...",
		"Connecting to session...",
		"Loading tools...",
	}

	borderLines := []string{
		"──────────────────────────────────────────────────────",
		"══════════════════════════════════════════════════════",
		"╰────────────────────────────────────────────────────╯",
		"",
	}

	t.Run("randomized_composite_screens_hard_invariants", func(t *testing.T) {
		t.Parallel()
		for _, seed := range []int64{111, 222, 333, 444} {
			rng := rand.New(rand.NewSource(seed))
			allPools := [][]string{
				proseBlocks, idlePromptBlocks, idleFooterBlocks,
				workingBlocks, bgBlocks, dialogBlocks, bareShellBlocks, bootBlocks, borderLines,
			}
			for i := 0; i < 200; i++ {
				parts := make([]string, 0, 8)
				n := rng.Intn(7)
				for k := 0; k < n; k++ {
					pool := allPools[rng.Intn(len(allPools))]
					chunk := pool[rng.Intn(len(pool))]
					if rng.Intn(5) == 0 && chunk != "" {
						// Wrap line in box borders like a TUI pane.
						chunk = "│ " + chunk + " │"
					}
					parts = append(parts, chunk)
				}
				screen := strings.Join(parts, "\n")
				r := scPropClassify(screen)
				scPropAssertHardInvariants(t, fmt.Sprintf("seed=%d/iter=%d", seed, i), screen, r)

				// Trailing blank/border invariance for the core 4 classifiers.
				padded := screen + "\n\n" + borderLines[rng.Intn(len(borderLines))] + "\n   \n"
				rp := scPropClassify(padded)
				scPropAssertHardInvariants(t, fmt.Sprintf("seed=%d/iter=%d/padded", seed, i), padded, rp)
				if r.idle != rp.idle || r.working != rp.working || r.bg != rp.bg || r.asks != rp.asks {
					t.Fatalf("seed=%d iter=%d: trailing blank/border changed classification:\norig=%+v\npadded=%+v\nscreen=%q",
						seed, i, r, rp, screen)
				}
			}
		}
	})

	t.Run("canonical_single_state_purity", func(t *testing.T) {
		t.Parallel()
		rng := rand.New(rand.NewSource(9999))

		for i := 0; i < 60; i++ {
			prose := proseBlocks[rng.Intn(len(proseBlocks))]
			sep := borderLines[rng.Intn(len(borderLines))]

			// A. Pure idle screen (prose + prompt + idle footer).
			idlePrompt := idlePromptBlocks[rng.Intn(len(idlePromptBlocks))]
			idleFooter := idleFooterBlocks[rng.Intn(len(idleFooterBlocks))]
			idleScreen := strings.Join([]string{prose, sep, idlePrompt, sep, idleFooter}, "\n")
			ri := scPropClassify(idleScreen)
			scPropAssertHardInvariants(t, fmt.Sprintf("pure-idle/%d", i), idleScreen, ri)
			if !ri.idle || ri.working || ri.bg || ri.asks {
				t.Fatalf("pure-idle/%d misclassified: %+v\nscreen:\n%s", i, ri, idleScreen)
			}

			// B. Pure actively working screen (prose + working indicator).
			work := workingBlocks[rng.Intn(len(workingBlocks))]
			workScreen := strings.Join([]string{prose, sep, work}, "\n")
			rw := scPropClassify(workScreen)
			scPropAssertHardInvariants(t, fmt.Sprintf("pure-working/%d", i), workScreen, rw)
			if !rw.working || rw.idle || rw.bg || rw.asks {
				t.Fatalf("pure-working/%d misclassified: %+v\nscreen:\n%s", i, rw, workScreen)
			}

			// C. Pure background-waiting screen (prose + idle prompt + background footer).
			bg := bgBlocks[rng.Intn(len(bgBlocks))]
			bgScreen := strings.Join([]string{prose, sep, "❯ ", sep, bg}, "\n")
			rb := scPropClassify(bgScreen)
			scPropAssertHardInvariants(t, fmt.Sprintf("pure-bg/%d", i), bgScreen, rb)
			if !rb.bg || rb.idle || rb.working || rb.asks {
				t.Fatalf("pure-bg/%d misclassified: %+v\nscreen:\n%s", i, rb, bgScreen)
			}

			// D. Pure interactive dialog (including standard "Esc to cancel" trust/approval dialogs).
			cleanDialogs := dialogBlocks[:4]
			dlg := cleanDialogs[rng.Intn(len(cleanDialogs))]
			dlgScreen := strings.Join([]string{prose, sep, dlg}, "\n")
			rd := scPropClassify(dlgScreen)
			scPropAssertHardInvariants(t, fmt.Sprintf("pure-dialog/%d", i), dlgScreen, rd)
			if !rd.asks || rd.idle || rd.working || rd.bg {
				t.Fatalf("pure-dialog/%d misclassified: %+v\nscreen:\n%s", i, rd, dlgScreen)
			}

			// E. Scrollback prose mentioning background tasks ABOVE idle prompt + footer must NOT trigger hasBackground.
			quotedBgScreen := strings.Join([]string{
				"● Checked status: 2 background tasks running on remote node.",
				"Notes: 1 shell still running earlier, now stopped.",
				sep,
				"❯ ",
				sep,
				"  ? for shortcuts",
			}, "\n")
			rq := scPropClassify(quotedBgScreen)
			scPropAssertHardInvariants(t, fmt.Sprintf("quoted-bg/%d", i), quotedBgScreen, rq)
			if rq.bg || !rq.idle || rq.working || rq.asks {
				t.Fatalf("quoted-bg/%d false-positive: %+v\nscreen:\n%s", i, rq, quotedBgScreen)
			}
		}
	})

	t.Run("arbitrary_random_unicode_screens_no_panic_no_contradiction", func(t *testing.T) {
		t.Parallel()
		tokens := []string{
			"❯", "›", ">", "●", "⏺", "✻", "✽", "⠋", "⠙", "◐", "•", "·", "*",
			"│", "─", "═", "╭", "╰", "1.", "2.", "3.", "Yes", "No",
			"Enter to confirm", "Esc to cancel", "esc to interrupt", "? for shortcuts",
			"Working…", "Worked for 5s", "1 background task running", "· 1 shell · ↓ to manage",
			"· 1 subagent · /agents", "● Agent(worker: demo)  Editing · 10s",
			"● Swarm(demo)  Done · alt+x dismiss", "● Swarm(demo)  post · 3 posts · alt+s board",
			"● Swarm(Very long title…", "> Summary:", "| 1 subagent | ok |",
			"Press up to edit queued messages",
			"▸ Follow-up (ref #1): check (alt+m to send immediately)",
			"▸ Follow-ups (2): check (alt+m to send immediately)",
			"▸ please also run tests (alt+m to send immediately)",
			"Press Enter to continue", "bypass permissions on", "85% context left",
			"user@host:~$ ", "Booting", "中文", "🚀", "\n", " ", "  ", "\t", "",
		}
		rng := rand.New(rand.NewSource(20261207))
		for i := 0; i < 400; i++ {
			var b strings.Builder
			nTok := rng.Intn(24)
			for j := 0; j < nTok; j++ {
				b.WriteString(tokens[rng.Intn(len(tokens))])
				if rng.Intn(4) == 0 {
					b.WriteByte('\n')
				} else if rng.Intn(3) == 0 {
					b.WriteByte(' ')
				}
			}
			screen := b.String()
			r := scPropClassify(screen)
			scPropAssertHardInvariants(t, fmt.Sprintf("rand-unicode/%d", i), screen, r)
		}
	})
}

// TestScreenClassifierPropertyRegressions locks in positive regression
// assertions for concrete classifier contradictions uncovered during property
// testing.
func TestScreenClassifierPropertyRegressions(t *testing.T) {
	t.Parallel()

	t.Run("regression_approval_dialog_esc_to_cancel_is_asks_not_working", func(t *testing.T) {
		t.Parallel()
		// Standard trust/permission dialog ending with "Esc to cancel" MUST be
		// classified as screenAsks=true and screenLooksActivelyWorking=false.
		screen := "Do you trust this folder?\n❯ 1. Yes, I trust this folder\n  2. No, exit\nEnter to confirm · Esc to cancel\n"
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "esc-to-cancel-dialog", screen, r)
		if !r.asks || r.working || r.idle {
			t.Fatalf("approval dialog with 'Esc to cancel' misclassified: %+v (want asks=true working=false idle=false)", r)
		}
	})

	t.Run("regression_two_line_shell_prompt_is_bare_shell_not_idle", func(t *testing.T) {
		t.Parallel()
		// Two-line prompt (e.g. Starship/Powerline style) without agent UI
		// footer MUST be classified as bare shell, never idle agent.
		screen := "user@devbox:~/project$ \n❯ \n"
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "two-line-shell", screen, r)
		if !r.bareShell || r.idle {
			t.Fatalf("two-line bare shell prompt misclassified: %+v (want bareShell=true idle=false)", r)
		}
	})

	t.Run("regression_footerless_idle_prompt_ignores_prose_above_for_hasBackground", func(t *testing.T) {
		t.Parallel()
		// Prose above a footerless idle prompt MUST NOT cross the prompt
		// boundary to trigger hasBackground or suppress screenLooksIdle.
		for _, screen := range []string{
			"Summary: 1 background task running on another host\n❯ \n",
			"Notes: 1 shell still running earlier, now stopped.\n❯ \n",
			"1 background task running on another host\n❯ \n",
		} {
			r := scPropClassify(screen)
			scPropAssertHardInvariants(t, "footerless-prose", screen, r)
			if r.bg || !r.idle {
				t.Fatalf("prose above footerless idle prompt misclassified (%q): %+v (want bg=false idle=true)", screen, r)
			}
		}
	})

	t.Run("regression_idleBelow_matches_all_idleFooterLineRe_variants", func(t *testing.T) {
		t.Parallel()
		// Every idle mode/context footer recognized by idleFooterLineRe must
		// also disqualify numbered lists above it in parseApproval/screenAsks.
		footers := []string{
			"  bypass permissions on",
			"  accept edits on",
			"  plan mode on",
			"  auto mode on",
			"  85% context left",
			"  model · 72% left",
		}
		for _, footer := range footers {
			screen := "Steps to run:\n1. Open terminal\n2. Confirm settings\nEnter to confirm\n" + footer + "\n"
			a := parseApproval(screen)
			r := scPropClassify(screen)
			scPropAssertHardInvariants(t, "idle-below/"+strings.TrimSpace(footer), screen, r)
			if !a.idleBelow || r.asks {
				t.Fatalf("footer %q failed idleBelow check: idleBelow=%v asks=%v", footer, a.idleBelow, r.asks)
			}
		}
	})

	t.Run("regression_codex_freeform_question_is_asks_not_idle_or_working", func(t *testing.T) {
		t.Parallel()
		screen := "Question 1/1\nWhich config file should we patch?\n\n› Type your answer (optional)\nenter to submit answer · esc to interrupt\n"
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "codex-freeform", screen, r)
		if !r.asks || r.idle || r.working || r.codexReady || !r.activeWork || !r.agentUI || r.bareShell {
			t.Fatalf("Codex freeform question misclassified: %+v", r)
		}
	})

	t.Run("regression_quoted_codex_freeform_above_idle_prompt_is_idle_not_asks", func(t *testing.T) {
		t.Parallel()
		screen := "Quoted dialog:\nQuestion 1/1\nWhich config file?\n› Type your answer\nenter to submit answer\n\n› \n  gpt-5.4 · 92% left · ~/repo\n"
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "quoted-codex-freeform", screen, r)
		if r.asks || !r.idle || r.working {
			t.Fatalf("quoted Codex freeform above idle prompt misclassified: %+v (want asks=false idle=true)", r)
		}
		// Even with "esc to interrupt" quoted above an idle prompt, screenAsks must remain false.
		withInterrupt := "Quoted dialog:\nQuestion 1/1\nWhich config file?\n› Type your answer\nenter to submit answer · esc to interrupt\n\n› \n  gpt-5.4 · 92% left · ~/repo\n"
		r2 := scPropClassify(withInterrupt)
		scPropAssertHardInvariants(t, "quoted-codex-freeform-interrupt", withInterrupt, r2)
		if r2.asks {
			t.Fatalf("quoted Codex freeform with esc-to-interrupt must not set asks=true: %+v", r2)
		}
	})

	t.Run("regression_markdown_list_above_working_esc_to_interrupt_is_working_not_asks", func(t *testing.T) {
		t.Parallel()
		screen := "Summary:\n1. First step done\n2. Second step done\nWorking... (esc to interrupt)\n"
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "md-list-working", screen, r)
		if r.asks || !r.working || r.idle {
			t.Fatalf("Markdown list above working line misclassified: %+v (want asks=false working=true)", r)
		}
	})

	t.Run("regression_agy_swarm_active_subagent_is_bg_not_idle", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"● Used SwarmWait (Waiting for @mentions after #10)",
			"──────────────────────────────────────────────────────",
			">",
			"──────────────────────────────────────────────────────",
			"  ● Swarm(Release Checklist)  backend-author: @coordinator [done] tests green… · 10 posts · alt+s board · alt+x dismiss",
			"  ● Agent(worker: Swarm Worker (ui-author))  Editing files · 10m59s",
			"──────────────────────────────────────────────────────",
			"? for shortcuts      Gemini Neon · high · 1 subagent · /agents",
		}, "\n")
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "agy-swarm-active", screen, r)
		if !r.bg || r.idle || r.working || r.asks || !r.activeWork || !r.agentUI || r.claudeBg {
			t.Fatalf("active agy swarm screen misclassified: %+v", r)
		}
	})

	t.Run("regression_agy_swarm_done_tray_is_idle_not_bg", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"All tests passed.",
			"──────────────────────────────────────────────────────",
			">",
			"──────────────────────────────────────────────────────",
			"  ● Swarm(Release Checklist)  Done · 15 posts · alt+s board · alt+x dismiss",
			"──────────────────────────────────────────────────────",
			"? for shortcuts      Gemini Neon · high",
		}, "\n")
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "agy-swarm-done", screen, r)
		if r.bg || !r.idle || r.working || r.asks || r.activeWork {
			t.Fatalf("finished agy swarm Done tray misclassified: %+v (want idle=true bg=false)", r)
		}
	})

	t.Run("regression_agy_subagent_markdown_table_and_prose_not_bg", func(t *testing.T) {
		t.Parallel()
		for _, screen := range []string{
			"| Item | Status |\n| 1 subagent | ok |\n",
			"> Summary:\n| 1 subagent | ok |\n",
			"> Captured tray:\n● Agent(worker: demo) finished.\n",
			"> Summary:\n· 1 subagent\n",
			"Summary:\n1. Spawned 2 subagents earlier.\n",
			"1 background task running\n>\n  ● Swarm(Very long title…\n",
			"● Agent(worker: demo) finished.\n──────────────────────────────────────────────────────\n>\n──────────────────────────────────────────────────────\n? for shortcuts      Gemini Neon · high\n",
		} {
			r := scPropClassify(screen)
			scPropAssertHardInvariants(t, "agy-subagent-non-bg", screen, r)
			if r.bg {
				t.Fatalf("non-bg screen falsely triggered hasBackground: %+v\nscreen:\n%s", r, screen)
			}
		}
	})

	t.Run("regression_agy_queued_followup_is_working_not_idle", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"⣟ 3/10 steps · Reconciling state... 1m 10s",
			"  ⎿  ✓ Step 1",
			"     ✓ Step 2",
			"     ✓ Step 3",
			"     ● Step 4",
			"     ○ Step 5",
			"     ○ Step 6",
			"     ○ Step 7",
			"     ○ Step 8",
			"     ○ Step 9",
			"     ○ Step 10",
			"▸ Follow-up (ref #t1): check edge cases (alt+m to send immediately)",
			"──────────────────────────────────────────────────────",
			">",
			"──────────────────────────────────────────────────────",
			"  Press up to edit queued messages      Gemini Neon · high",
		}, "\n")
		r := scPropClassify(screen)
		scPropAssertHardInvariants(t, "agy-queued-working", screen, r)
		if !r.working || r.idle || r.bg || r.asks || !r.activeWork || !r.agentUI {
			t.Fatalf("active agy queued follow-up screen misclassified: %+v", r)
		}
	})

	t.Run("regression_agy_queued_prose_and_blockquote_not_working", func(t *testing.T) {
		t.Parallel()
		for _, screen := range []string{
			"> Summary:\nPress up to edit queued messages\n",
			"Notes:\nPress up to edit queued messages\n",
			"▸ Follow-up (ref #1): quoted (alt+m to send immediately)\n──────────────────────────────────────────────────────\n>\n──────────────────────────────────────────────────────\n? for shortcuts      Gemini Neon · high\n",
		} {
			r := scPropClassify(screen)
			scPropAssertHardInvariants(t, "agy-queued-non-working", screen, r)
			if r.working {
				t.Fatalf("non-working screen falsely triggered screenLooksActivelyWorking: %+v\nscreen:\n%s", r, screen)
			}
		}
	})
}
