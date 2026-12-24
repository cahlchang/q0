package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A format is a hint about the file, never a filter. A malformed row
// remains addressable by its original physical line and byte offset.
type parser struct {
	name   string
	header []string
	custom *regexp.Regexp
}

type record struct {
	level, ts, message, fields, issue string
}

var (
	severity  = regexp.MustCompile(`(?i)\b(TRACE|DEBUG|INFO|NOTICE|WARN(?:ING)?|ERR(?:OR)?|CRITICAL|FATAL|PANIC)\b`)
	timestamp = regexp.MustCompile(`^\s*\[?(\d{4}[-/]\d\d[-/]\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?)`)
	pairs     = regexp.MustCompile(`(?:^|\s)([a-zA-Z_][a-zA-Z0-9_.-]*)=("(?:[^"\\]|\\.)*"|[^\s"]+)`)
	keyName   = regexp.MustCompile(`^[\pL_][\pL\pN_. -]{0,63}$`)
)

func normalized(s string) string {
	switch s = strings.ToUpper(s); s {
	case "WARNING":
		return "WARN"
	case "ERR":
		return "ERROR"
	case "TRACE", "DEBUG", "INFO", "NOTICE", "WARN", "ERROR", "CRITICAL", "FATAL", "PANIC":
		return s
	}
	return ""
}

func delimited(s, kind string) ([]string, error) {
	r := csv.NewReader(strings.NewReader(s))
	if kind == "tsv" {
		r.Comma = '\t'
	}
	return r.Read()
}

func header(s, kind string) []string {
	cols, err := delimited(s, kind)
	if err != nil || len(cols) < 2 || len(cols) > 128 {
		return nil
	}
	for i, k := range cols {
		if !keyName.MatchString(k) || slices.Contains(cols[:i], k) {
			return nil
		}
	}
	return cols
}

func detect(sample []string, hint string, custom *regexp.Regexp) (parser, bool) {
	if custom != nil {
		return parser{name: "regex", custom: custom}, false
	}
	if len(sample) == 0 {
		return parser{name: "text"}, false
	}
	matches := func(kind string) (parser, bool) {
		p := parser{name: kind}
		switch kind {
		case "csv", "tsv":
			p.header = header(sample[0], kind)
			if p.header == nil {
				return p, false
			}
			if len(sample) > 1 {
				row, e := delimited(sample[1], kind)
				if e != nil || len(row) != len(p.header) {
					return p, false
				}
			}
			return p, true
		case "jsonl", "logfmt":
			n, seen := 0, 0
			for _, line := range sample {
				s := strings.TrimSpace(line)
				if s == "" {
					continue
				}
				seen++
				if kind == "jsonl" && (s[0] == '{' || s[0] == '[') && json.Valid([]byte(s)) {
					n++
				}
				if kind == "logfmt" && !strings.HasPrefix(s, "{") && pairs.MatchString(s) {
					n++
				}
			}
			return p, n > 0 && n*2 >= seen
		}
		return p, false
	}
	if p, ok := matches(hint); ok {
		return p, true
	}
	for _, kind := range []string{"jsonl", "tsv", "csv", "logfmt"} {
		if p, ok := matches(kind); ok {
			return p, false
		}
	}
	return parser{name: "text"}, hint == "text"
}

func (p parser) parse(line int64, s string) record {
	r := record{message: s, fields: "{}"}
	m := make(map[string]any)
	switch p.name {
	case "jsonl":
		v := strings.TrimSpace(s)
		if !json.Valid([]byte(v)) {
			r.issue = "invalid JSON"
			break
		}
		r.fields = v
		if v[0] == '{' {
			dec := json.NewDecoder(strings.NewReader(v))
			dec.UseNumber()
			if err := dec.Decode(&m); err != nil {
				r.issue = "invalid object"
			}
		}
	case "csv", "tsv":
		row, err := delimited(s, p.name)
		if err != nil || len(row) != len(p.header) {
			r.issue = "column mismatch"
			break
		}
		if line == 1 {
			r.issue = "header"
			break
		}
		for i, k := range p.header {
			m[k] = row[i]
		}
	case "logfmt":
		for _, pair := range pairs.FindAllStringSubmatch(s, -1) {
			v := pair[2]
			if strings.HasPrefix(v, "\"") {
				var err error
				if v, err = strconv.Unquote(v); err != nil {
					r.issue = "invalid quote"
					continue
				}
			}
			m[pair[1]] = v
		}
		if len(m) == 0 {
			r.issue = "no key=value"
		}
	case "regex":
		groups := p.custom.FindStringSubmatch(s)
		if groups == nil {
			r.issue = "no match"
			break
		}
		for i, k := range p.custom.SubexpNames() {
			if k != "" {
				m[k] = groups[i]
			}
		}
	}
	if p.name != "jsonl" && len(m) > 0 {
		b, _ := json.Marshal(m)
		r.fields = string(b)
	}
	first := func(names ...string) string {
		for _, k := range names {
			if v, ok := m[k]; ok && v != nil {
				return fmt.Sprint(v)
			}
			if v, ok := m[strings.ToUpper(k)]; ok && v != nil {
				return fmt.Sprint(v)
			}
		}
		return ""
	}
	r.level = normalized(first("level", "severity", "lvl", "log.level"))
	r.ts = first("timestamp", "time", "ts", "@timestamp", "datetime")
	if msg := first("message", "msg", "text", "body"); msg != "" {
		r.message = msg
	}
	if r.issue != "header" && (len(m) == 0 || p.name == "logfmt") {
		if r.level == "" {
			r.level = normalized(severity.FindString(s))
		}
		if r.ts == "" {
			if match := timestamp.FindStringSubmatch(s); match != nil {
				r.ts = match[1]
			}
		}
	}
	return r
}

func compilePattern(expr string) (*regexp.Regexp, error) {
	if expr == "" {
		return nil, nil
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, k := range re.SubexpNames() {
		if k == "" {
			continue
		}
		if used[k] {
			return nil, fmt.Errorf("duplicate capture %q", k)
		}
		used[k] = true
	}
	if len(used) == 0 {
		return nil, fmt.Errorf("use named groups such as (?P<level>\\w+)")
	}
	return re, nil
}
