package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

var runtimeDir string
var localSlot = make(chan struct{}, 1)

func enginePath() (string, error) {
	dir := runtimeDir
	if dir == "" {
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		self, err = filepath.EvalSymlinks(self)
		if err != nil {
			return "", err
		}
		dir = filepath.Join(filepath.Dir(self), "q0-runtime")
	}
	name := "llama-completion"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe := filepath.Join(dir, name)
	if st, err := os.Stat(exe); err != nil || !st.Mode().IsRegular() {
		return "", errors.New("missing bundled q0-runtime, install the complete release archive")
	}
	return exe, nil
}

func (sel selection) complete(ctx context.Context, msg, grammar string, tokens int) (string, error) {
	return sel.generate(ctx, msg, grammar, tokens, false)
}

func (sel selection) generate(ctx context.Context, msg, grammar string, tokens int, stdin bool) (string, error) {
	exe, err := enginePath()
	if err != nil {
		return "", err
	}
	select {
	case localSlot <- struct{}{}:
		defer func() { <-localSlot }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err = sel.ensure(ctx); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-m", sel.Path, "--offline", "--conversation", "--single-turn", "--jinja", "--reasoning", "off", "--no-display-prompt", "--no-escape", "--no-warmup", "--simple-io", "-ngl", "0", "-c", "2048", "-t", strconv.Itoa(min(4, runtime.NumCPU())), "--temp", "0", "-n", strconv.Itoa(tokens), "--grammar", grammar)
	if stdin {
		// The natural language query stays off the process command line.
		cmd.Stdin = strings.NewReader(msg + "\n")
	} else {
		cmd.Args = append(cmd.Args, "-p", msg)
	}
	cmd.Dir = filepath.Dir(exe)
	// The subprocess runs from the installed runtime, never the log folder.
	// No provider keys, model overrides or external templates are inherited.
	for _, name := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "LOCALAPPDATA", "LANG"} {
		if v, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "LD_LIBRARY_PATH="+cmd.Dir, "DYLD_LIBRARY_PATH="+cmd.Dir, "PATH="+cmd.Dir)
	hideWindow(cmd)
	b, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("bundled engine failed (%w), check CPU and GGUF compatibility", err)
	}
	out := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(string(b)), "[end of text]"))
	if stdin {
		out = strings.TrimSpace(strings.TrimPrefix(out, ">"))
	}
	if out == "" {
		return "", errors.New("empty embedded response")
	}
	return out, nil
}

func literal(s string) string {
	return strconv.Quote(s)
}

var maskParts = regexp.MustCompile(`[A-Za-z0-9]+`)

// Constrain decoding to the punctuation seen in the sample. Numeric and
// free-text roles can vary, but literal values and executable code cannot.
func layoutGrammar(line string) (string, error) {
	lead := ""
	if match := timestamp.FindStringSubmatchIndex(line); match != nil {
		lead = line[:match[2]] + "{ts}"
		line = line[match[3]:]
	}
	m := maskedLine(line)
	words := maskParts.FindAllStringIndex(m, -1)
	if len(words) < 1 || len(words) > 10 {
		return "", errors.New("could not isolate layout fields; supply -pattern")
	}
	var parts []string
	add := func(s string) {
		if s != "" {
			parts = append(parts, literal(s))
		}
	}
	add(lead)
	at, n, num := 0, 0, 0
	hasLevel := false
	for i, w := range words {
		add(m[at:w[0]])
		v := m[w[0]:w[1]]
		at = w[1]
		switch {
		case normalized(v) != "" && !hasLevel:
			add("{level}")
			hasLevel = true
		case i == len(words)-1:
			if v == "123" {
				num++
				parts = append(parts, fmt.Sprintf(`("{number%d}" | "{msg}")`, num))
			} else {
				add("{msg}")
			}
		default:
			n++
			if v == "123" {
				num++
				parts = append(parts, fmt.Sprintf(`("{number%d}" | "{field%d}")`, num, n))
			} else {
				parts = append(parts, fmt.Sprintf(`("{field%d}" | "{number%d}")`, n, n))
			}
		}
	}
	add(m[at:])
	return "root ::= " + strings.Join(parts, " "), nil
}

func embeddedLayout(ctx context.Context, examples []string, prompt string) (layout, error) {
	grammar, err := layoutGrammar(examples[0])
	if err != nil {
		return layout{}, err
	}
	sel, err := selected()
	if err != nil {
		return layout{}, err
	}
	_, samples, _ := strings.Cut(prompt, "Examples: ")
	task := "Return only the matching template with the given delimiters. X denotes a text field, 123 an integer. Map X to {field1}, {field2} etc, a final message to {msg}, numeric columns to {number1}, {number2} etc, and severity to {level}. Input: " + samples
	answer, err := sel.complete(ctx, task, grammar, 160)
	if err != nil {
		return layout{}, err
	}
	return layout{Template: answer, By: sel.name()}, nil
}

// Numerical statements are derived from the exact local aggregates. Let
// the model prioritize the next check without inventing causes or counts.
func embeddedSummary(ctx context.Context, sel selection, msg string) (summary, error) {
	_, raw, ok := strings.Cut(msg, "\n")
	if !ok {
		return summary{}, errors.New("invalid summary input")
	}
	var groups map[string]tally
	if err := json.Unmarshal([]byte(raw), &groups); err != nil {
		return summary{}, err
	}
	types := make([]string, 0, len(groups))
	for k := range groups {
		types = append(types, k)
	}
	slices.Sort(types)
	var facts []string
	severe, issues := false, false
	for _, k := range types {
		t := groups[k]
		label := map[string]string{"initial": "初回", "appended": "追記", "reset": "再集計の差"}[k]
		if label == "" {
			label = k
		}
		line := fmt.Sprintf("%s %d行", label, t.Lines)
		keys := make([]string, 0, len(t.Levels))
		for key := range t.Levels {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			line += fmt.Sprintf(" %s %d", key, t.Levels[key])
			if t.Levels[key] > 0 && slices.Contains([]string{"ERROR", "FATAL", "PANIC", "CRITICAL", "WARN"}, key) {
				severe = true
			}
		}
		if t.Issues != 0 {
			line += fmt.Sprintf(" 解析エラー %d", t.Issues)
			issues = true
		}
		facts = append(facts, line)
	}
	options := []string{}
	if issues {
		options = append(options, "解析できなかった行の区切りを確認してください。", "一致しない行がどの時点から増えたか確認してください。")
	}
	if severe {
		options = append(options, "警告やエラーの直前の行を確認してください。", "警告やエラーをメッセージ別に集計すると、繰り返しを確認できます。")
	}
	if len(options) == 0 {
		options = []string{"次の追記で件数の変化を確認できます。", "時刻ごとに集計すると、発生の偏りを確認できます。"}
	}
	var allowed []string
	for _, v := range options {
		allowed = append(allowed, literal(v))
	}
	text := strings.Join(facts, "。")
	advice, err := sel.complete(ctx, "次のログ集計から、一番有用な確認手順を一つ選んでください。"+text+"\n"+strings.Join(options, "\n"), "root ::= "+strings.Join(allowed, " | "), 128)
	if err != nil {
		return summary{}, err
	}
	if !slices.Contains(options, advice) {
		return summary{}, errors.New("invalid embedded summary response")
	}
	return summary{Model: sel.name(), Text: text + "。" + advice}, nil
}
