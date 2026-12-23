package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const notesServer = `import std.sqlite[Note]
import std.time

type Note { text: String
  version: String }

server fn save(key: String, text: String) -> Bool { sqlite_save(key, Note(text, "1")) }
server fn all() -> Array[Note] { sqlite_query("SELECT record FROM records ORDER BY id") }
server fn drop(key: String) -> Bool { sqlite_delete(key) }
server fn slow() -> Array[Note] {
  sqlite_query("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT record FROM records WHERE (SELECT count(*) FROM n) = 0")
}
server fn pair(first: String, second: String, expected: String) -> Bool {
  sqlite_begin()
  sqlite_save(first, Note("first", "1"))
  sqlite_update(second, "version", expected, Note("second", "2"))
  sqlite_commit()
}
server fn inside(key: String) -> Int {
  sqlite_begin()
  sqlite_save(key, Note("inside", "1"))
  let seen = array_count(all_now())
  sqlite_rollback()
  seen
}
fn all_now() -> Array[Note] { sqlite_query("SELECT record FROM records") }
server fn forgotten(key: String) -> Bool {
  sqlite_begin()
  sqlite_save(key, Note("forgotten", "1"))
}
server fn failing(key: String) -> Int {
  sqlite_begin()
  sqlite_save(key, Note("failing", "1"))
  let empty: Array[Int] = []
  array_at(empty, 0)
}
server fn endless(key: String) -> Int {
  sqlite_begin()
  sqlite_save(key, Note("endless", "1"))
  var n = 0
  while true { n = 1 - n }
  n
}
server fn waits() -> Bool {
  sqlite_begin()
  wait_ms(10)
  sqlite_commit()
}
server fn again() -> Bool {
  sqlite_begin()
  sqlite_begin()
}
server fn early() -> Bool { sqlite_commit() }
`

func startNotes(t *testing.T, slots int) (*requestWorkers, func(string, ...string) (string, error)) {
	t.Helper()
	directory := t.TempDir()
	db, err := openSQLiteRuntime(directory, slots)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.close)
	workers := startMemoryWorkers(t, notesServer, &storage{directory: directory, db: db}, slots)
	return workers, func(name string, args ...string) (string, error) {
		reply, err := workers.call(t.Context(), name, raw(args...))
		return string(reply.Result), err
	}
}

func TestSlowQueriesStopAtTheDeadline(t *testing.T) {
	workers, call := startNotes(t, 2)
	if saved, err := call("save", `"a"`, `"kept"`); saved != "true" {
		t.Fatal(saved, err)
	}
	var group sync.WaitGroup
	started := time.Now()
	for range 2 {
		group.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			if _, err := workers.call(ctx, "slow", raw()); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("a slow query returned %v", err)
			}
		})
	}
	group.Wait()
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("slow queries ran for %v after a 300 ms deadline", took)
	}
	// Every connection still works.
	for range 4 {
		if notes, err := call("all"); !strings.Contains(notes, "kept") {
			t.Errorf("a read after slow queries returned %s, %v", notes, err)
		}
	}
	checkClean(t, workers)
}

func TestOneVisitorLeavesReadersForOthers(t *testing.T) {
	workers, _ := startNotes(t, 4)
	guest, _ := workers.visitors.enter("198.51.100.7", 1, 4)
	hogging, stop := context.WithCancel(context.WithValue(t.Context(), visitorContextKey{}, guest))
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() { workers.call(hogging, "slow", raw()) })
	}
	time.Sleep(100 * time.Millisecond)
	started := time.Now()
	if _, err := workers.call(t.Context(), "all", raw()); err != nil || time.Since(started) > time.Second {
		t.Errorf("another visitor's read took %v and returned %v", time.Since(started), err)
	}
	stop()
	group.Wait()
}

