package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	goparser "go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const sourceRows = 240
const sourceBytes = 24576

// A definition is a range of actual input lines. We never reformat source
// or ask a model to reconstruct a body.
type definition struct {
	File string `json:"file"`
	Name string `json:"name"`
	From int    `json:"from"`
	To   int    `json:"to"`
	Seen bool   `json:"seen,omitempty"`
	Text string `json:"text,omitempty"`
}
type decl struct {
	Name     string
	From, To int
	Refs     []string
	file     int
}
type codeFile struct {
	path  string
	src   string
	lines []string
	ns    string
	a     *source
}

func goDecls(f *codeFile) ([]decl, error) {
	fs := token.NewFileSet()
	tree, err := goparser.ParseFile(fs, f.path, f.src, goparser.ParseComments)
	if err != nil {
		return nil, err
	}
	f.ns = filepath.Dir(f.path) + "/" + tree.Name.Name
	var out []decl
	line := func(pos token.Pos) int { return fs.PositionFor(pos, false).Line }
	for _, n := range tree.Decls {
		var names []string
		var recv, typ string
		start := n.Pos()
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Doc != nil {
				start = x.Doc.Pos()
			}
			name := x.Name.Name
			if x.Recv != nil {
				r := x.Recv.List[0]
				if len(r.Names) > 0 {
					recv = r.Names[0].Name
				}
				t := r.Type
				if ptr, ok := t.(*ast.StarExpr); ok {
					t = ptr.X
				}
				switch i := t.(type) {
				case *ast.IndexExpr:
					t = i.X
				case *ast.IndexListExpr:
					t = i.X
				}
				if id, ok := t.(*ast.Ident); ok {
					typ = id.Name
				}
				name = typ + "." + name
			}
			names = []string{name}
		case *ast.GenDecl:
			if x.Tok == token.IMPORT {
				continue
			}
			if x.Doc != nil {
				start = x.Doc.Pos()
			}
			for _, spec := range x.Specs {
				switch y := spec.(type) {
				case *ast.ValueSpec:
					for _, id := range y.Names {
						if id.Name != "_" {
							names = append(names, id.Name)
						}
					}
				case *ast.TypeSpec:
					names = append(names, y.Name.Name)
				}
			}
		}
		refs := map[string]bool{}
		ast.Inspect(n, func(node ast.Node) bool {
			switch x := node.(type) {
			case *ast.SelectorExpr:
				if base, ok := x.X.(*ast.Ident); ok {
					if base.Name == recv && typ != "" {
						refs[typ+"."+x.Sel.Name] = true
					}
				} else {
					ast.Inspect(x.X, func(k ast.Node) bool {
						if id, ok := k.(*ast.Ident); ok && id.Obj != nil && id.Obj.Kind == ast.Fun {
							refs[id.Name] = true
						}
						return true
					})
				}
				return false
			case *ast.Ident:
				if x.Obj != nil && x.Obj.Pos() >= n.Pos() && x.Obj.Pos() <= n.End() {
					return true
				}
				if x.Name != "_" {
					refs[x.Name] = true
				}
			}
			return true
		})
		var keys []string
		for k := range refs {
			keys = append(keys, k)
		}
		for _, name := range names {
			out = append(out, decl{Name: name, From: line(start), To: line(n.End()), Refs: keys})
		}
	}
	return out, nil
}

