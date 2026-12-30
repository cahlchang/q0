package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	keyFolder    = "q0-state-keys"
	stateKeyFile = "q0-state.key"
	plainCache   = "CREATE TABLE cache(k TEXT PRIMARY KEY, body BLOB NOT NULL, seen INTEGER NOT NULL) WITHOUT ROWID"
	// A previous client must not be able to insert plaintext into a protected cache.
	sealedCache = "CREATE TABLE cache(k TEXT PRIMARY KEY, body BLOB NOT NULL CHECK(substr(body,1,4)=x'71307331'), seen INTEGER NOT NULL) WITHOUT ROWID"
)

var errProtected = errors.New("cannot authenticate protected state; check the account and state key")
var errSharedKey = errors.New("state key replaced or shared")

// Stage in the private key directory (0600 on Unix). A competing process
// may win the rename. In either case stateKey validates the published file.
func installStateKey(path string, src io.Reader) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".q0-state-*.key")
	if err != nil {
		return err
	}
	if _, err = io.Copy(f, src); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = moveKeyNoReplace(f.Name(), path)
		if err == nil {
			return nil
		}
		if errors.Is(err, os.ErrExist) {
			err = nil
		}
	}
	return errors.Join(err, os.Remove(f.Name()))
}

// The key lives outside the workspace in the operator's configuration area.
// Never replace a missing key for an existing protected database.
func stateKey(create bool) ([]byte, error) {
	base, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(base) {
		return nil, errors.New("need an absolute user configuration directory for protected state")
	}
	dir := filepath.Join(base, keyFolder)
	if create {
		if err := os.MkdirAll(base, 0700); err != nil {
			return nil, err
		}
		if err := mkdirPrivate(dir); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || linkedPath(info) || !privateOwner(info) {
		return nil, errors.New("need a private state key directory in user configuration")
	}
	path := filepath.Join(dir, stateKeyFile)
	before, err := os.Lstat(path)
	if create && errors.Is(err, os.ErrNotExist) {
		key := make([]byte, 32)
		rand.Read(key)
		defer clear(key)
		var blob []byte
		blob, err = wrapKey(key, true)
		if err != nil {
			return nil, err
		}
		defer clear(blob)
		if err := installStateKey(path, bytes.NewReader(blob)); err != nil {
			return nil, err
		}
		before, err = os.Lstat(path)
	}
	if err != nil || !before.Mode().IsRegular() || linkedPath(before) || !privateOwner(before) {
		return nil, errors.New("missing or unsafe state key in user configuration")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !os.SameFile(before, info) || !privateOwner(info) {
		return nil, errSharedKey
	}
	if !singleLink(f, info) {
		if err := recoverKeyLink(f); err != nil {
			return nil, err
		}
		info, err = os.Lstat(path)
		if err != nil || !os.SameFile(before, info) || !singleLink(f, info) || !privateOwner(info) {
			return nil, errSharedKey
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	defer clear(b)
	if err != nil || len(b) == 0 || len(b) > 4096 {
		return nil, errProtected
	}
	key, err := wrapKey(b, false)
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errProtected
	}
	return key, nil
}

// Derive a fresh AES-256 key per record, even across unrelated workspaces.
// Bind the record to its cache identifier so two rows cannot be exchanged.
func (s *store) recordCipher(salt []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, s.key, salt, "q0/state/v1", 32)
	if err != nil {
		return nil, err
	}
	defer clear(k)
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *store) seal(id string, plain []byte) ([]byte, error) {
	header := make([]byte, 36)
	copy(header, "q0s1")
	rand.Read(header[4:])
	aead, err := s.recordCipher(header[4:])
	if err != nil {
		return nil, err
	}
	return aead.Seal(header, nil, plain, []byte(id)), nil
}

func (s *store) unseal(id string, body []byte) ([]byte, error) {
	if len(body) < 36 || string(body[:4]) != "q0s1" {
		return nil, errProtected
	}
	aead, err := s.recordCipher(body[4:36])
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, body[36:], []byte(id))
	if err != nil {
		return nil, errProtected
	}
	return plain, nil
}

func (s *store) initCache(upgrade bool) error {
	if s.state == "" {
		_, err := s.db.Exec(plainCache)
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version, tables int
	if err = tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if err = tx.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='cache' AND type='table'").Scan(&tables); err != nil {
		return err
	}
	if version != 0 && version != 1 || version == 1 && tables != 1 {
		return errors.New("unknown state database format")
	}
	legacy := version == 0 && tables == 1
	if legacy && !upgrade {
		return errors.New("plaintext state found; stop older clients and run q0 protect-state with the same -root and -state, or use -memory")
	}
	if upgrade && !legacy {
		return errors.New("protect-state requires an existing plaintext cache")
	}
	s.key, err = stateKey(version == 0)
	if err != nil {
		return err
	}
	if version == 1 {
		var b []byte
		if err := tx.QueryRow("SELECT proof FROM state_format WHERE id=1").Scan(&b); err != nil {
			return err
		}
		got, err := s.unseal("key-check", b)
		if err != nil || !bytes.Equal(got, []byte("q0/state/v1")) {
			return errProtected
		}
		return tx.Commit()
	}
	if legacy {
		if _, err = tx.Exec("ALTER TABLE cache RENAME TO old_cache"); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(sealedCache); err != nil {
		return err
	}
	if legacy {
		if err = s.convertCache(tx); err != nil {
			return err
		}
	}
	proof, err := s.seal("key-check", []byte("q0/state/v1"))
	if err != nil {
		return err
	}
	if _, err = tx.Exec("CREATE INDEX last_seen ON cache(seen); CREATE TABLE state_format(id INTEGER PRIMARY KEY, proof BLOB NOT NULL); PRAGMA user_version=1"); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO state_format VALUES(1,?)", proof); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) convertCache(tx *sql.Tx) error {
	rows, err := tx.Query("SELECT k, body, seen FROM old_cache")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var body []byte
		var seen int64
		if err := rows.Scan(&id, &body, &seen); err != nil {
			return err
		}
		if !json.Valid(body) {
			return errors.New("invalid legacy state; conversion canceled")
		}
		protected, err := s.seal(id, body)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO cache VALUES(?,?,?)", id, protected, seen); err != nil {
			return fmt.Errorf("convert state: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec("DROP TABLE old_cache")
	return err
}
