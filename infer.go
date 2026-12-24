package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Layouts are data. Only Go constructs the anchored regexp, from a small
// vocabulary of captures and quoted punctuation. Never persist a model reply.
type layout struct {
	Template string `json:"template"`
	By       string `json:"by"`
}

type ruleReport struct {
	Review bool `json:"needs_review,omitempty"`
	layout
	Reused  bool `json:"reused,omitempty"`
	Matched int  `json:"matched,omitempty"`
	Checked int  `json:"checked,omitempty"`
	HeldOut int  `json:"held_out,omitempty"`
}

var slot = regexp.MustCompile(`\{(level|ts|msg|field[1-9]|number[1-9])\}`)
var timeField = regexp.MustCompile(`^(?:\d{4}[-/]\d\d[-/]\d\d[T ])?\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?$`)
var plainNumber = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`)

func delimiter(s string) bool {
	for _, c := range s {
		if !strings.ContainsRune(" \t[]()|,;:<>@./#_=-+~!", c) {
			return false
		}
	}
	return true
}

func compileLayout(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > 200 {
		return nil, errors.New("parser template too long")
	}
	slots := slot.FindAllStringSubmatchIndex(pattern, -1)
	if len(slots) < 2 || len(slots) > 12 {
		return nil, errors.New("expected 2 to 12 parser fields")
	}
	var b strings.Builder
	b.WriteString("^")
	at := 0
	structural := false
	typed := false
	for i, m := range slots {
		sep := pattern[at:m[0]]
		if !delimiter(sep) || i > 0 && sep == "" {
			return nil, errors.New("invalid parser separator")
		}
		if i > 0 && strings.Trim(sep, " ") != "" {
			structural = true
		}
		b.WriteString(regexp.QuoteMeta(sep))
		field := pattern[m[2]:m[3]]
		value := `.+?`
		switch {
		case field == "level":
			value = `(?i:TRACE|DEBUG|INFO|NOTICE|WARN(?:ING)?|ERR(?:OR)?|CRITICAL|FATAL|PANIC)`
			typed = true
		case field == "ts":
			value = strings.TrimSuffix(strings.TrimPrefix(timeField.String(), "^"), "$")
			typed = true
		case strings.HasPrefix(field, "number"):
			value = strings.TrimSuffix(strings.TrimPrefix(plainNumber.String(), "^"), "$")
			typed = true
		}
		b.WriteString("(?P<" + field + ">" + value + ")")
		at = m[1]
	}
	if !delimiter(pattern[at:]) || !structural && !typed {
		return nil, errors.New("parser needs a delimiter or a typed field")
	}
	b.WriteString(regexp.QuoteMeta(pattern[at:]) + "$")
	return compilePattern(b.String())
}

// Read distinct physical lines from three bounded windows. Ignore boundary
// fragments so a multibyte character split at the window edge stays intact.
func representative(f *os.File, size int64) ([]string, error) {
	const width = 16 << 10
	starts := []int64{0}
	if size > width {
		starts = append(starts, (size-width)/2, size-width)
	}
	var samples []string
	seen := map[int64]bool{}
	for _, start := range starts {
		end := min(start+width, size)
		buf := make([]byte, end-start)
		if _, err := f.ReadAt(buf, start); err != nil {
			return nil, err
		}
		pos := start
		var window []string
		for len(buf) > 0 {
			line, rest, found := bytes.Cut(buf, []byte{'\n'})
			off := pos
			pos += int64(len(line)) + 1
			buf = rest
			if start > 0 && off == start || !found && (end < size || len(window)+len(samples) >= 3) || seen[off] {
				continue
			}
			seen[off] = true
			if off == 0 {
				line = bytes.TrimPrefix(line, []byte("\uFEFF"))
			}
			line = bytes.TrimSuffix(line, []byte{'\r'})
			if len(line) == 0 || len(line) > 2048 {
				continue
			}
			if !utf8.Valid(line) || bytes.IndexByte(line, 0) >= 0 {
				return nil, errors.New("parser samples must be UTF-8 text")
			}
			window = append(window, string(line))
		}
		// Cover the end as well as the beginning even for short files.
		if len(window) <= 8 {
			samples = append(samples, window...)
		} else {
			for i := range 8 {
				samples = append(samples, window[i*(len(window)-1)/7])
			}
		}
	}
	return samples, nil
}

func maskedLine(line string) string {
	var out strings.Builder
	var word strings.Builder
	flush := func() {
		if word.Len() == 0 {
			return
		}
		token := word.String()
		word.Reset()
		switch {
		case normalized(token) != "":
			out.WriteString(normalized(token))
		case plainNumber.MatchString(token):
			out.WriteString("123")
		default:
			out.WriteString("X")
		}
	}
	for _, ch := range line {
		if unicode.IsLetter(ch) || unicode.IsDigit(ch) || !delimiter(string(ch)) {
			word.WriteRune(ch)
		} else {
			flush()
			out.WriteRune(ch)
		}
		if out.Len() > 240 {
			return ""
		}
	}
	flush()
	return out.String()
}

func parserPrompt(examples []string) (string, error) {
	var masked []string
	for i := range min(6, len(examples)) {
		idx := i * (len(examples) - 1) / max(1, min(6, len(examples))-1)
		if m := maskedLine(examples[idx]); m != "" {
			masked = append(masked, m)
		}

	}
	if len(masked) < 2 {
		return "", errors.New("not enough short masked samples to infer a parser")
	}
	data, _ := json.Marshal(masked)
	return `Infer a log layout from masked examples. Output just a single JSON object {"template":"[{level}] {field1} :: {msg}"}. Preserve the actual punctuation and spaces. X is a word, 123 is a number, severity names are retained. Use unique placeholders {level} for severity, {ts} for time, {msg} for a message, {field1} through {field9} for other values, {number1} through {number9} for numeric fields. Use at least two fields. No regex or literal words. No markdown. Examples: ` + string(data), nil
}

func (s *store) propose(ctx context.Context, examples []string) (layout, error) {
	if s.model.name == "off" || s.model.name == "" {
		return layout{}, errors.New("parser inference needs an enabled provider")
	}
	msg, err := parserPrompt(examples)
	if err != nil {
		return layout{}, err
	}
	if s.model.name == "embedded" {
		return embeddedLayout(ctx, examples, msg)
	}
	answer, err := s.model.generate(ctx, msg)
	if err != nil {
		return layout{}, err
	}
	// Require exactly one template property, including against duplicate keys.
	dec := json.NewDecoder(strings.NewReader(answer.Text))
	start, _ := dec.Token()
	key, _ := dec.Token()
	var pattern string
	if start != json.Delim('{') || key != "template" || dec.Decode(&pattern) != nil || dec.More() {
		return layout{}, errors.New("expected a JSON object containing only a parser template")
	}
	end, _ := dec.Token()
	if _, err = dec.Token(); end != json.Delim('}') || err != io.EOF {
		return layout{}, errors.New("invalid parser response")
	}
	return layout{Template: pattern, By: s.model.model}, nil
}

// Infer only unambiguous delimiter-separated severity records locally.
// The last field is free text and may itself contain the delimiter.
func simpleLayout(line string) layout {
	for _, sep := range []string{"|", ";", "\t"} {
		parts := strings.Split(line, sep)
		if len(parts) < 2 || len(parts) > 10 {
			continue
		}
		hasLevel := false
		field := 0
		for i, f := range parts {
			switch {
			case i == len(parts)-1:
				parts[i] = "{msg}"
			case !hasLevel && normalized(f) != "":
				parts[i] = "{level}"
				hasLevel = true
			case i == 0 && timeField.MatchString(f):
				parts[i] = "{ts}"
			default:
				field++
				parts[i] = fmt.Sprintf("{field%d}", field)
			}
		}
		if hasLevel {
			return layout{Template: strings.Join(parts, sep), By: "go"}
		}
	}
	return layout{}
}

// Reserve every third record before asking the model. Require 90% coverage
// in both sets, actual field extraction, and agreement with known severities.
func checkLayout(l layout, samples []string) (*regexp.Regexp, *ruleReport, error) {
	re, err := compileLayout(l.Template)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid parser layout: %w", err)
	}
	result := &ruleReport{layout: l, Checked: len(samples)}
	var heldMatches int
	for i, line := range samples {
		held := i%3 == 2
		if held {
			result.HeldOut++
		}
		parts := re.FindStringSubmatch(line)
		if parts == nil {
			continue
		}
		ok := true
		for _, part := range parts[1:] {
			if strings.TrimSpace(part) == "" {
				ok = false
			}
		}
		if sev := severity.FindString(line); sev != "" && re.SubexpIndex("level") < 0 {
			ok = false
		}
		if !ok {
			continue
		}
		result.Matched++
		if held {
			heldMatches++
		}
	}
	if result.HeldOut == 0 || heldMatches*10 < 9*result.HeldOut || (result.Matched-heldMatches)*10 < 9*(len(samples)-result.HeldOut) {
		return nil, nil, fmt.Errorf("parser failed validation (%d/%d matched, %d/%d held out)", result.Matched, len(samples), heldMatches, result.HeldOut)
	}
	return re, result, nil
}
