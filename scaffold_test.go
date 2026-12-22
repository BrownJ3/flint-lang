package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewAppScaffoldsWithoutOverwriting(t *testing.T) {
	for _, exists := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "notes")
		if exists {
			if err := os.Mkdir(dir, 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := newApp(dir); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"browser.fl", "server.fl"} {
			source, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || !bytes.Equal(source, mustEmbed("starter/"+name)) {
				t.Fatalf("scaffolded %s does not match the starter: %v", name, err)
			}
		}

		guide, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
		if err != nil || !bytes.Equal(guide, mustEmbed("docs/llms.txt")) {
			t.Fatalf("scaffolded AGENTS.md does not match the language reference: %v", err)
		}

		browser := filepath.Join(dir, "browser.fl")
		const edited = "// my changes\n"
		if err := os.WriteFile(browser, []byte(edited), 0644); err != nil {
			t.Fatal(err)
		}
		if err := newApp(dir); err == nil || !strings.Contains(err.Error(), "not empty") {
			t.Fatalf("expected nonempty directory error, got %v", err)
		}
		source, err := os.ReadFile(browser)
		if err != nil || string(source) != edited {
			t.Fatalf("existing browser.fl was changed: %v", err)
		}
	}
}
