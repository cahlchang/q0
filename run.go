package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

type inspection struct {
	Session string   `json:"session,omitempty" jsonschema:"Read scope"`
	Paths   []string `json:"paths" jsonschema:"Relative paths/globs"`
	Delta   bool     `json:"delta,omitempty" jsonschema:"Since last delta, complete lines"`
	Quick   bool     `json:"quick,omitempty" jsonschema:"Sample fields only"`
	Pattern string   `json:"pattern,omitempty" jsonschema:"Go regex with named groups"`
	Infer   bool     `json:"infer,omitempty" jsonschema:"With permission: model parses masked samples"`
	Summary bool     `json:"summary,omitempty" jsonschema:"With permission: model summarizes anonymous stats"`
	Detail  bool     `json:"detail,omitempty" jsonschema:"Include fields, ranges and diagnostics"`
	Full    bool     `json:"full,omitempty" jsonschema:"Full JSON"`
}

type request struct {
	Session  string `json:"session,omitempty" jsonschema:"Read scope"`
	Again    bool   `json:"again,omitempty" jsonschema:"Replay seen lines"`
	Lines    string `json:"lines,omitempty" jsonschema:"Range FIRST:LAST"`
	Watch    bool   `json:"watch,omitempty" jsonschema:"Log counts and last anomaly lines since prior watch"`
	Symbol   string `json:"symbol,omitempty" jsonschema:"Go/Python definition and direct dependencies"`
	lineRows bool
	span     interval
	Infer    bool     `json:"infer,omitempty" jsonschema:"With permission: model parses masked samples"`
	Delta    bool     `json:"-"`
	Quick    bool     `json:"-"`
	Detail   bool     `json:"-"`
	Full     bool     `json:"full,omitempty" jsonschema:"Full JSON"`
	Paths    []string `json:"paths" jsonschema:"Relative paths/globs"`
	SQL      string   `json:"sql,omitempty" jsonschema:"SQLite SELECT"`
	Filter   string   `json:"filter,omitempty" jsonschema:"Instead of SQL: contains \"text\", level=ERROR or natural language"`
	Review   bool     `json:"review,omitempty" jsonschema:"Include unverified candidate lines"`
	Pattern  string   `json:"pattern,omitempty" jsonschema:"Go regex with named groups"`
	Changes  bool     `json:"changes,omitempty" jsonschema:"Only new complete lines for same SQL"`
	MaxRows  int      `json:"max_rows,omitempty" jsonschema:"Default 40"`
	MaxBytes int      `json:"max_bytes,omitempty" jsonschema:"Default 16384"`

	deferCheckpoint bool
}

type counts struct {
	tally
	Shape   string `json:"shape,omitempty"`
	Next    point  `json:"next"`
	Partial bool   `json:"partial,omitempty"`
}

