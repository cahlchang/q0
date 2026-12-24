package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Store only a digest-backed file stamp and line ranges, never returned data.
// An unnamed one-shot CLI cannot know whether two readers share a context.
func defaultSession() string {
	if v, ok := os.LookupEnv("Q0_SESSION"); ok {
		return v
	}
	return os.Getenv("CODEX_THREAD_ID")
}

func (in request) tracking() bool {
	return in.Session != "" && in.lineRows && !in.Full && !in.Changes && !in.Infer
}

func prepareMode(in *request, inspect bool) error {
	modes := 0
	for _, on := range []bool{in.Lines != "", in.SQL != "", in.Filter != "", in.Watch, in.Symbol != ""} {
		if on {
			modes++
		}
	}
	if modes > 1 || inspect && modes > 0 {
		return errors.New("choose just one of lines, sql, filter, watch or symbol")
	}
	if in.Review && in.Filter == "" {
		return errors.New("review needs a filter")
	}
	if (in.Symbol != "" || in.Watch || in.Lines != "") && (in.Pattern != "" || in.Infer || in.Changes) {
		return errors.New("lines, watch and symbol have their own parsing and change rules")
	}
	if in.MaxRows < 0 || in.MaxBytes < 0 {
		return errors.New("response limits must be positive")
	}
	if in.Lines != "" {
		return (searchFlags{lines: in.Lines}).prepare(in)
	}
	if in.Watch {
		in.SQL = watchSQL
		in.Changes = true
	}
	return nil
}

type interval [2]int64
type intervals []interval

const maxRanges = 128

func (rs intervals) covers(lo, hi int64) bool {
	i, _ := slices.BinarySearchFunc(rs, lo, func(r interval, n int64) int {
		if r[1] < n {
			return -1
		}
		if r[0] > n {
			return 1
		}
		return 0
	})
	return i < len(rs) && rs[i][0] <= lo && rs[i][1] >= hi
}

func (rs intervals) insert(lo, hi int64) intervals {
	i := 0
	for i < len(rs) && rs[i][1] < lo-1 {
		i++
	}
	j := i
	for j < len(rs) && rs[j][0]-1 <= hi {
		lo = min(lo, rs[j][0])
		hi = max(hi, rs[j][1])
		j++
	}
	return slices.Replace(rs, i, j, interval{lo, hi})
}
func (rs intervals) String() string {
	var spans []string
	for _, r := range rs {
		n := strconv.FormatInt(r[0], 10)
		if r[0] != r[1] {
			n += "-" + strconv.FormatInt(r[1], 10)
		}
		spans = append(spans, n)
	}
	return strings.Join(spans, ",")
}

type readMark struct {
	Stamp   stamp
	Partial bool
	Ranges  intervals
}
type readView struct {
	key            string
	prev           []byte
	mark           readMark
	prior, omitted intervals
	overflow       bool
}

func (s *store) loadView(ctx context.Context, in request, a *source) error {
	v := &readView{key: "seen:" + digest(s.dir, in.Session, a.path)}
	var old readMark
	b, err := s.get(ctx, v.key, &old)
	if err != nil {
		return err
	}
	v.prev = b
	if b != nil {
		if len(old.Ranges) > maxRanges {
			return errors.New("invalid read state")
		}
		var last int64
		for _, r := range old.Ranges {
			if r[0] <= last || r[1] < r[0] {
				return errors.New("invalid read range")
			}
			last = r[1]
		}
		same, appendOnly, e := a.status(old.Stamp)
		if e != nil {
			return e
		}
		// A partly written final line can change even on an append.
		if same || appendOnly && !old.Partial {
			v.mark.Ranges = slices.Clone(old.Ranges)
			if !in.Again && (a.rule == nil || !a.rule.Review) {
				v.prior = old.Ranges
			}
		}
	}
	v.mark.Stamp = a.meta.Stamp
	if size := a.meta.Stamp.Size; size > 0 {
		var end [1]byte
		if _, err := a.f.ReadAt(end[:], size-1); err != nil {
			return err
		}
		v.mark.Partial = end[0] != '\n'
	}
	a.seen = v
	if in.span[0] > 0 && v.hide(in.span[0], in.span[1]) {
		a.skipped = true
	}
	return nil
}

func (v *readView) hide(lo, hi int64) bool {
	if len(v.omitted) >= maxRanges || !v.prior.covers(lo, hi) {
		return false
	}
	v.omitted = v.omitted.insert(lo, hi)
	return true
}

func (v *readView) add(lo, hi int64) {
	if v.overflow {
		return
	}
	v.mark.Ranges = v.mark.Ranges.insert(lo, hi)
	// Forget excess history rather than joining disjoint intervals over gaps.
	if len(v.mark.Ranges) > maxRanges {
		v.overflow = true
	}
}
func (v *readView) update() change {
	return change{key: v.key, value: v.mark, previous: v.prev, check: true}
}

// The CLI commits after a successful write. For stdio MCP the last observable
// step is building the reply. The client can always request another copy.
func (s *store) delivered(ctx context.Context, r result) error {
	if len(r.deliver) == 0 || r.Truncated {
		return nil
	}
	if err := s.commit(ctx, r.deliver); err != nil {
		return fmt.Errorf("delivery checkpoint: %w", err)
	}
	return nil
}
