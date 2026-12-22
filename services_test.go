package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const servicesApp = `import std.http
import std.time
import std.json[Forecast]
import std.json[DayPlan]

type Hour {
  at: Int
  rain: Bool
}

type Forecast {
  city: String
  high: Float
  hours: Array[Hour]
}

type DayPlan {
  title: String
  count: Int
}

fn show(result: HttpResult) -> String {
  match result {
    received(reply) { int_text(reply.code) + " " + reply.body }
    no_reply(reason) { "none: " + reason }
  }
}

server fn get(url: String) -> String { show(http_get(url)) }
server fn size(url: String) -> Int {
  match http_get(url) {
    received(reply) { length(reply.body) }
    no_reply(reason) { 0 }
  }
}
server fn post(url: String, body: String) -> String { show(http_post(url, body)) }
server fn send(method: String, url: String, name: String, value: String) -> String {
  show(http_send(method, url, [HttpHeader(name, value)], "hello"))
}
server fn keyed(url: String) -> String {
  show(http_send("GET", url, [HttpHeader("Authorization", "Bearer " + secret("FLINT_TEST_KEY"))], ""))
}
server fn part(value: String) -> String { url_encode(value) }
server fn pause(ms: Int) -> Bool { wait_ms(ms) }
server fn missing_key() -> String { secret("FLINT_TEST_UNSET") }
server fn read(text: String) -> String {
  let found = forecast_from_json(text)
  if array_count(found) == 0 { "no" } else {
    let forecast = array_at(found, 0)
    forecast.city + " " + int_text(array_count(forecast.hours))
  }
}
server fn write(title: String, count: Int) -> String { day_plan_to_json(DayPlan(title, count)) }
server fn both(a: String, b: String) -> String {
  together {
    let first = http_get(a)
    let label = part("x y")
    let second = http_get(b)
    let waited = wait_ms(150)
  }
  show(first) + ", " + label + ", " + show(second)
}
server fn apart(a: String, b: String) -> String { show(http_get(a)) + ", " + show(http_get(b)) }
`

func startServiceWorkers(t *testing.T, memory bool, slots int) *requestWorkers {
	t.Helper()
	vm := startEngine()
	defer vm.close()
	app, err := prepareSources(vm, appSources{serverMemory: memory, browser: "fn mount() -> Bool { true }\n", server: servicesApp})
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, slots)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workers.close)
	return workers
}

func ask(t *testing.T, workers *requestWorkers, route string, args ...any) string {
	t.Helper()
	sent := make([]json.RawMessage, len(args))
	for i, value := range args {
		sent[i] = mustJSON(value)
	}
	reply, err := workers.call(t.Context(), route, sent)
	if err != nil {
		t.Fatalf("%s(%v): %v", route, args, err)
	}
	var text string
	if json.Unmarshal(reply.Result, &text) != nil {
		return string(reply.Result)
	}
	return text
}

func startService(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	service := httptest.NewServer(handler)
	t.Cleanup(service.Close)
	return service
}

