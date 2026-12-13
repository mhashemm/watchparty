package main

import (
	"cmp"
	"database/sql"
	"errors"
	"time"

	_ "modernc.org/sqlite"
)

const (
	forgetAfter = 30 * 24 * time.Hour
	// about 30MB at most: anyone can open rooms, ten an hour from each address
	maxRemembered = 100_000
)

// errFull is a room left unremembered: it opens, and is forgotten once it closes.
var errFull = errors.New("the relay remembers as many rooms as it keeps")

// remembered keeps the rooms opened, so one reopens after its last member left only for
// its file. Only a room's key is stored: neither its name nor its secret.
type remembered struct {
	db     *sql.DB
	forget time.Duration
	max    int
}

type known struct {
	file string
}

func openRemembered(path string) (*remembered, error) {
	// pragmas in the DSN apply to every connection the pool opens
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=temp_store(MEMORY)")
	if err != nil {
		return nil, err
	}
	// one connection: sqlite has one writer, and ":memory:" is per connection
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS remembered (key BLOB PRIMARY KEY, file TEXT NOT NULL, used INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS remembered_used ON remembered (used)`,
	} {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &remembered{db: db, forget: forgetAfter, max: maxRemembered}, nil
}

func (s *remembered) remember(key, file string) error {
	now := time.Now().Unix()
	if _, err := s.db.Exec(`DELETE FROM remembered WHERE used < ?`, now-int64(s.forget.Seconds())); err != nil {
		return err
	}
	// a room already kept is kept up to date; a new one only while there is room
	res, err := s.db.Exec(`INSERT INTO remembered (key, file, used)
		SELECT ?, ?, ? WHERE (SELECT count(*) FROM remembered) < ? OR EXISTS (SELECT 1 FROM remembered WHERE key = ?)
		ON CONFLICT (key) DO UPDATE SET file = excluded.file, used = excluded.used`,
		[]byte(key), file, now, s.max, []byte(key))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, errFull)
	}
	return nil
}

func (s *remembered) touch(key string) error {
	_, err := s.db.Exec(`UPDATE remembered SET used = ? WHERE key = ?`, time.Now().Unix(), []byte(key))
	return err
}

// lookup returns nil for a room never opened, or forgotten.
func (s *remembered) lookup(key string) (*known, error) {
	k := &known{}
	err := s.db.QueryRow(`SELECT file FROM remembered WHERE key = ? AND used >= ?`, []byte(key), time.Now().Add(-s.forget).Unix()).Scan(&k.file)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return k, nil
}
