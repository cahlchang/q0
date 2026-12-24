package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const sampleLog = "[INFO] PrivateA :: start\n[ERROR] PrivateB :: timeout\n[WARN] HeldOut :: 再試行\n[INFO] PrivateC :: done\n"
const answerLayout = `{"template":"[{level}] {field1} :: {msg}"}`

func serveModel(t *testing.T, s *store, respond func(int, string) string) *atomic.Int32 {
	t.Helper()
	t.Setenv("LOGSQL_LOCAL_TOKEN", "")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var req struct{ Messages []struct{ Content string } }
		if err = json.Unmarshal(b, &req); err != nil || len(req.Messages) != 1 {
			t.Error("unexpected request")
			w.WriteHeader(400)
			return
		}
		msg := req.Messages[0].Content
		for _, bad := range []string{"Private", "HeldOut", "timeout", "再試行", "not-for-provider", "SELECT", "app.trace"} {
			if strings.Contains(msg, bad) {
				t.Error("raw input in model request")
			}
		}
		text := respond(int(calls.Add(1)), msg)
		if text == "" {
			w.WriteHeader(503)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": text}}}})
	}))
	t.Cleanup(srv.Close)
	s.model = provider{name: "local", model: "tiny", endpoint: srv.URL + "/v1"}
	return &calls
}