// Python's isolated parser sees only source strings on stdin. No input file
// is imported, loaded as a module, or evaluated.
const pyIndex = `import ast,json,sys
if sys.version_info < (3, 8):
    raise SystemExit(2)
def index(src):
    tree=ast.parse(src)
    out=[]
    aliases={}
    for node in tree.body:
        if isinstance(node,ast.ImportFrom) and node.module:
            for a in node.names:
                aliases[a.asname or a.name]=node.module.split('.')[-1]+':'+a.name
        if isinstance(node,ast.Import):
            for a in node.names:
                aliases[a.asname or a.name]=a.name.split('.')[-1]+':'
    def add(node,name,owner=''):
        refs=set()
        start=min([node.lineno]+[d.lineno for d in getattr(node,'decorator_list',())])
        local=set()
        if isinstance(node,(ast.FunctionDef,ast.AsyncFunctionDef)):
            local={v.arg for v in ast.walk(node) if isinstance(v,ast.arg)}
            local.update(v.id for v in ast.walk(node) if isinstance(v,ast.Name) and isinstance(v.ctx,ast.Store))
        for v in ast.walk(node):
            if isinstance(v,ast.Name) and isinstance(v.ctx,ast.Load) and v.id not in local:
                refs.add(aliases.get(v.id,v.id))
            if isinstance(v,ast.Attribute) and isinstance(v.value,ast.Name):
                b=v.value.id
                if owner and b in ('self','cls'):
                    refs.add(owner+'.'+v.attr)
                elif b in aliases and aliases[b].endswith(':') and b not in local:
                    refs.add(aliases[b]+v.attr)
        out.append(dict(Name=name,From=start,To=node.end_lineno,Refs=sorted(refs)))
    for node in tree.body:
        if isinstance(node,(ast.FunctionDef,ast.AsyncFunctionDef,ast.ClassDef)):
            add(node,node.name)
            if isinstance(node,ast.ClassDef):
                for m in node.body:
                    if isinstance(m,(ast.FunctionDef,ast.AsyncFunctionDef)):
                        add(m,node.name+'.'+m.name,node.name)
        elif isinstance(node,(ast.Assign,ast.AnnAssign)):
            for t in (node.targets if isinstance(node,ast.Assign) else [node.target]):
                if isinstance(t,ast.Name):
                    add(node,t.id)
    return out
result=[]
for i,src in enumerate(json.load(sys.stdin)):
    try:
        result.append(index(src))
    except SyntaxError as e:
        print(json.dumps(dict(file=i,line=e.lineno)))
        sys.exit(0)
print(json.dumps(dict(items=result)))`

func pythonDecls(ctx context.Context, files []codeFile) ([][]decl, error) {
	python := "python3"
	if runtime.GOOS == "windows" {
		python = "python"
	}
	exe, err := exec.LookPath(python)
	if err != nil || !filepath.IsAbs(exe) {
		return nil, fmt.Errorf("Python source requires Python 3.8+ (%s on PATH)", python)
	}
	var inputs []string
	for i, f := range files {
		files[i].ns = strings.TrimSuffix(filepath.Base(f.path), filepath.Ext(f.path))
		inputs = append(inputs, f.src)
	}
	input, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, "-I", "-B", "-S", "-X", "utf8", "-c", pyIndex)
	cmd.Dir = filepath.Dir(exe)
	hideWindow(cmd)
	for _, n := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP", "TMPDIR", "LOCALAPPDATA", "LANG"} {
		if v, ok := os.LookupEnv(n); ok {
			cmd.Env = append(cmd.Env, n+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+cmd.Dir)
	cmd.Stdin = strings.NewReader(string(input))
	b, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("Python AST parser requires Python 3.8+: %w", err)
	}
	var result struct {
		Items [][]decl
		File  *int
		Line  int
	}
	if json.Unmarshal(b, &result) != nil {
		return nil, errors.New("invalid Python parser output")
	}
	if result.File != nil && *result.File >= 0 && *result.File < len(files) {
		return nil, fmt.Errorf("%s:%d: Python syntax error", files[*result.File].path, result.Line)
	}
	if len(result.Items) != len(files) {
		return nil, errors.New("incomplete Python parser output")
	}
	return result.Items, nil
}

