//go:build unix

package main

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
)

const windowsACL = false

func privateOwner(fi os.FileInfo) bool {
	return fi.Mode().Perm()&0077 == 0 && int(fi.Sys().(*syscall.Stat_t).Uid) == os.Geteuid()
}

func linkedPath(fi os.FileInfo) bool { return fi.Mode()&os.ModeSymlink != 0 }

// Unix relies on owner-only access to the separate key file and directory.
func wrapKey(key []byte, _ bool) ([]byte, error) { return bytes.Clone(key), nil }

func mkdirPrivate(dir string) error { return os.Mkdir(dir, 0700) }

func singleLink(_ *os.File, fi os.FileInfo) bool {
	return fi.Sys().(*syscall.Stat_t).Nlink == 1
}

func identity(_ *os.File, fi os.FileInfo) (string, error) {
	st := fi.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x-%x", st.Dev, st.Ino), nil
}
