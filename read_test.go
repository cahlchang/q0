package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fresh(t *testing.T, dir string) *store {
	t.Helper()
	s, err := newStore(dir, "", 30)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

func write(t *testing.T, s *store, name, body string, add bool) {
	t.Helper()
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if add {
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, e := os.OpenFile(filepath.Join(s.dir, name), flags, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteString(body); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
}

func read(t *testing.T, s *store, in request) result {
	t.Helper()
	out, e := s.run(t.Context(), in, in.SQL == "", false)
	if e != nil {
		t.Fatal(e)
	}
	return out
}

func rows(t *testing.T, out result, want ...[]any) {
	t.Helper()
	if !reflect.DeepEqual(out.Rows, want) {
		t.Fatalf("got %+v want %v", out, want)
	}
}

func TestDeltaAcrossRestart(t *testing.T) {
	d := t.TempDir()
	s := fresh(t, d)
	write(t, s, "a.log", "\uFEFFあ\r\nb\n\xe3\x81", false)
	q := request{Paths: []string{"a.log"}, SQL: "SELECT line,offset,text FROM logs", Changes: true}
	out := read(t, s, q)
	rows(t, out, []any{int64(1), int64(0), "あ"}, []any{int64(2), int64(8), "b"})
	if !out.Files[0].Held || !*out.Advanced {
		t.Fatal(out)
	}
	s.close()
	s = fresh(t, d)
	out = read(t, s, q)
	rows(t, out)
	if !out.Files[0].Cached || out.Files[0].Scanned != 0 {
		t.Fatal(out)
	}
	write(t, s, "a.log", "\x82\n", true)
	out = read(t, s, q)
	rows(t, out, []any{int64(3), int64(10), "あ"})
	if out.Files[0].Scanned != 4 || out.Files[0].Held {
		t.Fatal(out)
	}
	rows(t, read(t, s, q))
	q.SQL = "SELECT count(*) FROM logs"
	rows(t, read(t, s, q), []any{int64(3)})
	rows(t, read(t, s, q), []any{int64(0)})
	q.Changes = false
	rows(t, read(t, s, q), []any{int64(3)})
}

func TestTruncationAndFailureDontAdvance(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "a.txt", "A\nB\n", false)
	q := request{Paths: []string{"a.txt"}, SQL: "SELECT text FROM logs", Changes: true, MaxRows: 1}
	out := read(t, s, q)
	if *out.Advanced || !out.Truncated {
		t.Fatal(out)
	}
	q.MaxRows = 10
	q.MaxBytes = 1
	if _, e := s.run(t.Context(), q, false, false); e == nil {
		t.Fatal("large row silently lost")
	}
	q.MaxBytes = 200
	rows(t, read(t, s, q), []any{"A"}, []any{"B"})
	q.SQL += " LIMIT 1"
	if *read(t, s, q).Advanced {
		t.Fatal("advanced past partial query")
	}
	q.SQL = "SELECT text FROM logs WHERE line>0"
	write(t, s, "a.txt", "C\n\xff\n", true)
	if _, e := s.run(t.Context(), q, false, false); e == nil {
		t.Fatal("accepted invalid encoding")
	}
	write(t, s, "a.txt", "A\nB\nC\n", false)
	rows(t, read(t, s, q), []any{"A"}, []any{"B"}, []any{"C"})
}

func TestReplaceTruncateRewrite(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "a.txt", "one\ntwo\n", false)
	q := request{Paths: []string{"a.txt"}, SQL: "select text from logs", Changes: true}
	read(t, s, q)
	file := filepath.Join(s.dir, "a.txt")
	fi, _ := os.Stat(file)
	if e := os.Rename(file, file+".old"); e != nil {
		t.Fatal(e)
	}
	write(t, s, "a.txt", "six\nten\n", false)
	if e := os.Chtimes(file, fi.ModTime(), fi.ModTime()); e != nil {
		t.Fatal(e)
	}
	rows(t, read(t, s, q), []any{"six"}, []any{"ten"})
	write(t, s, "a.txt", "c\n", false)
	rows(t, read(t, s, q), []any{"c"})
	write(t, s, "a.txt", "d\ne\n", false)
	rows(t, read(t, s, q), []any{"d"}, []any{"e"})
	s.strict = true
	big := strings.Repeat("x", 24000)
	write(t, s, "a.txt", big+"\n", false)
	q.SQL = "select substr(text,13001,1) from logs"
	read(t, s, q)
	write(t, s, "a.txt", big[:13000]+"y"+big[13001:]+"\nlast\n", false)
	rows(t, read(t, s, q), []any{"y"}, []any{""})
}

func TestInspectIncrementalAndExpiry(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "a.log", "INFO hello\nERROR: UNIQUE_fixture_717\n", false)
	q := request{Paths: []string{"a.log"}}
	read(t, s, q)
	cached := read(t, s, q).Files[0]
	if !cached.Cached || cached.Scanned != 0 || cached.Stats.Lines != 2 {
		t.Fatal(cached)
	}
	write(t, s, "a.log", "WARN now\n", true)
	f := read(t, s, q).Files[0]
	if f.Scanned != 9 || f.Stats.Levels["WARN"] != 1 || f.Stats.Lines != 3 {
		t.Fatal(f, f.Stats)
	}
	write(t, s, "a.log", "ERR", true)
	if !read(t, s, q).Files[0].Stats.Partial {
		t.Fatal("missing partial")
	}
	write(t, s, "a.log", "OR!\n", true)
	if got := read(t, s, q).Files[0].Stats; got.Lines != 4 || got.Levels["ERROR"] != 2 {
		t.Fatal(got)
	}
	if _, e := s.db.Exec("UPDATE cache SET seen=0"); e != nil {
		t.Fatal(e)
	}
	if e := s.prune(t.Context()); e != nil {
		t.Fatal(e)
	}
	var n int
	if e := s.db.QueryRow("SELECT count(*) FROM cache").Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
	if f = read(t, s, q).Files[0]; f.Cached || f.Scanned != f.Size {
		t.Fatal(f)
	}
	b, e := os.ReadFile(filepath.Join(s.state, "state.sqlite3"))
	if e != nil || bytes.Contains(b, []byte("UNIQUE_fixture_717")) {
		t.Fatal("raw contents leaked to state", e)
	}
}

