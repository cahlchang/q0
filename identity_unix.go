//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

func identity(_ *os.File, fi os.FileInfo) (string, error) {
	st := fi.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x-%x", st.Dev, st.Ino), nil
}
