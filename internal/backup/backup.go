// Package backup archives and restores a netwatch data directory.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const marker = "netwatch-backup\n"

// ErrDaemonRunning means the daemon answers on <data-dir>/netwatch.sock.
// A copy of a live SQLite database and spool is not consistent, and a restore
// under a live daemon mixes two states, so Create and Restore refuse.
var ErrDaemonRunning = errors.New("the daemon is running on this data directory: stop it first")

// daemonRunning reports whether a process accepts connections on the default
// daemon socket in dataDir. A stale socket file (no listener) does not count.
// A daemon started with --sock elsewhere is not detected.
func daemonRunning(dataDir string) bool {
	c, err := net.DialTimeout("unix", filepath.Join(dataDir, "netwatch.sock"), time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// Create writes a gzip tar of dataDir (sqlite db, tls, config snippets).
// It refuses while the daemon answers on the data directory's socket.
// It writes outPath.tmp and renames it to outPath only when the archive is complete.
func Create(dataDir, outPath string) error {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	if daemonRunning(dataDir) {
		return ErrDaemonRunning
	}
	outAbs, err := filepath.Abs(outPath)
	if err != nil {
		return err
	}
	tmp := outAbs + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := writeArchive(f, dataDir, outAbs, tmp); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, outAbs)
}

func writeArchive(w io.Writer, dataDir string, skip ...string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	meta := fmt.Sprintf("%screated=%s\nsource=%s\n", marker, time.Now().UTC().Format(time.RFC3339), dataDir)
	hdr := &tar.Header{Name: "BACKUP.txt", Mode: 0o644, Size: int64(len(meta)), ModTime: time.Now()}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write([]byte(meta)); err != nil {
		return err
	}
	err := filepath.Walk(dataDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		for _, s := range skip {
			if path == s {
				return nil // the archive itself, when it is written inside dataDir
			}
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
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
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

// entryTarget returns where an archive entry goes, or an error when the name
// would land outside dataDir.
func entryTarget(dataDir, name string) (string, error) {
	target := filepath.Join(dataDir, filepath.Clean("/"+name))
	if !strings.HasPrefix(target, dataDir+string(os.PathSeparator)) && target != dataDir {
		return "", fmt.Errorf("invalid path in archive: %s", name)
	}
	return target, nil
}

// checkArchive reads the whole archive once: the gzip checksum, every name,
// and the BACKUP.txt marker. Restore runs it before it changes anything.
func checkArchive(archive, dataDir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s: not a backup archive: %w", archive, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	found := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: damaged archive: %w", archive, err)
		}
		if hdr.Name == "BACKUP.txt" {
			b, err := io.ReadAll(io.LimitReader(tr, 4096))
			if err != nil {
				return fmt.Errorf("%s: damaged archive: %w", archive, err)
			}
			found = strings.HasPrefix(string(b), marker)
			continue
		}
		if _, err := entryTarget(dataDir, hdr.Name); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return fmt.Errorf("%s: damaged archive: %w", archive, err)
		}
	}
	if !found {
		return fmt.Errorf("%s: not a netwatch backup (no BACKUP.txt)", archive)
	}
	return nil
}

// Restore extracts archive into dataDir (must be empty or --force).
// It checks the whole archive before it removes or writes anything, and it
// refuses while the daemon answers on the data directory's socket.
func Restore(archive, dataDir string, force bool) error {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	if daemonRunning(dataDir) {
		return ErrDaemonRunning
	}
	if err := checkArchive(archive, dataDir); err != nil {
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
		target, err := entryTarget(dataDir, hdr.Name)
		if err != nil {
			return err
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
			if cerr := wf.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}