func TestFormats(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "a.log", "{\"level\":\"WARNING\",\"n\":3,\"msg\":\"hi\"}\nbroken\n", false)
	write(t, s, "b.log", "{\"level\":\"ERROR\",\"n\":5}\n", false)
	write(t, s, "c.log", "2026-01-10 00:10:03 INFO launch\n", false)
	read(t, s, request{Paths: []string{"a.log"}})
	if f := read(t, s, request{Paths: []string{"b.log"}}).Files[0]; !f.Reused || f.Format != "jsonl" {
		t.Fatal(f)
	}
	if f := read(t, s, request{Paths: []string{"c.log"}}).Files[0]; f.Reused || f.Format != "text" {
		t.Fatal(f)
	}
	q := request{Paths: []string{"*.log", "b.log"}, SQL: "SELECT level, sum(fields->>'n') FROM logs WHERE issue IS NULL AND format='jsonl' GROUP BY level ORDER BY level"}
	rows(t, read(t, s, q), []any{"ERROR", int64(5)}, []any{"WARN", int64(3)})
	q.SQL = "SELECT file, line, issue, text FROM logs WHERE issue IS NOT NULL"
	rows(t, read(t, s, q), []any{"a.log", int64(2), "invalid JSON", "broken"})
	q.SQL = "SELECT ts FROM logs WHERE text REGEXP 'launch$'"
	rows(t, read(t, s, q), []any{"2026-01-10 00:10:03"})
	write(t, s, "d.csv", "level,msg,tag\nWARN,\"a,b\",one\n", false)
	write(t, s, "e.tsv", "level\tmsg\ttag\r\nINFO\tok\ttwo\r\n", false)
	write(t, s, "f.txt", "level=ERROR msg=\"oops now\" tag=three\n", false)
	q = request{Paths: []string{"d.csv", "e.tsv", "f.txt"}}
	read(t, s, q)
	q.SQL = "SELECT format,level,message,fields->>'tag' FROM logs WHERE issue IS NULL ORDER BY file"
	rows(t, read(t, s, q), []any{"csv", "WARN", "a,b", "one"}, []any{"tsv", "INFO", "ok", "two"}, []any{"logfmt", "ERROR", "oops now", "three"})
	q = request{Paths: []string{"c.log"}, SQL: "select level,fields->>'label' from logs", Pattern: `(?P<level>INFO) (?P<label>.*)$`}
	rows(t, read(t, s, q), []any{"INFO", "launch"})
	q.Pattern = "no capture"
	if _, e := s.run(t.Context(), q, false, false); e == nil {
		t.Fatal("accepted regex with no columns")
	}
}

