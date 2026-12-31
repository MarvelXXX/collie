package web

import (
	"os"
	"strings"
	"testing"
)

func TestBitmapAvatarFrameSeam(t *testing.T) {
	t.Parallel()
	demo, err := os.ReadFile("../docs/demo/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for name, css := range map[string]string{"AppCSS": string(AppCSS()), "docs/demo/app.css": string(demo)} {
		t.Run(name, func(t *testing.T) {
			for _, want := range []string{
				"img.av-bitmap { object-fit: cover; }",
				".avatar:has(> img.av-bitmap)::after",
				".id-av-preview:has(> img.av-bitmap)::after",
				"#nav-collie .nav-ico:has(> img.av-bitmap)::after",
				"#v-collie .say > .avatar img.av-bitmap",
				".side.is-plan-a #nav-collie .nav-ico img.av-bitmap",
				"border: 1px solid var(--line); pointer-events: none;",
				"width: 100%; height: 100%; border-radius: 0; object-fit: cover; display: block; border: 0; padding: 0; box-shadow: none;",
			} {
				if !strings.Contains(css, want) {
					t.Fatalf("missing %s", want)
				}
			}
			for _, unwanted := range []string{
				".avatar:has(> img)",
				"img.av-bitmap { object-fit: cover; border:",
				", #nav-collie .nav-ico img.av-bitmap",
				".side #nav-collie .nav-ico img.av-bitmap",
			} {
				if strings.Contains(css, unwanted) {
					t.Fatalf("unexpected broad or redundant selector: %s", unwanted)
				}
			}
		})
	}
	base, err := os.ReadFile("css/01b-selection-bubbles-sys.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), ".avatar img { display: block; width: 20px; height: 20px; }") {
		t.Fatal("desktop default icon size changed")
	}
	mobile, err := os.ReadFile("css/03-responsive-views-pickers.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mobile), "#v-collie .say > .avatar img { width: 16px; height: 16px; }") {
		t.Fatal("mobile default icon size changed")
	}
}
