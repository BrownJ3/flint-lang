package main

/*
#cgo LDFLAGS: -lsqlite3
#include <sqlite3.h>
#include <stdlib.h>

static int flint_sqlite_bind(sqlite3_stmt *statement, int index, const char *value, int length) {
	return sqlite3_bind_text(statement, index, value, length, SQLITE_TRANSIENT);
}
static int flint_sqlite_select(void *context, int action, const char *a, const char *b, const char *database, const char *trigger) {
	switch (action) {
	case SQLITE_SELECT:
	case SQLITE_READ:
	case SQLITE_FUNCTION:
	case SQLITE_RECURSIVE:
		return SQLITE_OK;
	default:
		return SQLITE_DENY;
	}
}

static void flint_sqlite_limit_to_select(sqlite3 *db, int enabled) {
	sqlite3_set_authorizer(db, enabled ? flint_sqlite_select : NULL, NULL);
}
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

type sqliteDB struct {
	handle *C.sqlite3
}

func openSQLite(directory string) (*sqliteDB, error) {
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(directory, "app.sqlite3")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		err = file.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}

	db, err := connectSQLite(path, C.SQLITE_OPEN_READWRITE, 5000)
	if err != nil {
		return nil, err
	}
	if rows, err := db.run("PRAGMA journal_mode = WAL", false); err != nil || len(rows) != 1 || string(rows[0]) != "wal" {
		db.close()
		return nil, fmt.Errorf("could not enable SQLite WAL for %s: %v", path, err)
	}
	if err := db.migrate(directory); err != nil {
		db.close()
		return nil, fmt.Errorf("initialize %s: %w", path, err)
	}
	return db, nil
}

func connectSQLite(path string, mode, busyMS int) (*sqliteDB, error) {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	db := &sqliteDB{}
	flags := mode | C.SQLITE_OPEN_NOFOLLOW
	if code := C.sqlite3_open_v2(name, &db.handle, C.int(flags), nil); code != C.SQLITE_OK {
		err := db.failure()
		db.close()
		return nil, err
	}
	C.sqlite3_busy_timeout(db.handle, C.int(busyMS))
	return db, nil
}

type sqliteRuntime struct {
	writer  *sqliteDB
	readers chan *sqliteDB
	write   chan struct{}
}

func openSQLiteRuntime(directory string, count int) (*sqliteRuntime, error) {
	path, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	writer, err := openSQLite(path)
	if err != nil {
		return nil, err
	}
	// An external writer should fail promptly without occupying the request pool for seconds.
	C.sqlite3_busy_timeout(writer.handle, 200)
	db := &sqliteRuntime{writer: writer, readers: make(chan *sqliteDB, count), write: make(chan struct{}, 1)}
	for range count {
		reader, err := connectSQLite(filepath.Join(path, "app.sqlite3"), C.SQLITE_OPEN_READONLY, 200)
		if err != nil {
			db.close()
			return nil, err
		}
		db.readers <- reader
	}
	return db, nil
}

func (db *sqliteRuntime) close() {
	for len(db.readers) > 0 {
		(<-db.readers).close()
	}
	db.writer.close()
}

func (db *sqliteRuntime) call(ctx context.Context, operation string, args []json.RawMessage) (any, error) {
	if operation == "sqlite_save" || operation == "sqlite_update" {
		select {
		case db.write <- struct{}{}:
			defer func() { <-db.write }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return db.writer.call(operation, args)
	}
	select {
	case reader := <-db.readers:
		defer func() { db.readers <- reader }()
		return reader.call(operation, args)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (db *sqliteDB) close() {
	C.sqlite3_close(db.handle)
}

func (db *sqliteDB) failure() error {
	return fmt.Errorf("SQLite: %s", C.GoString(C.sqlite3_errmsg(db.handle)))
}

// The selected column contains the JSON representation of the imported Flint type.
func (db *sqliteDB) run(sql string, readOnly bool, params ...string) ([]json.RawMessage, error) {
	if strings.IndexByte(sql, 0) >= 0 {
		return nil, errors.New("SQLite statement contains a zero byte")
	}
	source := C.CString(sql)
	defer C.free(unsafe.Pointer(source))
	if readOnly {
		C.flint_sqlite_limit_to_select(db.handle, 1)
		defer C.flint_sqlite_limit_to_select(db.handle, 0)
	}
	var stmt *C.sqlite3_stmt
	var tail *C.char
	if code := C.sqlite3_prepare_v2(db.handle, source, -1, &stmt, &tail); code != C.SQLITE_OK {
		return nil, db.failure()
	}
	defer C.sqlite3_finalize(stmt)
	if stmt == nil || strings.TrimSpace(C.GoString(tail)) != "" {
		return nil, errors.New("SQLite needs one statement")
	}
	if readOnly && (C.sqlite3_stmt_readonly(stmt) == 0 || C.sqlite3_column_count(stmt) != 1) {
		return nil, errors.New("sqlite_query needs a read-only statement returning one column")
	}
	if int(C.sqlite3_bind_parameter_count(stmt)) != len(params) {
		return nil, errors.New("SQLite parameter count does not match")
	}
	for index, param := range params {
		value := C.CString(param)
		code := C.flint_sqlite_bind(stmt, C.int(index+1), value, C.int(len(param)))
		C.free(unsafe.Pointer(value))
		if code != C.SQLITE_OK {
			return nil, db.failure()
		}
	}

	rows := make([]json.RawMessage, 0)
	for {
		switch C.sqlite3_step(stmt) {
		case C.SQLITE_ROW:
			value := C.sqlite3_column_text(stmt, 0)
			rows = append(rows, C.GoBytes(unsafe.Pointer(value), C.sqlite3_column_bytes(stmt, 0)))
		case C.SQLITE_DONE:
			return rows, nil
		default:
			return nil, db.failure()
		}
	}
}

func (db *sqliteDB) migrate(directory string) error {
	if _, err := db.run("BEGIN IMMEDIATE", false); err != nil {
		return err
	}
	defer db.run("ROLLBACK", false)

	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS records (id TEXT PRIMARY KEY, record TEXT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS flint_migrations (name TEXT PRIMARY KEY)",
	} {
		if _, err := db.run(statement, false); err != nil {
			return err
		}
	}
	migrations, err := db.run("SELECT 1 FROM flint_migrations WHERE name = 'json-v1'", true)
	if err != nil {
		return err
	}
	if len(migrations) == 0 {
		if err := db.importJSON(directory); err != nil {
			return err
		}
		if _, err := db.run("INSERT INTO flint_migrations VALUES ('json-v1')", false); err != nil {
			return err
		}
	}
	_, err = db.run("COMMIT", false)
	return err
}

func (db *sqliteDB) importJSON(directory string) error {
	files, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, file := range files {
		key, suffix := strings.CutSuffix(file.Name(), ".json")
		if !suffix || !file.Type().IsRegular() || !recordKey.MatchString(key) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, file.Name()))
		if err != nil {
			return err
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(data, &record); err != nil || record == nil {
			return fmt.Errorf("cannot migrate %s: expected a JSON record", file.Name())
		}
		if _, err := db.run("INSERT INTO records VALUES (?, ?) ON CONFLICT(id) DO NOTHING", false, key, string(data)); err != nil {
			return fmt.Errorf("import %s: %w", file.Name(), err)
		}
	}
	return nil
}

func (db *sqliteDB) call(operation string, args []json.RawMessage) (any, error) {
	var first string
	expected := 1
	switch operation {
	case "sqlite_save", "sqlite_query_params":
		expected = 2
	case "sqlite_update":
		expected = 4
	}
	if len(args) != expected || json.Unmarshal(args[0], &first) != nil {
		return nil, fmt.Errorf("invalid arguments to %s", operation)
	}
	switch operation {
	case "sqlite_query":
		return db.run(first, true)
	case "sqlite_query_params":
		var values []string
		if err := json.Unmarshal(args[1], &values); err != nil || values == nil {
			return nil, errors.New("sqlite_query_params requires an array of text parameters")
		}
		return db.run(first, true, values...)
	}
	if !recordKey.MatchString(first) {
		if operation == "sqlite_get" {
			return []json.RawMessage{}, nil
		}
		return false, nil
	}
	if operation == "sqlite_get" {
		return db.run("SELECT record FROM records WHERE id = ?", true, first)
	}
	if operation == "sqlite_update" {
		var field, version string
		if json.Unmarshal(args[1], &field) != nil || json.Unmarshal(args[2], &version) != nil || field == "" {
			return nil, errors.New("sqlite_update needs a version field and its expected string value")
		}
		path := "$." + field
		rows, err := db.run(`UPDATE records SET record = ? WHERE id = ?
			AND json_extract(record, ?) = ? AND json_extract(?, ?) <> ? RETURNING 1`,
			false, string(args[3]), first, path, version, string(args[3]), path, version)
		return len(rows) != 0, err
	}
	if operation == "sqlite_exists" {
		rows, err := db.run("SELECT 1 FROM records WHERE id = ?", true, first)
		return len(rows) != 0, err
	}
	_, err := db.run("INSERT INTO records VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET record = excluded.record", false, first, string(args[1]))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return err == nil, nil
}
