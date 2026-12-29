package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	sqlite "github.com/ncruces/go-sqlite3"
	sqre "github.com/ncruces/go-sqlite3/ext/regexp"
)

type table struct {
	mcpMode     bool
	strictLevel bool
	ctx         context.Context
	files       []*source
	problem     error
}

func (t *table) connect(db *sqlite.Conn, _, _, _ string, _ ...string) (*table, error) {
	return t, db.DeclareVTab("CREATE TABLE logs(file TEXT,line INTEGER,offset INTEGER,text TEXT,level TEXT,ts TEXT,message TEXT,fields TEXT,format TEXT,issue TEXT)")
}

// Push integer line bounds down to the reader. SQLite rechecks every
// condition to preserve its type affinity and NULL semantics.
func (t *table) BestIndex(info *sqlite.IndexInfo) error {
	var ops []byte
	for i, c := range info.Constraint {
		if !c.Usable || c.Column != 1 {
			continue
		}
		switch c.Op {
		case sqlite.INDEX_CONSTRAINT_EQ, sqlite.INDEX_CONSTRAINT_GE, sqlite.INDEX_CONSTRAINT_GT, sqlite.INDEX_CONSTRAINT_LT, sqlite.INDEX_CONSTRAINT_LE:
			ops = append(ops, byte(c.Op))
			info.ConstraintUsage[i].ArgvIndex = len(ops)
		}
	}
	info.IdxStr = string(ops)
	info.EstimatedCost = 100000
	if len(ops) > 0 {
		info.EstimatedCost = 1000
	}
	return nil
}

type cursor struct {
	t           *table
	nextFile    int
	r           *reader
	lo, hi      int64
	p           point
	rowid, base int64
	text        string
	parsed      *record
	eof         bool
}

func (t *table) Open() (sqlite.VTabCursor, error) { return &cursor{t: t}, nil }
func (c *cursor) EOF() bool                       { return c.eof }
func (c *cursor) RowID() (int64, error)           { return c.rowid, nil }

func (c *cursor) Filter(_ int, ops string, values ...sqlite.Value) error {
	*c = cursor{t: c.t, lo: 1, hi: math.MaxInt64}
	for i, v := range values {
		if v.Type() != sqlite.INTEGER {
			continue
		}
		x := v.Int64()
		switch sqlite.IndexConstraintOp(ops[i]) {
		case sqlite.INDEX_CONSTRAINT_EQ:
			c.lo = max(c.lo, x)
			c.hi = min(c.hi, x)
		case sqlite.INDEX_CONSTRAINT_GE:
			c.lo = max(c.lo, x)
		case sqlite.INDEX_CONSTRAINT_GT:
			if x < math.MaxInt64 {
				c.lo = max(c.lo, x+1)
			}
		case sqlite.INDEX_CONSTRAINT_LE:
			c.hi = min(c.hi, x)
		case sqlite.INDEX_CONSTRAINT_LT:
			if x > math.MinInt64 {
				c.hi = min(c.hi, x-1)
			}
		}
	}
	return c.Next()
}

func (c *cursor) Next() error {
	for {
		if c.r == nil {
			if c.nextFile == len(c.t.files) {
				c.eof = true
				return nil
			}
			if c.nextFile > 0 {
				c.base += c.t.files[c.nextFile-1].meta.Stamp.Size + 1
			}
			a := c.t.files[c.nextFile]
			c.nextFile++
			if a.skipped || c.lo > c.hi {
				continue
			}
			c.r = a.reader(c.lo)
		}
		if c.r.p.Line > c.hi {
			c.r = nil
			continue
		}
		p, text, e := c.r.next(c.t.ctx)
		if e == io.EOF {
			c.r = nil
			continue
		}
		if e != nil {
			c.t.problem = e
			return e
		}
		if p.Line < c.lo {
			continue
		}
		c.rowid = c.base + p.Line
		c.p, c.text, c.parsed = p, text, nil
		return nil
	}
}

func (c *cursor) Column(ctx sqlite.Context, n int) error {
	a := c.r.a
	switch n {
	case 0:
		ctx.ResultText(a.path)
	case 1:
		ctx.ResultInt64(c.p.Line)
	case 2:
		ctx.ResultInt64(c.p.Offset)
	case 3:
		ctx.ResultText(c.text)
	case 8:
		ctx.ResultText(a.parse.name)
	default:
		if c.parsed == nil {
			r := a.parse.parse(c.p.Line, c.text)
			c.parsed = &r
		}
		r := c.parsed
		var value string
		switch n {
		case 4:
			value = r.level
			if c.t.strictLevel {
				value = explicitLevel(a.parse.name, c.text, r)
			}
		case 5:
			value = r.ts
		case 6:
			ctx.ResultText(r.message)
			return nil
		case 7:
			value = r.fields
		case 9:
			value = r.issue
		}
		if value == "" {
			ctx.ResultNull()
		} else {
			ctx.ResultText(value)
		}
	}
	return nil
}

func allow(op sqlite.AuthorizerActionCode, object, fn, _, _ string) sqlite.AuthorizerReturnCode {
	switch op {
	case sqlite.AUTH_SELECT, sqlite.AUTH_RECURSIVE:
		return sqlite.AUTH_OK
	case sqlite.AUTH_READ:
		if object == "logs" || object == "json_each" || object == "json_tree" {
			return sqlite.AUTH_OK
		}
	case sqlite.AUTH_FUNCTION:
		switch strings.ToLower(fn) {
		case "load_extension", "readfile", "writefile", "fts3_tokenizer", "eval":
			return sqlite.AUTH_DENY
		}
		return sqlite.AUTH_OK
	}
	return sqlite.AUTH_DENY
}