func TestServiceCalls(t *testing.T) {
	service := startService(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hello":
			io.WriteString(w, "hello "+r.URL.Query().Get("name"))
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			io.WriteString(w, r.Method+" "+r.Header.Get("Content-Type")+" "+r.Header.Get("X-Note")+" "+string(body))
		case "/broken":
			w.WriteHeader(500)
			io.WriteString(w, "oops")
		case "/most":
			w.Write(make([]byte, maxServiceReply))
		case "/large":
			w.Write(make([]byte, maxServiceReply+1))
		case "/headers":
			w.Header().Set("X-Long", strings.Repeat("a", 100<<10))
		case "/cut":
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, "short")
		case "/binary":
			w.Write([]byte{'a', 0xff, 'b'})
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	})
	t.Setenv("FLINT_HTTP_ALLOW", strings.TrimPrefix(service.URL, "http://"))
	for _, memory := range []bool{true, false} {
		workers := startServiceWorkers(t, memory, 2)
		for _, test := range []struct {
			want  string
			route string
			args  []any
		}{
			{"200 hello a b&c", "get", []any{service.URL + "/hello?name=" + url.QueryEscape("a b&c")}},
			{"500 oops", "get", []any{service.URL + "/broken"}},
			{"200 a\ufffdb", "get", []any{service.URL + "/binary"}},
			{"none: too large", "get", []any{service.URL + "/large"}},
			{"none: unreachable", "get", []any{service.URL + "/cut"}},
			{"none: unreachable", "get", []any{"http://flint.invalid/"}},
			{"none: bad address", "get", []any{"file:///etc/passwd"}},
			{"none: bad address", "get", []any{"ftp://127.0.0.1/"}},
			{"none: bad address", "get", []any{"not an address"}},
			{"none: unreachable", "get", []any{service.URL + "/headers"}},
			{"none: bad address", "get", []any{""}},
			{"none: bad address", "get", []any{"http://user:key@example.com/"}},
			{`200 POST application/json  {"a":1}`, "post", []any{service.URL + "/echo", `{"a":1}`}},
			{"200 PUT application/json yes hello", "send", []any{"PUT", service.URL + "/echo", "X-Note", "yes"}},
			{"200 PUT text/plain  hello", "send", []any{"PUT", service.URL + "/echo", "content-type", "text/plain"}},
			{"none: bad request", "send", []any{"PUT", service.URL + "/echo", "X-Note", "a\r\nX-Other: b"}},
			{"none: bad request", "send", []any{"PUT", service.URL + "/echo", "Host", "other"}},
			{"none: bad request", "send", []any{"A B", service.URL + "/echo", "X-Note", "yes"}},
			{"a%20b%26c%2F%3F%C3%A9%2B", "part", []any{"a b&c/?é+"}},
			{"Paris 1", "read", []any{`{"city":"Paris","high":21,"new":{"a":[1]},"hours":[{"at":9,"rain":false,"wind":3}]}`}},
			{"no", "read", []any{`{"city":"Paris","high":"warm","hours":[]}`}},
			{"no", "read", []any{`{"city":"Paris","high":21}`}},
			{"no", "read", []any{`{"city":"Paris","high":21,"hours":[]}` + strings.Repeat(" ", maxJSONText)}},
			{"no", "read", []any{`null`}},
			{"no", "read", []any{`{"city":`}},
			{"no", "read", []any{strings.Repeat("[", 20000)}},
		} {
			if got := ask(t, workers, test.route, test.args...); got != test.want {
				t.Errorf("memory %v: %s(%v) = %q, want %q", memory, test.route, test.args, got, test.want)
			}
		}
		if got := ask(t, workers, "size", service.URL+"/most"); got != "1048576" {
			t.Errorf("memory %v: the largest allowed reply had length %s", memory, got)
		}
		if got := ask(t, workers, "get", service.URL+"/loop"); !strings.HasPrefix(got, "302 ") {
			t.Errorf("memory %v: endless redirects returned %q", memory, got)
		}
		var plan struct {
			Title string
			Count int
		}
		if text := ask(t, workers, "write", `a "b" <c>`, 3); json.Unmarshal([]byte(text), &plan) != nil || plan.Title != `a "b" <c>` || plan.Count != 3 {
			t.Errorf("memory %v: wrote %s", memory, text)
		}
		if _, err := workers.call(t.Context(), "missing_key", nil); err == nil || !strings.Contains(err.Error(), "FLINT_TEST_UNSET") {
			t.Errorf("memory %v: a missing key returned %v", memory, err)
		}
		if memory {
			checkClean(t, workers)
		}
	}
}

