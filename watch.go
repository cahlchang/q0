package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Count over the original files using the standard virtual table. Keep
// uncertain text matches separate from explicit severities. Never expose
// message bodies automatically or checkpoint an incomplete aggregate.
// Aggregate a file at a time. OFFSET keeps the classifier as a streaming
// subquery, without a temp table or a GROUP BY sorter for the entire log.
const watchSQL = `WITH classified AS (
 SELECT file,line,CASE
 WHEN issue IS NOT NULL AND issue <> 'header' THEN 1
 WHEN issue='header' THEN 0
 WHEN level IN ('ERROR','FATAL','CRITICAL','PANIC') THEN 2
 WHEN level='WARN' THEN 3
 WHEN text REGEXP '(?i)\b(error|err|warn|warning|panic|fatal|critical|failed|failure|traceback|[a-z]*exception|[a-z]+error)\b' THEN 4
 ELSE 0 END AS k FROM logs LIMIT -1 OFFSET 0)
 SELECT file,count(*),
 count(*) FILTER (WHERE k=2),max(line) FILTER (WHERE k=2),
 count(*) FILTER (WHERE k=3),max(line) FILTER (WHERE k=3),
 count(*) FILTER (WHERE k=1),max(line) FILTER (WHERE k=1),
 count(*) FILTER (WHERE k=4),max(line) FILTER (WHERE k=4)
 FROM classified`

func (t *table) watchQuery(in request, out *result) error {
	if len(t.files) > in.MaxRows {
		return errors.New("too many watch files; increase max_rows, checkpoint unchanged")
	}
	for _, a := range t.files {
		if a.skipped {
			continue
		}
		one := table{ctx: t.ctx, mcpMode: t.mcpMode, strictLevel: true, files: []*source{a}}
		var part result
		if err := one.query(in, &part); err != nil {
			return err
		}
		if part.Truncated || len(part.Rows) != 1 {
			return errors.New("incomplete watch; checkpoint unchanged")
		}
		if part.Rows[0][1] != int64(0) {
			out.Rows = append(out.Rows, part.Rows[0])
		}
	}
	return nil
}

type watchStats struct {
	Status      string `json:"status"`
	Lines       int64  `json:"lines"`
	Errors      int64  `json:"errors,omitempty"`
	LastError   int64  `json:"last_error,omitempty"`
	Warnings    int64  `json:"warnings,omitempty"`
	LastWarning int64  `json:"last_warning,omitempty"`
	Issues      int64  `json:"issues,omitempty"`
	LastIssue   int64  `json:"last_issue,omitempty"`
	Hints       int64  `json:"hints,omitempty"`
	LastHint    int64  `json:"last_hint,omitempty"`
}

func makeWatch(r *result, files []*source, budget int) error {
	if r.Truncated {
		return errors.New("watch truncated; increase max_rows or max_bytes, checkpoint unchanged")
	}
	byPath := map[string]*source{}
	for _, a := range files {
		if !a.done && !a.skipped {
			return errors.New("incomplete watch; checkpoint unchanged")
		}
		a.watch = &watchStats{Status: "unchanged"}
		if a.oldCursor == nil {
			a.watch.Status = "initial"
		} else if a.reset {
			a.watch.Status = "reset"
		}
		byPath[a.path] = a
	}
	for _, row := range r.Rows {
		a := byPath[row[0].(string)]
		w := a.watch
		if w.Status == "unchanged" {
			w.Status = "appended"
		}
		w.Lines = row[1].(int64)
		w.Errors = row[2].(int64)
		w.LastError, _ = row[3].(int64)
		w.Warnings = row[4].(int64)
		w.LastWarning, _ = row[5].(int64)
		w.Issues = row[6].(int64)
		w.LastIssue, _ = row[7].(int64)
		w.Hints = row[8].(int64)
		w.LastHint, _ = row[9].(int64)
	}
	for _, a := range files {
		b, err := json.Marshal(a.watch)
		if err != nil {
			return err
		}
		budget -= len(b) + len(a.path)
		if budget < 0 {
			return errors.New("watch too large; increase max_bytes, checkpoint unchanged")
		}
	}
	r.Rows = nil
	r.Columns = nil
	return nil
}

func renderWatch(r result) string {
	var out []string
	for _, f := range r.Files {
		w := f.Watch
		parts := []string{}
		if len(r.Files) > 1 {
			parts = append(parts, strconv.Quote(f.File))
		}
		parts = append(parts, w.Status)
		if w.Lines != 0 || w.Status != "unchanged" {
			parts = append(parts, countsText(tally{Lines: w.Lines}, false))
		}
		for _, g := range []struct {
			label       string
			count, last int64
		}{
			{"errors", w.Errors, w.LastError}, {"warnings", w.Warnings, w.LastWarning},
			{"issues", w.Issues, w.LastIssue}, {"hints?", w.Hints, w.LastHint},
		} {
			if g.count > 0 {
				parts = append(parts, fmt.Sprintf("%s %d last=%d", g.label, g.count, g.last))
			}
		}
		if f.Held {
			parts = append(parts, "partial_line_pending")
		}
		if f.Rule != nil && f.Rule.Review {
			parts = append(parts, "parser.needs_review")
		}
		out = append(out, strings.Join(parts, " "))
	}
	return strings.Join(out, "\n")
}
