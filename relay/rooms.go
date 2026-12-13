package main

import (
	"cmp"
	"crypto/sha256"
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

// remembered keeps the rooms opened, so one reopens after its last member left only with
// its secret and for its file. Only a hash of the secret is stored.
type remembered struct {
	db     *sql.DB
	forget time.Duration
	max    int
}

type known struct {
	secret [sha256.Size]byte
	file   string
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
		`CREATE TABLE IF NOT EXISTS rooms (name TEXT PRIMARY KEY, secret BLOB NOT NULL, file TEXT NOT NULL, used INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS rooms_used ON rooms (used)`,
	} {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &remembered{db: db, forget: forgetAfter, max: maxRemembered}, nil
}

func (s *remembered) remember(name string, secret []byte, file string) error {
	now := time.Now().Unix()
	if _, err := s.db.Exec(`DELETE FROM rooms WHERE used < ?`, now-int64(s.forget.Seconds())); err != nil {
		return err
	}
	sum := sha256.Sum256(secret)
	// a room already kept is kept up to date; a new one only while there is room
	res, err := s.db.Exec(`INSERT INTO rooms (name, secret, file, used)
		SELECT ?, ?, ?, ? WHERE (SELECT count(*) FROM rooms) < ? OR EXISTS (SELECT 1 FROM rooms WHERE name = ?)
		ON CONFLICT (name) DO UPDATE SET secret = excluded.secret, file = excluded.file, used = excluded.used`,
		name, sum[:], file, now, s.max, name)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, errFull)
	}
	return nil
}

func (s *remembered) touch(name string) error {
	_, err := s.db.Exec(`UPDATE rooms SET used = ? WHERE name = ?`, time.Now().Unix(), name)
	return err
}

// lookup returns nil for a room never opened, or forgotten.
func (s *remembered) lookup(name string) (*known, error) {
	var secret []byte
	k := &known{}
	err := s.db.QueryRow(`SELECT secret, file FROM rooms WHERE name = ? AND used >= ?`, name, time.Now().Add(-s.forget).Unix()).Scan(&secret, &k.file)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	copy(k.secret[:], secret)
	return k, nil
}
