package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestQuotaSheetContentBasisAndScroll(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("quota.css")
	if err != nil {
		t.Fatal(err)
	}
	for selector, rules := range map[string][]string{
		".qp-body":                {"flex: 1 1 auto;", "min-height: 0;", "overflow-y: auto;", "overscroll-behavior: contain;"},
		"#quota-popover":          {"max-height:", "overflow: hidden;", "flex-direction: column;"},
		"#quota-popover.is-sheet": {"max-height:", "padding-bottom: max(6px, env(safe-area-inset-bottom));"},
		".qp-head":                {"flex: none;"},
		".qp-foot":                {"flex: none;"},
	} {
		block := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(selector) + ` \{([^}]*)\}`).FindSubmatch(css)
		if len(block) != 2 {
			t.Fatalf("missing layout block %s", selector)
		}
		for _, rule := range rules {
			if !strings.Contains(string(block[1]), rule) {
				t.Errorf("%s must preserve %s", selector, rule)
			}
		}
	}
	demo, err := os.ReadFile("../docs/demo/quota.css")
	if err != nil {
		t.Fatal(err)
	}
	if string(demo) != string(css) {
		t.Fatal("demo quota.css must match served quota.css")
	}
}
