package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalSelectionAndInvalidUpdate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("Q0_MODEL_HOME", dir)
	initial, err := selected()
	if err != nil || initial != standard(dir) || initial.name() != defaultID {
		t.Fatal(initial, err)
	}
	bad := filepath.Join(dir, "bad.gguf")
	if err = os.WriteFile(bad, []byte("not a model"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = modelCommand([]string{"use", bad}); err == nil {
		t.Fatal("accepted a non-GGUF file")
	}
	sel, err := selected()
	if err != nil || sel != initial {
		t.Fatal("selection changed", err)
	}
	if _, err = os.Stat(initial.Path); !os.IsNotExist(err) {
		t.Fatal("unexpected download")
	}
	if err = os.WriteFile(filepath.Join(dir, "model.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = selected(); err == nil {
		t.Fatal("malformed selection")
	}
}

func TestWeightIntegrity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("Q0_MODEL_HOME", dir)
	const test = "GGUF-test"
	dest := selection{Path: filepath.Join(dir, "model.gguf"), SHA: fmt.Sprintf("%x", sha256.Sum256([]byte(test)))}
	if err := saveDownload(dest, strings.NewReader(test), int64(len(test))); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{test + "!", test[:4], "GGUF-fake"} {
		if err := saveDownload(dest, strings.NewReader(bad), int64(len(test))); err == nil {
			t.Fatal("accepted bad download")
		}
		if err := dest.ensure(context.Background()); err != nil {
			t.Fatal("lost verified weights", err)
		}
	}
	if err := os.WriteFile(dest.Path, []byte("GGUF-edited"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := dest.ensure(context.Background()); err == nil {
		t.Fatal("changed model not detected")
	}
}

func TestEmbeddedOnlyOnRequest(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("Q0_MODEL_HOME", filepath.Join(dir, "weights"))
	s := fresh(t, dir)
	s.model = provider{name: "embedded"}
	if err := s.model.validate(); err != nil {
		t.Fatal(err)
	}
	if (provider{name: "embedded", endpoint: "http://127.0.0.1:8080/v1"}).validate() == nil {
		t.Fatal("external endpoint accepted")
	}
	write(t, s, "sample.txt", "one\ntwo\nthree\n", false)
	read(t, s, request{Paths: []string{"sample.txt"}, Delta: true})
	read(t, s, request{Paths: []string{"sample.txt"}, SQL: "SELECT count(*) FROM logs"})
	if _, err := os.Stat(os.Getenv("Q0_MODEL_HOME")); !os.IsNotExist(err) {
		t.Fatal("unexpected model initialization")
	}
	g, err := layoutGrammar("[INFO] private :: sample")
	if err != nil || strings.Contains(g, "private") || !strings.Contains(g, "{level}") {
		t.Fatal(g, err)
	}
}
