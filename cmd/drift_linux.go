package cmd

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func trustedDriftState(path string) bool {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 ||
		dir.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return false
	}
	state, err := os.Lstat(path)
	if err != nil || !state.Mode().IsRegular() || state.Mode().Perm() != 0600 {
		return false
	}
	stat := state.Sys().(*syscall.Stat_t)
	return stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1
}

func readManagedFile(path string) ([]byte, string) {
	dir, err := syscall.Open(filepath.Dir(path), syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, "UNSAFE_SOURCE"
	}
	defer syscall.Close(dir)
	var parent syscall.Stat_t
	if syscall.Fstat(dir, &parent) != nil || parent.Uid != uint32(os.Geteuid()) || parent.Mode&0022 != 0 {
		return nil, "UNSAFE_SOURCE"
	}

	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// The parent must still be the trusted directory we just opened.
		current, err := os.Lstat(filepath.Dir(path))
		if err != nil || !sameInode(&parent, current.Sys().(*syscall.Stat_t)) {
			return nil, "CHANGED_DURING_READ"
		}
		return nil, ""
	}
	if err != nil {
		return nil, "READ_FAILED"
	}
	stat := before.Sys().(*syscall.Stat_t)
	if !before.Mode().IsRegular() || before.Mode().Perm()&0133 != 0 || before.Mode().Perm()&0400 == 0 ||
		stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return nil, "UNSAFE_SOURCE"
	}
	if before.Size() > maxCronFileSize {
		return nil, "LIMIT"
	}
	fd, err := syscall.Openat(dir, filepath.Base(path), syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, "READ_FAILED"
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !unchangedSource(before, opened) {
		return nil, "CHANGED_DURING_READ"
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCronFileSize+1))
	if err != nil {
		return nil, "READ_FAILED"
	}
	after, err := os.Lstat(path)
	if err != nil || !unchangedSource(before, after) || int64(len(data)) != before.Size() {
		return nil, "CHANGED_DURING_READ"
	}
	return data, ""
}

func sameInode(a, b *syscall.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino
}

func unchangedSource(a, b os.FileInfo) bool {
	left := a.Sys().(*syscall.Stat_t)
	right := b.Sys().(*syscall.Stat_t)
	return sameInode(left, right) && left.Ctim == right.Ctim && left.Mtim == right.Mtim &&
		a.Size() == b.Size() && a.Mode() == b.Mode() && left.Uid == right.Uid && left.Nlink == right.Nlink
}