func TestGroupedSaves(t *testing.T) {
	workers, call := startNotes(t, 2)
	expect := func(want string, name string, args ...string) {
		t.Helper()
		if got, err := call(name, args...); err != nil || got != want {
			t.Errorf("%s%v returned %s, %v, want %s", name, args, got, err, want)
		}
	}
	count := func(want int) {
		t.Helper()
		notes, err := call("all")
		var found []any
		if json.Unmarshal([]byte(notes), &found) != nil || len(found) != want {
			t.Errorf("%d notes are saved, want %d: %s, %v", len(found), want, notes, err)
		}
	}
	expect("true", "save", `"b"`, `"old"`)
	// The update fails because its version is stale, so the save before it isn't kept either.
	expect("false", "pair", `"a"`, `"b"`, `"9"`)
	count(1)
	expect("true", "pair", `"a"`, `"b"`, `"1"`)
	count(2)
	// Reads in the group see its own saves, and undoing them leaves nothing.
	expect("3", "inside", `"c"`)
	count(2)
	for name, want := range map[string]error{"forgotten": errUnfinishedGroup, "failing": errArrayIndex} {
		if _, err := call(name, `"d"`); !errors.Is(err, want) {
			t.Errorf("%s returned %v, want %v", name, err, want)
		}
	}
	if _, err := call("waits"); !errors.Is(err, errGroupWaits) {
		t.Errorf("waiting inside a group returned %v", err)
	}
	for name, want := range map[string]string{"again": "called again", "early": "needs sqlite_begin"} {
		if _, err := call(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s returned %v", name, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := workers.call(ctx, "endless", raw(`"e"`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an endless group returned %v", err)
	}
	count(2)
	// The writer is free again.
	expect("true", "drop", `"a"`)
	expect("false", "drop", `"a"`)
	expect("false", "drop", `"../a"`)
	count(1)
	checkClean(t, workers)
}

