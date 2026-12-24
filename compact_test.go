package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func render(t *testing.T, s *store, in request, inspect bool) string {
	t.Helper()
	r, _, err := s.reply(t.Context(), in, inspect, false)
	if err != nil {
		t.Fatal(err)
	}
	return r.Content[0].(*mcp.TextContent).Text
}

func TestCompactResponse(t *testing.T) {
	s := fresh(t, t.TempDir())
	write(t, s, "file.log", "ERROR timeout\nERROR timeout\n", false)
	q := request{Paths: []string{"file.log"}, SQL: `SELECT 'NULL',NULL,'',7,char(10),x'00' FROM logs LIMIT 1`}
	if got := render(t, s, q, false); got != "\"NULL\"\tnull\t\"\"\t7\t\"\\n\"\tbase64(AA==)" {
		t.Fatal(got)
	}
	q.SQL = "SELECT count(*) FROM logs"
	if got := render(t, s, q, false); got != "2" {
		t.Fatal(got)
	}
	q.Full = true
	var full result
	if err := json.Unmarshal([]byte(render(t, s, q, false)), &full); err != nil || len(full.Rows) != 1 || len(full.Files) != 1 {
		t.Fatal(full, err)
	}
	q.Full = false
	q.SQL = "SELECT file,line,text FROM logs"
	r := read(t, s, q)
	if got := compact(r, q, false, true, ""); got != "1:ERROR timeout\n2:ERROR timeout" {
		t.Fatal(got)
	}
	q.Changes, q.MaxRows = true, 1
	if got := render(t, s, q, false); !strings.Contains(got, "truncated\ncheckpoint_committed=false") {
		t.Fatal(got)
	}
	q.MaxRows = 10
	if got := render(t, s, q, false); !strings.Contains(got, "checkpoint_committed=true") || strings.Count(got, "ERROR timeout") != 2 {
		t.Fatal(got)
	}
	q.Changes = false
	q.SQL += " WHERE 0"
	if got := render(t, s, q, false); got != "no rows" {
		t.Fatal(got)
	}
	q = request{Paths: q.Paths}
	short := render(t, s, q, true)
	q.Detail = true
	detail := render(t, s, q, true)
	if !strings.Contains(short, "2 lines ERROR 2") || strings.Contains(short, "bytes") || !strings.Contains(detail, "lines 1-2") || !strings.Contains(detail, "shape ") {
		t.Fatal(short, detail)
	}
	q.Detail, q.Delta = false, true
	_ = render(t, s, q, true)
	if got := render(t, s, q, true); got != "unchanged" {
		t.Fatal(got)
	}
	write(t, s, "file.log", "ERROR partial", true)
	for i := 0; i < 2; i++ {
		if got := render(t, s, q, true); !strings.Contains(got, "partial_line_pending") {
			t.Fatal(got)
		}
	}
	write(t, s, "file.log", "\n", true)
	if got := render(t, s, q, true); !strings.Contains(got, "appended 1 line ERROR 1") || strings.Contains(got, "pending") {
		t.Fatal(got)
	}
	r = result{Summary: &summary{Model: "test", Text: "集計。追記。手順。"}}
	if got := compact(r, q, true, false, "embedded"); got != "手順。" {
		t.Fatal(got)
	}
	if got := compact(r, q, true, false, "external"); got != "test 集計。追記。手順。" {
		t.Fatal(got)
	}
}