// An address typed by a user must not reach this computer or its network, however it is written.
func TestPrivateAddressesAreRefused(t *testing.T) {
	var reached atomic.Int32
	private := startService(t, func(http.ResponseWriter, *http.Request) { reached.Add(1) })
	_, port, _ := strings.Cut(strings.TrimPrefix(private.URL, "http://"), ":")
	open := startService(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:"+port+"/", http.StatusFound)
	})
	t.Setenv("FLINT_HTTP_ALLOW", strings.TrimPrefix(open.URL, "http://"))
	workers := startServiceWorkers(t, true, 2)
	for _, host := range []string{"127.0.0.1", "localhost", "LOCALHOST", "localhost.", "[::1]", "[::ffff:127.0.0.1]", "0.0.0.0", "[::]"} {
		if got := ask(t, workers, "get", "http://"+host+":"+port+"/"); got != "none: private address" {
			t.Errorf("%s returned %q", host, got)
		}
	}
	for _, host := range []string{"127.1", "2130706433", "0x7f000001"} {
		if got := ask(t, workers, "get", "http://"+host+":"+port+"/"); !strings.HasPrefix(got, "none: ") {
			t.Errorf("%s returned %q", host, got)
		}
	}
	if got := ask(t, workers, "get", open.URL); got != "none: private address" {
		t.Errorf("a redirect to a private address returned %q", got)
	}
	if count := reached.Load(); count != 0 {
		t.Errorf("the private service was reached %d times", count)
	}
	// A proxy would make the connection itself, past the check. Go never uses one for localhost, so a request can't show this.
	if workers.services.client.Transport.(*http.Transport).Proxy != nil {
		t.Error("requests can go through a proxy")
	}
	for address, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "::ffff:8.8.8.8": true,
		"10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false,
		"224.0.0.1": false, "255.255.255.255": false, "0.1.2.3": false, "198.18.0.1": false, "::ffff:10.0.0.1": false, "::ffff:100.64.0.1": false, "168.63.129.16": false,
		"::ffff:0:10.0.0.1": false, "3fff::1": false, "5f00::1": false,
		"fd00::1": false, "fe80::1%en0": false, "ff02::1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false, "::a00:1": false,
	} {
		if got := publicAddress(netip.MustParseAddr(address)); got != want {
			t.Errorf("publicAddress(%s) = %v", address, got)
		}
	}
}

func TestKeysStayWithTheirService(t *testing.T) {
	const key = "test-key-1"
	var mu sync.Mutex
	seen := map[string][]string{}
	record := func(name string, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		seen[name] = append(seen[name], r.Method+" "+r.Header.Get("Authorization")+r.Header.Get("Referer")+string(body))
	}
	other := startService(t, func(w http.ResponseWriter, r *http.Request) { record("other", r) })
	service := startService(t, func(w http.ResponseWriter, r *http.Request) {
		record("service"+r.URL.Path, r)
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		case "/near":
			http.Redirect(w, r, "/here", http.StatusFound)
		}
	})
	t.Setenv("FLINT_TEST_KEY", key)
	t.Setenv("FLINT_HTTP_ALLOW", "127.0.0.1")
	workers := startServiceWorkers(t, true, 2)
	ask(t, workers, "keyed", service.URL+"/near?key="+key)
	if got := seen["service/here"]; len(got) != 1 || got[0] != "GET Bearer "+key {
		t.Errorf("a redirect within the service sent %q", got)
	}
	ask(t, workers, "keyed", service.URL+"/away?key="+key)
	if got := seen["other"]; len(got) != 1 || got[0] != "GET " {
		t.Errorf("another service was sent %q", got)
	}
	if got := ask(t, workers, "post", service.URL+"/away", "private"); !strings.HasPrefix(got, "307 ") || len(seen["other"]) != 1 {
		t.Errorf("a redirected body returned %q and the other service saw %q", got, seen["other"])
	}
	// A GET can carry a body too.
	if got := ask(t, workers, "send", "GET", service.URL+"/away", "X-Note", "a"); !strings.HasPrefix(got, "307 ") || len(seen["other"]) != 1 {
		t.Errorf("a redirected GET with a body returned %q and the other service saw %q", got, seen["other"])
	}
	first := httptest.NewRequest("GET", "https://example.com/", nil)
	next := httptest.NewRequest("GET", "http://example.com/", nil)
	next.Header.Set("Authorization", key)
	if err := workers.services.client.CheckRedirect(next, []*http.Request{first}); err != nil || next.Header.Get("Authorization") != "" {
		t.Errorf("leaving HTTPS returned %v and kept %v", err, next.Header)
	}
}

