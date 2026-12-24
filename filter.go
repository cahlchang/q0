package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	sqlite "github.com/ncruces/go-sqlite3"
)

// Only a complete match of an explicit condition can produce ordinary rows.
// Suggested terms never become code or a confirmed result, even after reuse.
type filterReport struct {
	Condition  string   `json:"condition,omitempty"`
	Pending    bool     `json:"pending,omitempty"`
	Terms      []string `json:"terms,omitempty"`
	Model      string   `json:"model,omitempty"`
	Reviewed   bool     `json:"preview,omitempty"`
	Count      *int64   `json:"candidate_count,omitempty"`
	Candidates [][]any  `json:"candidates,omitempty"`
}

var (
	literalJP      = regexp.MustCompile(`^「([^「」\r\n]+)」を(含む|含まない)(?:行|ログ)?(?:だけ|のみ)?[。]?$`)
	literalEN      = regexp.MustCompile(`(?i)^(contains|excludes) "([^"\r\n]+)"$`)
	levelCondition = regexp.MustCompile(`(?i)^(?:level\s*=\s*([a-z]+)|(?:ログ)?レベルが([a-z]+)の(?:行|ログ)|([a-z]+)レベルの(?:行|ログ))(?:だけ|のみ)?$`)
	validTerm      = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9 _.-]{0,31}$`)
	levelAndText   = regexp.MustCompile(`^([A-Za-z]+)レベルで(「[^「」\r\n]+」を(?:含む|含まない)行)$`)
	includeExclude = regexp.MustCompile(`^「([^「」\r\n]+)」を含み、?「([^「」\r\n]+)」を含まない行$`)
	levelPrefix    = regexp.MustCompile(`(?i)^\s*(?:\[?(?:\d{4}[-/]\d\d[-/]\d\d[T ])?\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?\]?\s+)?(?:\[([a-z]+)\]|([a-z]+))(?:[ \t:|]|$)`)
)

func levelKey(key string) bool {
	switch strings.ToLower(key) {
	case "level", "severity", "lvl", "log.level":
		return true
	}
	return false
}

// Filtering on severity needs stronger evidence than the legacy SQL level
// column, which also recognizes a severity word inside arbitrary text.
func explicitLevel(format, text string, r *record) string {
	if r.issue != "" || r.level == "" {
		return ""
	}
	switch format {
	case "text", "regex":
		if m := levelPrefix.FindStringSubmatch(text); m != nil && normalized(m[1]+m[2]) == r.level {
			return r.level
		}
		return ""
	case "logfmt":
		// The parsed map may have overwritten duplicate keys. Check the raw
		// tokens too, including gaps caused by malformed quoted strings.
		last, keys := 0, 0
		for _, m := range pairs.FindAllStringSubmatchIndex(text, -1) {
			if strings.TrimSpace(text[last:m[0]]) != "" {
				return ""
			}
			if levelKey(text[m[2]:m[3]]) {
				keys++
			}
			last = m[1]
		}
		if keys != 1 || strings.TrimSpace(text[last:]) != "" {
			return ""
		}
	case "jsonl", "csv", "tsv":
	default:
		return ""
	}
	// Inspect every top-level key, including escaped or duplicate JSON keys.
	d := json.NewDecoder(strings.NewReader(r.fields))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	found := false
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return ""
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return ""
		}
		if key, ok := k.(string); ok && levelKey(key) {
			var v string
			if found || json.Unmarshal(raw, &v) != nil || normalized(v) != r.level {
				return ""
			}
			found = true
		}
	}
	if !found {
		return ""
	}
	return r.level
}

func exactFilter(q string) (where, description string) {
	if m := levelAndText.FindStringSubmatch(q); m != nil {
		a, x := exactFilter("level=" + m[1])
		b, y := exactFilter(m[2])
		if a != "" && b != "" {
			return "(" + a + ") AND " + b, x + " AND " + y
		}
		return "", ""
	}
	if m := includeExclude.FindStringSubmatch(q); m != nil {
		a, x := exactFilter("「" + m[1] + "」を含む行")
		b, y := exactFilter("「" + m[2] + "」を含まない行")
		if a != "" && b != "" {
			return a + " AND " + b, x + " AND " + y
		}
		return "", ""
	}
	if m := levelCondition.FindStringSubmatch(q); m != nil {
		value := normalized(m[1] + m[2] + m[3])
		if value == "" {
			return "", ""
		}
		return "level=" + sqlite.Quote(value), "level=" + value
	}
	var term string
	var negate bool
	if m := literalJP.FindStringSubmatch(q); m != nil {
		term, negate = m[1], m[2] == "含まない"
	} else if m := literalEN.FindStringSubmatch(q); m != nil {
		term, negate = m[2], strings.EqualFold(m[1], "excludes")
	}
	if strings.TrimSpace(term) == "" {
		return "", ""
	}
	expr := "instr(text," + sqlite.Quote(term) + ")"
	if negate {
		return expr + "=0", "excludes " + strconv.Quote(term)
	}
	return expr + ">0", "contains " + strconv.Quote(term)
}

const termGrammar = `root ::= "[\"" term "\",\"" term "\",\"" term "\"]"
term ::= [A-Za-z] [A-Za-z0-9 _.-]{0,31}`

func parseTerms(s string) ([]string, error) {
	var terms []string
	if json.Unmarshal([]byte(s), &terms) != nil || len(terms) != 3 {
		return nil, errors.New("invalid model terms; no filter applied")
	}
	var out []string
	for _, v := range terms {
		if !validTerm.MatchString(v) {
			return nil, errors.New("invalid model term; no filter applied")
		}
		v = strings.ToLower(strings.TrimSpace(v))
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *store) suggest(ctx context.Context, query string) ([]string, string, error) {
	if s.model.name != "embedded" {
		return nil, "", errors.New("natural language suggestions require the embedded provider; use an exact condition or SQL")
	}
	if len(query) > 1024 {
		return nil, "", errors.New("use a shorter filter (up to 1024 bytes)")
	}
	sel, err := selected()
	if err != nil {
		return nil, "", err
	}
	s.inference.Lock()
	defer s.inference.Unlock()
	if err := s.prune(ctx); err != nil {
		return nil, "", err
	}
	key := "terms:" + digest(s.dir, sel.SHA, "terms-v1", query)
	var raw string
	saved, err := s.get(ctx, key, &raw)
	if err != nil {
		return nil, "", err
	}
	if saved == nil {
		// Only the query reaches the local engine. Never interpolate a log, path or SQL statement.
		quoted, _ := json.Marshal(query)
		prompt := `Translate the user query into three short search keywords as they would appear in logs. Example: DNS不調 => ["dns","unresolved","lookup failed"]. ログイン失敗 => ["login failed","authentication failed","unauthorized"]. Query: ` + string(quoted[1:len(quoted)-1]) + ` => /no_think`
		raw, err = sel.generate(ctx, prompt, termGrammar, 124, true)
		if err != nil {
			return nil, "", err
		}
	}
	terms, err := parseTerms(raw)
	if err != nil {
		return nil, "", err
	}
	if err = s.commit(ctx, []change{{key: key, value: raw}}); err != nil {
		return nil, "", err
	}
	return terms, sel.name(), nil
}

func (s *store) prepareFilter(ctx context.Context, in *request) (*filterReport, error) {
	q := strings.TrimSpace(in.Filter)
	if strings.ContainsRune(q, 0) {
		return nil, errors.New("invalid filter")
	}
	if _, err := s.paths(in.Paths); err != nil {
		return nil, err
	}
	where, desc := exactFilter(q)
	if where != "" {
		in.SQL = "SELECT file,line,text FROM logs WHERE " + where
		return &filterReport{Condition: desc}, nil
	}
	if in.Changes || in.Infer {
		return nil, errors.New("use an exact condition or SQL for changes or parser inference")
	}
	terms, model, err := s.suggest(ctx, q)
	if err != nil {
		return nil, err
	}
	setCandidateQuery(in, terms)
	return &filterReport{Pending: true, Terms: terms, Model: model, Reviewed: in.Review}, nil
}

func setCandidateQuery(in *request, terms []string) {
	var cond []string
	for _, term := range terms {
		cond = append(cond, "instr(lower(text),"+sqlite.Quote(term)+")>0")
	}
	fields := "count(*)"
	if in.Review {
		fields = "file,line,text"
	}
	in.SQL = "SELECT " + fields + " FROM logs WHERE " + strings.Join(cond, " OR ")
}
