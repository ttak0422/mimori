package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Replace writes a complete private record in the destination directory.
func Replace(path string, data []byte) error {
	if err := PrivateDir(filepath.Dir(path), false); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".mimori-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func WriteJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return Replace(path, b)
}

// OpenPrivateFile opens only a private regular file owned by this user.
// Callers validate the state directory separately. A negative limit allows
// streaming an index of arbitrary length.
func OpenPrivateFile(path string, limit int64) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || limit >= 0 && st.Size() > limit {
		f.Close()
		return nil, errors.New("expected a private regular file within the size limit")
	}
	return f, nil
}

func ReadPrivate(path string, limit int64) ([]byte, error) {
	if err := PrivateDir(filepath.Dir(path), false); err != nil {
		return nil, err
	}
	f, err := OpenPrivateFile(path, limit)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("file exceeds size limit")
	}
	return data, err
}
func ReadJSON(path string, v any) error {
	b, err := ReadPrivate(path, 16<<20)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("unexpected data after JSON record")
	}
	return nil
}

func Lock(path string) (*os.File, error) {
	if err := PrivateDir(filepath.Dir(path), false); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