func TestSlowServicesDoNotHoldCalls(t *testing.T) {
	release := make(chan struct{})
	service := startService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/drip" {
			io.WriteString(w, "start")
			w.(http.Flusher).Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	t.Setenv("FLINT_HTTP_ALLOW", strings.TrimPrefix(service.URL, "http://"))
	workers := startServiceWorkers(t, true, 1)
	var group sync.WaitGroup
	for _, path := range []string{"/", "/drip"} {
		group.Add(1)
		go func() {
			defer group.Done()
			start := time.Now()
			got := ask(t, workers, "get", service.URL+path)
			if took := time.Since(start); got != "none: timeout" || took < 2*time.Second || took > 4500*time.Millisecond {
				t.Errorf("%s returned %q after %v", path, got, took)
			}
		}()
	}
	// The only execution slot must stay free while both requests wait.
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	if ask(t, workers, "part", "a"); time.Since(start) > time.Second {
		t.Errorf("a call that needs no service took %v", time.Since(start))
	}
	group.Wait()

	// With little of the call's own time left, the request gives up early enough to answer.
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	start = time.Now()
	reply, err := workers.call(ctx, "get", []json.RawMessage{mustJSON(service.URL)})
	if took := time.Since(start); took > 650*time.Millisecond {
		t.Errorf("a call with 700 ms left took %v", took)
	}
	if err != nil || string(reply.Result) != `"none: timeout"` {
		t.Errorf("a call with little time left returned %s, %v", reply.Result, err)
	}
	// A wait longer than the call allows ends the call.
	short, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	if _, err := workers.call(short, "pause", raw("60000")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a long wait returned %v", err)
	}
	checkClean(t, workers)
}

func TestTogetherOverlapsServices(t *testing.T) {
	var running, most atomic.Int32
	service := startService(t, func(w http.ResponseWriter, r *http.Request) {
		now := running.Add(1)
		for old := most.Load(); now > old && !most.CompareAndSwap(old, now); old = most.Load() {
		}
		time.Sleep(150 * time.Millisecond)
		running.Add(-1)
		io.WriteString(w, r.URL.Path)
	})
	t.Setenv("FLINT_HTTP_ALLOW", strings.TrimPrefix(service.URL, "http://"))
	for _, memory := range []bool{true, false} {
		workers := startServiceWorkers(t, memory, 1)
		most.Store(0)
		if got := ask(t, workers, "apart", service.URL+"/a", service.URL+"/b"); got != "200 /a, 200 /b" || most.Load() != 1 {
			t.Errorf("memory %v: separate calls returned %q, %d at once", memory, got, most.Load())
		}
		most.Store(0)
		if got := ask(t, workers, "both", service.URL+"/a", service.URL+"/b"); got != "200 /a, x%20y, 200 /b" || most.Load() != 2 {
			t.Errorf("memory %v: together returned %q, %d at once", memory, got, most.Load())
		}
	}
}

func TestServiceImportProblems(t *testing.T) {
	const page = "fn mount() -> Bool { true }\n"
	for _, test := range []struct{ server, browser, want string }{
		{"import std.http\n", "import std.http\n" + page, "std.http can only be imported on the server"},
		{"import std.http\n", "import std.time\n" + page, "std.time can only be imported on the server"},
		{"import std.http\nserver fn a() -> Int { 1 }\n", "fn mount() -> Bool { secret(\"KEY\") == \"\" }\n", "Unknown function secret"},
		{"import std.http[Int]\n", page, "Use import std.http without a type"},
		{"import std.json\n", page, "Use import std.json[Record]"},
		{"type A {\n  b: Int\n}\nimport std.json[A]\nimport std.json[A]\n", page, "Duplicate import std.json[A]"},
		{"import std.http\ntype HttpReply {\n  b: Int\n}\n", page, "unique record name"},
	} {
		vm := startEngine()
		_, err := prepareSources(vm, appSources{serverMemory: true, server: test.server, browser: test.browser})
		vm.close()
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%q with %q returned %v, want %q", test.server, test.browser, err, test.want)
		}
	}
}

