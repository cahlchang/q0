package main

import "golang.org/x/sys/unix"

func moveKeyNoReplace(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	return finishKeyRename(from, to, err)
}

func finishKeyRename(from, to string, err error) error {
	// Both paths are in the same directory and the only flag is
	// RENAME_NOREPLACE. Older kernels or filesystems may not implement it.
	switch err {
	case unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP:
		return linkKeyNoReplace(from, to)
	default:
		return err
	}
}
