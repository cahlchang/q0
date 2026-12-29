//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

const windowsACL = false

func mkdirPrivate(dir string) error { return os.Mkdir(dir, 0700) }

func singleLink(_ *os.File, fi os.FileInfo) bool {
	return fi.Sys().(*syscall.Stat_t).Nlink == 1
}

func identity(_ *os.File, fi os.FileInfo) (string, error) {
	st := fi.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x-%x", st.Dev, st.Ino), nil
}
