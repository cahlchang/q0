package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func containsAll(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Fatalf("missing %q in %q", w, got)
		}
	}
}

func TestDeliveredRanges(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "x", "alpha\nbeta\ngamma\ndelta\n", false)
	q := request{Paths: []string{"x"}, Session: "a", Lines: "1:2"}
	read := func() string { return render(t, s, q, false) }
	containsAll(t, read(), "1:alpha", "2:beta")
	if got := read(); got != "seen 1-2" {
		t.Fatal(got)
	}
	q.Lines = "2:4"
	got := read()
	containsAll(t, got, "seen 2", "3:gamma", "4:delta")
	if strings.Contains(got, "beta") {
		t.Fatal(got)
	}
	q.Lines = "1:4"
	if got := read(); got != "seen 1-4" {
		t.Fatal(got)
	}
	q.Full = true
	var r result
	if err := json.Unmarshal([]byte(read()), &r); err != nil || len(r.Rows) != 4 {
		t.Fatal(err, r)
	}
	q.Full = false
	q.Session = "b"
	containsAll(t, read(), "alpha", "delta")
	q.Session = "a"
	q.Again = true
	containsAll(t, read(), "alpha", "delta")
	q.Again = false
	q.Lines = ""
	q.SQL = "SELECT count(*) FROM logs"
	if got := read(); got != "4" {
		t.Fatal(got)
	}
	q.SQL = ""
	q.Lines = "1:5"
	write(t, s, "x", "alpha\n", true)
	if got := read(); got != "seen 1-4\n5:alpha" {
		t.Fatal(got)
	}
	if _, e := s.db.Exec("UPDATE cache SET seen=0 WHERE k LIKE 'seen:%'"); e != nil {
		t.Fatal(e)
	}
	containsAll(t, read(), "1:alpha", "5:alpha")
	q.Session = ""
	containsAll(t, read(), "1:alpha", "5:alpha")
}

func TestNoLostOutput(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "x", "a\nb\nc\n", false)
	q := request{Paths: []string{"x"}, Session: "s", Lines: "1:3", MaxRows: 1}
	containsAll(t, render(t, s, q, false), "truncated")
	q.MaxRows = 0
	q.MaxBytes = 1
	if _, e := s.run(t.Context(), q, false, false); e == nil {
		t.Fatal("byte overflow")
	}
	q.MaxBytes = 0
	r, err := s.run(t.Context(), q, false, false)
	if err != nil || len(r.Rows) != 3 {
		t.Fatal(err, r)
	}
	q.Lines = "2:2"
	containsAll(t, render(t, s, q, false), "2:b")
	if err := s.delivered(t.Context(), r); err == nil {
		t.Fatal("stale delivery overwrote newer state")
	}
	q.Lines = "1:3"
	containsAll(t, render(t, s, q, false), "1:a", "seen 2", "3:c")
}

func TestSameMetadataAndPartial(t *testing.T) {
	s := fresh(t, t.TempDir())
	q := request{Session: "s", Paths: []string{"x"}, Lines: "1:1"}
	write(t, s, "x", "OK   \n", false)
	file := filepath.Join(s.dir, "x")
	fi, e := os.Stat(file)
	if e != nil {
		t.Fatal(e)
	}
	containsAll(t, render(t, s, q, false), "OK")
	write(t, s, "x", "ERROR\n", false)
	if e := os.Chtimes(file, fi.ModTime(), fi.ModTime()); e != nil {
		t.Fatal(e)
	}
	containsAll(t, render(t, s, q, false), "1:ERROR")
	write(t, s, "x", "ER", false)
	containsAll(t, render(t, s, q, false), "1:ER")
	write(t, s, "x", "ROR\n", true)
	containsAll(t, render(t, s, q, false), "1:ERROR")
	q.Lines = ""
	q.Filter = "level=ERROR"
	containsAll(t, render(t, s, q, false), "seen 1")
	q.Changes = true
	containsAll(t, render(t, s, q, false), "1:ERROR")
}

