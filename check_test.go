package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckReportsAppDiagnosticsWithoutStartingRuntime(t *testing.T) {
	app := filepath.Join(t.TempDir(), "agent-app")
	if err := newApp(app); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(app, "isolated-data")
	t.Setenv("FLINT_DATA_DIR", data)
	t.Setenv("FLINT_PORT", "deliberately-invalid")
	var stdout, stderr bytes.Buffer
	if err := checkApp([]string{app, "--json"}, &stdout, &stderr); err != nil ||
		strings.TrimSpace(stdout.String()) != `{"ok":true,"diagnostics":[]}` || stderr.Len() != 0 {
		t.Fatalf("successful check returned %v, stdout %q, stderr %q", err, &stdout, &stderr)
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checking the app touched its data directory: %v", err)
	}

	write := func(name, source string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(app, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("server.fl", "server fn greeting(name: String) -> String { name }\r\n")
	write("browser.fl", "import std.browser\r\nfn mount() -> Bool { greeting(2) == \"hi\" }\r\n")
	stdout.Reset()
	if err := checkApp([]string{"--json", app}, &stdout, &stderr); !errors.Is(err, errCheckFailed) {
		t.Fatalf("invalid RPC argument returned %v", err)
	}
	var response struct {
		OK          bool
		Diagnostics []buildDiagnostic
	}
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil || response.OK || len(response.Diagnostics) != 1 {
		t.Fatalf("unexpected JSON diagnostic: %s (%v)", &stdout, err)
	}
	d := response.Diagnostics[0]
	if d.File != "browser.fl" || d.Line != 2 || d.Column != 31 || d.EndColumn != 32 ||
		d.Severity != "error" || d.Message != "Expected String, got Int." || stderr.Len() != 0 {
		t.Fatalf("incorrect RPC diagnostic: %+v", d)
	}

	write("browser.fl", "fn mount() -> Bool { len(\"Flint\") == 5 }\n")
	stdout.Reset()
	if err := checkApp([]string{app}, &stdout, &stderr); !errors.Is(err, errCheckFailed) {
		t.Fatalf("unknown function returned %v", err)
	}
	output := stderr.String()
	if stdout.Len() != 0 || !strings.Contains(output, "browser.fl:1:22: Unknown function len.") ||
		!strings.Contains(output, "\n  fn mount() -> Bool { len(\"Flint\") == 5 }\n                       ^\n") ||
		!strings.Contains(output, "Use length(s) for String or array_count(a) for Array.") {
		t.Fatalf("incorrect text diagnostic: %q", output)
	}
}

// Every app in the repository has to keep compiling when the language or a library changes.
func TestAppsInTheRepositoryPassCheck(t *testing.T) {
	for _, app := range []string{"starter", "feedback", "issues", "examples/hello", "examples/packages", "bench/compare/app"} {
		var output, problems bytes.Buffer
		if err := checkApp([]string{app}, &output, &problems); err != nil {
			t.Errorf("%s: %v\n%s%s", app, err, output.String(), problems.String())
		}
	}
}
