package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
)

var errCheckFailed = errors.New("Flint check failed")

type buildDiagnostic struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndColumn int    `json:"end_column"`
	Severity  string `json:"severity"`
	Message   string `json:"message"`
	Hint      string `json:"hint"`
	Source    string `json:"source,omitempty"`
}

func (d *buildDiagnostic) Error() string {
	if d.Line > 0 {
		return fmt.Sprintf("%s:%d:%d: %s", d.File, d.Line, d.Column, d.Message)
	}
	return d.Message
}

func sourceDiagnostic(err error, sources appSources) *buildDiagnostic {
	var diagnostic *buildDiagnostic
	if !errors.As(err, &diagnostic) {
		return &buildDiagnostic{Severity: "error", Message: err.Error()}
	}
	result := *diagnostic
	source := sources.server
	if result.File == "browser.fl" {
		source = sources.browser
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n"), "\n")
	if result.Line > 0 && result.Line <= len(lines) {
		result.Source = lines[result.Line-1]
	}
	return &result
}

func (d *buildDiagnostic) print(w io.Writer) {
	fmt.Fprintln(w, d.Error())
	if d.Line > 0 {
		var indent strings.Builder
		position := 1
		for _, r := range d.Source {
			if position >= d.Column {
				break
			}
			if r == '\t' {
				indent.WriteByte('\t')
			} else {
				indent.WriteByte(' ')
			}
			position += utf16.RuneLen(r)
		}
		fmt.Fprintf(w, "  %s\n  %s^\n", d.Source, indent.String())
	}
	if d.Hint != "" {
		fmt.Fprintln(w, "Hint: "+d.Hint)
	}
}

func checkApp(args []string, stdout, stderr io.Writer) error {
	jsonOutput := false
	var directories []string
	for _, arg := range args {
		if arg == "--json" {
			jsonOutput = true
		} else {
			directories = append(directories, arg)
		}
	}

	sources := appSources{}
	var err error
	if len(directories) != 1 || strings.HasPrefix(directories[0], "-") {
		err = errors.New("Usage: flint check <app-directory> [--json]")
	} else {
		sources = readAppSources(directories[0])
		vm := startEngine()
		var app *linkedApp
		app, err = compileSources(vm, sources)
		vm.close()
		if err == nil {
			// Link the same server Wasm imports as flint run, without opening storage.
			var workers *requestWorkers
			workers, err = startRequestWorkers(&storage{}, app.Image, 1)
			if err == nil {
				workers.close()
			}
		}
	}

	if jsonOutput {
		response := struct {
			OK          bool               `json:"ok"`
			Diagnostics []*buildDiagnostic `json:"diagnostics"`
		}{OK: err == nil, Diagnostics: []*buildDiagnostic{}}
		if err != nil {
			response.Diagnostics = append(response.Diagnostics, sourceDiagnostic(err, sources))
		}
		if encodeErr := json.NewEncoder(stdout).Encode(response); encodeErr != nil {
			return encodeErr
		}
	} else if err != nil {
		sourceDiagnostic(err, sources).print(stderr)
	} else {
		fmt.Fprintln(stdout, "Flint check passed.")
	}
	if err != nil {
		return errCheckFailed
	}
	return nil
}
