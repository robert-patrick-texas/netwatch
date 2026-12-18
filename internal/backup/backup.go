// Package backup archives and restores a netwatch data directory.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Create writes a gzip tar of dataDir (sqlite db, tls, config snippets).
// Caller should stop the daemon first for a consistent snapshot.
func Create(dataDir, outPath string) error {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	meta := fmt.Sprintf("netwatch-backup\ncreated=%s\nsource=%s\n", time.Now().UTC().Format(time.RFC3339), dataDir)
	hdr := &tar.Header{Name: "BACKUP.txt", Mode: 0o644, Size: int64(len(meta)), ModTime: time.Now()}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write([]byte(meta)); err != nil {
		return err
	}

	return filepath.Walk(dataDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dataDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if strings.HasSuffix(rel, ".sock") || strings.HasSuffix(rel, ".pid") {
			return nil
		}
		name := filepath.ToSlash(rel)
		if info.IsDir() {
			hdr := &tar.Header{Name: name + "/", Mode: int64(info.Mode().Perm()), Typeflag: tar.TypeDir, ModTime: info.ModTime()}
			return tw.WriteHeader(hdr)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = name
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		rf, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, rf)
		_ = rf.Close()
		return copyErr
	})
}

// clearForForce removes stale SQLite sidecars and spool so a restore cannot mix eras.
func clearForForce(dataDir string) error {
	matches, _ := filepath.Glob(filepath.Join(dataDir, "*.db-wal"))
	matches2, _ := filepath.Glob(filepath.Join(dataDir, "*.db-shm"))
	matches = append(matches, matches2...)
	for _, m := range matches {
		_ = os.Remove(m)
	}
	spool := filepath.Join(dataDir, "spool")
	if err := os.RemoveAll(spool); err != nil {
		return err
	}
	// Also drop the main db so an incomplete extract cannot leave a hybrid.
	_ = os.Remove(filepath.Join(dataDir, "netwatch.db"))
	return nil
}

// Restore extracts archive into dataDir (must be empty or --force).
func Restore(archive, dataDir string, force bool) error {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return err
	}
	ents, err := os.ReadDir(dataDir)
	if err != nil {
		return err
	}
	if len(ents) > 0 && !force {
		return fmt.Errorf("data-dir %s is not empty (pass --force to overwrite)", dataDir)
	}
	if force && len(ents) > 0 {
		if err := clearForForce(dataDir); err != nil {
			return err
		}
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Name == "BACKUP.txt" {
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		target := filepath.Join(dataDir, filepath.Clean("/"+hdr.Name))
		if !strings.HasPrefix(target, dataDir+string(os.PathSeparator)) && target != dataDir {
			return fmt.Errorf("invalid path in archive: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o750); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o640
			}
			wf, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(wf, tr)
			_ = wf.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}
