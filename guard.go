package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// drainTime is how long a stopping server waits for the calls it has already started. A call has five
// seconds, and its reply still needs to be sent.
const drainTime = 10 * time.Second

// pagePolicy lets a page run only Flint's own scripts. An app can still show pictures, sound, and frames
// from other sites, and set its own styles.
const pagePolicy = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; " +
	"img-src * data: blob:; media-src * data: blob:; frame-src https:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// siteGuard runs before every request. It answers health checks, sets the security headers, and refuses
// requests that another website sent.
type siteGuard struct {
	next http.Handler
	// sites are the names from FLINT_SITE that this app answers to.
	sites map[string]bool
	// open accepts any name. It is set when FLINT_HOST opens the app to a network and FLINT_SITE is empty.
	open   bool
	origin *http.CrossOriginProtection
}

// newSiteGuard takes FLINT_SITE, such as "app.example.com,www.example.com".
func newSiteGuard(next http.Handler, sites string, open bool) (*siteGuard, error) {
	guard := &siteGuard{next: next, sites: map[string]bool{}, origin: http.NewCrossOriginProtection()}
	for _, site := range strings.Split(sites, ",") {
		if site = strings.ToLower(strings.TrimSpace(site)); site == "" {
			continue
		}
		if strings.ContainsAny(site, "/: ") {
			return nil, fmt.Errorf("FLINT_SITE needs names such as app.example.com, without https:// or a port, not %q", site)
		}
		guard.sites[site] = true
	}
	guard.open = open && len(guard.sites) == 0
	return guard, nil
}

// known says whether a request was meant for this app. Another website can point its own name at this
// computer and then read the app's replies as its own. It can't do that with an address or localhost.
func (guard *siteGuard) known(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if guard.open || guard.sites[host] || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	_, err := netip.ParseAddr(host)
	return err == nil
}

func (guard *siteGuard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	// A reply to a call is never shown as a page, and calls should stay small.
	if r.URL.Path != "/rpc" && !strings.HasPrefix(r.URL.Path, "/rpc/") {
		header.Set("Content-Security-Policy", pagePolicy)
	}
	// Hosting services check health by address, with a name of their own.
	if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		header.Set("Cache-Control", "no-store")
		header.Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
		return
	}
	if !guard.known(r.Host) {
		strangers.refused(http.StatusMisdirectedRequest, fmt.Errorf("the last one asked for %q. If that is this app's name, add it to FLINT_SITE", shorten(r.Host, 100)))
		fail(w, http.StatusMisdirectedRequest, "This app doesn't answer to that name. Set FLINT_SITE to the app's own name.")
		return
	}
	if err := guard.origin.Check(r); err != nil && !guard.ownOrigin(r) {
		fail(w, http.StatusForbidden, "Another website can't call this app.")
		return
	}
	header.Set("X-Request-Id", requestID())
	guard.next.ServeHTTP(w, r)
}

// ownOrigin accepts a page on one of the app's own names when a proxy has changed the name in the request.
// Browsers say themselves where a request came from, except on sites without HTTPS.
func (guard *siteGuard) ownOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && r.Header.Get("Sec-Fetch-Site") == "" && guard.sites[strings.ToLower(origin.Hostname())]
}

func requestID() string {
	var bytes [6]byte
	// This never fails on the systems Flint runs on.
	_, _ = rand.Read(bytes[:])
	return hex.EncodeToString(bytes[:])
}

func shorten(text string, limit int) string {
	if len(text) > limit {
		return text[:limit] + "..."
	}
	return text
}

// serveUntilStopped answers requests until the process is asked to stop, then lets running calls finish.
// A second request to stop ends the process at once.
func serveUntilStopped(server *http.Server, listener net.Listener) error {
	asked, release := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer release()
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	select {
	case err := <-stopped:
		return err
	case <-asked.Done():
	}
	release()
	fmt.Println("Flint is stopping. It will finish the calls that are running.")
	ctx, cancel := context.WithTimeout(context.Background(), drainTime)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		server.Close()
		return fmt.Errorf("some requests were still open after %v, so they were cut off", drainTime)
	}
	return nil
}

// failureLog writes one line for each failed call. A full server can turn away thousands of calls a
// second, so those are counted and written at most once a second.
type failureLog struct {
	lock   sync.Mutex
	busy   int
	logged time.Time
}

var failures, strangers failureLog

// oneLine keeps an error on its own line of the log. Errors can quote what a visitor sent, and a line
// break in that could pass for another entry.
func oneLine(err error) string {
	var line strings.Builder
	for _, part := range shorten(err.Error(), 4000) {
		if unicode.IsPrint(part) {
			line.WriteRune(part)
		} else {
			quoted := strconv.QuoteRune(part)
			line.WriteString(quoted[1 : len(quoted)-1])
		}
	}
	return line.String()
}

func (failures *failureLog) call(id, name string, status int, started time.Time, err error) {
	if id == "" {
		id = "-"
	}
	log.Printf("%s %s failed with %d after %d ms: %s", id, name, status, time.Since(started).Milliseconds(), oneLine(err))
}

func (failures *failureLog) refused(status int, err error) {
	failures.lock.Lock()
	defer failures.lock.Unlock()
	failures.busy++
	if now := time.Now(); now.Sub(failures.logged) >= time.Second {
		log.Printf("Turned away %d requests with %d: %v", failures.busy, status, err)
		failures.busy, failures.logged = 0, now
	}
}
