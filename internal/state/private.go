// Package state checks Mimori's private storage locations.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// PrivateDir checks the owner and permissions of an absolute directory.
// When create is false a missing directory is returned as os.ErrNotExist.
func PrivateDir(dir string, create bool) error {
	if !filepath.IsAbs(dir) {
		return errors.New("absolute state path required")
	}
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return fmt.Errorf("expected private directory (0700): %s", dir)
	}
	return nil
}
