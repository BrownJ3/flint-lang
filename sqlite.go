package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
)

type sqliteDB struct {
	connection *sqlite3.Conn
	// budget limits what the running call may read.
	budget *readBudget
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

	db, err := connectSQLite(path, sqlite3.OPEN_READWRITE, 5*time.Second)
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

func connectSQLite(path string, mode sqlite3.OpenFlag, wait time.Duration) (*sqliteDB, error) {
	connection, err := sqlite3.OpenFlags(path, mode|sqlite3.OPEN_NOFOLLOW)
	if err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	if err := connection.BusyTimeout(wait); err != nil {
		connection.Close()
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	return &sqliteDB{connection: connection}, nil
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
	if err := writer.connection.BusyTimeout(200 * time.Millisecond); err != nil {
		writer.close()
		return nil, err
	}
	db := &sqliteRuntime{writer: writer, readers: make(chan *sqliteDB, count), write: make(chan struct{}, 1)}
	for range count {
		reader, err := connectSQLite(filepath.Join(path, "app.sqlite3"), sqlite3.OPEN_READONLY, 200*time.Millisecond)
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

// saveGroup is what one call has open between sqlite_begin and sqlite_commit. It holds the only writer.
type saveGroup struct{ failed bool }

var errUnfinishedGroup = errors.New("the call ended without sqlite_commit or sqlite_rollback, so nothing it saved after sqlite_begin was kept")

func (db *sqliteRuntime) call(ctx context.Context, operation string, args []json.RawMessage) (any, error) {
	call, _ := ctx.Value(callContextKey{}).(*serverCall)
	if call != nil && call.group != nil {
		return db.inGroup(ctx, call, operation, args)
	}
	switch operation {
	case "sqlite_commit", "sqlite_rollback":
		return nil, fmt.Errorf("%s needs sqlite_begin first", operation)
	case "sqlite_begin", "sqlite_save", "sqlite_update", "sqlite_delete":
		select {
		case db.write <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if operation == "sqlite_begin" && call != nil {
			_, err := db.writer.within(ctx, func() (any, error) { return db.writer.run("BEGIN IMMEDIATE", false) })
			if err != nil {
				<-db.write
				return nil, err
			}
			call.group = &saveGroup{}
			return true, nil
		}
		defer func() { <-db.write }()
		return db.writer.within(ctx, func() (any, error) { return db.writer.call(operation, args) })
	}
	if guest := visitorFrom(ctx); guest != nil {
		// Slow reads can't be paused, so one visitor gets at most half of the connections.
		select {
		case guest.readers <- struct{}{}:
			defer func() { <-guest.readers }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	select {
	case reader := <-db.readers:
		defer func() { db.readers <- reader }()
		return reader.within(ctx, func() (any, error) { return reader.call(operation, args) })
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// inGroup runs an operation on the writer that this call holds, so its reads see its own saves.
func (db *sqliteRuntime) inGroup(ctx context.Context, call *serverCall, operation string, args []json.RawMessage) (any, error) {
	switch operation {
	case "sqlite_begin":
		return nil, errors.New("sqlite_begin was called again before sqlite_commit or sqlite_rollback")
	case "sqlite_rollback":
		db.endGroup(call, false)
		return true, nil
	case "sqlite_commit":
		return db.endGroup(call, true), nil
	}
	// SQLite can end the group by itself, such as when the disk is full. Anything saved after that would be
	// kept alone, so a group that has failed saves nothing more.
	writes := operation == "sqlite_save" || operation == "sqlite_update" || operation == "sqlite_delete"
	ended := db.writer.connection.GetAutocommit()
	if ended {
		call.group.failed = true
	}
	if call.group.failed && writes {
		return false, nil
	}
	if ended {
		return nil, errors.New("SQLite ended this group of saves after an error, so nothing in it can be read or kept")
	}
	value, err := db.writer.within(ctx, func() (any, error) { return db.writer.call(operation, args) })
	if saved, _ := value.(bool); err != nil || ((operation == "sqlite_save" || operation == "sqlite_update") && !saved) {
		call.group.failed = true
	}
	return value, err
}

// endGroup keeps every save in the group or none of them, and says whether it kept them. SQLite can end a
// transaction by itself, such as when the disk is full.
func (db *sqliteRuntime) endGroup(call *serverCall, keep bool) bool {
	failed := call.group.failed
	call.group = nil
	defer func() { <-db.write }()
	if keep && !failed && !db.writer.connection.GetAutocommit() {
		_, err := db.writer.run("COMMIT", false)
		if err == nil {
			return true
		}
		log.Printf("could not finish a group of saves: %s", oneLine(err))
	}
	if !db.writer.connection.GetAutocommit() {
		if _, err := db.writer.run("ROLLBACK", false); err != nil {
			log.Printf("could not undo a group of saves: %s", oneLine(err))
		}
	}
	return false
}

// within stops SQLite at the call's deadline. A save that is stopped changes nothing.
func (db *sqliteDB) within(ctx context.Context, work func() (any, error)) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before := db.connection.SetInterrupt(ctx)
	db.budget = budgetFrom(ctx)
	defer func() {
		db.budget = nil
		db.connection.SetInterrupt(before)
	}()
	value, err := work()
	if err != nil && errors.Is(err, sqlite3.INTERRUPT) && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return value, err
}

func (db *sqliteDB) close() {
	db.connection.Close()
}

// onlySelect stops a query from doing anything but reading.
func onlySelect(action sqlite3.AuthorizerActionCode, _, _, _, _ string) sqlite3.AuthorizerReturnCode {
	switch action {
	case sqlite3.AUTH_SELECT, sqlite3.AUTH_READ, sqlite3.AUTH_FUNCTION, sqlite3.AUTH_RECURSIVE:
		return sqlite3.AUTH_OK
	default:
		return sqlite3.AUTH_DENY
	}
}

// The selected column contains the JSON representation of the imported Flint type.
func (db *sqliteDB) run(sql string, readOnly bool, params ...string) ([]json.RawMessage, error) {
	if strings.IndexByte(sql, 0) >= 0 {
		return nil, errors.New("SQLite statement contains a zero byte")
	}
	if readOnly {
		if err := db.connection.SetAuthorizer(onlySelect); err != nil {
			return nil, fmt.Errorf("SQLite: %w", err)
		}
		defer db.connection.SetAuthorizer(nil)
	}
	stmt, tail, err := db.connection.Prepare(sql)
	if err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	defer stmt.Close()
	if stmt == nil || strings.TrimSpace(tail) != "" {
		return nil, errors.New("SQLite needs one statement")
	}
	if readOnly && (!stmt.ReadOnly() || stmt.ColumnCount() != 1) {
		return nil, errors.New("sqlite_query needs a read-only statement returning one column")
	}
	if stmt.BindCount() != len(params) {
		return nil, errors.New("SQLite parameter count does not match")
	}
	for index, param := range params {
		if err := stmt.BindText(index+1, param); err != nil {
			return nil, fmt.Errorf("SQLite: %w", err)
		}
	}

	rows := make([]json.RawMessage, 0)
	for stmt.Step() {
		// SQLite owns the text and reuses it for the next row.
		row := stmt.ColumnRawText(0)
		if err := db.budget.add(len(row)); err != nil {
			return nil, err
		}
		rows = append(rows, append([]byte{}, row...))
	}
	if err := stmt.Err(); err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	return rows, nil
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
		switch operation {
		case "sqlite_get":
			return []json.RawMessage{}, nil
		case "sqlite_find":
			return nil, nil
		}
		return false, nil
	}
	if operation == "sqlite_get" {
		return db.run("SELECT record FROM records WHERE id = ?", true, first)
	}
	if operation == "sqlite_find" {
		rows, err := db.run("SELECT record FROM records WHERE id = ?", true, first)
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		var record any
		err = json.Unmarshal(rows[0], &record)
		return record, err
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
	if operation == "sqlite_delete" {
		rows, err := db.run("DELETE FROM records WHERE id = ? RETURNING 1", false, first)
		return len(rows) != 0, err
	}
	if operation == "sqlite_exists" {
		rows, err := db.run("SELECT 1 FROM records WHERE id = ?", true, first)
		return len(rows) != 0, err
	}
	_, err := db.run("INSERT INTO records VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET record = excluded.record", false, first, string(args[1]))
	if errors.Is(err, sqlite3.INTERRUPT) {
		return nil, err
	}
	if err != nil {
		log.Printf("could not save %s: %s", first, oneLine(err))
	}
	return err == nil, nil
}
