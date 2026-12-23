package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
)

// backupCommand copies an app's data while the app runs or not. The copy is a data folder of its own, so
// restoring means putting it back in place, or starting the app with FLINT_DATA_DIR set to it.
func backupCommand(directory, target string) error {
	if chosen := os.Getenv("FLINT_DATA_DIR"); chosen != "" {
		directory = chosen
	}
	records, err := backup(directory, target)
	if err != nil {
		return fmt.Errorf("could not back up %s: %w", directory, err)
	}
	fmt.Printf("Backed up %s to %s and checked it: %s.\n", directory, target, records)
	return nil
}

func backup(directory, target string) (records string, err error) {
	files, err := os.ReadDir(directory)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); err == nil {
		return "", fmt.Errorf("%s already exists. Name a new folder", target)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// The folder gets its real name only when everything is in it, so a half-made copy never looks whole.
	partial, err := os.MkdirTemp(filepath.Dir(filepath.Clean(target)), ".flint-backup-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(partial)

	// SQLite refuses to follow links, which some systems have on the way to a folder.
	if directory, err = filepath.EvalSymlinks(directory); err != nil {
		return "", err
	}
	copying, err := filepath.EvalSymlinks(partial)
	if err != nil {
		return "", err
	}
	found, saved := false, 0
	for _, file := range files {
		name := file.Name()
		if name == "app.sqlite3" {
			if saved, err = backupSQLite(filepath.Join(directory, name), filepath.Join(copying, name)); err != nil {
				return "", err
			}
			found = true
		}
	}
	copied, err := copyRecords(directory, partial, files)
	if err != nil {
		return "", err
	}
	// Records that an app names with as are in folders of their own.
	for _, folder := range files {
		if !folderName.MatchString(folder.Name()) {
			continue
		}
		// The folder may be a link to one on another disk.
		if info, err := os.Stat(filepath.Join(directory, folder.Name())); err != nil {
			return "", fmt.Errorf("%s can't be opened, so its records would be missing. If it's a link, connect the disk it points to, or remove it if nothing uses it: %w", folder.Name(), err)
		} else if !info.IsDir() {
			continue
		}
		from, to := filepath.Join(directory, folder.Name()), filepath.Join(partial, folder.Name())
		inside, err := os.ReadDir(from)
		if err != nil {
			return "", err
		}
		if err := os.Mkdir(to, 0755); err != nil {
			return "", err
		}
		count, err := copyRecords(from, to, inside)
		if err != nil {
			return "", err
		}
		if copied += count; count == 0 {
			// The app makes an empty folder again when it starts.
			if err := os.Remove(to); err != nil {
				return "", err
			}
		}
	}
	if !found && copied == 0 {
		return "", errors.New("there are no saved records in it")
	}
	if err := os.Rename(partial, target); err != nil {
		return "", err
	}
	parts := []string{}
	if found {
		parts = append(parts, plural(saved, "record")+" in app.sqlite3")
	}
	if copied > 0 {
		parts = append(parts, plural(copied, "record file"))
	}
	return strings.Join(parts, " and "), nil
}

var folderName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,49}$`)

// copyRecords copies the record files in one folder and says how many there were.
func copyRecords(from, to string, files []os.DirEntry) (copied int, err error) {
	for _, file := range files {
		key, suffix := strings.CutSuffix(file.Name(), ".json")
		if !suffix || !file.Type().IsRegular() || !recordKey.MatchString(key) {
			continue
		}
		// Each record is replaced in one step, so a copy is always one whole version of it.
		err := copyFile(filepath.Join(from, file.Name()), filepath.Join(to, file.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		copied++
	}
	return copied, nil
}

func countRecords(files []os.DirEntry) (count int) {
	for _, file := range files {
		if key, suffix := strings.CutSuffix(file.Name(), ".json"); suffix && file.Type().IsRegular() && recordKey.MatchString(key) {
			count++
		}
	}
	return count
}

func plural(count int, thing string) string {
	if count == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", count, thing)
}

// backupSQLite uses SQLite's own backup, because the newest saves can still be in a second file. Copying
// the database file alone can miss them.
func backupSQLite(source, target string) (records int, err error) {
	db, err := connectSQLite(source, sqlite3.OPEN_READWRITE, 5*time.Second)
	if err != nil {
		return 0, err
	}
	defer db.close()
	if err := os.WriteFile(target, nil, 0600); err != nil {
		return 0, err
	}
	if err := db.connection.Backup("main", target); err != nil {
		return 0, fmt.Errorf("SQLite: %w", err)
	}
	made, err := connectSQLite(target, sqlite3.OPEN_READWRITE, 5*time.Second)
	if err != nil {
		return 0, err
	}
	defer made.close()
	// This also leaves the copy as one file.
	if _, err := made.run("PRAGMA journal_mode = DELETE", false); err != nil {
		return 0, err
	}
	health, err := made.run("PRAGMA integrity_check", false)
	if err != nil {
		return 0, err
	}
	if len(health) != 1 || string(health[0]) != "ok" {
		return 0, fmt.Errorf("the copy of %s is damaged: %s", source, health)
	}
	tables, err := made.run("SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite~_%' ESCAPE '~' AND name <> 'flint_migrations'", false)
	if err != nil {
		return 0, err
	}
	for _, table := range tables {
		rows, err := made.run("SELECT count(*) FROM "+quoteName(string(table)), false)
		if err != nil {
			return 0, err
		}
		count, err := strconv.Atoi(string(rows[0]))
		if err != nil {
			return 0, err
		}
		records += count
	}
	return records, nil
}

func copyFile(source, target string) error {
	from, err := os.Open(source)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(to, from)
	return errors.Join(copyErr, to.Sync(), to.Close())
}