func TestBoundedReadRanges(t *testing.T) {
	var v readView
	for i := int64(1); i < maxRanges*2; i += 2 {
		v.add(i, i)
	}
	if v.mark.Ranges.covers(1, 3) || v.mark.Ranges.covers(2, 2) {
		t.Fatal("gap marked delivered")
	}
	v.add(2, 2)
	if !v.mark.Ranges.covers(1, 3) {
		t.Fatal("adjacent spans not merged")
	}
	v.prior = intervals{{1, 9999}}
	for i := int64(1); i <= 9999; i += 2 {
		v.hide(i, i)
	}
	if len(v.omitted) > maxRanges || v.omitted.covers(2, 2) {
		t.Fatal("unbounded ranges")
	}
}

func TestWatchOrdersAndReplay(t *testing.T) {
	s := fresh(t, t.TempDir())
	q := request{Session: "w", Paths: []string{"x.log"}, Watch: true}
	read := func() string { return render(t, s, q, false) }
	write(t, s, "x.log", "INFO ok\nERROR broken\nno errors, failed earlier\nWARN disk\nER", false)
	first := read()
	containsAll(t, first, "initial 4 lines", "errors 1 last=2", "warnings 1 last=4", "hints? 1 last=3", "partial_line_pending")
	if strings.Contains(first, "broken") {
		t.Fatal(first)
	}
	containsAll(t, read(), "unchanged", "partial_line_pending")
	write(t, s, "x.log", "ROR broken\nERROR broken\n", true)
	containsAll(t, read(), "appended 2 lines", "errors 2 last=6")
	if got := read(); got != "unchanged" {
		t.Fatal(got)
	}
	q.Session = "other"
	containsAll(t, read(), "initial 6 lines", "errors 3 last=6")
	q.Session = "w"
	q.Again = true
	containsAll(t, read(), "reset 6 lines", "errors 3 last=6")
	q.Again = false
	write(t, s, "x.log", "ERROR changed\n", false)
	containsAll(t, read(), "reset", "errors 1 last=1")
	q.Watch = false
	q.Lines = "1:1"
	containsAll(t, read(), "1:ERROR changed")
}

func TestWatchKeepsAllFilesOnFailure(t *testing.T) {
	s := fresh(t, t.TempDir())
	q := request{Paths: []string{"a", "b"}, Watch: true, MaxRows: 1, Session: "a"}
	for _, p := range q.Paths {
		write(t, s, p, "ERROR test\n", false)
	}
	if _, e := s.run(t.Context(), q, false, false); e == nil {
		t.Fatal("incomplete watch")
	}
	q.MaxRows = 3
	if _, e := s.run(t.Context(), q, false, false); e != nil {
		t.Fatal(e)
	}
	if got := render(t, s, q, false); strings.Count(got, "initial") != 2 {
		t.Fatal(got)
	}
	if got := render(t, s, q, false); strings.Count(got, "unchanged") != 2 {
		t.Fatal(got)
	}
}

func TestWatchFormatAndBoundaries(t *testing.T) {
	s := fresh(t, t.TempDir())
	q := request{Session: "s", Paths: []string{"small.csv"}, Watch: true}
	read := func() string { return render(t, s, q, false) }
	write(t, s, "small.csv", "", false)
	containsAll(t, read(), "initial", "0 lines")
	write(t, s, "small.csv", "level,message\nERROR,oops\nWARN,late\n", false)
	containsAll(t, read(), "errors 1 last=2", "warnings 1 last=3")
	q.Again = true
	containsAll(t, read(), "errors 1 last=2", "warnings 1 last=3")
	q.Again = false
	q.Paths = []string{"notes.log"}
	write(t, s, "notes.log", "ER", false)
	containsAll(t, read(), "initial", "partial_line_pending")
	write(t, s, "notes.log", "ROR fail\n", true)
	containsAll(t, read(), "errors 1 last=1")
	write(t, s, "notes.log", "ERROR step=15\nWARN step=16\n", false)
	got := read()
	if strings.Contains(got, "errors ") || strings.Contains(got, "warnings ") {
		t.Fatal(got)
	}
	containsAll(t, got, "hints? 2 last=2")
}

