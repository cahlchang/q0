package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestKeyRenameErrors(t *testing.T) {
	for _, cause := range []error{unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP} {
		t.Run(cause.Error(), func(t *testing.T) {
			dir := t.TempDir()
			first := stagedKey(t, dir)
			path := filepath.Join(dir, stateKeyFile)
			if err := finishKeyRename(first, path, cause); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(first); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("temporary link left behind", err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := finishKeyRename(stagedKey(t, dir), path, cause); !errors.Is(err, os.ErrExist) {
				t.Fatal("expected a competing key", err)
			}
			if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) || !singleLink(nil, after) {
				t.Fatal("existing key replaced or shared", err)
			}
		})
	}
	dir := t.TempDir()
	from, to := stagedKey(t, dir), filepath.Join(dir, stateKeyFile)
	for _, cause := range []error{unix.EACCES, unix.EPERM, unix.EIO, unix.EEXIST, unix.EXDEV} {
		if err := finishKeyRename(from, to, cause); err != cause {
			t.Errorf("expected %v, got %v", cause, err)
		}
	}
	if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published a key after a rename error", err)
	}
}
