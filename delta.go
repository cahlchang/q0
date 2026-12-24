package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// A delta inspection has its own checkpoint. Neither SQL queries nor full
// inspections consume it, and an unsuccessful summary never advances it.
type tally struct {
	Lines      int64            `json:"lines"`
	Levels     map[string]int64 `json:"levels,omitempty"`
	Issues     int64            `json:"issues,omitempty"`
	Timestamps int64            `json:"timestamps,omitempty"`
}

func (t *tally) count(rec record) {
	t.Lines++
	if rec.issue != "" && rec.issue != "header" {
		t.Issues++
	}
	if rec.ts != "" {
		t.Timestamps++
	}
	if rec.level != "" {
		if t.Levels == nil {
			t.Levels = make(map[string]int64)
		}
		t.Levels[rec.level]++
	}
}

func (t *tally) add(o tally, factor int64) {
	t.Lines += factor * o.Lines
	t.Issues += factor * o.Issues
	t.Timestamps += factor * o.Timestamps
	for k, n := range o.Levels {
		if t.Levels == nil {
			t.Levels = make(map[string]int64)
		}
		t.Levels[k] += n * factor
		if t.Levels[k] == 0 {
			delete(t.Levels, k)
		}
	}
}

type deltaMark struct {
	Stamp  stamp
	Next   point
	Format string
	Parser string
	Totals tally
}

type difference struct {
	Status string `json:"status"`
	tally
}

func (s *store) changesSince(ctx context.Context, a *source, session string) (change, error) {
	key := "delta:" + digest(a.key)
	if session != "" {
		key = "delta:" + digest(a.key, session)
	}
	var old deltaMark
	raw, err := s.get(ctx, key, &old)
	if err != nil {
		return change{}, err
	}
	same, appendOnly, err := a.status(old.Stamp)
	if err != nil {
		return change{}, err
	}
	next := deltaMark{Stamp: a.meta.Stamp, Format: a.parse.name, Parser: a.parserID(), Next: point{1, 0}}
	status := "initial"
	if raw != nil {
		status = "reset"
		if (same || appendOnly) && old.Format == next.Format && old.Parser == next.Parser {
			next.Next = old.Next
			next.Totals.add(old.Totals, 1)
			status = "appended"
			a.skipped = same
		}
	}
	a.from = next.Next
	a.cursorKey = key // the reader holds back any unterminated last line
	if !a.skipped {
		r := a.reader(a.from.Line)
		for {
			p, text, err := r.next(ctx)
			if err == io.EOF {
				next.Next = p
				break
			}
			if err != nil {
				return change{}, err
			}
			rec := a.parse.parse(p.Line, text)
			next.Totals.count(rec)
		}
	}
	d := &difference{Status: status}
	d.add(next.Totals, 1)
	d.add(old.Totals, -1)
	if status == "appended" && d.Lines == 0 {
		d.Status = "unchanged"
	}
	a.diff = d
	a.last = next.Next
	return change{key: key, value: next, previous: raw, check: true}, nil
}

// Only fixed categories and signed counts go to the model. A reset compares
// two snapshots and is never represented as an append.
func deltaSummary(files []report) (brief, prompt string) {
	groups := make(map[string]tally)
	for _, f := range files {
		d := f.Delta
		if d.Status == "unchanged" || d.Status == "initial" && d.Lines == 0 {
			continue
		}
		t := groups[d.Status]
		t.add(d.tally, 1)
		groups[d.Status] = t
	}
	if len(groups) == 0 {
		return "改行まで揃った新しい行はありません。", ""
	}
	labels := map[string]string{"initial": "初回", "appended": "追記", "reset": "再集計した結果と前回の差"}
	var parts []string
	for _, status := range []string{"initial", "appended", "reset"} {
		t, ok := groups[status]
		if !ok {
			continue
		}
		b := fmt.Sprintf("%s %+d行", labels[status], t.Lines)
		for _, key := range slices.Sorted(maps.Keys(t.Levels)) {
			b += fmt.Sprintf(" %s %+d", key, t.Levels[key])
		}
		if t.Issues != 0 {
			b += fmt.Sprintf(" 解析エラー %+d", t.Issues)
		}
		parts = append(parts, b)
	}
	data, _ := json.Marshal(groups)
	return strings.Join(parts, "。"), "ログの件数の変化を日本語で簡潔に要約し、必要なら次の確認点を1つ挙げてください。initialは初回の総数、appendedは新規に改行が揃った行、resetはファイルの置換や解析条件の変更後の再集計と前回の差です。resetを追記と混同せず、原因は推測しないでください。\n" + string(data)
}