func TestReadScopesAndOriginals(t *testing.T) {
	t.Setenv("CODEX_THREAD_ID", "thread")
	t.Setenv("Q0_SESSION", "task")
	if defaultSession() != "task" {
		t.Fatal("explicit session should win")
	}
	a := fresh(t, t.TempDir())
	b, e := newStore(t.TempDir(), a.state, 30)
	if e != nil {
		t.Fatal(e)
	}
	defer b.close()
	q := request{Paths: []string{"f"}, Lines: "1:1", Session: "s"}
	for _, s := range []*store{a, b} {
		write(t, s, "f", "unique-raw-body\n", false)
		containsAll(t, render(t, s, q, false), "unique-raw-body")
		containsAll(t, render(t, s, q, false), "seen 1")
	}
	var count int
	if e := a.db.QueryRow("SELECT count(*) FROM cache WHERE k LIKE 'seen:%' AND instr(body, 'unique-raw-body')=0").Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
}

func TestSourceGo(t *testing.T) {
	s := fresh(t, t.TempDir())
	q := request{Session: "s", Paths: []string{"*.go"}, Symbol: "calc", MaxRows: 1}
	write(t, s, "a.go", "package p\n// calc comment\nfunc calc() int { return helper(limit) }\nfunc unrelated() {}\n", false)
	write(t, s, "b.go", "package p\nconst limit = 5\nfunc helper(x int) int { return twice(x) }\nfunc twice(x int) int { return 2*x }\n", false)
	read := func() string { return render(t, s, q, false) }
	containsAll(t, read(), "truncated", "omitted")
	q.MaxRows = 0
	got := read()
	containsAll(t, got, "// calc comment", "func calc", "func helper", "const limit")
	if strings.Contains(got, "func twice") || strings.Contains(got, "unrelated") {
		t.Fatal(got)
	}
	if got := read(); got != "seen calc +2 refs" {
		t.Fatal(got)
	}
	q.Again = true
	containsAll(t, read(), "func calc", "func helper")
	q.Again = false
	write(t, s, "b.go", "package p\nconst limit = 8\nfunc helper(x int) int { return x }\n", false)
	containsAll(t, read(), "limit = 8", "return x")
	write(t, s, "c.go", "package p\nfunc calc() {}\n", false)
	if _, e := s.run(t.Context(), q, false, false); e == nil {
		t.Fatal("ambiguous name")
	}
}

func TestSourcePython(t *testing.T) {
	name := "python3"
	if runtime.GOOS == "windows" {
		name = "python.exe"
	}
	if _, e := exec.LookPath(name); e != nil {
		t.Skip("needs local Python")
	}
	s := fresh(t, t.TempDir())
	q := request{Session: "s", Paths: []string{"*.py"}, Symbol: "step"}
	write(t, s, "main.py", "raise Exception('must never run')\nfrom ops import plus as inc\n@profile\ndef step(x):\n    return inc(x)\n", false)
	write(t, s, "ops.py", "def plus(x):\n    return x+1\n\ndef unused(): pass\n", false)
	got := render(t, s, q, false)
	containsAll(t, got, "@profile", "def step", "def plus", "return x+1")
	if strings.Contains(got, "unused") || strings.Contains(got, "raise") {
		t.Fatal(got)
	}
	t.Setenv("PATH", t.TempDir())
	containsAll(t, render(t, s, q, false), "seen step +1 refs")
	q.Again = true
	if _, e := s.run(t.Context(), q, false, false); e == nil {
		t.Fatal("missing interpreter must be explicit")
	}
}
