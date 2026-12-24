package main

import (
	"testing"
)

func TestShortSearch(t *testing.T) {
	s := fresh(t, t.TempDir())
	const name = "report.out"
	write(t, s, name, "INFO init\nError a.b\nWARN O'Brien\nERROR axb\n", false)
	cases := []struct {
		flags searchFlags
		args  []string
		want  [][]any
	}{
		{searchFlags{}, []string{"^E(RROR|rror)", name}, [][]any{{name, int64(2), "Error a.b"}, {name, int64(4), "ERROR axb"}}},
		{searchFlags{literal: true}, []string{"O'Brien", name}, [][]any{{name, int64(3), "WARN O'Brien"}}},
		{searchFlags{literal: true, fold: true}, []string{"A.B", name}, [][]any{{name, int64(2), "Error a.b"}}},
		{searchFlags{lines: "3:3"}, []string{name}, [][]any{{name, int64(3), "WARN O'Brien"}}},
		{searchFlags{count: true, fold: true}, []string{"error", name}, [][]any{{int64(2)}}},
		{searchFlags{literal: true}, []string{"x') OR 1=1 --", name}, nil},
		{searchFlags{}, []string{"' OR 1=1 --", name}, nil},
	}
	for _, tc := range cases {
		q := request{Paths: tc.args}
		if err := tc.flags.prepare(&q); err != nil {
			t.Fatal(err)
		}
		rows(t, read(t, s, q), tc.want...)
	}
}

func TestShortSearchRejectsBadInput(t *testing.T) {
	for _, r := range []string{"3:1", "0:1", "1:4; select 1", "2:", "x", "-5:-3"} {
		if (searchFlags{lines: r}).prepare(&request{Paths: []string{"a"}}) == nil {
			t.Fatal(r)
		}
	}
	for _, pattern := range []string{"", "a\x00b", "["} {
		if (searchFlags{}).prepare(&request{Paths: []string{pattern, "a"}}) == nil {
			t.Fatal(pattern)
		}
	}
	if (searchFlags{}).prepare(&request{Paths: []string{"no-file"}}) == nil {
		t.Fatal("missing file")
	}
}
