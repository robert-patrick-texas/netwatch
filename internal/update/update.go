// Package update checks and applies standalone binary updates.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"netwatch/internal/buildinfo"
)

// DefaultMetadataURL is the GitHub releases latest API for this project.
const DefaultMetadataURL = "https://api.github.com/repos/robert-patrick-texas/netwatch/releases/latest"

// Result is a check or apply outcome.
type Result struct {
	Current         string `json:"current"`
	Latest          string `json:"latest,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	AssetURL        string `json:"asset_url,omitempty"`
	ChecksumURL     string `json:"checksum_url,omitempty"`
	Message         string `json:"message,omitempty"`
	AppliedPath     string `json:"applied_path,omitempty"`
}

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// Check queries release metadata (no download).
func Check(ctx context.Context, metadataURL string) (Result, error) {
	if metadataURL == "" {
		metadataURL = DefaultMetadataURL
	}
	res := Result{Current: buildinfo.Version}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataURL, nil)
	if err != nil {
		return res, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "netwatch-update/"+buildinfo.Version)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		res.Message = "metadata unreachable: " + err.Error()
		return res, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		res.Message = fmt.Sprintf("metadata HTTP %d", resp.StatusCode)
		return res, fmt.Errorf("%s", res.Message)
	}
	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return res, err
	}
	latest := strings.TrimPrefix(rel.TagName, "v")
	res.Latest = latest
	res.UpdateAvailable = newerVersion(latest, buildinfo.Version)
	want := fmt.Sprintf("netwatch_%s_%s", runtime.GOOS, runtime.GOARCH)
	for _, a := range rel.Assets {
		n := strings.ToLower(a.Name)
		if strings.Contains(n, "checksum") || strings.HasSuffix(n, ".sha256") || n == "sha256sums.txt" {
			res.ChecksumURL = a.BrowserDownloadURL
		}
		if strings.Contains(n, want) || (runtime.GOOS == "linux" && runtime.GOARCH == "amd64" && (n == "netwatch" || strings.HasSuffix(n, "_linux_amd64") || strings.HasSuffix(n, "-linux-amd64"))) {
			if strings.HasSuffix(n, ".tgz") || strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".deb") {
				continue
			}
			res.AssetURL = a.BrowserDownloadURL
		}
	}
	if !res.UpdateAvailable {
		res.Message = "already on latest (or no newer tag)"
	}
	return res, nil
}

// Apply downloads the asset, verifies optional sha256sums, and atomically replaces destPath.
func Apply(ctx context.Context, metadataURL, destPath string) (Result, error) {
	res, err := Check(ctx, metadataURL)
	if err != nil {
		return res, err
	}
	if !res.UpdateAvailable {
		return res, nil
	}
	if res.AssetURL == "" {
		res.Message = "release has no matching asset for " + runtime.GOOS + "/" + runtime.GOARCH + "; use apt or container image replace"
		return res, fmt.Errorf("%s", res.Message)
	}
	tmp, err := os.CreateTemp(filepath.Dir(destPath), "netwatch-update-*")
	if err != nil {
		return res, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, res.AssetURL, nil)
	if err != nil {
		_ = tmp.Close()
		return res, err
	}
	req.Header.Set("User-Agent", "netwatch-update/"+buildinfo.Version)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		_ = tmp.Close()
		return res, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		_ = tmp.Close()
		return res, fmt.Errorf("download HTTP %d", resp.StatusCode)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		_ = tmp.Close()
		return res, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	_ = tmp.Close()
	if res.ChecksumURL != "" {
		if err := verifyChecksum(ctx, res.ChecksumURL, filepath.Base(res.AssetURL), sum); err != nil {
			return res, err
		}
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return res, err
	}
	backup := destPath + ".bak"
	_ = os.Remove(backup)
	if err := os.Rename(destPath, backup); err != nil && !os.IsNotExist(err) {
		return res, fmt.Errorf("backup current binary: %w", err)
	}
	if err := os.Rename(tmpName, destPath); err != nil {
		_ = os.Rename(backup, destPath) // rollback
		return res, err
	}
	res.AppliedPath = destPath
	res.Message = "replaced binary; previous saved as " + backup + "; restart daemon to run new version"
	return res, nil
}

// newerVersion reports whether latest is strictly newer than current (simple dotted numeric compare).
func newerVersion(latest, current string) bool {
	latest = strings.TrimPrefix(strings.Split(latest, "-")[0], "v")
	current = strings.TrimPrefix(strings.Split(current, "-")[0], "v")
	if latest == "" || latest == current {
		return false
	}
	lp := strings.Split(latest, ".")
	cp := strings.Split(current, ".")
	n := len(lp)
	if len(cp) > n {
		n = len(cp)
	}
	for i := 0; i < n; i++ {
		var l, c int
		if i < len(lp) {
			fmt.Sscanf(lp[i], "%d", &l)
		}
		if i < len(cp) {
			fmt.Sscanf(cp[i], "%d", &c)
		}
		if l > c {
			return true
		}
		if l < c {
			return false
		}
	}
	return false
}

func verifyChecksum(ctx context.Context, url, assetBase, gotHex string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum, name := fields[0], fields[len(fields)-1]
		name = strings.TrimPrefix(name, "*")
		if name == assetBase || strings.HasSuffix(name, assetBase) {
			if !strings.EqualFold(sum, gotHex) {
				return fmt.Errorf("sha256 mismatch: got %s want %s", gotHex, sum)
			}
			return nil
		}
	}
	return fmt.Errorf("asset %s not listed in checksum file", assetBase)
}
