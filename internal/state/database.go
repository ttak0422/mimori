package state

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	_ "modernc.org/sqlite"
)

// Database opens a private SQLite file in a private state directory.
// A read-only open never creates the directory, database or tables.
func Database(dir, name, mode string) (*sql.DB, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || (mode != "ro" && mode != "rw" && mode != "rwc") {
		return nil, errors.New("invalid database path or mode")
	}
	if !filepath.IsAbs(dir) {
		return nil, errors.New("absolute state path required")
	}
	if mode == "rwc" {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	// Editors may use different aliases for the same private state root.
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		// A broken alias is a configuration failure, not a new project.
		// Returning an empty list would replace the editor's last good view.
		if errors.Is(err, os.ErrNotExist) {
			if st, statErr := os.Lstat(filepath.Clean(dir)); statErr == nil && st.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("state directory alias has no target: %s", dir)
			}
		}
		return nil, err
	}
	if err := PrivateDir(root, false); err != nil {
		return nil, err
	}
	file := filepath.Join(root, name)
	if mode == "rwc" {
		f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if err := f.Close(); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return nil, fmt.Errorf("expected private file (0600): %s", file)
	}
	// Serialize the entire read-modify-write, including a token lookup.
	u := url.URL{Scheme: "file", Path: file, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(1500)&_txlock=immediate"}
	return sql.Open("sqlite", u.String())
}
