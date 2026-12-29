//go:build unix && !darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func stagedKey(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(dir, ".q0-state-*.key")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(bytes.Repeat([]byte{42}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestInterruptedKeyPublication(t *testing.T) {
	dir := filepath.Join(setupTestProfile(t), keyFolder)
	from := stagedKey(t, dir)
	unrelated := stagedKey(t, dir)
	to := filepath.Join(dir, stateKeyFile)
	if err := os.Link(from, to); err != nil {
		t.Fatal(err)
	}
	// Multiple readers may find the same interrupted publication.
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			key, err := stateKey(false)
			if err != nil || !bytes.Equal(key, bytes.Repeat([]byte{42}, 32)) {
				t.Error("could not recover the original key", err)
			}
		})
	}
	readers.Wait()
	if _, err := os.Lstat(from); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("still has a staging link", err)
	}
	if _, err := os.Lstat(unrelated); err != nil {
		t.Fatal("removed another writer's key", err)
	}
}

func TestRejectUnrelatedKeyLinks(t *testing.T) {
	dir := filepath.Join(setupTestProfile(t), keyFolder)
	path := filepath.Join(dir, stateKeyFile)
	if _, err := stateKey(true); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, ".q0-state-backup.key")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(dir, ".q0-state-123.key")
	if err := os.Symlink(path, symlink); err != nil {
		t.Fatal(err)
	}
	if _, err := stateKey(true); !errors.Is(err, errSharedKey) {
		t.Fatal("accepted a shared key", err)
	}
	third := filepath.Join(dir, ".q0-state-456.key")
	if err := os.Link(path, third); err != nil {
		t.Fatal(err)
	}
	if _, err := stateKey(false); !errors.Is(err, errSharedKey) {
		t.Fatal("accepted extra links", err)
	}
	for _, name := range []string{alias, symlink, third} {
		if _, err := os.Lstat(name); err != nil {
			t.Fatal("removed an unexpected link", err)
		}
	}
}

func TestKeyReaderWaitsForPublisher(t *testing.T) {
	// Hold the publisher lock in a separate process, then exit without
	// unlinking. Use only the descriptor passed by the parent test.
	if os.Getenv("Q0_TEST_KEY_WRITER") == "1" {
		f := os.NewFile(3, "staged key")
		defer f.Close()
		if err := lockKeyFile(f, unix.F_WRLCK); err != nil {
			t.Fatal(err)
		}
		os.Stdout.Write([]byte{1})
		io.Copy(io.Discard, os.Stdin)
		return
	}
	dir := filepath.Join(setupTestProfile(t), keyFolder)
	from := stagedKey(t, dir)
	f, err := os.OpenFile(from, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKeyReaderWaitsForPublisher$")
	cmd.Env = append(os.Environ(), "Q0_TEST_KEY_WRITER=1")
	cmd.ExtraFiles = []*os.File{f}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		input.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	var ready [1]byte
	if _, err := io.ReadFull(output, ready[:]); err != nil || ready[0] != 1 {
		t.Fatal("publisher did not acquire the lock", err)
	}
	if err := os.Link(from, filepath.Join(dir, stateKeyFile)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := stateKey(false)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatal("reader did not wait for the publisher", err)
	case <-time.After(100 * time.Millisecond):
	}
	input.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