const (
	maxQueryBytes = 128 << 10
	maxReplyBytes = 4 << 20
	maxReplyRows  = 10000
	maxInputLine  = 8 << 20
)

func (t *table) query(in request, out *result) (err error) {
	// go-sqlite3 v0.39.1 reports SQLITE_NOMEM as a panic. Scope recovery
	// to this disposable connection and propagate all unrelated failures.
	defer func() {
		if v := recover(); v != nil {
			if e, ok := v.(error); !ok || e.Error() != "sqlite3: out of memory" {
				panic(v)
			}
			err = errors.New("SQLite memory or statement complexity limit exceeded")
		}
	}()
	ctx := t.ctx
	if t.mcpMode {
		if len(in.SQL) > maxQueryBytes {
			return errors.New("SQL exceeds 128 KiB")
		}
		ctx = sqlite.WithMaxMemory(ctx, 128<<20)
	}
	db, err := sqlite.OpenContext(ctx, ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetInterrupt(t.ctx)
	if _, err = db.Config(sqlite.DBCONFIG_DEFENSIVE, true); err != nil {
		return err
	}
	// Bound individual expressions before allocating a potentially huge
	// value (for example a generated blob), ahead of reply truncation.
	db.Limit(sqlite.LIMIT_LENGTH, 64<<20)
	db.Limit(sqlite.LIMIT_SQL_LENGTH, 1<<20)
	db.Limit(sqlite.LIMIT_ATTACHED, 0)
	db.Limit(sqlite.LIMIT_WORKER_THREADS, 0)
	if t.mcpMode {
		db.HardHeapLimit(96 << 20)
		db.Limit(sqlite.LIMIT_LENGTH, maxInputLine)
		db.Limit(sqlite.LIMIT_SQL_LENGTH, maxQueryBytes)
		db.Limit(sqlite.LIMIT_COLUMN, 128)
		db.Limit(sqlite.LIMIT_EXPR_DEPTH, 100)
		db.Limit(sqlite.LIMIT_PARSER_DEPTH, 200)
		db.Limit(sqlite.LIMIT_COMPOUND_SELECT, 32)
		db.Limit(sqlite.LIMIT_VDBE_OP, 100000)
		db.Limit(sqlite.LIMIT_FUNCTION_ARG, 64)
		db.Limit(sqlite.LIMIT_LIKE_PATTERN_LENGTH, 4096)
	}
	if err = db.Exec("PRAGMA temp_store=MEMORY; PRAGMA query_only=ON"); err != nil {
		return err
	}
	if err = sqre.Register(db); err != nil {
		return err
	}
	if err = sqlite.CreateModule(db, "logs", nil, t.connect); err != nil {
		return err
	}
	// Resolve the trusted module before restricting subsequent user SQL.
	if err = db.Exec("SELECT 1 FROM logs LIMIT 0; SELECT 1 FROM json_each('[]') LIMIT 0; SELECT 1 FROM json_tree('[]') LIMIT 0"); err != nil {
		return err
	}
	if err = db.SetAuthorizer(allow); err != nil {
		return err
	}
	if strings.ContainsRune(in.SQL, 0) {
		return errors.New("invalid SQL")
	}
	stmt, rest, err := db.Prepare(in.SQL)
	if err != nil {
		return err
	}
	if stmt == nil {
		return errors.New("SQL required")
	}
	defer stmt.Close()
	if strings.TrimSpace(rest) != "" || !stmt.ReadOnly() || stmt.ColumnCount() == 0 || stmt.BindCount() != 0 {
		return errors.New("expected a single read-only SELECT on logs, with no placeholders")
	}
	for i := 0; i < stmt.ColumnCount(); i++ {
		out.Columns = append(out.Columns, stmt.ColumnName(i))
	}
	used := 0
	views := map[string]*readView{}
	if in.tracking() {
		for _, a := range t.files {
			views[a.path] = a.seen
		}
	}
	for stmt.Step() {
		// Only visible rows count toward the limit. Tracked queries always
		// begin with file and line, so we can skip seen rows without copying text.
		var view *readView
		var line int64
		if in.tracking() {
			view = views[stmt.ColumnText(0)]
			line = stmt.ColumnInt64(1)
			if view.hide(line, line) {
				continue
			}
		}
		if len(out.Rows) >= in.MaxRows {
			out.Truncated = true
			break
		}
		if t.mcpMode {
			// Repeated references to the same expression can be inexpensive
			// inside SQLite and large when copied into Go and marshaled.
			size := 0
			for i := range out.Columns {
				switch stmt.ColumnType(i) {
				case sqlite.TEXT:
					size += len(stmt.ColumnRawText(i))
				case sqlite.BLOB:
					size += len(stmt.ColumnRawBlob(i))
				}
				if size > maxReplyBytes {
					return errors.New("SQL row exceeds 4 MiB; select smaller values with substr()")
				}
			}
		}
		row := make([]any, len(out.Columns))
		if err = stmt.Columns(row...); err != nil {
			return err
		}
		data, e := json.Marshal(row)
		if e != nil {
			return fmt.Errorf("SQL output: %w", e)
		}
		if used+len(data) > in.MaxBytes {
			if used == 0 {
				return fmt.Errorf("first row needs %d bytes: use substr() or increase max_bytes", len(data))
			}
			out.Truncated = true
			break
		}
		if view != nil {
			view.add(line, line)
		}
		out.Rows = append(out.Rows, row)
		used += len(data)
	}
	if t.problem != nil {
		return t.problem
	}
	if err = stmt.Err(); err != nil {
		return err
	}
	return t.ctx.Err()
}
