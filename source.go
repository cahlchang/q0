package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	hotSize   = 1 << 20
	maxPoints = 256
	blockSize = 256 << 10
)

type stamp struct {
	ID             string
	Size, Modified int64
	Hash           string
	Strict         bool
}

type point struct{ Line, Offset int64 }

// Delta-coded bookmarks cost about 7 bytes per anchor in the metadata,
// including JSON's base64 wrapper for a typical 256 KiB interval.
type anchors []point

func (idx anchors) MarshalJSON() ([]byte, error) {
	var packed []byte
	var prev point
	for _, p := range idx {
		packed = binary.AppendUvarint(packed, uint64(p.Line-prev.Line))
		packed = binary.AppendUvarint(packed, uint64(p.Offset-prev.Offset))
		prev = p
	}
	return json.Marshal(packed)
}

func (idx *anchors) UnmarshalJSON(raw []byte) error {
	var packed []byte
	if err := json.Unmarshal(raw, &packed); err != nil {
		return err
	}
	var p point
	for len(packed) > 0 {
		lines, n := binary.Uvarint(packed)
		if n <= 0 || lines == 0 {
			return errors.New("invalid index line")
		}
		offset, m := binary.Uvarint(packed[n:])
		if m <= 0 || offset == 0 || len(*idx) >= maxPoints {
			return errors.New("invalid index position")
		}
		next := point{p.Line + int64(lines), p.Offset + int64(offset)}
		if next.Line <= p.Line || next.Offset <= p.Offset {
			return errors.New("invalid index delta")
		}
		*idx = append(*idx, next)
		p = next
		packed = packed[n+m:]
	}
	return nil
}

type metadata struct {
	Review bool    `json:",omitempty"`
	Rule   *layout `json:",omitempty"`
	Probed bool    `json:",omitempty"`
	Stamp  stamp
	Kind   string
	Names  []string `json:",omitempty"`
	Uses   int
	Index  anchors `json:",omitempty"`
	Stats  *counts `json:",omitempty"`
}
type checkpoint struct {
	Parser string `json:",omitempty"`
	Stamp  stamp
	Next   point
}

type source struct {
	bounded                    bool
	deny                       contentPolicy
	same                       bool
	sample                     []string
	rule                       *ruleReport
	diff                       *difference
	ruleKey, cursorParser      string
	f                          *os.File
	path, key, extKey          string
	old, oldCursor             []byte
	meta                       metadata
	parse                      parser
	from                       point
	cursorKey                  string
	last                       point
	skipped, done, reused, hot bool
	read, seek                 int64
	reset                      bool
	seen                       *readView
	watch                      *watchStats
}

func (s *store) paths(patterns []string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, errors.New("specify relative paths or globs")
	}
	if s.mcpMode {
		return s.scopedPaths(patterns)
	}
	var names []string
	for _, pattern := range patterns {
		p := filepath.ToSlash(pattern)
		if !fs.ValidPath(p) || !filepath.IsLocal(pattern) || p == "." || strings.ContainsRune(p, 0) {
			return nil, fmt.Errorf("invalid path %q", pattern)
		}
		if strings.ContainsAny(p, "*?[") {
			if _, err := s.root.Stat(pattern); err != nil {
				matches, e := fs.Glob(s.root.FS(), p)
				if e != nil {
					return nil, e
				}
				if len(matches) == 0 {
					return nil, fmt.Errorf("no files match %q", p)
				}
				for _, name := range matches {
					fi, e := s.root.Stat(filepath.FromSlash(name))
					if e != nil {
						return nil, e
					}
					if fi.Mode().IsRegular() {
						names = append(names, name)
					}
				}
				continue
			}
		}
		names = append(names, p)
	}
	slices.Sort(names)
	if len(names) == 0 {
		return nil, errors.New("no regular files")
	}
	return slices.Compact(names), nil
}

