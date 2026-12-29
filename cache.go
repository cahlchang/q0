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
	key        []byte
	mcpMode    bool
	policy     filePolicy
	deny       contentPolicy
	sqlTimeout time.Duration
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
	return openStore(dir, state, days, false, false)
}

func openStore(dir, state string, days int, memory, upgrade bool) (*store, error) {
	if memory && (state != "" || upgrade) {
		return nil, errors.New("-memory cannot use a state directory or upgrade")
	}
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
	path := ":memory:"
	if !memory {
		state, err = stateDirectory(dir, state)
		if err != nil {
			return fail(err)
		}
		path = filepath.Join(state, "state.sqlite3")
		for _, suffix := range []string{"-journal", "-wal", "-shm", ""} {
			if err := checkStateFile(path+suffix, suffix == "" && !upgrade); err != nil {
				return fail(err)
			}
		}
		if upgrade {
			if _, err := os.Stat(path); err != nil {
				return fail(err)
			}
		}
	}
	db, err := driver.Open(path, func(c *sqlite.Conn) error {
		if err := c.BusyTimeout(4 * time.Second); err != nil {
			return err
		}
		return c.Exec("PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY; PRAGMA secure_delete=ON")
	})
	if err != nil {
		return fail(err)
	}
	db.SetMaxOpenConns(1)
	s := &store{root: root, db: db, dir: dir, state: state, ttl: time.Duration(days) * 24 * time.Hour}
	if err := s.initCache(upgrade); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func stateDirectory(dir, state string) (string, error) {
	if state == "" {
		state = filepath.Join(dir, ".logsql")
	}
	state, err := filepath.Abs(state)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(state), 0700); err != nil {
		return "", err
	}
	if err := mkdirPrivate(state); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	fi, err := os.Lstat(state)
	if err != nil || !fi.IsDir() || linkedPath(fi) || fi.Mode().Perm()&0022 != 0 && !windowsACL {
		return "", errors.New("use a trusted, private state directory without links or shared write access")
	}
	return filepath.EvalSymlinks(state)
}

// SQLite reopens files by name. The directory must stay under the operator's
// control for the lifetime of the process, including recovery of sidecars.
func checkStateFile(path string, create bool) error {
	if create {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err == nil {
			return f.Close()
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	before, err := os.Lstat(path)
	if !create && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !before.Mode().IsRegular() || linkedPath(before) {
		return errors.New("invalid state file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !singleLink(f, info) {
		return errors.New("state file replaced or linked")
	}
	if !windowsACL && info.Mode().Perm()&0077 != 0 {
		return f.Chmod(0600)
	}
	return nil
}

func (s *store) close() { s.root.Close(); s.db.Close(); clear(s.key) }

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
	// Optimistic writes compare the original sealed bytes, not a re-encryption.
	plain := body
	if s.key != nil {
		plain, err = s.unseal(k, body)
		if err != nil {
			return nil, err
		}
	}
	if err = json.Unmarshal(plain, dst); err != nil {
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
		if s.key != nil {
			b, e = s.seal(u.key, b)
			if e != nil {
				return e
			}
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
