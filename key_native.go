//go:build windows || darwin

package main

import "os"

// Native exclusive rename never creates a second name for the key.
func recoverKeyLink(*os.File) error { return errSharedKey }
