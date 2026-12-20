package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func newApp(dir string) (err error) {
	createdDir := false
	if err = os.Mkdir(dir, 0755); err == nil {
		createdDir = true
	} else if errors.Is(err, os.ErrExist) {
		info, lookupErr := os.Lstat(dir)
		if lookupErr != nil {
			return lookupErr
		}
		if !info.IsDir() {
			return fmt.Errorf("choose a new or empty directory: %s", dir)
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			return readErr
		}
		if len(entries) != 0 {
			return fmt.Errorf("directory is not empty: %s", dir)
		}
	} else {
		return err
	}

	var created []string
	defer func() {
		if err == nil {
			return
		}
		for _, path := range created {
			err = errors.Join(err, os.Remove(path))
		}
		if createdDir {
			err = errors.Join(err, os.Remove(dir))
		}
	}()
	for _, name := range []string{"browser.fl", "server.fl", "AGENTS.md"} {
		path := filepath.Join(dir, name)
		file, openErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if openErr != nil {
			return openErr
		}
		created = append(created, path)
		source := "starter/" + name
		if name == "AGENTS.md" {
			source = "docs/llms.txt"
		}
		_, writeErr := file.Write(mustEmbed(source))
		if err = errors.Join(writeErr, file.Close()); err != nil {
			return err
		}
	}
	return nil
}
