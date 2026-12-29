package web

import (
	"io/fs"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func asset(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(Assets, "static/"+name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// scripts returns the text of every script, by file name.
func scripts(t *testing.T) map[string]string {
	t.Helper()
	names, err := fs.Glob(Assets, "static/*.js")
	if err != nil || len(names) == 0 {
		t.Fatalf("scripts: %v %v", names, err)
	}
	out := map[string]string{}
	for _, name := range names {
		name = strings.TrimPrefix(name, "static/")
		out[name] = asset(t, name)
	}
	return out
}

// TestAssetsLoadUnderAPrefix checks that every file the page loads is embedded
// and named by a relative address, so a reverse proxy can serve the UI under a
// path of its own.
func TestAssetsLoadUnderAPrefix(t *testing.T) {
	refs := regexp.MustCompile(`(?:src|href)="([^"#]+)"`).FindAllStringSubmatch(asset(t, "index.html"), -1)
	if len(refs) < 4 {
		t.Fatalf("index.html loads only %v", refs)
	}
	for name, js := range scripts(t) {
		for _, m := range regexp.MustCompile(`from "\./([^"]+)"`).FindAllStringSubmatch(js, -1) {
			refs = append(refs, []string{name, m[1]})
		}
		// The only full address is the name of the SVG language.
		js = strings.ReplaceAll(js, "http://www.w3.org/2000/svg", "")
		if m := regexp.MustCompile("[\"'`](/|https?:)[a-z/]+").FindString(strings.ReplaceAll(js, `"https://example.com/"`, "")); m != "" {
			t.Errorf("%s has the absolute address %s", name, m)
		}
	}
	for _, ref := range refs {
		if _, err := fs.Stat(Assets, "static/"+ref[1]); err != nil {
			t.Errorf("%s: not a file beside index.html: %v", ref[0], err)
		}
	}
}

// TestScriptsKeepDataOutOfMarkup: API text must never become markup, and the
// token must never go into a URL, where a proxy would log it.
func TestScriptsKeepDataOutOfMarkup(t *testing.T) {
	for name, js := range scripts(t) {
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "DOMParser", "eval(", "new EventSource", "?token="} {
			if strings.Contains(js, bad) {
				t.Errorf("%s uses %s", name, bad)
			}
		}
	}
}

// TestThemeContrast checks each theme against WCAG 2 AA: 4.5:1 for text, and
// 3:1 for a mark or the edge of a control.
func TestThemeContrast(t *testing.T) {
	css := asset(t, "styles.css")
	themes := regexp.MustCompile(`(?s)\[data-theme="(\w+)"\] \{(.*?)\n\}`).FindAllStringSubmatch(css, -1)
	if len(themes) != 6 {
		t.Fatalf("found %d themes, want 6", len(themes))
	}
	pairs := []struct {
		front, back string
		want        float64
	}{
		{"ink", "bg", 4.5}, {"ink", "panel", 4.5}, {"ink", "hover", 4.5},
		{"muted", "bg", 4.5}, {"muted", "panel", 4.5}, {"muted", "hover", 4.5},
		{"accent", "bg", 4.5}, {"accent", "panel", 4.5}, {"on-accent", "accent", 4.5},
		{"down", "bg", 4.5}, {"down", "panel", 4.5}, {"on-down", "down", 4.5},
		{"bg", "ink", 4.5}, // the note
		{"ok", "panel", 3}, {"ok", "hover", 3}, {"degraded", "panel", 3}, {"degraded", "hover", 3},
		{"quiet", "panel", 3}, {"quiet", "hover", 3}, {"series", "panel", 3}, {"edge", "panel", 3}, {"edge", "bg", 3},
	}
	for _, theme := range themes {
		colors := map[string]string{}
		for _, m := range regexp.MustCompile(`--([a-z-]+): #([0-9a-f]{6});`).FindAllStringSubmatch(theme[2], -1) {
			colors[m[1]] = m[2]
		}
		for _, p := range pairs {
			if colors[p.front] == "" || colors[p.back] == "" {
				t.Fatalf("%s: no color for %s or %s", theme[1], p.front, p.back)
			}
			if got := contrast(t, colors[p.front], colors[p.back]); got < p.want {
				t.Errorf("%s: %s on %s is %.2f:1, want %.1f:1", theme[1], p.front, p.back, got, p.want)
			}
		}
	}
}

// contrast is the WCAG 2 contrast ratio of two RRGGBB colors.
func contrast(t *testing.T, a, b string) float64 {
	t.Helper()
	luminance := func(hex string) float64 {
		n, err := strconv.ParseUint(hex, 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		part := func(shift uint) float64 {
			v := float64(n>>shift&0xff) / 255
			if v <= 0.04045 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		return 0.2126*part(16) + 0.7152*part(8) + 0.0722*part(0)
	}
	x, y := luminance(a), luminance(b)
	return (math.Max(x, y) + 0.05) / (math.Min(x, y) + 0.05)
}
