package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func lockDirectory(path string) (func(), error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	info, e := f.Stat()
	if e != nil || !info.IsDir() {
		f.Close()
		return nil, fmt.Errorf("not a lock directory: %s", path)
	}
	for {
		e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if e != syscall.EINTR {
			break
		}
	}
	if e != nil {
		f.Close()
		return nil, e
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}
func atomicFile(dest string, data []byte, mode os.FileMode) error {
	f, e := os.CreateTemp(filepath.Dir(dest), ".pipkin-write-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = f.Chmod(mode); e != nil {
		return e
	}
	if _, e = f.Write(data); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), dest)
}
func writePrivateSnapshot(base, dest string, data []byte) error {
	rel, e := filepath.Rel(base, dest)
	if e != nil || !safeRel(rel) {
		return fmt.Errorf("unsafe snapshot path: %s", dest)
	}
	cur := base
	for _, part := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		if part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if e = os.Mkdir(cur, 0700); e != nil && !os.IsExist(e) {
			return e
		}
		info, err := os.Lstat(cur)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe snapshot directory: %s", cur)
		}
	}
	if info, e := os.Lstat(dest); e == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("unsafe snapshot file: %s", dest)
	} else if e != nil && !os.IsNotExist(e) {
		return e
	}
	return atomicFile(dest, data, 0600)
}

// Open only the regular file that was inspected. Nonblocking open also avoids
// hanging if a concurrently modified workspace replaces a file with a FIFO.
func openCheckedFile(path string, expected os.FileInfo) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(expected, actual) {
		f.Close()
		return nil, fmt.Errorf("file changed while opening: %s", path)
	}
	return f, nil
}