func pickDefinitions(ctx context.Context, files []codeFile, name string, ext string) ([]decl, error) {
	index := make([][]decl, len(files))
	if ext == ".py" {
		var err error
		index, err = pythonDecls(ctx, files)
		if err != nil {
			return nil, err
		}
	} else {
		for i := range files {
			var err error
			index[i], err = goDecls(&files[i])
			if err != nil {
				return nil, err
			}
		}
	}
	var targets []decl
	byName := map[string][]decl{}
	for i, ns := range index {
		for _, n := range ns {
			if n.From < 1 || n.From > n.To || n.To > len(files[i].lines) {
				return nil, errors.New("invalid definition boundary")
			}
			n.file = i
			if n.Name == name {
				targets = append(targets, n)
			}
			key := files[i].ns + ":" + n.Name
			byName[key] = append(byName[key], n)
		}
	}
	if len(targets) != 1 {
		return nil, fmt.Errorf("found %d definitions of %q; specify one definition and its files", len(targets), name)
	}
	entry := targets[0]
	out := []decl{entry}
	for _, k := range entry.Refs {
		if !strings.Contains(k, ":") {
			k = files[entry.file].ns + ":" + k
		}
		deps := byName[k]
		if len(deps) > 1 {
			return nil, fmt.Errorf("ambiguous dependency %q; narrow paths", k)
		}
		if len(deps) == 1 {
			dep := deps[0]
			if dep.file == entry.file && dep.From == entry.From && dep.To == entry.To {
				continue
			}
			out = append(out, dep)
		}
	}
	slices.SortFunc(out[1:], func(a, b decl) int {
		if a.file != b.file {
			return a.file - b.file
		}
		if a.From != b.From {
			return a.From - b.From
		}
		return strings.Compare(a.Name, b.Name)
	})
	return slices.CompactFunc(out, func(a, b decl) bool { return a.file == b.file && a.From == b.From && a.To == b.To }), nil
}

// Store only numeric coordinates. A path set, parser, or content change
// invalidates the selection, even if the entry point itself did not change.
type sourceSelection struct {
	Hash  string
	Spans [][3]int
}

func (p sourceSelection) seen(files []codeFile, hash string) bool {
	if p.Hash != hash || len(p.Spans) == 0 || len(p.Spans) > maxRanges {
		return false
	}
	for _, b := range p.Spans {
		if b[0] < 0 || b[0] >= len(files) || b[1] < 1 || b[2] < b[1] ||
			!files[b[0]].a.seen.prior.covers(int64(b[1]), int64(b[2])) {
			return false
		}
	}
	return true
}

