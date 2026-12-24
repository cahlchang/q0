package main

import (
	"errors"
	"flag"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	sqlite "github.com/ncruces/go-sqlite3"
)

const usage = `q0 [-i] [-F] [-c] [--] PATTERN FILE...
q0 -r FIRST:LAST FILE...
q0 watch FILE... (counts and last anomaly lines since last check)
q0 source NAME FILE... (Go or Python definition and direct dependencies)
use -again to repeat lines in a session
q0 inspect [-delta] [-summary] [-detail] FILE...
q0 query (-sql SELECT | -filter CONDITION [-review]) FILE...
q0 mcp -root DIR
use -full for v1 JSON
q0 model status|fetch|use FILE.gguf|use default`

type searchFlags struct {
	literal, fold, count bool
	lines                string
}

func (s *searchFlags) flags(f *flag.FlagSet) {
	f.Usage = func() { fmt.Fprintln(f.Output(), usage); f.PrintDefaults() }
	f.BoolVar(&s.literal, "F", false, "match a literal string")
	f.BoolVar(&s.fold, "i", false, "ignore case")
	f.BoolVar(&s.count, "c", false, "return the total number of matching lines")
	f.StringVar(&s.lines, "r", "", "inclusive line range FIRST:LAST")
}

// Compile only a fixed SELECT. A search term is a quoted value, never SQL.
func (s searchFlags) prepare(q *request) error {
	q.lineRows = !s.count
	selectSQL := "SELECT file,line,text FROM logs WHERE "
	if s.count {
		selectSQL = "SELECT count(*) FROM logs WHERE "
	}
	if s.lines != "" {
		lo, hi, ok := strings.Cut(s.lines, ":")
		first, e1 := strconv.ParseInt(lo, 10, 64)
		last, e2 := strconv.ParseInt(hi, 10, 64)
		if !ok || e1 != nil || e2 != nil || first < 1 || last < first || s.fold || s.literal || len(q.Paths) == 0 {
			return errors.New("use -r FIRST:LAST FILE, with 1 <= FIRST <= LAST, without -i or -F")
		}
		q.SQL = selectSQL + fmt.Sprintf("line BETWEEN %d AND %d", first, last)
		q.span = interval{first, last}
		return nil
	}
	if len(q.Paths) < 2 || q.Paths[0] == "" || strings.ContainsRune(q.Paths[0], 0) {
		return errors.New(usage)
	}
	pattern := q.Paths[0]
	q.Paths = q.Paths[1:]
	if s.literal && !s.fold {
		q.SQL = selectSQL + "instr(text," + sqlite.Quote(pattern) + ")>0"
		return nil
	}
	if s.literal {
		pattern = regexp.QuoteMeta(pattern)
	}
	if s.fold {
		pattern = "(?i)" + pattern
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return err
	}
	q.SQL = selectSQL + "text REGEXP " + sqlite.Quote(pattern)
	return nil
}
