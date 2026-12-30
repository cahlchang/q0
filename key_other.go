//go:build unix && !linux && !darwin

package main

func moveKeyNoReplace(from, to string) error {
	return linkKeyNoReplace(from, to)
}
