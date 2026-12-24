package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	sqlite "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
)

// SQLite stores derived state only. Queries use a different connection and
// never see the management database or a table of copied log records.
type store struct {
	sync.Mutex
	inference  sync.Mutex
	summaries  sync.Mutex
	db         *sql.DB
	root       *os.Root
	dir, state string
	session    string
	ttl        time.Duration
	strict     bool
	model      provider
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, s := range parts {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func newStore(dir, state string, days int) (*store, error) {
	if days < 1 || days > 36500 {
		return nil, errors.New("ttl-days must be 1..36500")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	fail := func(e error) (*store, error) { root.Close(); return nil, e }
	if state == "" {
		state = filepath.Join(dir, ".logsql")
		if fi, e := os.Lstat(state); e == nil && !fi.IsDir() {
			return fail(errors.New(".logsql must be a real directory"))
		}
	}
	if err = os.MkdirAll(state, 0700); err != nil {
		return fail(err)
	}
	state, err = filepath.Abs(state)
	if err != nil {
		return fail(err)
	}
	state, err = filepath.EvalSymlinks(state)
	if err != nil {
		return fail(err)
	}
	path := filepath.Join(state, "state.sqlite3")
	if fi, e := os.Lstat(path); e == nil && !fi.Mode().IsRegular() {
		return fail(errors.New("invalid state file"))
	}
	db, err := driver.Open(path, func(c *sqlite.Conn) error { return c.BusyTimeout(4 * time.Second) })
	if err != nil {
		return fail(err)
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE TABLE IF NOT EXISTS cache(k TEXT PRIMARY KEY, body BLOB NOT NULL, seen INTEGER NOT NULL) WITHOUT ROWID; CREATE INDEX IF NOT EXISTS last_seen ON cache(seen)")
	if err != nil {
		db.Close()
		return fail(err)
	}
	return &store{root: root, db: db, dir: dir, state: state, ttl: time.Duration(days) * 24 * time.Hour}, nil
}

func (s *store) close() { s.root.Close(); s.db.Close() }

func (s *store) prune(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM cache WHERE seen < ?", time.Now().Add(-s.ttl).Unix())
	return err
}

func (s *store) get(ctx context.Context, k string, dst any) ([]byte, error) {
	var body []byte
	err := s.db.QueryRowContext(ctx, "SELECT body FROM cache WHERE k=?", k).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(body, dst); err != nil {
		return nil, fmt.Errorf("invalid cached %s: %w", k, err)
	}
	return body, nil
}

type change struct {
	key      string
	value    any
	previous []byte
	check    bool
}

// Only hold the database write lock while publishing the completed read.
// Refuse to move a cursor backwards if another process finished first.
func (s *store) commit(ctx context.Context, updates []change) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, u := range updates {
		b, e := json.Marshal(u.value)
		if e != nil {
			return e
		}
		command := "INSERT INTO cache(k,body,seen) VALUES(?,?,?) ON CONFLICT(k) DO UPDATE SET body=excluded.body,seen=excluded.seen"
		args := []any{u.key, b, time.Now().Unix()}
		if u.check {
			if u.previous == nil {
				command = "INSERT OR IGNORE INTO cache(k,body,seen) VALUES(?,?,?)"
			} else {
				command = "UPDATE cache SET body=?,seen=? WHERE k=? AND body=?"
				args = []any{b, time.Now().Unix(), u.key, u.previous}
			}
		}
		res, e := tx.ExecContext(ctx, command, args...)
		if e != nil {
			return e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return e
		}
		if n != 1 {
			return errors.New("concurrent state change; run again")
		}
	}
	return tx.Commit()
}
