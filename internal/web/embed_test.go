package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestAssetsEmbedded(t *testing.T) {
	idx, err := fs.ReadFile(Assets, "static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"/app.js", "/styles.css"} {
		if !strings.Contains(string(idx), ref) {
			t.Errorf("index.html does not load %s", ref)
		}
		if _, err := fs.Stat(Assets, "static"+ref); err != nil {
			t.Errorf("%s not embedded: %v", ref, err)
		}
	}
}