// Unchanged files use stat only. For growing files compare windows from
// the old prefix. Strict mode hashes every byte, including on cache hits.
func fingerprint(f *os.File, size int64, strict bool) (string, error) {
	h := sha256.New()
	const n = 1024
	if strict || size <= 4*n {
		if _, e := io.CopyN(h, io.NewSectionReader(f, 0, size), size); e != nil {
			return "", e
		}
	} else {
		var buf [n]byte
		for _, off := range []int64{0, size / 3, 2 * size / 3, size - n} {
			if _, e := f.ReadAt(buf[:], off); e != nil {
				return "", e
			}
			h.Write(buf[:])
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (st stamp) matches(old stamp) bool {
	return st.ID == old.ID && st.Size == old.Size && st.Modified == old.Modified && st.Strict == old.Strict
}

func (a *source) status(old stamp) (same, grown bool, err error) {
	cur := a.meta.Stamp
	if old.ID != cur.ID || old.Strict != cur.Strict {
		return false, false, nil
	}
	if old.Size == cur.Size {
		return cur.matches(old) && cur.Hash == old.Hash, false, nil
	}
	if old.Size > cur.Size || old.Size == 0 {
		return false, false, nil
	}
	prev, e := fingerprint(a.f, old.Size, cur.Strict)
	return false, e == nil && prev == old.Hash, e
}

func (s *store) open(ctx context.Context, path, expr, delta string, re *regexp.Regexp, describe bool, hints map[string]string) (*source, error) {
	return s.openVerified(ctx, path, expr, delta, re, describe, hints, s.strict)
}

func (s *store) openVerified(ctx context.Context, path, expr, delta string, re *regexp.Regexp, describe bool, hints map[string]string, strict bool) (*source, error) {
	name := filepath.FromSlash(path)
	fi, err := s.root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("regular text files only")
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(s.dir, name))
	if err != nil {
		return nil, err
	}
	if rel, e := filepath.Rel(s.dir, resolved); e != nil || !filepath.IsLocal(rel) {
		return nil, errors.New("file outside configured root")
	} else if privatePath(rel) || privatePath(name) {
		return nil, errors.New("management data is private")
	} else if s.mcpMode && (!s.policy.permits(rel) || !s.policy.permits(name)) {
		return nil, errScope
	}
	if rel, e := filepath.Rel(s.state, resolved); s.state != "" && e == nil && filepath.IsLocal(rel) {
		return nil, errors.New("management data is private")
	}
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	fail := func(e error) (*source, error) { f.Close(); return nil, e }
	info, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if !os.SameFile(fi, info) {
		return fail(errors.New("file replaced while opening"))
	}
	if !singleLink(f, info) {
		return fail(errors.New("cannot verify a single link to the file"))
	}
	id, err := identity(f, info)
	if err != nil {
		return fail(err)
	}
	a := &source{path: path, f: f, key: "file:" + digest(s.dir, path, expr), from: point{1, 0}, bounded: s.mcpMode}
	a.deny = s.deny
	ext := strings.ToLower(filepath.Ext(path))
	if ext != "" && re == nil {
		a.extKey = "ext:" + digest(s.dir, ext)
	}
	a.old, err = s.get(ctx, a.key, &a.meta)
	if err != nil {
		return fail(err)
	}
	prev := a.meta.Stamp
	st := stamp{ID: id, Size: info.Size(), Modified: info.ModTime().UnixNano(), Strict: strict}
	if !strict && st.matches(prev) {
		st.Hash = prev.Hash
	} else {
		st.Hash, err = fingerprint(f, st.Size, strict)
		if err != nil {
			return fail(err)
		}
	}
	a.meta.Stamp = st
	same, grown, err := a.status(prev)
	if err != nil {
		return fail(err)
	}
	a.same = same
	if !same && !grown {
		a.meta = metadata{Stamp: st}
	}
	if grown && a.meta.Stats != nil && a.meta.Stats.Partial {
		// A final unterminated line may now carry different values.
		a.meta.Stats = nil
	}
	if !same && a.meta.Stats != nil && a.meta.Stats.Next.Offset == 0 {
		a.meta.Stats = nil
	}
	if delta != "" {
		a.cursorKey = "cursor:" + digest(a.key, delta)
		var mark checkpoint
		a.oldCursor, err = s.get(ctx, a.cursorKey, &mark)
		if err != nil {
			return fail(err)
		}
		sameCursor, appendCursor, e := a.status(mark.Stamp)
		if e != nil {
			return fail(e)
		}
		a.cursorParser = mark.Parser
		a.skipped = sameCursor
		a.reset = a.oldCursor != nil && !sameCursor && !appendCursor
		if sameCursor || appendCursor {
			a.from = mark.Next
		}
	}
	a.meta.Uses++
	a.hot = st.Size >= hotSize && a.meta.Uses >= 2
	needsHeader := a.meta.Kind == "csv" || a.meta.Kind == "tsv"
	statsReady := describe && a.meta.Stats != nil && a.meta.Stats.Next.Offset == st.Size
	if same && a.meta.Kind != "" && (statsReady || !needsHeader) {
		a.parse = parser{name: a.meta.Kind, custom: re}
		a.reused = true
	} else {
		hint := a.meta.Kind
		if hint == "" {
			hint = hints[a.extKey]
		}
		if hint == "" && a.extKey != "" {
			if _, e := s.get(ctx, a.extKey, &hint); e != nil {
				return fail(e)
			}
		}
		sample, e := sampleLines(f, st.Size)
		if e != nil {
			return fail(e)
		}
		if e := a.deny.check(sample...); e != nil {
			return fail(e)
		}
		a.sample = sample
		a.parse, a.reused = detect(sample, hint, re)
		a.meta.Names = a.parse.names(sample)
		if a.meta.Kind != "" && a.meta.Kind != a.parse.name {
			a.meta.Stats = nil
			a.from = point{1, 0}
		}
		a.meta.Kind = a.parse.name
	}
	if a.extKey != "" && st.Size > 0 {
		hints[a.extKey] = a.parse.name
	}
	return a, nil
}

func privatePath(name string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(name), "/") {
		if strings.EqualFold(part, ".logsql") || strings.EqualFold(part, keyFolder) || strings.EqualFold(part, stateKeyFile) {
			return true
		}
	}
	return false
}

func sampleLines(f *os.File, size int64) ([]string, error) {
	n := min(size, 64<<10)
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return nil, err
	}
	if bytes.IndexByte(buf, 0) >= 0 {
		return nil, errors.New("expected UTF-8 text, found NUL")
	}
	lines := bytes.SplitN(bytes.TrimPrefix(buf, []byte("\uFEFF")), []byte{'\n'}, 10)
	if size > n || len(lines) == 10 {
		lines = lines[:len(lines)-1]
	}
	var out []string
	for _, b := range lines {
		if len(b) > 0 {
			out = append(out, strings.TrimSuffix(string(b), "\r"))
		}
	}
	return out, nil
}