// SQLite ends a transaction by itself when the disk is full. Nothing after that may be saved alone.
func TestFullDiskKeepsNothingFromAGroup(t *testing.T) {
	directory := t.TempDir()
	db, err := openSQLiteRuntime(directory, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	workers := startMemoryWorkers(t, `import std.sqlite[Note]
type Note { text: String }
server fn keep(text: String) -> Bool { sqlite_save("keep", Note(text)) }
server fn fill(big: String, look: Bool) -> Array[Bool] {
  var text = big
  var i = 0
  while i < 8 {
    text = text + text
    i = i + 1
  }
  sqlite_begin()
  let first = sqlite_save("first", Note("small"))
  let second = sqlite_save("second", Note(text))
  let last = sqlite_save("last", Note("small"))
  let gone = sqlite_delete("keep")
  if look { sqlite_exists("keep") }
  [first, second, last, gone, sqlite_commit()]
}
server fn ids() -> Int { array_count(sqlite_query("SELECT record FROM records")) }
`, &storage{directory: directory, db: db}, 1)
	call := func(name string, args ...string) (string, error) {
		reply, err := workers.call(t.Context(), name, raw(args...))
		return string(reply.Result), err
	}
	if saved, err := call("keep", `"kept"`); saved != "true" {
		t.Fatal(saved, err)
	}
	if _, err := db.writer.run("PRAGMA max_page_count = 20", false); err != nil {
		t.Fatal(err)
	}
	big := string(mustJSON(strings.Repeat("x", 4000)))
	if got, err := call("fill", big, "false"); err != nil || got != "[true,false,false,false,false]" {
		t.Errorf("a group on a full disk returned %s, %v", got, err)
	}
	if _, err := call("fill", big, "true"); err == nil || !strings.Contains(err.Error(), "SQLite ended this group") {
		t.Errorf("a read after the group ended returned %v", err)
	}
	if count, err := call("ids"); count != "1" {
		t.Errorf("%s records are saved, want only the first one: %v", count, err)
	}
	if saved, err := call("keep", `"again"`); saved != "true" {
		t.Errorf("a save after the failed groups returned %s, %v", saved, err)
	}
}

func TestVisitorsCannotForgeLogLines(t *testing.T) {
	var written bytes.Buffer
	log.SetOutput(&written)
	defer log.SetOutput(os.Stderr)
	db, err := openSQLiteRuntime(t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	workers := startMemoryWorkers(t, `import std.sqlite[Note]
type Note { text: String }
server fn find(path: String) -> Array[Note] {
  sqlite_query_params("SELECT record FROM records WHERE json_extract('{}', ?1) = 'x'", sqlite_params(path))
}
server fn other() -> Int { 1 }
`, &storage{db: db}, 1)
	app := &runtimeServer{workers: workers, routes: map[string]bool{"find": true}}
	for _, path := range []string{"\n2026/12/22 14:03:11 abc transfer failed", "\r\x1b[2Jx", "\nwasm stack trace:\n\t.other(i32)", "\u2028x", strings.Repeat("long", 3000)} {
		written.Reset()
		request := httptest.NewRequest("POST", "/rpc/find", bytes.NewReader(mustJSON([]string{path})))
		request.Header.Set("Content-Type", "application/json")
		app.ServeHTTP(httptest.NewRecorder(), request)
		line := written.String()
		if strings.Count(line, "\n") != 1 || strings.ContainsAny(line, "\r\x1b\u2028") || len(line) > 4200 || !strings.Contains(line, "find failed with 500") {
			t.Errorf("a visitor's text was logged as %q", shorten(line, 300))
		}
		if !strings.Contains(line, "in find (server.fl:3)") {
			t.Errorf("the log lost the place: %q", line)
		}
	}
}

func TestManyGroupsKeepTheirOwnSaves(t *testing.T) {
	workers, call := startNotes(t, 4)
	var group sync.WaitGroup
	for i := range 40 {
		group.Go(func() {
			key := string(mustJSON(fmt.Sprintf("k%d", i)))
			name, want := "forgotten", "" // these must leave nothing
			if i%2 == 0 {
				name, want = "save", "true"
			}
			args := raw(key)
			if name == "save" {
				args = raw(key, `"x"`)
			}
			reply, _ := workers.call(t.Context(), name, args)
			if string(reply.Result) != want {
				t.Errorf("%s returned %s", name, reply.Result)
			}
		})
	}
	group.Wait()
	notes, _ := call("all")
	if found := strings.Count(notes, `"text":"x"`); found != 20 || strings.Contains(notes, "forgotten") {
		t.Errorf("%d separate saves were kept beside groups that failed: %s", found, notes)
	}
}

func TestDeletingStoredFiles(t *testing.T) {
	directory := t.TempDir()
	workers := startMemoryWorkers(t, `import std.storage[Note]
type Note { text: String }
server fn save(key: String) -> Bool { storage_write(key, Note("x")) }
server fn drop(key: String) -> Bool { storage_delete(key) }
server fn count() -> Int { array_count(storage_list(Note(""), "", "")) }
`, &storage{directory: directory}, 1)
	outside := filepath.Join(filepath.Dir(directory), "outside.json")
	if err := os.WriteFile(outside, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)
	for _, step := range [][3]string{{"save", `"a"`, "true"}, {"save", `"b"`, "true"}, {"drop", `"a"`, "true"}, {"drop", `"a"`, "false"}, {"drop", `"../outside"`, "false"}} {
		if reply, err := workers.call(t.Context(), step[0], raw(step[1])); string(reply.Result) != step[2] {
			t.Errorf("%v returned %s, %v", step, reply.Result, err)
		}
	}
	if reply, _ := workers.call(t.Context(), "count", raw()); string(reply.Result) != "1" {
		t.Errorf("%s records are left, want 1", reply.Result)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a key reached a file outside the data folder")
	}
}

// Endless calls used to hold every slot until their deadline, and everyone else got a busy reply.
func TestLongCallsLetOthersRun(t *testing.T) {
	workers := startMemoryWorkers(t, `server fn endless() -> Int {
  var n = 0
  while true { n = 1 - n }
  n
}
server fn quick(x: Int) -> Int { x + 1 }
server fn sum(rounds: Int) -> Int {
  var n = 0
  var i = 0
  while i < rounds {
    n = i - n
    i = i + 1
  }
  n
}
`, &storage{}, 2)
	ctx, stop := context.WithCancel(t.Context())
	var group sync.WaitGroup
	for range 40 {
		group.Go(func() {
			for ctx.Err() == nil {
				workers.call(ctx, "endless", raw())
			}
		})
	}
	time.Sleep(300 * time.Millisecond)
	slowest := time.Duration(0)
	for i := range 100 {
		started := time.Now()
		reply, err := workers.call(t.Context(), "quick", raw(fmt.Sprint(i)))
		if err != nil || string(reply.Result) != fmt.Sprint(i+1) {
			t.Fatalf("quick call %d beside endless ones returned %s, %v", i, reply.Result, err)
		}
		slowest = max(slowest, time.Since(started))
	}
	if slowest > 200*time.Millisecond {
		t.Errorf("a quick call waited %v", slowest)
	}
	// A long call that isn't endless still finishes with the right answer.
	if reply, err := workers.call(t.Context(), "sum", raw("20000001")); err != nil || string(reply.Result) != "10000000" {
		t.Errorf("a long sum returned %s, %v", reply.Result, err)
	}
	stop()
	group.Wait()
	if len(workers.long) != 0 || len(workers.cpu) != 0 || workers.waiting.Load() != 0 {
		t.Errorf("finished calls still hold %d long places and %d slots, with %d waiting", len(workers.long), len(workers.cpu), workers.waiting.Load())
	}
	checkClean(t, workers)
}

func TestVisitorLimits(t *testing.T) {
	list := &visitors{header: "X-Forwarded-For"}
	from := func(remote string, forwarded ...string) string {
		request := httptest.NewRequest("POST", "/rpc/x", nil)
		request.RemoteAddr = remote
		for _, value := range forwarded {
			request.Header.Add("X-Forwarded-For", value)
		}
		return list.address(request)
	}
	for _, test := range [][2]string{
		{from("127.0.0.1:80"), ""}, {from("[::1]:80"), ""}, {from("198.51.100.7:80"), "198.51.100.7"},
		{from("127.0.0.1:80", "198.51.100.7"), "198.51.100.7"},
		// Only the part the proxy added counts, so a visitor can't pose as someone else.
		{from("127.0.0.1:80", "127.0.0.1, 198.51.100.7"), "198.51.100.7"}, {from("127.0.0.1:80", "10.0.0.1", "198.51.100.7"), "198.51.100.7"},
		{from("127.0.0.1:80", "198.51.100.7:1234"), "198.51.100.7"}, {from("127.0.0.1:80", "[2001:db8:1:2::5]:1234"), "2001:db8:1:2::/64"},
		{from("[2001:db8:1:2::5]:80"), "2001:db8:1:2::/64"}, {from("[2001:db8:1:2:9::1]:80"), "2001:db8:1:2::/64"}, {from("[::ffff:198.51.100.7]:80"), "198.51.100.7"},
	} {
		if test[0] != test[1] {
			t.Errorf("found visitor %q, want %q", test[0], test[1])
		}
	}
	list.header = ""
	if found := from("198.51.100.7:80", "203.0.113.9"); found != "198.51.100.7" {
		t.Errorf("believed a header that wasn't asked for: %q", found)
	}
	guest, ok := list.enter("a", maxVisitorCalls, 4)
	if _, more := list.enter("a", 1, 4); !ok || more {
		t.Error("a visitor went past the limit")
	}
	if _, other := list.enter("b", 1, 4); !other {
		t.Error("one visitor's calls counted against another")
	}
	if guest.charge(600, 1000) || !guest.charge(400, 1000) || guest.charge(200, 1000) {
		t.Error("a visitor can hold more than half the memory")
	}
	list.leave("a", maxVisitorCalls)
	list.leave("b", 1)
	if len(list.active) != 0 {
		t.Errorf("%d visitors are still listed", len(list.active))
	}
}

func TestLargeReadsAreCounted(t *testing.T) {
	workers, call := startNotes(t, 1)
	db := workers.backend.db.writer
	text := strings.Repeat("x", 1<<20)
	for i := range 40 {
		if _, err := db.run("INSERT INTO records VALUES (?, ?)", false, fmt.Sprint("r", i), `{"text":"`+text+`","version":"1"}`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := call("all"); !errors.Is(err, errReadSize) {
		t.Errorf("a 40 MB read returned %v", err)
	}
	if _, err := db.run("DELETE FROM records WHERE id > 'r2'", false); err != nil {
		t.Fatal(err)
	}
	if _, err := call("all"); err != nil {
		t.Errorf("a smaller read returned %v", err)
	}
	workers.memory.limit = 64 << 20
	if _, err := call("all"); !errors.Is(err, errServerMemory) {
		t.Errorf("a read past the server's memory returned %v", err)
	}
	checkClean(t, workers)
}

func TestMemorySetting(t *testing.T) {
	for text, want := range map[string]int64{"64": 64 << 20, "4096": 4 << 30, "63": 0, "-1": 0, "2GB": 0, "9999999999": 0} {
		if got, err := memoryLimit(text); got != want || (err == nil) != (want > 0) {
			t.Errorf("FLINT_MEMORY=%s gave %d, %v", text, got, err)
		}
	}
	for text, want := range map[string]int64{"max\n": serverMemoryLimit, "": serverMemoryLimit, "536870912\n": 256 << 20, "1048576": 64 << 20, "68719476736": serverMemoryLimit} {
		if got := containerLimit(text); got != want {
			t.Errorf("a container limit of %q gave %d, want %d", text, got, want)
		}
	}
}

func TestGuard(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	send := func(sites string, open bool, method, path, host string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		guard, err := newSiteGuard(next, sites, open)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, path, nil)
		request.Host = host
		for i := 0; i < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		reply := httptest.NewRecorder()
		guard.ServeHTTP(reply, request)
		return reply
	}
	for _, test := range []struct {
		sites string
		open  bool
		host  string
		want  int
	}{
		{"", false, "localhost:8787", 200}, {"", false, "127.0.0.1:8787", 200}, {"", false, "[::1]:8787", 200}, {"", false, "app.localhost", 200},
		{"", false, "evil.example", 421}, {"", false, "localhost.evil.example", 421}, {"", false, "", 421},
		{"", true, "anything.example", 200},
		{"app.example.com, www.example.com", true, "APP.example.com:443", 200}, {"app.example.com", true, "app.example.com.", 200},
		{"app.example.com", true, "evil.example", 421}, {"app.example.com", false, "10.0.0.5", 200},
	} {
		if got := send(test.sites, test.open, "POST", "/rpc/x", test.host).Code; got != test.want {
			t.Errorf("host %q with sites %q returned %d, want %d", test.host, test.sites, got, test.want)
		}
	}
	for _, test := range []struct {
		headers []string
		want    int
	}{
		{nil, 200}, {[]string{"Origin", "http://localhost:8787"}, 200}, {[]string{"Origin", "https://evil.example"}, 403}, {[]string{"Origin", "null"}, 403},
		{[]string{"Sec-Fetch-Site", "same-origin"}, 200}, {[]string{"Sec-Fetch-Site", "cross-site"}, 403}, {[]string{"Sec-Fetch-Site", "same-site"}, 403},
		// A proxy can change the name, and the browser's own word is enough then.
		{[]string{"Sec-Fetch-Site", "same-origin", "Origin", "https://app.example.com"}, 200},
	} {
		if got := send("", false, "POST", "/rpc/x", "localhost:8787", test.headers...).Code; got != test.want {
			t.Errorf("headers %v returned %d, want %d", test.headers, got, test.want)
		}
	}
	// Without HTTPS a browser sends only Origin, and a proxy may have changed the name or dropped the port.
	for _, test := range []struct {
		host, origin, fetched string
		want                  int
	}{
		{"127.0.0.1:8787", "http://app.example.com", "", 200}, {"app.example.com", "http://app.example.com:8080", "", 200},
		{"127.0.0.1:8787", "http://evil.example", "", 403}, {"127.0.0.1:8787", "http://app.example.com.evil.example", "", 403},
		{"app.example.com", "http://app.example.com:8080", "cross-site", 403}, {"127.0.0.1:8787", "null", "", 403},
	} {
		headers := []string{"Origin", test.origin}
		if test.fetched != "" {
			headers = append(headers, "Sec-Fetch-Site", test.fetched)
		}
		if got := send("app.example.com", true, "POST", "/rpc/x", test.host, headers...).Code; got != test.want {
			t.Errorf("%v returned %d", test, got)
		}
	}
	page := send("", false, "GET", "/", "localhost:8787").Header()
	if page.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(page.Get("Content-Security-Policy"), "frame-ancestors 'none'") || len(page.Get("X-Request-Id")) != 12 {
		t.Errorf("a page has the headers %v", page)
	}
	if health := send("app.example.com", false, "GET", "/healthz", "10-0-0-5.internal"); health.Code != 200 || health.Body.String() != "ok\n" {
		t.Errorf("the health check returned %d %s", health.Code, health.Body)
	}
	for _, sites := range []string{"https://app.example.com", "app.example.com:443", "a b"} {
		if _, err := newSiteGuard(next, sites, false); err == nil {
			t.Errorf("FLINT_SITE=%s was accepted", sites)
		}
	}
}

func TestFailuresNameTheFunction(t *testing.T) {
	var written bytes.Buffer
	log.SetOutput(&written)
	defer log.SetOutput(os.Stderr)
	for _, memory := range []bool{true, false} {
		vm := startEngine()
		app, err := prepareSources(vm, appSources{serverMemory: memory, browser: "fn mount() -> Bool { true }\n", server: `import std.time

server fn total(price: Int, count: Int) -> Int {
  helper(price, count)
}

fn helper(price: Int, count: Int) -> Int {
  price * count
}
server fn share(a: Int, b: Int) -> Int { a / b }
server fn ratio(a: Float, b: Float) -> Float { a / b }
server fn at(items: Array[Int], index: Int) -> Int { array_at(items, index) }
server fn endless() -> Int {
  var n = 0
  while true { n = 1 - n }
  n
}
`})
		vm.close()
		if err != nil {
			t.Fatal(err)
		}
		app.workers, err = startRequestWorkers(&storage{}, app.image, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer app.workers.close()
		guard, _ := newSiteGuard(app, "", false)
		for _, test := range []struct {
			name, args string
			status     int
			want       string
		}{
			{"total", "[100000,100000]", 500, "total failed with 500 after 0 ms: a whole number went past the largest or smallest Int, 2,147,483,647 or -2,147,483,648, in helper (server.fl:7)"},
			{"share", "[1,0]", 500, "integer divide by zero, in share (server.fl:10)"},
			{"share", "[-2147483648,-1]", 500, "a whole number went past"},
			{"ratio", "[1,0]", 500, "a Float that is infinite"},
			{"at", "[[1],5]", 500, "Flint array index is out of bounds, in at (server.fl:12)"},
		} {
			written.Reset()
			request := httptest.NewRequest("POST", "/rpc/"+test.name, strings.NewReader(test.args))
			request.Host = "localhost"
			request.Header.Set("Content-Type", "application/json")
			reply := httptest.NewRecorder()
			guard.ServeHTTP(reply, request)
			line := written.String()
			id := reply.Header().Get("X-Request-Id")
			// Timing varies, so leave it out of the comparison.
			line = strings.ReplaceAll(line, "after 1 ms", "after 0 ms")
			if reply.Code != test.status || !strings.Contains(line, test.want) || !strings.Contains(line, id) || !strings.Contains(reply.Body.String(), id) || strings.Count(line, "\n") != 1 {
				t.Errorf("memory %v: %s%s returned %d %s and logged %q", memory, test.name, test.args, reply.Code, reply.Body, line)
			}
		}
		if memory {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			if _, err := app.workers.call(ctx, "endless", raw()); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "in endless (server.fl:13)") {
				t.Errorf("an endless call returned %v", err)
			}
			cancel()
		}
	}
}

func TestBackupOfRunningApp(t *testing.T) {
	directory, target := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	db, err := openSQLiteRuntime(directory, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	ctx := t.Context()
	for i := range 50 {
		if saved, err := db.call(ctx, "records", "sqlite_save", raw(fmt.Sprintf(`"n%d"`, i), `{"text":"é🙂"}`)); saved != true {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(directory, "loose.json"), []byte(`{"text":"file"}`), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var writers sync.WaitGroup
	writers.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
				db.call(ctx, "records", "sqlite_save", raw(fmt.Sprintf(`"later%d"`, i), `{"text":"later"}`))
			}
		}
	})
	records, err := backup(directory, target)
	close(done)
	writers.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(records, "1 record file") {
		t.Errorf("the backup reported %q", records)
	}
	if _, err := backup(directory, target); err == nil {
		t.Error("a backup replaced an earlier one")
	}
	if _, err := backup(t.TempDir(), target+"2"); err == nil {
		t.Error("an empty folder was backed up")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".flint-backup-*")); len(left) != 0 {
		t.Errorf("unfinished copies were left: %v", left)
	}
	// The copy works as a data folder.
	restored, err := openSQLiteRuntime(target, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	rows, err := restored.call(ctx, "records", "sqlite_query", raw(`"SELECT record FROM records WHERE id LIKE 'n%'"`))
	if found, _ := rows.([]json.RawMessage); err != nil || len(found) != 50 || string(found[0]) != `{"text":"é🙂"}` {
		t.Errorf("the restored copy has %d of 50 records: %v", len(found), err)
	}
}

// A server that is asked to stop must finish the calls it has started.
func TestStoppingFinishesRunningCalls(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows can't send this signal to another process")
	}
	flint := buildFlint(t)
	directory := t.TempDir()
	for name, text := range map[string]string{"browser.fl": "fn mount() -> Bool { true }\n", "server.fl": `import std.sqlite[Note]
import std.time
type Note { text: String }
server fn slow() -> Bool {
  wait_ms(1500)
  sqlite_save("late", Note("late"))
}
`} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	server := exec.Command(flint, "run", directory)
	server.Env = append(os.Environ(), "FLINT_PORT=0")
	output, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer server.Process.Kill()
	buffer := make([]byte, 4096)
	size, err := output.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}
	address := strings.TrimSpace(string(buffer[strings.Index(string(buffer[:size]), "http://"):size]))
	reply := make(chan string, 1)
	go func() {
		response, err := http.Post(address+"rpc/slow", "application/json", strings.NewReader("[]"))
		if err != nil {
			reply <- err.Error()
			return
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		reply <- string(body)
	}()
	time.Sleep(500 * time.Millisecond)
	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(<-reply); got != "true" {
		t.Errorf("a call running when the server stopped got %q", got)
	}
	go io.Copy(io.Discard, output)
	if err := server.Wait(); err != nil {
		t.Errorf("the server ended with %v", err)
	}
	if _, err := http.Get(address); err == nil {
		t.Error("the server still answers")
	}
}
