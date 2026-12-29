//go:build unix && !darwin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// POSIX record locks coordinate processes, not goroutines in one process.
// Only the link/unlink window and recovery need serialization.
var keyLinkMu sync.Mutex

func lockKeyFile(f *os.File, kind int16) error {
	lock := unix.Flock_t{Type: kind, Whence: 0}
	for {
		err := unix.FcntlFlock(f.Fd(), unix.F_SETLKW, &lock)
		if err != unix.EINTR {
			return err
		}
	}
}

func linkKeyNoReplace(from, to string) error {
	return publishKeyLink(from, to, os.Remove)
}

func publishKeyLink(from, to string, removeTemp func(string) error) error {
	keyLinkMu.Lock()
	defer keyLinkMu.Unlock()
	f, err := os.OpenFile(from, os.O_WRONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close() // releases the write lock, including on process exit
	if err := lockKeyFile(f, unix.F_WRLCK); err != nil {
		return err
	}
	if err := os.Link(from, to); err != nil {
		return err
	}
	if err := removeTemp(from); err != nil {
		// The link was published. Only proceed if the final name still
		// refers to our file. stateKey reopens it and runs recoverKeyLink
		// before accepting a key that still has a temporary name.
		staged, statErr := f.Stat()
		final, pathErr := os.Lstat(to)
		if statErr != nil || pathErr != nil || !os.SameFile(staged, final) {
			return errors.Join(err, statErr, pathErr, errSharedKey)
		}
	}
	return nil
}

// Match only the numbered temporary names created by installStateKey.
var keyTempName = regexp.MustCompile(`^\.q0-state-[0-9]{1,10}\.key$`)

func recoverKeyLink(f *os.File) error {
	keyLinkMu.Lock()
	defer keyLinkMu.Unlock()
	if err := lockKeyFile(f, unix.F_RDLCK); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil || singleLink(f, info) {
		return err
	}
	// A publisher that died between link and unlink leaves exactly two
	// names for a complete Unix key. Never remove a different file or follow
	// a symlink. The caller rechecks the final name and link count.
	if info.Sys().(*syscall.Stat_t).Nlink != 2 || info.Size() != 32 || !privateOwner(info) {
		return errSharedKey
	}
	final, err := os.Lstat(f.Name())
	if err != nil || !os.SameFile(info, final) {
		return errSharedKey
	}
	dir := filepath.Dir(f.Name())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !keyTempName.MatchString(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if tmp, err := os.Lstat(path); err == nil && os.SameFile(info, tmp) {
			// Another reader can finish the same recovery concurrently.
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			break
		}
	}
	return nil
}
