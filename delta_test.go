package main

import (
	"strings"
	"testing"
)

func TestDeltaSummaries(t *testing.T) {
	dir := t.TempDir()
	s := fresh(t, dir)
	calls := serveModel(t, s, func(n int, msg string) string {
		if !strings.Contains(msg, `"appended":{"lines":1,"levels":{"ERROR":1}`) || strings.Contains(msg, "INFO") || strings.Contains(msg, "shape") {
			t.Error("expected only changed counts", msg)
		}
		if n == 1 {
			return ""
		}
		return "追加エラー1件"
	})
	write(t, s, "app.trace", "INFO PrivateA\nERR", false)
	q := request{Paths: []string{"app.trace"}, Delta: true}
	first := read(t, s, q)
	f := first.Files[0]
	if f.Delta.Status != "initial" || f.Delta.Lines != 1 || !f.Held || !*first.Advanced {
		t.Fatal(first, f)
	}
	write(t, s, "app.trace", "OR timeout\n", true)
	all := read(t, s, request{Paths: q.Paths})
	if all.Files[0].Stats.Lines != 2 {
		t.Fatal(all)
	}
	read(t, s, request{Paths: q.Paths, SQL: "SELECT count(*) FROM logs", Changes: true})
	if _, e := s.run(t.Context(), q, true, true); e == nil {
		t.Fatal("missing provider error")
	}
	r, e := s.run(t.Context(), q, true, true)
	if e != nil || r.Summary == nil || r.Summary.Text != "追加エラー1件" || r.Files[0].From != 2 || r.Files[0].Delta.Lines != 1 || !*r.Advanced {
		t.Fatal(r, e)
	}
	other := fresh(t, dir)
	other.model = s.model
	quiet, e := other.run(t.Context(), q, true, true)
	if e != nil || quiet.Files[0].Delta.Status != "unchanged" || quiet.Files[0].Scanned != 0 || quiet.Summary != nil || calls.Load() != 2 {
		t.Fatal(quiet, e, calls.Load())
	}
	write(t, other, "app.trace", "ERROR another\n", true)
	cached, e := other.run(t.Context(), q, true, true)
	if e != nil || cached.Summary == nil || !cached.Summary.Cached || calls.Load() != 2 {
		t.Fatal(e, cached)
	}
}

func TestNoModelForEmptyDelta(t *testing.T) {
	s := fresh(t, t.TempDir())
	calls := serveModel(t, s, func(int, string) string { return "" })
	write(t, s, "app.trace", "ERR", false)
	q := request{Paths: []string{"app.trace"}, Delta: true}
	out, err := s.run(t.Context(), q, true, true)
	if err != nil || calls.Load() != 0 || !out.Files[0].Held || out.Summary != nil {
		t.Fatal(err, out)
	}
}

func TestDeltaReplacementAndPartial(t *testing.T) {
	s := fresh(t, t.TempDir())
	q := request{Paths: []string{"events.txt"}, Delta: true}
	write(t, s, "events.txt", "INFO a long line\nERROR example\n", false)
	read(t, s, q)
	write(t, s, "events.txt", "INFO x\nWARN y\n", false)
	r := read(t, s, q)
	d := r.Files[0].Delta
	if d.Status != "reset" || d.Lines != 0 || d.Levels["ERROR"] != -1 || d.Levels["WARN"] != 1 || !strings.Contains(r.Brief, "ERROR -1") {
		t.Fatal(d, r.Brief)
	}
	write(t, s, "events.txt", "WAR", true)
	f := read(t, s, q).Files[0]
	if f.Delta.Status != "unchanged" || !f.Held {
		t.Fatal(f)
	}
	write(t, s, "events.txt", "N example\r\n", true)
	f = read(t, s, q).Files[0]
	if f.Delta.Lines != 1 || f.Delta.Levels["WARN"] != 1 || f.Held || f.From != 3 {
		t.Fatal(f)
	}
	write(t, s, "events.txt", "", false)
	d = read(t, s, q).Files[0].Delta
	if d.Status != "reset" || d.Lines != -3 || d.Levels["WARN"] != -2 {
		t.Fatal(d)
	}
}

func TestDefaultInspectAndSeparateDeltas(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "events.txt", "INFO hi\n", false)
	q := request{Paths: []string{"events.txt"}}
	read(t, s, q)
	write(t, s, "events.txt", "ERROR stopped\n", true)
	f := read(t, s, q).Files[0]
	if f.Delta == nil || f.Delta.Lines != 1 || f.Delta.Levels["ERROR"] != 1 || f.Stats.Lines != 2 {
		t.Fatal(f)
	}
	q.Delta = true
	if read(t, s, q).Files[0].Delta.Lines != 2 {
		t.Fatal("missing baseline")
	}
	q.Pattern = `^(?P<level>[A-Z]+) (?P<msg>.*)$`
	if read(t, s, q).Files[0].Delta.Lines != 2 {
		t.Fatal("shared parser checkpoint")
	}
	q.Quick = true
	if _, err := s.run(t.Context(), q, true, false); err == nil {
		t.Fatal("quick delta")
	}
}

func TestDeltaAcrossFilesIsAtomic(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "one.txt", "INFO a\n", false)
	write(t, s, "two.txt", "INFO b\n", false)
	q := request{Paths: []string{"*.txt"}, Delta: true}
	read(t, s, q)
	write(t, s, "one.txt", "WARN a\n", true)
	write(t, s, "two.txt", "\xff\n", true)
	if _, err := s.run(t.Context(), q, true, false); err == nil {
		t.Fatal("invalid UTF-8")
	}
	write(t, s, "two.txt", "INFO b\nERROR corrected\n", false)
	f := read(t, s, q).Files[0]
	if f.File != "one.txt" || f.Delta.Levels["WARN"] != 1 {
		t.Fatal(f)
	}
}

// Delayed requests cannot move the cursor behind a completed newer one.
func TestDeltaRejectsStaleCheckpoint(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "events.txt", "INFO a\n", false)
	q := request{Paths: []string{"events.txt"}, Delta: true}
	read(t, s, q)
	write(t, s, "events.txt", "WARN b\n", true)
	r, err := s.scan(t.Context(), q, true, false)
	if err != nil {
		t.Fatal(err)
	}
	write(t, s, "events.txt", "ERROR c\n", true)
	if read(t, s, q).Files[0].Delta.Lines != 2 {
		t.Fatal("missing lines")
	}
	if err = s.commit(t.Context(), r.pending); err == nil {
		t.Fatal("stale write")
	}
	if read(t, s, q).Files[0].Delta.Lines != 0 {
		t.Fatal("cursor rewound")
	}
}