func TestExplicitFilters(t *testing.T) {
	s := fresh(t, t.TempDir())
	s.model = provider{name: "off"}
	write(t, s, "events.txt", "ERROR timeout\nINFO no ERROR\nWARN timeout setting\n[ERR] timeout retry\nERRORless\nno ERROR\n12:34:56 ERROR: O'Brien\n[ERROR]disabled\n", false)
	write(t, s, "events.jsonl", `{"level":"ERROR","msg":"timeout"}
{"msg":"ERROR"}
{"level":"ERROR","severity":"INFO"}
{"level":"ERROR","le\u0076el":"ERROR"}
{"level":"INFO","msg":"ERROR"}
{"log.level":"ERR"}
{"level":"ERROR"
{"level":null,"severity":"error"}
`, false)
	write(t, s, "events.kv", `level=ok msg="ERROR"
level=ERROR msg="failed"
level=INFO level=error
msg="no level=ERROR"
level=ERROR msg="bad
level="err" msg="timeout"
`, false)
	write(t, s, "events.csv", "level,msg\nINFO,ERROR\nERROR,fail\nWARN,no\n", false)
	tests := []struct {
		name, filter string
		want         []int64
	}{
		{"events.txt", "level=ERROR", []int64{1, 4, 7}},
		{"events.txt", "レベルがERRORの行", []int64{1, 4, 7}},
		{"events.txt", "ERRORレベルで「timeout」を含む行", []int64{1, 4}},
		{"events.txt", "ERRORレベルで「timeout」を含まない行", []int64{7}},
		{"events.txt", "「timeout」を含み、「retry」を含まない行", []int64{1, 3}},
		{"events.txt", `contains "O'Brien"`, []int64{7}},
		{"events.txt", `excludes "timeout"`, []int64{2, 5, 6, 7, 8}},
		{"events.txt", "「' OR 1=1 --」を含む行", nil},
		{"events.jsonl", "level=ERROR", []int64{1, 6}},
		{"events.kv", "level=ERROR", []int64{2, 6}},
		{"events.csv", "level=ERROR", []int64{3}},
	}
	for _, tt := range tests {
		q := request{Paths: []string{tt.name}, Filter: tt.filter}
		r, err := s.run(t.Context(), q, false, false)
		if err != nil || r.Filter == nil || r.Filter.Pending {
			t.Fatalf("%s: %v %+v", tt.filter, err, r.Filter)
		}
		var got []int64
		for _, row := range r.Rows {
			got = append(got, row[1].(int64))
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s %s got %v, want %v", tt.name, tt.filter, got, tt.want)
		}
	}
	for _, q := range []request{
		{Filter: "ERROR以外"}, {Filter: "level=ERROR or WARN"}, {Filter: "レベルがERRORの行を除く"},
		{Filter: "「x」を含む行とそれ以外"}, {Filter: "  "}, {Filter: "contains \"bad\x00\""},
		{Filter: "level=ERROR", SQL: "SELECT * FROM logs"}, {Review: true},
	} {
		q.Paths = []string{"events.txt"}
		if _, err := s.run(t.Context(), q, false, false); err == nil {
			t.Errorf("accepted %+v", q)
		}
	}
}

func TestCandidateIsolation(t *testing.T) {
	t.Setenv("Q0_MODEL_HOME", t.TempDir())
	s := fresh(t, t.TempDir())
	s.model = provider{name: "embedded"}
	write(t, s, "file.txt", "ERROR timeout\nINFO timeout setting changed\nWARN late\n", false)
	q := request{Paths: []string{"file.txt"}, Filter: "タイムアウト関連"}
	key := "terms:" + digest(s.dir, weightsHash, "terms-v1", q.Filter)
	if err := s.commit(t.Context(), []change{{key: key, value: `["timeout","timed out","TIMEOUT"]`}}); err != nil {
		t.Fatal(err)
	}
	short := render(t, s, q, false)
	if !strings.Contains(short, "unverified terms timeout | timed out\n2 candidates") || strings.Contains(short, "setting") {
		t.Fatal(short)
	}
	for _, review := range []bool{false, true} {
		q.Full, q.Review = true, review
		var r result
		if err := json.Unmarshal([]byte(render(t, s, q, false)), &r); err != nil || r.Filter == nil || !r.Filter.Pending || r.Rows != nil || r.Advanced != nil {
			t.Fatal(err, r)
		}
		if review {
			if len(r.Filter.Candidates) != 2 || r.Filter.Count != nil {
				t.Fatal(r.Filter)
			}
		} else if len(r.Filter.Candidates) != 0 || r.Filter.Count == nil || *r.Filter.Count != 2 {
			t.Fatal(r.Filter)
		}
	}
	q.Full = false
	if got := render(t, s, q, false); !strings.Contains(got, "\n?1:ERROR timeout\n?2:INFO timeout setting changed") {
		t.Fatal(got)
	}
	q.MaxRows = 1
	if got := render(t, s, q, false); !strings.HasPrefix(got, "truncated\nunverified") || strings.Contains(got, "?2:") {
		t.Fatal(got)
	}
	q.Changes = true
	if _, err := s.run(t.Context(), q, false, false); err == nil {
		t.Fatal("checkpoint for suggestions")
	}
	q.Changes, q.Infer = false, true
	if _, err := s.run(t.Context(), q, false, false); err == nil {
		t.Fatal("inference for suggestions")
	}
	q.Infer, q.Review = false, false
	write(t, s, "empty.log", "ok\n", false)
	q.Paths = []string{"empty.log"}
	if got := render(t, s, q, false); !strings.Contains(got, "0 candidates") || !strings.Contains(got, "unverified") {
		t.Fatal(got)
	}
	for _, raw := range []string{`[]`, `["","x","y"]`, `["x","--","b"]`, `["a","b","' OR 1=1"]`, `["a","b","c"] text`, `null`} {
		if _, err := parseTerms(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
