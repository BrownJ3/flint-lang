package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppStylesComeAfterFlintStyles(t *testing.T) {
	directory := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("server.fl", "server fn value() -> Int { 7 }\n")
	write("browser.fl", "fn mount() -> Bool { value() == 7 }\n")
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		vm := startEngine()
		defer vm.close()
		app, err := prepareSources(vm, readAppSources(directory))
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}

	if page := get("/").Body.String(); strings.Contains(page, `"/style.css"`) {
		t.Fatal("an app without styles links to some")
	}
	if code := get("/style.css").Code; code != http.StatusNotFound {
		t.Fatalf("missing styles answered %d", code)
	}
	write("style.css", "h1 { color: red }\n")
	page := get("/").Body.String()
	base, own := strings.Index(page, `"/_flint/style.css"`), strings.Index(page, `"/style.css"`)
	if base < 0 || own < base {
		t.Fatalf("the app's styles don't come last: %s", page)
	}
	styles := get("/style.css")
	if styles.Body.String() != "h1 { color: red }\n" || !strings.HasPrefix(styles.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("got %q as %s", styles.Body.String(), styles.Header().Get("Content-Type"))
	}
}