func (s *store) sourceCode(ctx context.Context, in request) (result, error) {
	s.Lock()
	defer s.Unlock()
	if err := s.prune(ctx); err != nil {
		return result{}, err
	}
	paths, err := s.paths(in.Paths)
	if err != nil {
		return result{}, err
	}
	ext := strings.ToLower(filepath.Ext(paths[0]))
	if ext != ".go" && ext != ".py" {
		return result{}, errors.New("source supports .go and .py files")
	}
	files := make([]codeFile, len(paths))
	defer func() {
		for _, f := range files {
			if f.a != nil {
				f.a.f.Close()
			}
		}
	}()
	track := in.Session != "" && !in.Full
	var hashes []string
	for i, path := range paths {
		if strings.ToLower(filepath.Ext(path)) != ext {
			return result{}, errors.New("use one source language per request")
		}
		a, e := s.openVerified(ctx, path, "", "", nil, false, map[string]string{}, true)
		if e != nil {
			return result{}, e
		}
		files[i].a = a
		files[i].path = path
		if track {
			if e := s.loadView(ctx, in, a); e != nil {
				return result{}, e
			}
			hashes = append(hashes, a.meta.Stamp.Hash)
		}
	}
	var cache change
	var scope sourceSelection
	if track {
		cache.key = "symbol:" + digest(s.dir, in.Session, in.Symbol, digest(paths...))
		cache.check = true
		cache.previous, err = s.get(ctx, cache.key, &scope)
		if err != nil {
			return result{}, err
		}
		hash := digest(version, digest(hashes...))
		if !in.Again && scope.seen(files, hash) {
			for _, f := range files {
				if e := f.a.confirm(s); e != nil {
					return result{}, e
				}
			}
			r := result{Code: []definition{{Name: in.Symbol, Seen: true}}}
			for range scope.Spans[1:] {
				r.Code = append(r.Code, definition{Seen: true})
			}
			cache.value = scope
			r.deliver = []change{cache}
			return r, nil
		}
		scope = sourceSelection{Hash: hash}
	}
	remaining := int64(16 << 20)
	for i, path := range paths {
		a := files[i].a
		if s.mcpMode {
			if a.meta.Stamp.Size > remaining {
				return result{}, errors.New("MCP symbol inputs exceed 16 MiB")
			}
			remaining -= a.meta.Stamp.Size
		}
		raw, e := io.ReadAll(io.NewSectionReader(a.f, 0, a.meta.Stamp.Size))
		if e != nil {
			return result{}, e
		}
		src := strings.TrimPrefix(string(raw), "\uFEFF")
		if !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
			return result{}, fmt.Errorf("%s: expected UTF-8 source", path)
		}
		files[i].src = strings.ReplaceAll(src, "\r\n", "\n")
		files[i].lines = strings.Split(files[i].src, "\n")
		if err := s.deny.check(files[i].lines...); err != nil {
			return result{}, err
		}
	}
	chosen, err := pickDefinitions(ctx, files, in.Symbol, ext)
	if err != nil {
		return result{}, err
	}
	if in.MaxRows == 0 {
		in.MaxRows = sourceRows
	}
	if in.MaxBytes == 0 {
		in.MaxBytes = sourceBytes
	}
	var r result
	for _, n := range chosen {
		if track && len(chosen) <= maxRanges {
			scope.Spans = append(scope.Spans, [3]int{n.file, n.From, n.To})
		}
		f := files[n.file]
		b := definition{File: f.path, Name: n.Name, From: n.From, To: n.To}
		v := f.a.seen
		// Either return the whole definition or an explicit pointer to it.
		if v != nil && v.hide(int64(n.From), int64(n.To)) {
			b.Seen = true
		} else {
			body := strings.Join(f.lines[n.From-1:n.To], "\n")
			size := n.To - n.From + 1
			if in.MaxRows < size || in.MaxBytes < len(body) {
				r.Truncated = true
				r.Code = append(r.Code, b)
				break
			}
			b.Text = body
			in.MaxRows -= size
			in.MaxBytes -= len(body)
			if v != nil {
				v.add(int64(n.From), int64(n.To))
			}
		}
		r.Code = append(r.Code, b)
	}
	for _, f := range files {
		if err := f.a.confirm(s); err != nil {
			return result{}, err
		}
		if v := f.a.seen; v != nil && !v.overflow && !r.Truncated && (len(v.omitted) > 0 || !slices.Equal(v.mark.Ranges, v.prior)) {
			r.deliver = append(r.deliver, v.update())
		}
	}
	if len(scope.Spans) > 0 && !r.Truncated {
		cache.value = scope
		r.deliver = append(r.deliver, cache)
	}
	return r, nil
}

func renderCode(r result) string {
	if len(r.Code) > 0 && !r.Truncated && !slices.ContainsFunc(r.Code, func(d definition) bool { return !d.Seen }) {
		return fmt.Sprintf("seen %s +%d refs", r.Code[0].Name, len(r.Code)-1)
	}
	var b strings.Builder
	if r.Truncated {
		b.WriteString("truncated; increase max_rows or max_bytes\n")
	}
	for i, v := range r.Code {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i > 0 {
			b.WriteString("ref ")
		}
		fmt.Fprintf(&b, "%s:%d-%d %s", strconv.Quote(v.File), v.From, v.To, v.Name)
		if v.Seen {
			b.WriteString(" seen")
		} else if v.Text == "" {
			b.WriteString(" omitted")
		} else {
			b.WriteString("\n" + v.Text)
		}
	}
	return b.String()
}