// A finished reply waits in its together block for the ones before it. It must count until its call has it.
func TestWaitingRepliesCount(t *testing.T) {
	release := make(chan struct{})
	service := startService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.Write(make([]byte, maxServiceReply))
	})
	t.Setenv("FLINT_HTTP_ALLOW", strings.TrimPrefix(service.URL, "http://"))
	workers := startServiceWorkers(t, true, 1)
	const calls = 20
	var group sync.WaitGroup
	for range calls {
		group.Go(func() {
			if got := ask(t, workers, "both", service.URL+"/slow", service.URL+"/large"); !strings.HasPrefix(got, "200 , x%20y, 200 ") {
				t.Errorf("together returned %.40q", got)
			}
		})
	}
	reach(t, workers, calls*maxServiceReply, "waiting replies")
	// Reading a reply also counts for a moment, so look again once every reply has arrived.
	time.Sleep(500 * time.Millisecond)
	reach(t, workers, calls*maxServiceReply, "waiting replies")
	// The only slot is free while the blocks wait.
	start := time.Now()
	if ask(t, workers, "part", "a"); time.Since(start) > time.Second {
		t.Errorf("a call that needs no service took %v", time.Since(start))
	}
	close(release)
	group.Wait()
	checkClean(t, workers)

	// Replies that no call collects give their memory back too.
	stuck := make(chan struct{})
	release = stuck
	ctx, cancel := context.WithCancel(t.Context())
	group.Go(func() {
		if _, err := workers.call(ctx, "both", []json.RawMessage{mustJSON(service.URL + "/slow"), mustJSON(service.URL + "/large")}); !errors.Is(err, context.Canceled) {
			t.Errorf("a canceled block returned %v", err)
		}
	})
	reach(t, workers, maxServiceReply, "a waiting reply")
	time.Sleep(500 * time.Millisecond)
	reach(t, workers, maxServiceReply, "a waiting reply")
	cancel()
	group.Wait()
	for range 200 {
		if workers.memory.held.Load() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	checkClean(t, workers)

	// A server that is already full refuses more.
	workers.memory.held.Add(serverMemoryLimit)
	if result := workers.services.fetch(t.Context(), &workers.memory, "GET", service.URL+"/large", nil, ""); !errors.Is(result.err, errServerMemory) {
		t.Errorf("a full server returned %v", result.err)
	}
	workers.memory.held.Add(-serverMemoryLimit)
}

// Large bodies are held while their requests wait.
func TestWaitingBodiesCount(t *testing.T) {
	release := make(chan struct{})
	service := startService(t, func(w http.ResponseWriter, r *http.Request) { <-release })
	t.Setenv("FLINT_HTTP_ALLOW", strings.TrimPrefix(service.URL, "http://"))
	workers := startServiceWorkers(t, true, 1)
	body := strings.Repeat("a", 1<<20)
	args := []json.RawMessage{mustJSON(service.URL), mustJSON(body)}
	done := make(chan serviceResult)
	go func() {
		done <- workers.request(t.Context(), wasmImport{Name: "http_post", wasmSignature: wasmSignature{Params: []wasmParam{{Type: "String"}, {Type: "String"}}}}, args)
	}()
	reach(t, workers, 2<<20, "a waiting body")
	close(release)
	if result := <-done; result.err != nil {
		t.Error(result.err)
	}
	checkClean(t, workers)
}

func TestServiceLimits(t *testing.T) {
	service := startService(t, func(http.ResponseWriter, *http.Request) {})
	t.Setenv("FLINT_HTTP_ALLOW", strings.TrimPrefix(service.URL, "http://"))
	workers := startServiceWorkers(t, true, 1)
	if transport := workers.services.client.Transport.(*http.Transport); transport.MaxConnsPerHost != 1024 {
		t.Errorf("one service can have %d connections", transport.MaxConnsPerHost)
	}
	// With every request in use, the next one waits and then gives up.
	for range cap(workers.services.open) {
		workers.services.open <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	if reply, err := workers.call(ctx, "get", []json.RawMessage{mustJSON(service.URL)}); err != nil || string(reply.Result) != `"none: timeout"` {
		t.Errorf("a full server returned %s, %v", reply.Result, err)
	}
	for range cap(workers.services.open) {
		<-workers.services.open
	}
	if got := ask(t, workers, "get", service.URL); got != "200 " {
		t.Errorf("a free server returned %q", got)
	}

	// This computer's own public addresses, and its IPv6 neighbors, are refused.
	workers.services.addresses = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("8.8.4.4").To4(), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("2600:1:2:3::4"), Mask: net.CIDRMask(64, 128)},
		}, nil
	}
	for address, want := range map[string]bool{"8.8.4.4": true, "::ffff:8.8.4.4": true, "8.8.4.5": false, "2600:1:2:3::4": true, "2600:1:2:3::5": true, "2600:1:2:4::4": false} {
		if got := workers.services.ownAddress(netip.MustParseAddr(address)); got != want {
			t.Errorf("ownAddress(%s) = %v", address, got)
		}
	}
	if got := ask(t, workers, "get", "http://8.8.4.4/"); got != "none: private address" {
		t.Errorf("this computer's own address returned %q", got)
	}

	// A panic in a started request must not stop the server.
	workers.services = nil
	if _, err := workers.call(t.Context(), "both", []json.RawMessage{mustJSON(service.URL), mustJSON(service.URL)}); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Errorf("a panic returned %v", err)
	}
}