func TestQuickAndNestedFields(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "a.csv", "tag,level,msg\ncart,WARN,done\n", false)
	q := request{Paths: []string{"a.csv"}, Quick: true}
	f := read(t, s, q).Files[0]
	if !reflect.DeepEqual(f.Fields, []string{"tag", "level", "msg"}) || f.Scanned != 0 || f.Stats != nil {
		t.Fatal(f)
	}
	if _, err := s.run(t.Context(), q, true, true); err == nil {
		t.Fatal("summary on partial sample")
	}
	q.Quick = false
	q.SQL = "select level,message,fields->>'tag' from logs where issue is null"
	rows(t, read(t, s, q), []any{"WARN", "done", "cart"})
	write(t, s, "a.jsonl", "{\"values\":[3,4]}\n", false)
	q.Paths = []string{"a.jsonl"}
	q.SQL = "SELECT SUM(j.value) FROM logs, json_each(fields,'$.values') AS j"
	rows(t, read(t, s, q), []any{int64(7)})
}

func TestSparseSeek(t *testing.T) {
	s := fresh(t, t.TempDir())
	line := "あ" + strings.Repeat("y", 60) + "\n"
	write(t, s, "big.log", strings.Repeat(line, 80000), false)
	q := request{Paths: []string{"big.log"}, SQL: "select count(*) from logs"}
	if f := read(t, s, q).Files[0]; f.Points != 0 {
		t.Fatal(f)
	}
	if f := read(t, s, q).Files[0]; f.Points == 0 || f.Points > maxPoints {
		t.Fatal(f)
	}
	q.SQL = "select line,offset,substr(text,1,1) from logs where line between 79997 and 79998"
	out := read(t, s, q)
	rows(t, out, []any{int64(79997), int64(79996 * 64), "あ"}, []any{int64(79998), int64(79997 * 64), "あ"})
	f := out.Files[0]
	if f.Seek == 0 || f.Scanned > blockSize+128 {
		t.Fatal(f)
	}
	t.Logf("size=%d anchors=%d line-range scanned=%d", f.Size, f.Points, f.Scanned)
}

func TestReadOnlyAndAtomic(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "a.txt", "start\n", false)
	for _, sql := range []string{"DELETE FROM logs", "PRAGMA user_version=42", "ATTACH ':memory:' AS x", "SELECT * FROM cache", "SELECT * FROM sqlite_master", "SELECT 1; SELECT 2", "SELECT load_extension('disabled')", "SELECT ?", "SELECT 1\x00"} {
		if _, e := s.run(t.Context(), request{Paths: []string{"a.txt"}, SQL: sql}, false, false); e == nil {
			t.Errorf("accepted %s", sql)
		}
	}
	for _, p := range []string{"../other.log", s.dir, ".logsql/state.sqlite3", "../*.txt"} {
		if _, e := s.run(t.Context(), request{Paths: []string{p}}, true, false); e == nil {
			t.Errorf("read %q", p)
		}
	}
	f, e := s.open(t.Context(), "a.txt", "", "", nil, false, map[string]string{})
	if e != nil {
		t.Fatal(e)
	}
	defer f.f.Close()
	write(t, s, "a.txt", "new\n", true)
	if f.confirm(s) == nil {
		t.Fatal("file changed while reading")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	if _, e := s.run(ctx, request{Paths: []string{"a.txt"}}, true, false); e == nil {
		t.Fatal("ignored cancellation")
	}
	if e = s.commit(t.Context(), []change{{key: "a", value: 1}, {key: "b", value: 2, previous: []byte("old"), check: true}}); e == nil {
		t.Fatal("missed race")
	}
	var v int
	if raw, e := s.get(t.Context(), "a", &v); e != nil || raw != nil {
		t.Fatal("partial commit", e)
	}
}