func (a *source) confirm(s *store) error {
	fi, e := s.root.Stat(filepath.FromSlash(a.path))
	if e != nil {
		return e
	}
	now, e := a.f.Stat()
	if e != nil {
		return e
	}
	st := a.meta.Stamp
	if !os.SameFile(fi, now) || now.Size() != st.Size || now.ModTime().UnixNano() != st.Modified {
		return fmt.Errorf("%s changed during read; checkpoint unchanged", a.path)
	}
	return nil
}

// Sparse anchors are at physical line starts, never inside a UTF-8 rune.
// Increase the stride for very large files. At most 256 (line,offset) pairs.
func (a *source) anchor(p point) {
	if !a.hot {
		return
	}
	idx := a.meta.Index
	stride := max(int64(blockSize), a.meta.Stamp.Size/maxPoints+1)
	last := int64(0)
	if len(idx) > 0 {
		last = idx[len(idx)-1].Offset
	}
	if p.Offset-last < stride {
		return
	}
	if len(idx) >= maxPoints {
		small := idx[:0]
		for i := 1; i < len(idx); i += 2 {
			small = append(small, idx[i])
		}
		idx = small
	}
	a.meta.Index = append(idx, p)
}

type reader struct {
	a  *source
	br *bufio.Reader
	p  point
}

func (a *source) reader(low int64) *reader {
	start := a.from
	if n, _ := slices.BinarySearchFunc(a.meta.Index, low, func(p point, x int64) int {
		if p.Line <= x {
			return -1
		}
		return 1
	}); n > 0 && a.meta.Index[n-1].Offset > start.Offset {
		start = a.meta.Index[n-1]
		a.seek = max(a.seek, start.Offset)
	}
	return &reader{a, bufio.NewReaderSize(io.NewSectionReader(a.f, start.Offset, a.meta.Stamp.Size-start.Offset), 64<<10), start}
}

func (r *reader) next(ctx context.Context) (point, string, error) {
	if err := ctx.Err(); err != nil {
		return point{}, "", err
	}
	p, a := r.p, r.a
	var b []byte
	var err error
	if !a.bounded {
		b, err = r.br.ReadBytes('\n')
	} else {
		for {
			var part []byte
			part, err = r.br.ReadSlice('\n')
			if len(part) > maxInputLine-len(b) {
				return p, "", errors.New("MCP input line exceeds 8 MiB")
			}
			b = append(b, part...)
			if err != bufio.ErrBufferFull {
				break
			}
			if e := ctx.Err(); e != nil {
				return p, "", e
			}
		}
	}
	a.read += int64(len(b))
	if errors.Is(err, io.EOF) {
		if len(b) == 0 || a.cursorKey != "" {
			a.done = true
			a.last = p
			return p, "", io.EOF
		}
	} else if err != nil {
		return p, "", err
	}
	a.anchor(p)
	r.p = point{p.Line + 1, p.Offset + int64(len(b))}
	b = bytes.TrimSuffix(bytes.TrimSuffix(b, []byte{'\n'}), []byte{'\r'})
	if p.Offset == 0 {
		b = bytes.TrimPrefix(b, []byte("\uFEFF"))
	}
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return p, "", fmt.Errorf("%s:%d is not UTF-8 text", a.path, p.Line)
	}
	if a.deny.blocked(b) {
		return p, "", errCredential
	}
	return p, string(b), nil
}