func TestInferAndReuse(t *testing.T) {
	dir := t.TempDir()
	s := fresh(t, dir)
	calls := serveModel(t, s, func(_ int, msg string) string {
		if !strings.Contains(msg, "[ERROR] X :: X") || strings.Contains(msg, "[WARN]") {
			t.Error("bad training split")
		}
		return answerLayout
	})
	write(t, s, "app.trace", sampleLog, false)
	q := request{Paths: []string{"app.trace"}, Infer: true}
	got := read(t, s, q).Files[0]
	if got.Rule == nil || got.Rule.By != "tiny" || got.Rule.Checked != 4 || got.Rule.HeldOut != 1 || got.Stats.Levels["WARN"] != 1 {
		t.Fatal(got)
	}
	if f := read(t, s, q).Files[0]; !f.Cached || f.Scanned != 0 || !f.Rule.Reused {
		t.Fatal(f)
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	other := fresh(t, dir)
	other.model = provider{name: "off"}
	q.Infer = false
	q.SQL = "SELECT level,fields->>'field1',message FROM logs WHERE line=3"
	rows(t, read(t, other, q), []any{"WARN", "HeldOut", "再試行"})
	write(t, other, "also.trace", sampleLog, false)
	q.Paths = []string{"also.trace"}
	if f := read(t, other, q).Files[0]; f.Rule == nil || !f.Rule.Reused {
		t.Fatal(f)
	}
	write(t, other, "plain.trace", "plain\nother\nunchanged\n", false)
	q.Paths = []string{"plain.trace"}
	if f := read(t, other, q).Files[0]; f.Rule != nil || f.Format != "text" {
		t.Fatal(f)
	}
	write(t, other, "app.trace", "bad row\n", true)
	q.Paths = []string{"app.trace"}
	q.SQL = "SELECT line,issue,text FROM logs WHERE issue IS NOT NULL"
	rows(t, read(t, other, q), []any{int64(5), "no match", "bad row"})
	raw, err := os.ReadFile(filepath.Join(s.state, "state.sqlite3"))
	if err != nil || strings.Contains(string(raw), "PrivateA") {
		t.Fatal("log values in metadata", err)
	}
}

func TestAutomaticAndKnownParsersStayOffline(t *testing.T) {
	s := fresh(t, t.TempDir())
	calls := serveModel(t, s, func(int, string) string { return "" })
	write(t, s, "events.pipe", "INFO|one|ok\nERROR|two|failed\nWARN|three|retry\n", false)
	q := request{Paths: []string{"events.pipe"}, SQL: "SELECT fields->>'field1',message FROM logs WHERE level='ERROR'"}
	got := read(t, s, q)
	rows(t, got, []any{"two", "failed"})
	if got.Files[0].Rule == nil || got.Files[0].Rule.By != "go" {
		t.Fatal(got)
	}
	write(t, s, "events.jsonl", "{\"level\":\"INFO\"}\n", false)
	read(t, s, request{Paths: []string{"events.pipe", "events.jsonl"}, Infer: true})
	write(t, s, "app.trace", sampleLog, false)
	if f := read(t, s, request{Paths: []string{"app.trace"}}).Files[0]; f.Rule != nil {
		t.Fatal(f)
	}
	if calls.Load() != 0 {
		t.Fatal("unexpected inference")
	}
}

func TestRejectLayoutsAndBadOptions(t *testing.T) {
	for _, bad := range []string{"{msg}", "{field1}{level}", "{field1} :: {field1}", "{field1} {field2}", "{level}.*{unknown}", "{level}literal{msg}", "{level}::(?P<test>.*){msg}"} {
		if _, err := compileLayout(bad); err == nil {
			t.Fatal(bad)
		}
	}
	s := fresh(t, t.TempDir())
	calls := serveModel(t, s, func(n int, _ string) string {
		return []string{`{"template":"{msg}"}`, answerLayout + " extra", `{"template":"{level}|{msg}","raw":"x"}`, answerLayout}[n-1]
	})
	write(t, s, "app.trace", "[INFO] one :: ok\n[ERROR] two :: late\nunrelated\n", false)
	q := request{Paths: []string{"app.trace"}, Infer: true}
	for range 4 {
		if _, e := s.run(t.Context(), q, true, false); e == nil {
			t.Fatal("accepted invalid reply or failed holdout")
		}
	}
	if f := read(t, s, request{Paths: q.Paths}).Files[0]; f.Rule != nil || f.Format != "text" {
		t.Fatal(f)
	}
	q.Pattern = "(?P<msg>.*)"
	if _, e := s.run(t.Context(), q, true, false); e == nil {
		t.Fatal("conflicting pattern")
	}
	q.Pattern = ""
	q.Quick = true
	if _, e := s.run(t.Context(), q, true, false); e == nil {
		t.Fatal("quick inference")
	}
	q.Quick = false
	write(t, s, "app.trace", "one\ntwo\n", false)
	if _, e := s.run(t.Context(), q, true, false); e == nil || calls.Load() != 4 {
		t.Fatal("insufficient holdout")
	}
}

func TestLayoutChangeRestartsQuery(t *testing.T) {
	s := fresh(t, t.TempDir())
	serveModel(t, s, func(int, string) string { return answerLayout })
	write(t, s, "app.trace", sampleLog, false)
	q := request{Paths: []string{"app.trace"}, Changes: true, SQL: "SELECT fields->>'field1' FROM logs"}
	if r := read(t, s, q); len(r.Rows) != 4 || !*r.Advanced {
		t.Fatal(r)
	}
	if r := read(t, s, q); len(r.Rows) != 0 {
		t.Fatal(r)
	}
	q.Infer = true
	r := read(t, s, q)
	if len(r.Rows) != 4 || r.Rows[1][0] != "PrivateB" || !*r.Advanced {
		t.Fatal(r)
	}
	if r := read(t, s, q); len(r.Rows) != 0 {
		t.Fatal(r)
	}
}

func TestSampleCoverage(t *testing.T) {
	for _, n := range []int{25, 8000} {
		dir := t.TempDir()
		p := filepath.Join(dir, "events.txt")
		body := "first\n" + strings.Repeat("日本語\n", n) + "last\n"
		if e := os.WriteFile(p, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
		f, e := os.Open(p)
		if e != nil {
			t.Fatal(e)
		}
		lines, e := representative(f, int64(len(body)))
		f.Close()
		if e != nil || len(lines) < 3 || len(lines) > 24 || lines[0] != "first" || lines[len(lines)-1] != "last" {
			t.Fatal(lines, e)
		}
	}
}
