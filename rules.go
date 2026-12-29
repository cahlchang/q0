package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

func (a *source) parserID() string {
	if a.meta.Rule != nil {
		return digest(a.meta.Rule.Template)
	}
	return ""
}

// Data about inferred layouts is separate from built-in format hints. A
// shared extension only suggests a template, never establishes a match.
func (s *store) choose(ctx context.Context, a *source, infer bool, rules map[string]layout) error {
	if a.parse.name != "text" {
		a.meta.Rule = nil
		a.meta.Review = false
		return nil
	}
	prior := a.parserID()
	if a.extKey != "" {
		a.ruleKey = "layout:" + digest(a.extKey)
	}
	if a.same && a.meta.Rule != nil && !(infer && a.meta.Review) {
		re, err := compileLayout(a.meta.Rule.Template)
		if err != nil {
			return fmt.Errorf("invalid stored parser: %w", err)
		}
		a.useRule(re, &ruleReport{layout: *a.meta.Rule, Reused: true, Review: a.meta.Review})
		return nil
	}
	// An already checked, unchanged file needs no more I/O.
	if a.same && a.meta.Probed && !infer {
		return nil
	}
	a.meta.Probed = true
	candidate := a.meta.Rule
	if candidate == nil && a.ruleKey != "" {
		hint, ok := rules[a.ruleKey]
		if !ok {
			raw, err := s.get(ctx, a.ruleKey, &hint)
			if err != nil {
				return err
			}
			ok = raw != nil
		}
		if ok {
			candidate = &hint
		}
	}
	if len(a.sample) == 0 {
		var err error
		a.sample, err = sampleLines(a.f, a.meta.Stamp.Size)
		if err != nil {
			return err
		}
		if err := a.deny.check(a.sample...); err != nil {
			return err
		}
	}
	if len(a.sample) == 0 {
		if infer {
			return errors.New("parser inference needs nonempty samples")
		}
		return nil
	}
	simple := simpleLayout(a.sample[0])
	if candidate == nil && simple.Template == "" && !infer {
		return nil
	}
	lines, err := representative(a.f, a.meta.Stamp.Size)
	if err != nil {
		return err
	}
	if err := a.deny.check(lines...); err != nil {
		return err
	}
	if len(lines) < 3 && infer && candidate == nil {
		return errors.New("parser inference needs at least three sample lines")
	}
	var picked *ruleReport
	var re *regexp.Regexp
	if candidate != nil {
		re, picked, err = checkLayout(*candidate, lines)
		if err == nil {
			picked.Reused = true
		} else if a.meta.Rule != nil && !infer {
			// Retain the previous rule on append. Mismatches stay visible
			// as issues until a caller requests a fresh inference.
			re, err = compileLayout(candidate.Template)
			if err != nil {
				return err
			}
			picked = &ruleReport{layout: *candidate, Reused: true, Checked: len(lines), Review: true}
			for _, line := range lines {
				if re.MatchString(line) {
					picked.Matched++
				}
			}
		}
	}
	if picked == nil && simple.Template != "" && len(lines) >= 3 {
		re, picked, _ = checkLayout(simple, lines)
	}
	if picked == nil && infer {
		var train []string
		for i, line := range lines {
			if i%3 != 2 {
				train = append(train, line)
			}
		}
		if len(train) < 2 {
			return errors.New("parser inference needs at least three sample lines")
		}
		l, err := s.propose(ctx, train)
		if err != nil {
			return err
		}
		re, picked, err = checkLayout(l, lines)
		if err != nil {
			return err
		}
	}
	if picked != nil {
		a.useRule(re, picked)
		if a.ruleKey != "" {
			rules[a.ruleKey] = picked.layout
		}
		if prior != a.parserID() {
			a.meta.Stats = nil
		}
	}
	return nil
}

func (a *source) useRule(re *regexp.Regexp, info *ruleReport) {
	a.rule = info
	a.meta.Review = info.Review
	a.meta.Rule = &info.layout
	a.parse = parser{name: "regex", custom: re}
	a.meta.Names = nil
	for _, n := range re.SubexpNames() {
		if strings.TrimSpace(n) != "" {
			a.meta.Names = append(a.meta.Names, n)
		}
	}
	a.reused = info.Reused
}
