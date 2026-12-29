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

func (t *table) query(in request, out *result) error {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetInterrupt(t.ctx)
	// Bound individual expressions before allocating a potentially huge
	// value (for example a generated blob), ahead of reply truncation.
	db.Limit(sqlite.LIMIT_LENGTH, 64<<20)
	db.Limit(sqlite.LIMIT_SQL_LENGTH, 1<<20)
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
		row := make([]any, len(out.Columns))
		if err = stmt.Columns(row...); err != nil {
			return err
		}
		if in.tracking() {
			view := views[row[0].(string)]
			n := row[1].(int64)
			if view.hide(n, n) {
				continue
			}
			view.add(n, n)
		}
		if len(out.Rows) >= in.MaxRows {
			out.Truncated = true
			break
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
