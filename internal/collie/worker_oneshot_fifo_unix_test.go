//go:build unix

package collie

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTranscriptStrictOpenNonBlockingFIFOAndCancel(t *testing.T) {
	fifo := t.TempDir() + "/sample.jsonl"
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		_, ok := readFreshStrictTranscript(fifo, "cursor")
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("FIFO must not be treated as a reliable transcript")
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("readFreshStrictTranscript blocked on writerless FIFO")
	}

	srv, sp, node, w := lgSetupWorker(t)
	w.Kind = "cursor"
	node.panes[0].kind = w.Kind
	path := writeACPTestTranscript(t, sp, w.Kind, w.Session, w.PaneID, []map[string]any{
		{"type": "user", "text": "initial"},
		{"type": "tool", "id": "r", "kind": "command", "title": "Bash", "input": "collie report --done complete", "status": "done"},
	})
	lgHookPhase1(sp, func() error {
		if err := os.Remove(path); err != nil {
			return err
		}
		return syscall.Mkfifo(path, 0o600)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lgHookRPC(srv, node, func(m string, _ map[string]any) (any, *HerdrError, bool) {
		if m == "agent.get" {
			if fi, err := os.Stat(path); err == nil && fi.Mode()&os.ModeNamedPipe != 0 {
				cancel()
			}
			return lgAgentDetail(node.panes[0]), nil, true
		}
		return nil, nil, false
	})
	rec := httptest.NewRecorder()
	srv.superTopicClose(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Sample","release_done_oneshots":true}`)))
	if rec.Code != http.StatusConflict || w.Hibernating || w.Ended || len(node.closedWS) != 0 {
		t.Fatalf("FIFO swap during close must fail fast: code=%d hib=%v ended=%v closed=%v", rec.Code, w.Hibernating, w.Ended, node.closedWS)
	}
	sp.mu.Lock()
	left := len(sp.gc.closing) + len(sp.gc.closingPane)
	sp.mu.Unlock()
	if left != 0 {
		t.Fatalf("closing reservations leaked after FIFO cancel: %d", left)
	}
}
