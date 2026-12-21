package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

type release struct {
	tag       string
	asset     []byte
	sums      string // "" means no checksum asset
	sumsName  string // default SHA256SUMS.txt
	assetCode int
	noAsset   bool
}

func serve(t *testing.T, rel release) *httptest.Server {
	t.Helper()
	assetName := fmt.Sprintf("netwatch_%s_%s", runtime.GOOS, runtime.GOARCH)
	var hs *httptest.Server
	hs = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			var assets []string
			if !rel.noAsset {
				assets = append(assets, fmt.Sprintf(`{"name":%q,"browser_download_url":%q}`, assetName, hs.URL+"/dl/"+assetName))
				assets = append(assets, fmt.Sprintf(`{"name":%q,"browser_download_url":%q}`, assetName+".tar.gz", hs.URL+"/dl/tgz"))
			}
			if rel.sums != "" {
				name := rel.sumsName
				if name == "" {
					name = "SHA256SUMS.txt"
				}
				assets = append(assets, fmt.Sprintf(`{"name":%q,"browser_download_url":%q}`, name, hs.URL+"/dl/sums"))
			}
			fmt.Fprintf(w, `{"tag_name":%q,"assets":[%s]}`, rel.tag, strings.Join(assets, ","))
		case "/dl/" + assetName:
			if rel.assetCode != 0 {
				w.WriteHeader(rel.assetCode)
				return
			}
			_, _ = w.Write(rel.asset)
		case "/dl/sums":
			_, _ = w.Write([]byte(rel.sums))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(hs.Close)
	return hs
}

func sumLine(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]) + "  " + fmt.Sprintf("netwatch_%s_%s", runtime.GOOS, runtime.GOARCH) + "\n"
}

