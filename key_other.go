//go:build unix && !linux && !darwin

package main

import "os"

// On other Unix targets a hard link creates the final name exclusively.
// Remove the temporary name before the single-link check in stateKey.
func moveKeyNoReplace(from, to string) error {
	if err := os.Link(from, to); err != nil {
		return err
	}
	return os.Remove(from)
}
