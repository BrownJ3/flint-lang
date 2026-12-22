package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNativeFeedbackAcrossRuntimeRestart(t *testing.T) {
	backend := &storage{directory: t.TempDir()}
	build := func() (*runtimeServer, *requestWorkers) {
		t.Helper()
		vm := startEngine()
		app, err := prepareSources(vm, readAppSources("feedback"))
		vm.close()
		if err != nil {
			t.Fatal(err)
		}
		app.workers, err = startRequestWorkers(backend, app.image, 2)
		if err != nil {
			t.Fatal(err)
		}
		return app, app.workers
	}
	call := func(app *runtimeServer, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		app.ServeHTTP(out, request)
		return out
	}

	app, vm := build()
	defer func() { vm.close() }()
	invalid := call(app, "/rpc/submit", `[{"name":"Ada","rating":5,"minutes":24,"would_return":true}]`)
	if invalid.Code != 422 {
		t.Fatalf("missing build returned HTTP %d, want 422", invalid.Code)
	}
	const request = `[{"name":"  Adá \"Q\"  ","build":" v1 ","rating":5,"minutes":24,"would_return":true}]`
	saved := call(app, "/rpc/submit", request)
	if saved.Code != 200 || saved.Header().Get("X-Flint-Result") != "1" {
		t.Fatalf("save returned HTTP %d: %s", saved.Code, saved.Body)
	}
	var result struct {
		Case  string
		Value json.RawMessage
	}
	if err := json.Unmarshal(saved.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}

	// Start a fresh server runtime and load the records from disk.
	restarted, fresh := build()
	vm.close()
	vm = fresh
	listed := call(restarted, "/rpc/list_sessions", "[]")
	if listed.Code != 200 {
		t.Fatalf("list returned HTTP %d: %s", listed.Code, listed.Body)
	}
	var list []json.RawMessage
	if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if result.Case != "saved" || len(list) != 1 || string(list[0]) != string(result.Value) ||
		!strings.Contains(string(list[0]), `"name":"Adá \"Q\""`) {
		t.Fatalf("reloaded records do not match the saved record: %s", listed.Body)
	}
}

func TestServedSourcesOmitServerOnlyCode(t *testing.T) {
	vm := startEngine()
	defer vm.close()
	app, err := prepareSources(vm, appSources{
		server:  "# SECRET note\nfn secret() -> String { \"SECRET\" }\nfn clean(value: String) -> String { trim(value) }\nserver fn size() -> Int { length(secret()) }\n",
		browser: "fn mount() -> Bool { clean(\"x\") == \"x\" }\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, served := range app.assets {
		if strings.Contains(string(served.body), "SECRET") {
			t.Errorf("%s exposes server-only code", path)
		}
	}
	if !strings.Contains(string(app.assets["/server.fl"].body), "fn clean(") {
		t.Error("/server.fl is missing the helper browser.fl calls")
	}
}