type report struct {
	Seen    string      `json:"seen,omitempty"`
	Watch   *watchStats `json:"watch,omitempty"`
	Rule    *ruleReport `json:"parser,omitempty"`
	Delta   *difference `json:"delta,omitempty"`
	Fields  []string    `json:"field_names,omitempty"`
	File    string      `json:"file"`
	Format  string      `json:"format"`
	Size    int64       `json:"bytes"`
	Scanned int64       `json:"scanned_bytes"`
	Reused  bool        `json:"format_reused,omitempty"`
	Cached  bool        `json:"cached,omitempty"`
	Seek    int64       `json:"seek_offset,omitempty"`
	Points  int         `json:"anchors,omitempty"`
	From    int64       `json:"from_line,omitempty"`
	Held    bool        `json:"partial_line_pending,omitempty"`
	Stats   *counts     `json:"stats,omitempty"`
}
type result struct {
	deliver   []change
	Code      []definition  `json:"definitions,omitempty"`
	Filter    *filterReport `json:"filter,omitempty"`
	Brief     string        `json:"brief,omitempty"`
	pending   []change
	Files     []report `json:"files"`
	Columns   []string `json:"columns,omitempty"`
	Rows      [][]any  `json:"rows,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Advanced  *bool    `json:"checkpoint_committed,omitempty"`
	Summary   *summary `json:"summary,omitempty"`
}

// Keep the structure, never the literal contents of a sample. Only these
// structural tokens and fixed categories can enter a model request.
func shape(line string) string {
	var b strings.Builder
	var prev rune
	for _, ch := range line {
		switch {
		case ch >= '0' && ch <= '9':
			ch = '9'
		case strings.ContainsRune(" \t,:;=|./[](){}-_\"", ch):
			if ch == '\t' {
				ch = '|'
			}
		default:
			ch = 'x'
		}
		if ch != prev {
			b.WriteRune(ch)
		}
		prev = ch
		if b.Len() >= 80 {
			break
		}
	}
	return b.String()
}

func (a *source) inspect(ctx context.Context) error {
	st := a.meta.Stats
	if st == nil {
		st = &counts{Next: point{1, 0}}
		a.meta.Stats = st
	} else if st.Next.Offset == a.meta.Stamp.Size {
		a.skipped = true
		return nil
	}
	a.from = st.Next
	r := a.reader(a.from.Line)
	for {
		p, s, e := r.next(ctx)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		rec := a.parse.parse(p.Line, s)
		if st.Shape == "" {
			st.Shape = shape(s)
		}
		st.count(rec)
	}
	st.Next = r.p
	if st.Next.Offset > 0 {
		var b [1]byte
		if _, err := a.f.ReadAt(b[:], st.Next.Offset-1); err != nil {
			return err
		}
		st.Partial = b[0] != '\n'
	}
	return nil
}

func (s *store) run(ctx context.Context, in request, describe, explain bool) (result, error) {
	if s.mcpMode && (in.MaxRows > maxReplyRows || in.MaxBytes > maxReplyBytes || len(in.SQL) > maxQueryBytes) {
		return result{}, errors.New("MCP request exceeds query or response limits")
	}
	if s.model.name == "off" {
		if explain {
			return result{}, errors.New("model summaries disabled")
		}
		if in.Infer {
			return result{}, errors.New("parser inference needs an enabled provider")
		}
	}
	if in.Session == "" {
		in.Session = s.session
	}
	if strings.ContainsRune(in.Session, 0) || (in.Session != "" && strings.TrimSpace(in.Session) == "") {
		return result{}, errors.New("invalid session")
	}
	if err := prepareMode(&in, describe); err != nil {
		return result{}, err
	}
	if in.Symbol != "" {
		return s.sourceCode(ctx, in)
	}
	var filter *filterReport
	if in.Filter != "" || in.Review {
		if describe || in.SQL != "" || strings.TrimSpace(in.Filter) == "" {
			return result{}, errors.New("use filter instead of SQL; review needs a filter")
		}
		var err error
		filter, err = s.prepareFilter(ctx, &in)
		if err != nil {
			return result{}, err
		}
		in.lineRows = !filter.Pending
	}
	out, err := s.scan(ctx, in, describe, explain)
	if err != nil {
		return result{}, err
	}
	out.Filter = filter
	if filter != nil && filter.Pending {
		if filter.Reviewed {
			filter.Candidates = out.Rows
		} else {
			if len(out.Rows) != 1 || len(out.Rows[0]) != 1 {
				return result{}, errors.New("missing candidate count")
			}
			n, ok := out.Rows[0][0].(int64)
			if !ok {
				return result{}, errors.New("invalid candidate count")
			}
			filter.Count = &n
		}
		out.Rows = nil
	}
	var message string
	if in.Delta {
		out.Brief, message = deltaSummary(out.Files)
	} else if explain {
		message = prompt(out.Files)
	}
	if explain && message != "" {
		out.Summary, err = s.explain(ctx, message)
		if err != nil {
			return result{}, err
		}
	}
	if in.Delta {
		if in.deferCheckpoint {
			out.deliver = append(out.deliver, out.pending...)
		} else if err = s.commit(ctx, out.pending); err != nil {
			return result{}, err
		}
		out.pending = nil
		ok := true
		out.Advanced = &ok
	}
	return out, nil
}

func (p parser) names(sample []string) []string {
	if p.name == "text" {
		return nil
	}
	if p.header != nil {
		return p.header[:min(24, len(p.header))]
	}
	var keys []string
	for i, raw := range sample {
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(p.parse(int64(i+1), raw).fields), &fields) != nil {
			continue
		}
		for k := range fields {
			if keyName.MatchString(k) && !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
		if len(keys) >= 24 {
			break
		}
	}
	slices.Sort(keys)
	return keys[:min(24, len(keys))]
}

func (s *store) scan(ctx context.Context, in request, describe, explain bool) (result, error) {
	// A slow inference does not block unrelated ordinary queries. For
	// conflicting writers commit checks the exact prior SQLite records.
	if in.Infer {
		s.inference.Lock()
		defer s.inference.Unlock()
	} else {
		s.Lock()
		defer s.Unlock()
	}
	var out result
	if in.MaxRows == 0 {
		in.MaxRows = 40
	}
	if in.MaxBytes == 0 {
		in.MaxBytes = 16384
	}
	if in.MaxRows < 1 || in.MaxBytes < 1 {
		return out, errors.New("response limits must be positive")
	}
	if !describe && strings.TrimSpace(in.SQL) == "" {
		return out, errors.New("missing SQL")
	}
	if in.Infer && in.Pattern != "" {
		return out, errors.New("choose either infer or pattern")
	}
	if describe && in.Changes || !describe && (explain || in.Delta) || in.Quick && (!describe || explain || in.Delta || in.Infer) {
		return out, errors.New("invalid options")
	}
	re, err := compilePattern(in.Pattern)
	if err != nil {
		return out, err
	}
	names, err := s.paths(in.Paths)
	if err != nil {
		return out, err
	}
	if err = s.prune(ctx); err != nil {
		return out, err
	}
	t := &table{ctx: ctx, strictLevel: in.Filter != "" || in.Watch, mcpMode: s.mcpMode}
	defer func() {
		for _, a := range t.files {
			a.f.Close()
		}
	}()
	delta := ""
	hints := map[string]string{}
	rules := map[string]layout{}
	if in.Changes {
		delta = in.SQL
		if t.strictLevel {
			delta = "filter:v1:" + delta
		}
		if in.Session != "" {
			delta = "scoped:" + digest(in.Session, delta)
		}
	}
	for _, name := range names {
		check := s.strict || in.tracking() || in.Watch || (in.Session != "" && (in.Changes || in.Delta))
		a, e := s.openVerified(ctx, name, in.Pattern, delta, re, describe && !in.Delta, hints, check)
		if e != nil {
			return out, fmt.Errorf("%s: %w", name, e)
		}
		t.files = append(t.files, a)
		if e = s.choose(ctx, a, in.Infer, rules); e != nil {
			return result{}, fmt.Errorf("%s: %w", name, e)
		}
		if in.tracking() {
			if e := s.loadView(ctx, in, a); e != nil {
				return result{}, e
			}
		}
		if in.Changes && (a.cursorParser != a.parserID() || in.Watch && in.Again) {
			a.reset = a.oldCursor != nil
			a.skipped = false
			a.from = point{1, 0}
		}
		if in.Delta {
			update, err := s.changesSince(ctx, a, in.Session)
			if err != nil {
				return result{}, err
			}
			out.pending = append(out.pending, update)
		} else if describe && !in.Quick {
			before := a.meta.Stats
			var prior tally
			if before != nil {
				prior.add(before.tally, 1)
			}
			if e = a.inspect(ctx); e != nil {
				return out, e
			}
			if before != nil && !a.skipped && !a.meta.Stats.Partial {
				a.diff = &difference{Status: "appended"}
				a.diff.add(a.meta.Stats.tally, 1)
				a.diff.add(prior, -1)
			}
		}
	}
	if s.mcpMode && !describe {
		var cancel context.CancelFunc
		t.ctx, cancel = context.WithTimeout(ctx, s.sqlTimeout)
		defer cancel()
	}
	if in.Watch {
		if err = t.watchQuery(in, &out); err != nil {
			return result{}, err
		}
	} else if !describe {
		if err = t.query(in, &out); err != nil {
			return result{}, err
		}
	}
	advance := !out.Truncated
	for _, a := range t.files {
		if err = a.confirm(s); err != nil {
			return result{}, err
		}
		if !a.done && !a.skipped {
			advance = false
		}
	}
	if in.Changes {
		out.Advanced = &advance
	}
	if in.Watch {
		if err := makeWatch(&out, t.files, in.MaxBytes); err != nil {
			return result{}, err
		}
	}
	var updates []change
	for _, a := range t.files {
		r := report{Rule: a.rule, Delta: a.diff, File: a.path, Format: a.parse.name, Size: a.meta.Stamp.Size, Scanned: a.read, Reused: a.reused, Cached: a.skipped, Seek: a.seek, Points: len(a.meta.Index)}
		if in.Watch {
			r.Watch = a.watch
		}
		if a.seen != nil {
			r.Seen = a.seen.omitted.String()
			if !out.Truncated && (a.rule == nil || !a.rule.Review) && !a.seen.overflow {
				out.deliver = append(out.deliver, a.seen.update())
			}
		}
		if describe {
			r.Fields = a.meta.Names
			if in.Delta {
				r.From = a.from.Line
				r.Held = a.last.Offset < r.Size
			} else if !in.Quick {
				r.Stats = a.meta.Stats
			}
		}
		if in.Changes {
			r.From = a.from.Line
			if advance {
				pos := a.last
				if a.skipped {
					pos = a.from
				}
				r.Held = pos.Offset < r.Size
				mark := change{a.cursorKey, checkpoint{Stamp: a.meta.Stamp, Next: pos, Parser: a.parserID()}, a.oldCursor, true}
				if in.Watch || in.deferCheckpoint {
					out.deliver = append(out.deliver, mark)
				} else {
					updates = append(updates, mark)
				}
			}
		}
		out.Files = append(out.Files, r)
		updates = append(updates, change{a.key, a.meta, a.old, true})
		if a.extKey != "" && a.meta.Stamp.Size > 0 {
			updates = append(updates, change{key: a.extKey, value: a.meta.Kind})
			if a.rule != nil && !a.rule.Review {
				updates = append(updates, change{key: a.ruleKey, value: a.rule.layout})
			}
		}
	}
	if err = s.commit(ctx, updates); err != nil {
		return result{}, err
	}
	return out, nil
}
