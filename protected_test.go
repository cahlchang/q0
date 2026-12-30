package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3/driver"
)

// Simulated restarts must see the same account, never the developer's key.
func TestMain(m *testing.M) {
	root, err := os.OpenRoot(os.TempDir())
	if err != nil {
		panic(err)
	}
	defer root.Close()
	profile, err := os.MkdirTemp(os.TempDir(), "q0-profile-")
	if err != nil {
		panic(err)
	}
	defer root.RemoveAll(filepath.Base(profile))
	for _, name := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME"} {
		if err := os.Setenv(name, profile); err != nil {
			panic(err)
		}
	}
	m.Run()
}

func setupTestProfile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(name, dir)
	}
	// On macOS the configuration directory is under HOME/Library/Application Support.
	configDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if rel, err := filepath.Rel(dir, configDir); err != nil || !filepath.IsLocal(rel) {
		t.Fatalf("configuration directory %q is outside test profile %q", configDir, dir)
	}
	return configDir
}

func TestStateKeyPublication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateKeyFile)
	// Hold the write open so the visibility check cannot miss a short race.
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := installStateKey(path, reader)
		reader.CloseWithError(err)
		done <- err
	}()
	if _, err := io.WriteString(writer, "partial"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Error("an incomplete key was visible", err)
	}
	writer.CloseWithError(io.ErrUnexpectedEOF)
	if err := <-done; !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("expected write interruption", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("interrupted write left key material", err)
	}
	for _, data := range []string{"first", "second"} {
		if err := installStateKey(path, strings.NewReader(data)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "first" {
		t.Fatal("existing key replaced", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatal("unused key left on disk", err)
	}
}

func TestConcurrentStateKey(t *testing.T) {
	configDir := setupTestProfile(t)
	const clients = 16
	start := make(chan struct{})
	keys := make(chan []byte, clients)
	for range clients {
		go func() {
			<-start
			key, err := stateKey(true)
			if err != nil {
				t.Error(err)
			}
			keys <- key
		}()
	}
	close(start)
	first := <-keys
	for i := 1; i < clients; i++ {
		if other := <-keys; len(other) != 32 || !bytes.Equal(first, other) {
			t.Error("concurrent clients did not load the same key")
		}
	}
	key, err := stateKey(false)
	if err != nil || !bytes.Equal(first, key) {
		t.Fatal("could not reopen the original key", err)
	}
	entries, err := os.ReadDir(filepath.Join(configDir, keyFolder))
	if err != nil || len(entries) != 1 || entries[0].Name() != stateKeyFile {
		t.Fatal("unexpected files in key directory", err)
	}
}

func TestProtectedState(t *testing.T) {
	configDir := setupTestProfile(t)
	dir := t.TempDir()
	s, err := newStore(dir, "", 30)
	if err != nil {
		t.Fatal(err)
	}
	id := "summary:" + digest(dir, "sample")
	const text = "synthetic-sensitive-aggregate"
	if err := s.commit(t.Context(), []change{{key: id, value: text}}); err != nil {
		t.Fatal(err)
	}
	var body []byte
	if err := s.db.QueryRow("SELECT body FROM cache WHERE k=?", id).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(text)) || bytes.Contains(body, s.key) {
		t.Fatal("plaintext in stored value")
	}
	if _, err := s.unseal("different-key", body); !errors.Is(err, errProtected) {
		t.Fatal("accepted wrong row")
	}
	body[len(body)-1] ^= 1
	if _, err := s.unseal(id, body); !errors.Is(err, errProtected) {
		t.Fatal("accepted modified value")
	}
	if _, err := s.db.Exec("UPDATE cache SET body='plain'"); err == nil {
		t.Fatal("accepted legacy write")
	}
	path := filepath.Join(s.state, "state.sqlite3")
	s.close()
	if b, err := os.ReadFile(path); err != nil || bytes.Contains(b, []byte(text)) {
		t.Fatal("plaintext on disk", err)
	}
	s, err = newStore(dir, "", 30)
	if err != nil {
		t.Fatal(err)
	}
	var value string
	if _, err := s.get(t.Context(), id, &value); err != nil || value != text {
		t.Fatal("failed reopen", err)
	}
	s.close()
	key := filepath.Join(configDir, keyFolder, stateKeyFile)
	if err := os.Rename(key, key+".test"); err != nil {
		t.Fatal(err)
	}
	if other, err := newStore(dir, "", 30); err == nil {
		other.close()
		t.Fatal("accepted missing key")
	}
	if _, err := os.Stat(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recreated a missing key")
	}
	if err := os.WriteFile(key, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if other, err := newStore(dir, "", 30); err == nil {
		other.close()
		t.Fatal("accepted damaged key")
	}
	setupTestProfile(t)
	other, err := newStore(t.TempDir(), "", 30)
	if err != nil {
		t.Fatal(err)
	}
	other.close()
	if wrong, err := newStore(dir, "", 30); !errors.Is(err, errProtected) {
		if wrong != nil {
			wrong.close()
		}
		t.Fatal("accepted different account key", err)
	}
}

func TestUpgradeState(t *testing.T) {
	setupTestProfile(t)
	for _, valid := range []bool{true, false} {
		dir := t.TempDir()
		state := filepath.Join(dir, ".logsql")
		if err := mkdirPrivate(state); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(state, "state.sqlite3")
		db, err := driver.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(plainCache + "; CREATE INDEX last_seen ON cache(seen)"); err != nil {
			t.Fatal(err)
		}
		k := "summary:" + digest(dir)
		if _, err := db.Exec("INSERT INTO cache VALUES(?,?,?)", k, []byte(`"legacy-sensitive-summary"`), 123); err != nil {
			t.Fatal(err)
		}
		if !valid {
			if _, err := db.Exec("INSERT INTO cache VALUES('z', 'invalid', 0)"); err != nil {
				t.Fatal(err)
			}
		}
		db.Close()
		if newer, err := newStore(dir, "", 30); err == nil || !strings.Contains(err.Error(), "protect-state") {
			if newer != nil {
				newer.close()
			}
			t.Fatal("missing migration notice", err)
		}
		err = run([]string{"protect-state", "-root", dir})
		if !valid {
			if err == nil {
				t.Fatal("invalid state converted")
			}
			db, err = driver.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			var n int
			err = db.QueryRow("SELECT count(*) FROM cache WHERE k=? AND instr(body,'legacy-sensitive-summary')>0", k).Scan(&n)
			db.Close()
			if err != nil || n != 1 {
				t.Fatal("migration did not roll back", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		s, err := newStore(dir, "", 30)
		if err != nil {
			t.Fatal(err)
		}
		var value string
		if _, err = s.get(t.Context(), k, &value); err != nil || value != "legacy-sensitive-summary" {
			t.Fatal(err)
		}
		var seen int64
		if err := s.db.QueryRow("SELECT seen FROM cache WHERE k=?", k).Scan(&seen); err != nil || seen != 123 {
			t.Fatal("retention changed", err)
		}
		s.close()
		if b, err := os.ReadFile(path); err != nil || bytes.Contains(b, []byte(value)) {
			t.Fatal("plaintext after conversion", err)
		}
	}
}

func TestInMemoryState(t *testing.T) {
	configDir := setupTestProfile(t)
	dir := t.TempDir()
	for range 2 {
		s, err := openStore(dir, "", 30, true, false)
		if err != nil {
			t.Fatal(err)
		}
		write(t, s, "a.log", "example\n", false)
		q := request{Paths: []string{"a.log"}, Session: "session", Lines: "1:1"}
		containsAll(t, render(t, s, q, false), "1:example")
		containsAll(t, render(t, s, q, false), "seen 1")
		q.Again = true
		containsAll(t, render(t, s, q, false), "1:example")
		s.close()
	}
	for _, p := range []string{filepath.Join(dir, ".logsql"), filepath.Join(configDir, keyFolder)} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created %s", p)
		}
	}
	if err := run([]string{"mcp", "-root", dir, "-state", dir, "-memory"}); err == nil {
		t.Fatal("conflicting state arguments accepted")
	}
}