func installed(t *testing.T) (dir, dest string) {
	t.Helper()
	dir = t.TempDir()
	dest = filepath.Join(dir, "netwatch")
	if err := os.WriteFile(dest, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, dest
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCheckFindsAssetAndChecksum(t *testing.T) {
	hs := serve(t, release{tag: "v99.0.0", asset: []byte("x"), sums: "x"})
	res, err := Check(context.Background(), hs.URL+"/latest")
	if err != nil {
		t.Fatal(err)
	}
	if !res.UpdateAvailable || res.Latest != "99.0.0" || !strings.HasSuffix(res.AssetURL, runtime.GOARCH) ||
		!strings.HasSuffix(res.ChecksumURL, "/dl/sums") {
		t.Fatalf("%+v", res)
	}
	old := serve(t, release{tag: "v0.0.0"})
	res, err = Check(context.Background(), old.URL+"/latest")
	if err != nil || res.UpdateAvailable || res.Message == "" {
		t.Fatalf("no newer release: %+v %v", res, err)
	}
}

func TestCheckErrors(t *testing.T) {
	ctx := context.Background()
	hs := serve(t, release{})
	res, err := Check(ctx, hs.URL+"/missing")
	if err == nil || !strings.Contains(res.Message, "private") || !strings.Contains(res.Message, "--metadata-url") {
		t.Fatalf("404 must say the repository may be private: %q %v", res.Message, err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/500" {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte("not json"))
	}))
	t.Cleanup(bad.Close)
	if res, err := Check(ctx, bad.URL+"/500"); err == nil || res.Message != "metadata HTTP 500" {
		t.Fatalf("500: %q %v", res.Message, err)
	}
	if res, err := Check(ctx, bad.URL+"/junk"); err == nil || !strings.Contains(res.Message, "not the JSON of a GitHub release") {
		t.Fatalf("junk metadata: %q %v", res.Message, err)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	url := closed.URL
	closed.Close()
	if res, err := Check(ctx, url); err == nil || !strings.HasPrefix(res.Message, "metadata unreachable") {
		t.Fatalf("unreachable: %q %v", res.Message, err)
	}
	if _, err := Check(ctx, "http://127.0.0.1:0/\x7f"); err == nil {
		t.Fatal("bad url accepted")
	}
}

func TestApplyReplacesBinaryWithNoGap(t *testing.T) {
	newBin := []byte("new binary")
	hs := serve(t, release{tag: "v99.0.0", asset: newBin, sums: "0000  other\n" + sumLine(newBin)})
	dir, dest := installed(t)
	saw := false
	rename = func(from, to string) error {
		if to == dest {
			saw = true
			if _, err := os.Stat(dest); err != nil {
				t.Errorf("no binary at %s during the swap: %v", dest, err)
			}
		}
		return os.Rename(from, to)
	}
	t.Cleanup(func() { rename = os.Rename })
	res, err := Apply(context.Background(), hs.URL+"/latest", dest)
	if err != nil {
		t.Fatal(err)
	}
	if !saw {
		t.Fatal("swap not seen")
	}
	if readFile(t, dest) != "new binary" || readFile(t, dest+".bak") != "old" || res.AppliedPath != dest {
		t.Fatalf("after apply: %+v", res)
	}
	st, err := os.Stat(dest)
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
	if got := files(t, dir); strings.Join(got, ",") != "netwatch,netwatch.bak" {
		t.Fatalf("left behind: %v", got)
	}
}

func TestApplyRefusals(t *testing.T) {
	good := []byte("new binary")
	cases := []struct {
		name string
		rel  release
		max  int64
		want string
	}{
		{"checksum mismatch", release{tag: "v99.0.0", asset: good, sums: sumLine([]byte("other"))}, 0, "mismatch"},
		{"checksum mismatch in SHA256SUMS", release{tag: "v99.0.0", asset: good, sums: sumLine([]byte("other")), sumsName: "SHA256SUMS"}, 0, "mismatch"},
		{"checksum mismatch in .sha256", release{tag: "v99.0.0", asset: good, sums: sumLine([]byte("other")), sumsName: "netwatch_linux_amd64.sha256"}, 0, "mismatch"},
		{"asset not in checksum file", release{tag: "v99.0.0", asset: good, sums: "abcd  something-else\n"}, 0, "not listed"},
		{"too large", release{tag: "v99.0.0", asset: good, sums: sumLine(good)}, 4, "larger than"},
		{"download fails", release{tag: "v99.0.0", assetCode: 404, sums: sumLine(good)}, 0, "HTTP 404"},
		{"no asset for this platform", release{tag: "v99.0.0", noAsset: true}, 0, "no matching asset"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.max > 0 {
				MaxDownloadBytes = c.max
				t.Cleanup(func() { MaxDownloadBytes = 256 << 20 })
			}
			hs := serve(t, c.rel)
			dir, dest := installed(t)
			_, err := Apply(context.Background(), hs.URL+"/latest", dest)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error with %q, got %v", c.want, err)
			}
			if readFile(t, dest) != "old" {
				t.Fatal("binary changed")
			}
			if got := files(t, dir); strings.Join(got, ",") != "netwatch" {
				t.Fatalf("left behind: %v", got)
			}
		})
	}
}

func TestApplyNoUpdateAndNoChecksum(t *testing.T) {
	ctx := context.Background()
	hs := serve(t, release{tag: "v0.0.0", asset: []byte("x")})
	_, dest := installed(t)
	if res, err := Apply(ctx, hs.URL+"/latest", dest); err != nil || res.AppliedPath != "" || readFile(t, dest) != "old" {
		t.Fatalf("no newer release must change nothing: %+v %v", res, err)
	}
	// A release with no checksum file installs without a check (see docs/UPDATE.md).
	hs2 := serve(t, release{tag: "v99.0.0", asset: []byte("unchecked")})
	if _, err := Apply(ctx, hs2.URL+"/latest", dest); err != nil || readFile(t, dest) != "unchecked" {
		t.Fatalf("no checksum file: %v", err)
	}
	// A first install has no old binary to back up.
	fresh := filepath.Join(t.TempDir(), "netwatch")
	if _, err := Apply(ctx, hs2.URL+"/latest", fresh); err != nil || readFile(t, fresh) != "unchecked" {
		t.Fatalf("fresh install: %v", err)
	}
	if _, err := os.Stat(fresh + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("fresh install made a backup: %v", err)
	}
}
