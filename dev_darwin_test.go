package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDevelopmentRecoversAndRejectsStalePreview(t *testing.T) {
	appDir := t.TempDir()
	dataDir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(appDir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("server.fl", "server fn value() -> Int { 7 }\n")
	write("browser.fl", "fn mount() -> Bool { value() == true }\n")
	builder := appBuilder{directory: dataDir, count: 1}
	defer builder.close()
	dev := startDevelopment(appDir, &builder)
	defer dev.close()

	get := func(path, revision string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Flint-Revision", revision)
		recorder := httptest.NewRecorder()
		dev.ServeHTTP(recorder, request)
		return recorder
	}
	status := func() developmentStatus {
		t.Helper()
		var result developmentStatus
		response := get("/_flint/dev/status", "")
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	wait := func(accept func(developmentStatus) bool) developmentStatus {
		t.Helper()
		deadline := time.Now().Add(6 * time.Second)
		for {
			current := status()
			if accept(current) {
				return current
			}
			if time.Now().After(deadline) {
				t.Fatalf("unexpected preview status: %+v", current)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}

	diagnostic := status().Diagnostic
	if diagnostic == nil || diagnostic.File != "browser.fl" || diagnostic.Line != 1 || !strings.Contains(diagnostic.Source, "value() == true") {
		t.Fatalf("unexpected initial diagnostic: %+v", diagnostic)
	}
	if page := get("/", ""); page.Code != 200 || !strings.Contains(page.Body.String(), "/_flint/dev.js") {
		t.Fatalf("initial preview returned HTTP %d: %s", page.Code, page.Body)
	}

	write("browser.fl", "fn mount() -> Bool { value() == 7 }\n")
	first := wait(func(current developmentStatus) bool { return current.Revision != "" && current.Diagnostic == nil })
	write("server.fl", "server fn value() -> Int { false }\n")
	broken := wait(func(current developmentStatus) bool { return current.Diagnostic != nil })
	if broken.Revision != first.Revision || broken.Diagnostic.File != "server.fl" {
		t.Fatalf("failed edit displaced the working revision: %+v", broken)
	}
	if response := get("/browser.fl", first.Revision); response.Code != 200 || !strings.Contains(response.Body.String(), "== 7") {
		t.Fatal("failed edit displaced the working source")
	}

	write("server.fl", "server fn value() -> Int { 8 }\n")
	write("browser.fl", "fn mount() -> Bool { value() == 8 }\n")
	next := wait(func(current developmentStatus) bool {
		return current.Revision != first.Revision && current.Diagnostic == nil
	})
	if response := get("/browser.fl", first.Revision); response.Code != http.StatusConflict {
		t.Fatalf("stale preview got HTTP %d, want 409", response.Code)
	}
	if response := get("/browser.fl", next.Revision); response.Code != 200 || !strings.Contains(response.Body.String(), "== 8") {
		t.Fatal("recovery did not publish the new browser source")
	}
}
