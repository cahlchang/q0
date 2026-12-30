package main

import (
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Render after scan verification. MCP checks this text before committing
// checkpoints. Output preferences do not affect checkpoint or model cache keys.
func compact(r result, in request, inspect, search bool, providerName string) string {
	if len(r.Code) > 0 {
		return renderCode(r)
	}
	if in.Watch {
		return renderWatch(r)
	}
	search = search || in.Lines != ""
	var out []string
	if r.Truncated {
		out = append(out, "truncated")
	}
	if r.Advanced != nil && (!*r.Advanced || in.Changes) {
		out = append(out, fmt.Sprintf("checkpoint_committed=%t", *r.Advanced))
	}
	many := len(r.Files) != 1 || len(in.Paths) != 1 || strings.ContainsAny(in.Paths[0], "*?[")
	if inspect && in.Delta && !in.Detail && !in.Infer && r.Advanced != nil && *r.Advanced && !r.Truncated && r.Summary == nil && len(r.Files) > 0 {
		same := true
		for _, f := range r.Files {
			if f.Held || f.Delta == nil || f.Delta.Status != "unchanged" || (f.Rule != nil && f.Rule.Review) {
				same = false
				break
			}
		}
		if same {
			return "unchanged"
		}
	}
	for _, f := range r.Files {
		var parts []string
		if f.Seen != "" {
			parts = append(parts, "seen "+f.Seen)
		}
		if inspect {
			if !in.Delta || in.Detail {
				parts = append(parts, f.Format)
			}
			if f.Stats != nil {
				parts = append(parts, countsText(f.Stats.tally, false))
				if f.Stats.Partial {
					parts = append(parts, "partial last line included")
				}
			}
			if d := f.Delta; d != nil {
				parts = append(parts, d.Status)
				if d.Status != "unchanged" {
					parts = append(parts, countsText(d.tally, d.Status == "reset"))
				}
			}
			if in.Detail {
				parts = append(parts, fmt.Sprintf("%d bytes, %d scanned", f.Size, f.Scanned))
				if f.Stats != nil && f.Stats.Lines > 0 {
					parts = append(parts, fmt.Sprintf("lines 1-%d", f.Stats.Lines))
					if f.Stats.Shape != "" {
						parts = append(parts, "shape "+strconv.Quote(f.Stats.Shape))
					}
				}
				if f.Cached {
					parts = append(parts, "cached")
				}
			}
			if (in.Quick || in.Detail) && len(f.Fields) > 0 {
				parts = append(parts, "fields "+strings.Join(f.Fields, ","))
			}
		}
		if f.From > 0 && (in.Changes || in.Detail || f.From > 1) {
			parts = append(parts, fmt.Sprintf("from_line=%d", f.From))
		}
		if f.Held {
			parts = append(parts, "partial_line_pending")
		}
		if p := f.Rule; p != nil && (p.Review || in.Infer || in.Detail || in.Quick || !p.Reused) {
			if p.Review {
				parts = append(parts, "parser.needs_review")
			}
			parts = append(parts, "parser "+strconv.Quote(p.Template)+" by "+p.By)
			if p.Checked > 0 {
				parts = append(parts, fmt.Sprintf("%d/%d matched, %d held out", p.Matched, p.Checked, p.HeldOut))
			}
		}
		if len(parts) > 0 {
			text := strings.Join(parts, " ")
			if many {
				text = strconv.Quote(f.File) + " " + text
			}
			out = append(out, text)
		}
	}
	if !inspect {
		rows := r.Rows
		marker := ""
		if f := r.Filter; f != nil {
			search = true
			if f.Pending {
				out = append(out, "unverified terms "+strings.Join(f.Terms, " | "))
				if !f.Reviewed {
					out = append(out, fmt.Sprintf("%d candidates (review=true to view)", *f.Count))
					return strings.Join(out, "\n")
				}
				rows = f.Candidates
				marker = "?"
			} else {
				out = append(out, oneLine(f.Condition))
			}
		}
		if len(rows) == 0 && !slices.ContainsFunc(r.Files, func(f report) bool { return f.Seen != "" }) {
			if r.Filter != nil && r.Filter.Pending {
				out = append(out, "no candidates")
			} else {
				out = append(out, "no rows")
			}
		}
		last := ""
		for _, row := range rows {
			if search && len(row) == 3 {
				file := row[0].(string)
				if many && last != file {
					out = append(out, strconv.Quote(file))
					last = file
				}
				out = append(out, fmt.Sprintf("%s%d:%s", marker, row[1], oneLine(row[2].(string))))
			} else {
				cells := make([]string, len(row))
				for i, v := range row {
					cells[i] = valueText(v)
				}
				out = append(out, strings.Join(cells, "\t"))
			}
		}
	}
	if v := r.Summary; v != nil {
		text := v.Text
		// Counted facts are already printed. Only the bundled renderer has
		// this fixed fact/advice boundary; preserve other providers verbatim.
		if !in.Detail && providerName == "embedded" {
			if i := strings.LastIndex(strings.TrimSuffix(text, "。"), "。"); i >= 0 {
				text = text[i+len("。"):]
			}
		}
		if in.Detail || providerName != "embedded" {
			text = v.attribution() + " " + text
		}
		out = append(out, text)
	}
	return strings.Join(out, "\n")
}

func countsText(t tally, signed bool) string {
	count := func(n int64) string {
		if signed {
			return fmt.Sprintf("%+d", n)
		}
		return strconv.FormatInt(n, 10)
	}
	unit := " lines"
	if t.Lines == 1 || t.Lines == -1 {
		unit = " line"
	}
	parts := []string{count(t.Lines) + unit}
	for _, k := range slices.Sorted(maps.Keys(t.Levels)) {
		parts = append(parts, k+" "+count(t.Levels[k]))
	}
	if t.Issues != 0 {
		parts = append(parts, "issues "+count(t.Issues))
	}
	if t.Timestamps != 0 {
		parts = append(parts, "timed "+count(t.Timestamps))
	}
	return strings.Join(parts, " ")
}

func oneLine(s string) string {
	if strings.IndexFunc(s, func(c rune) bool { return unicode.IsControl(c) && c != '\t' || c == '\u2028' || c == '\u2029' }) >= 0 {
		return strconv.Quote(s)
	}
	return s
}

func valueText(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return strconv.Quote(x)
	case []byte:
		return "base64(" + base64.StdEncoding.EncodeToString(x) + ")"
	default:
		return fmt.Sprint(v)
	}
}
