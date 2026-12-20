package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestConcurrentIssueHandlers(t *testing.T) {
	directory := t.TempDir()
	db, err := openSQLiteRuntime(directory, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	backend := &storage{directory: directory, db: db}
	vm := startEngine()
	defer vm.close()
	app, err := prepareSources(vm, readAppSources("issues"))
	if err != nil {
		t.Fatal(err)
	}
	app.workers, err = startRequestWorkers(backend, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer app.workers.close()
	call := func(route, args string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/rpc/"+route, strings.NewReader(args))
		request.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		app.ServeHTTP(out, request)
		return out
	}
	const create = `["","",{"title":"Original","details":"","closed":false}]`
	type issue struct {
		ID      string `json:"id"`
		Version string `json:"updated_at"`
	}
	var saved struct {
		Case  string
		Value issue
	}
	reply := call("save_issue", create)
	if err := json.Unmarshal(reply.Body.Bytes(), &saved); err != nil || reply.Code != 200 || saved.Case != "saved" {
		t.Fatalf("initial save returned %d: %s", reply.Code, reply.Body)
	}

	if _, err := db.writer.run("BEGIN IMMEDIATE", false); err != nil {
		t.Fatal(err)
	}
	// Hold a write transaction on the only writer. Listing must use a separate connection.
	reply = call("list_issues", "[false]")
	_, rollbackErr := db.writer.run("ROLLBACK", false)
	if rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	if reply.Code != 200 || !strings.Contains(reply.Body.String(), saved.Value.ID) {
		t.Fatalf("list during write transaction returned %d: %s", reply.Code, reply.Body)
	}

	// Park a save on writer admission. A list must finish while the only
	// execution slot would otherwise be occupied by that save.
	db.write <- struct{}{}
	pending := make(chan *httptest.ResponseRecorder, 1)
	go func() { pending <- call("save_issue", create) }()
	readyBy := time.Now().Add(time.Second)
	for len(app.workers.tickets) == 0 && time.Now().Before(readyBy) {
		time.Sleep(time.Millisecond)
	}
	if len(app.workers.tickets) != 1 {
		<-db.write
		t.Fatal("save did not enter the scheduler")
	}
	listed := call("list_issues", "[false]")
	select {
	case <-pending:
		<-db.write
		t.Fatal("parked save finished before writer admission reopened")
	default:
	}
	<-db.write
	if listed.Code != 200 {
		t.Fatalf("list behind parked save returned %d: %s", listed.Code, listed.Body)
	}
	if response := <-pending; response.Code != 200 || !strings.Contains(response.Body.String(), `"case":"saved"`) {
		t.Fatalf("resumed save returned %d: %s", response.Code, response.Body)
	}

	results := make(chan *httptest.ResponseRecorder, 2)
	for _, title := range []string{"First edit", "Second edit"} {
		args, err := json.Marshal([]any{saved.Value.ID, saved.Value.Version, map[string]any{
			"title": title, "details": "", "closed": false,
		}})
		if err != nil {
			t.Fatal(err)
		}
		go func() { results <- call("save_issue", string(args)) }()
	}
	cases := map[string]int{}
	for range 2 {
		select {
		case reply := <-results:
			var result struct{ Case string }
			if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil || reply.Code != 200 {
				t.Fatalf("edit returned %d: %s", reply.Code, reply.Body)
			}
			cases[result.Case]++
		case <-time.After(3 * time.Second):
			t.Fatal("edit did not return")
		}
	}
	if cases["saved"] != 1 || cases["unavailable"] != 1 {
		t.Fatalf("edit replies were %v", cases)
	}
}
