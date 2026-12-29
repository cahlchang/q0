package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Use an actual NTFS directory junction. All names are fixed relative to a
// private fixture, and the target itself stays inside the same test directory.
func TestWindowsJunction(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "workspace")
	target := filepath.Join(tmp, "outside")
	for _, p := range []string{dir, target} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	original := filepath.Join(target, "value.txt")
	if err := os.WriteFile(original, []byte("synthetic outside\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference='Stop'; New-Item -ItemType Junction -Path workspace/alias -Target (Resolve-Path -LiteralPath outside).Path | Out-Null")
	cmd.Dir = tmp
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create test junction: %v: %s", err, out)
	}
	link := filepath.Join(dir, "alias")
	info, err := os.Lstat(link)
	if err != nil || !linkedPath(info) {
		t.Fatalf("missing reparse point: %v", err)
	}
	if a, err := os.Stat(filepath.Join(link, "value.txt")); err != nil || a.Size() == 0 {
		t.Fatalf("inactive junction: %v", err)
	}
	s := fresh(t, dir)
	for _, pattern := range []string{"alias/value.txt", "alias/*.txt"} {
		if _, err := s.run(t.Context(), request{Paths: []string{pattern}}, true, false); err == nil {
			t.Fatal("CLI followed junction", pattern)
		}
	}
	cs := clientFor(t, s)
	for _, pattern := range []string{"alias/value.txt", "alias/*.txt", "*/*.txt"} {
		for _, tool := range []string{"log_inspect", "log_query"} {
			args := map[string]any{"paths": []string{pattern}}
			if tool == "log_query" {
				args["lines"] = "1:1"
			}
			callPolicy(t, cs, tool, args, true)
		}
	}
	if bad, err := newStore(dir, link, 30); err == nil {
		bad.close()
		t.Fatal("junction used for state")
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 1 || entries[0].Name() != "value.txt" {
		t.Fatal("outside modified", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(original); err != nil {
		t.Fatal("target lost", err)
	}
}
