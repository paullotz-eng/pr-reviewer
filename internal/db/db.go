// Package db keeps the app's state in one SQLite file: a table per kind of
// record (reviews, uitests, ...), one row per record, stored as JSON so the
// structs can change without schema migrations. Query it with json_extract:
//
//	sqlite3 pr-reviewer.db "select key, json_extract(data, '$.verdict') from reviews"
package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // pure Go, no cgo
)

// Tables are the kinds of records kept.
var Tables = []string{"reviews", "feedback", "uitests", "usage", "tasks", "settings", "hidden"}

// DB is the app's SQLite database.
type DB struct{ sql *sql.DB }

// Open opens (or creates) the database at path, with a table for each of Tables.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// WAL lets the app write while you read the file with sqlite3; busy_timeout
	// waits for such a reader instead of failing.
	s, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	s.SetMaxOpenConns(1) // one writer: SQLite serialises writes anyway
	for _, t := range Tables {
		_, err := s.Exec(`CREATE TABLE IF NOT EXISTS ` + t + ` (
			key        TEXT PRIMARY KEY,
			data       TEXT NOT NULL, -- the record as JSON
			updated_at TEXT NOT NULL
		)`)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("open %s: %v", path, err)
		}
	}
	os.Chmod(path, 0o600)
	return &DB{sql: s}, nil
}

// Close closes the database.
func (d *DB) Close() error { return d.sql.Close() }

// Table is one table of records of type T, by key.
type Table[T any] struct {
	db   *DB
	name string
}

// NewTable returns the table name (one of Tables) of d.
func NewTable[T any](d *DB, name string) *Table[T] { return &Table[T]{db: d, name: name} }

// All returns every record. Rows that no longer parse are skipped.
func (t *Table[T]) All() map[string]*T {
	all := map[string]*T{}
	rows, err := t.db.sql.Query(`SELECT key, data FROM ` + t.name)
	if err != nil {
		log.Printf("loading %s: %v", t.name, err)
		return all
	}
	defer rows.Close()
	for rows.Next() {
		var key, data string
		if err := rows.Scan(&key, &data); err != nil {
			log.Printf("loading %s: %v", t.name, err)
			continue
		}
		v := new(T)
		if err := json.Unmarshal([]byte(data), v); err != nil {
			log.Printf("skipping %s %s: %v", t.name, key, err)
			continue
		}
		all[key] = v
	}
	if err := rows.Err(); err != nil {
		log.Printf("loading %s: %v", t.name, err)
	}
	return all
}

// Get returns a record, or nil if there is none that parses.
func (t *Table[T]) Get(key string) *T {
	var data string
	err := t.db.sql.QueryRow(`SELECT data FROM `+t.name+` WHERE key = ?`, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	v := new(T)
	if err == nil {
		err = json.Unmarshal([]byte(data), v)
	}
	if err != nil {
		log.Printf("loading %s %s: %v", t.name, key, err)
		return nil
	}
	return v
}

// Put stores a record, replacing the one with the same key.
func (t *Table[T]) Put(key string, v *T) {
	b, err := json.Marshal(v)
	if err == nil {
		_, err = t.db.sql.Exec(`INSERT INTO `+t.name+` (key, data, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`,
			key, string(b), time.Now().UTC().Format(time.RFC3339))
	}
	if err != nil {
		log.Printf("saving %s %s: %v", t.name, key, err)
	}
}

// Delete removes a record.
func (t *Table[T]) Delete(key string) {
	if _, err := t.db.sql.Exec(`DELETE FROM `+t.name+` WHERE key = ?`, key); err != nil {
		log.Printf("deleting %s %s: %v", t.name, key, err)
	}
}

// Import copies records from a JSON file the app used before SQLite (an
// object of records by key, or with one set, a single record under that key)
// into the table, then renames the file to .imported so it runs once.
func (t *Table[T]) Import(path, single string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return // nothing to import
	}
	all := map[string]*T{}
	if single != "" {
		v := new(T)
		err = json.Unmarshal(b, v)
		all[single] = v
	} else {
		err = json.Unmarshal(b, &all)
	}
	if err != nil {
		log.Printf("not importing %s: %v", path, err)
		return
	}
	tx, err := t.db.sql.Begin()
	if err != nil {
		log.Printf("importing %s: %v", path, err)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for key, v := range all {
		data, _ := json.Marshal(v)
		// Rows already in the table are newer than the file: keep them.
		_, err = tx.Exec(`INSERT OR IGNORE INTO `+t.name+` (key, data, updated_at) VALUES (?, ?, ?)`, key, string(data), now)
		if err != nil {
			tx.Rollback()
			log.Printf("importing %s: %v", path, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("importing %s: %v", path, err)
		return
	}
	os.Rename(path, path+".imported")
	log.Printf("imported %d %s from %s", len(all), t.name, path)
}

// MustOpen is Open for tests: it panics on error.
func MustOpen(path string) *DB {
	d, err := Open(path)
	if err != nil {
		panic(err)
	}
	return d
}
