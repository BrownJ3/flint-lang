package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"
)

const (
	// A request stops here, or sooner when the call's own time is nearly up, so there is time to answer.
	serviceTimeout  = 3 * time.Second
	serviceReserve  = 250 * time.Millisecond
	maxServiceReply = 1 << 20
	maxJSONText     = 1 << 20
	// Calls to one service past this many wait for a connection.
	maxServiceConnections = 1024
	// About what a request's goroutines, buffers, and connection hold while it waits.
	serviceOverhead = 32 << 10
	waitOverhead    = 4 << 10
)

var errPrivateAddress = errors.New("private address")

// serviceClient makes the requests of std.http. Its errors can hold addresses and keys, so callers only
// ever see one of the short reasons in fetch.
type serviceClient struct {
	client  http.Client
	allowed map[string]bool
	// open limits the requests to every service together, because each one can need its own connection.
	open chan struct{}
	// addresses lists this computer's own network addresses.
	addresses func() ([]net.Addr, error)
}

// newServiceClient takes the hosts from FLINT_HTTP_ALLOW, such as "localhost:9000,billing.internal".
func newServiceClient(allow string) *serviceClient {
	service := &serviceClient{allowed: map[string]bool{}, open: make(chan struct{}, maxCalls), addresses: net.InterfaceAddrs}
	for _, host := range strings.Split(allow, ",") {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			service.allowed[host] = true
		}
	}
	public := &net.Dialer{Timeout: serviceTimeout, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		// The name has been looked up by now, so this is the address the connection will really use.
		target, err := netip.ParseAddrPort(address)
		if err != nil || !publicAddress(target.Addr()) || service.ownAddress(target.Addr()) {
			return errPrivateAddress
		}
		return nil
	}}
	private := &net.Dialer{Timeout: serviceTimeout}
	service.client = http.Client{
		Transport: &http.Transport{
			// No proxy: a proxy would make the connections itself, past the address check.
			Proxy: nil,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return nil, err
				}
				if service.allowed[strings.ToLower(host)] || service.allowed[strings.ToLower(address)] {
					return private.DialContext(ctx, network, address)
				}
				return public.DialContext(ctx, network, address)
			},
			ForceAttemptHTTP2:      true,
			MaxConnsPerHost:        maxServiceConnections,
			MaxIdleConns:           maxServiceConnections,
			MaxIdleConnsPerHost:    maxServiceConnections,
			IdleConnTimeout:        60 * time.Second,
			TLSHandshakeTimeout:    serviceTimeout,
			MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(request *http.Request, earlier []*http.Request) error {
			first := earlier[0]
			// Sending a body again could give it to another service, so the redirect itself is the reply.
			if first.Method != http.MethodGet || first.ContentLength != 0 || len(earlier) > 5 {
				return http.ErrUseLastResponse
			}
			if request.URL.Scheme != "http" && request.URL.Scheme != "https" {
				return http.ErrUseLastResponse
			}
			// The address just left can hold a key, and so can any header.
			request.Header.Del("Referer")
			if request.URL.Scheme != first.URL.Scheme || !strings.EqualFold(request.URL.Host, first.URL.Host) {
				request.Header = http.Header{"User-Agent": {"Flint"}}
			}
			return nil
		},
	}
	return service
}

// Ranges that netip has no name for: shared, test, and reserved networks, and the IPv6 ranges that carry
// an IPv4 address inside them.
var specialAddresses = func() (ranges []netip.Prefix) {
	for _, text := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		// Azure answers its own virtual machines here.
		"168.63.129.16/32",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "::/96", "::ffff:0:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fec0::/10"} {
		ranges = append(ranges, netip.MustParsePrefix(text))
	}
	return ranges
}()

func publicAddress(address netip.Addr) bool {
	address = address.Unmap().WithZone("")
	if !address.IsGlobalUnicast() || address.IsPrivate() {
		return false
	}
	for _, special := range specialAddresses {
		if special.Contains(address) {
			return false
		}
	}
	return true
}

// ownAddress finds this computer's public addresses and its neighbors on the same IPv6 network. A firewall
// may hide those from everyone outside.
func (service *serviceClient) ownAddress(address netip.Addr) bool {
	address = address.Unmap().WithZone("")
	own, err := service.addresses()
	if err != nil {
		return true
	}
	for _, entry := range own {
		network, err := netip.ParsePrefix(entry.String())
		if err != nil {
			continue
		}
		if network.Addr().Unmap() == address || (address.Is6() && network.Bits() >= 48 && network.Contains(address)) {
			return true
		}
	}
	return false
}

type httpHeader struct{ Name, Value string }

// serviceResult is an answer from outside. held is its memory, which stays counted against the server
// until the value has been copied into its call.
type serviceResult struct {
	value any
	held  int64
	err   error
}

// fetch returns an HttpResult. Only running out of server memory is an error.
func (service *serviceClient) fetch(ctx context.Context, memory *memoryPool, method, address string, headers []httpHeader, body string) serviceResult {
	noReply := func(reason string) serviceResult {
		return serviceResult{value: map[string]any{"case": "no_reply", "value": reason}}
	}
	target, err := url.Parse(address)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" || target.User != nil {
		return noReply("bad address")
	}
	limit := serviceTimeout
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)-serviceReserve)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(body))
	if err != nil {
		return noReply("bad request")
	}
	request.Header.Set("User-Agent", "Flint")
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for _, header := range headers {
		// Go sets the headers that describe the connection.
		switch strings.ToLower(header.Name) {
		case "host", "content-length", "transfer-encoding", "connection", "upgrade", "trailer", "te", "expect":
			return noReply("bad request")
		}
		if !httpguts.ValidHeaderFieldName(header.Name) || !httpguts.ValidHeaderFieldValue(header.Value) {
			return noReply("bad request")
		}
		request.Header.Set(header.Name, header.Value)
	}

	reason := func(err error) string {
		switch {
		case errors.Is(err, errPrivateAddress):
			return "private address"
		case ctx.Err() != nil, errors.Is(err, os.ErrDeadlineExceeded):
			return "timeout"
		default:
			return "unreachable"
		}
	}
	select {
	case service.open <- struct{}{}:
		defer func() { <-service.open }()
	case <-ctx.Done():
		return noReply("timeout")
	}
	if !memory.charge(serviceOverhead) {
		return serviceResult{err: errServerMemory}
	}
	defer memory.held.Add(-serviceOverhead)
	response, err := service.client.Do(request)
	if err != nil {
		return noReply(reason(err))
	}
	defer response.Body.Close()
	var content []byte
	var charged int64
	defer func() { memory.held.Add(-charged) }()
	for {
		if len(content) == cap(content) {
			// Thousands of replies can arrive at once, so they count from their first byte.
			larger := make([]byte, len(content), max(4096, 2*cap(content)))
			if !memory.charge(int64(cap(larger)) - charged) {
				return serviceResult{err: errServerMemory}
			}
			charged = int64(cap(larger))
			copy(larger, content)
			content = larger
		}
		count, err := response.Body.Read(content[len(content):cap(content)])
		if content = content[:len(content)+count]; len(content) > maxServiceReply {
			return noReply("too large")
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return noReply(reason(err))
		}
	}
	// Replacing a broken byte takes three.
	size := int64(len(content))
	if !utf8.Valid(content) {
		size *= 4
	}
	if !memory.charge(size) {
		return serviceResult{err: errServerMemory}
	}
	charged += size
	text := strings.ToValidUTF8(string(content), "\ufffd")
	// Only the text is left once this returns.
	held := int64(len(text))
	charged -= held
	reply := map[string]any{"code": int32(response.StatusCode), "body": text}
	return serviceResult{value: map[string]any{"case": "received", "value": reply}, held: held}
}

// service runs one function from std.http, std.json, or std.time. handled is false for any other name.
func (pool *requestWorkers) service(ctx context.Context, binding wasmImport, args []json.RawMessage) (result serviceResult, handled bool) {
	failed := func(err error) (serviceResult, bool) { return serviceResult{err: err}, true }
	texts := make([]string, len(args))
	for i, param := range binding.Params {
		if param.Type == "String" {
			if err := json.Unmarshal(args[i], &texts[i]); err != nil {
				return failed(err)
			}
		}
	}
	switch binding.operation() {
	case "wait_ms":
		var ms int64
		if err := json.Unmarshal(args[0], &ms); err != nil {
			return failed(err)
		}
		timer := time.NewTimer(time.Duration(max(0, ms)) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			result.value = true
		case <-ctx.Done():
			result.err = ctx.Err()
		}
	case "http_get":
		result = pool.services.fetch(ctx, &pool.memory, http.MethodGet, texts[0], nil, "")
	case "http_post":
		result = pool.services.fetch(ctx, &pool.memory, http.MethodPost, texts[0], nil, texts[1])
	case "http_send":
		var headers []httpHeader
		if err := json.Unmarshal(args[2], &headers); err != nil {
			return failed(err)
		}
		result = pool.services.fetch(ctx, &pool.memory, texts[0], texts[1], headers, texts[3])
	case "url_encode":
		// %20 is right for a space in every part of an address. + is only right after the question mark.
		result.value = strings.ReplaceAll(url.QueryEscape(texts[0]), "+", "%20")
	case "secret":
		found := os.Getenv(texts[0])
		if found == "" {
			return failed(fmt.Errorf("server.fl needs the environment variable %s", texts[0]))
		}
		result.value = found
	case "record_from_json":
		result.value = pool.program.fromJSON(binding.Result, texts[0])
	case "record_to_json":
		result.value = string(args[0])
	default:
		return result, false
	}
	return result, true
}

// request runs a function that waits. Its arguments can be large, so they count until it is done.
func (pool *requestWorkers) request(ctx context.Context, binding wasmImport, args []json.RawMessage) serviceResult {
	size := int64(waitOverhead)
	for _, arg := range args {
		// Each one is held as JSON and as text.
		size += 2 * int64(len(arg))
	}
	if !pool.memory.charge(size) {
		return serviceResult{err: errServerMemory}
	}
	defer pool.memory.held.Add(-size)
	result, _ := pool.service(ctx, binding, args)
	return result
}

// waits says whether a function spends its time waiting, so its call should give up its execution slot.
func (binding wasmImport) waits() bool {
	switch binding.operation() {
	case "wait_ms", "http_get", "http_post", "http_send":
		return true
	default:
		return false
	}
}

func (binding wasmImport) operation() string {
	if binding.Operation != "" {
		return binding.Operation
	}
	return binding.Name
}

// fromJSON returns the record in the text, or nothing when the text doesn't fit the type.
func (image *serverImage) fromJSON(kind, text string) any {
	var value any
	if len(text) > maxJSONText || json.Unmarshal([]byte(text), &value) != nil || value == nil {
		return nil
	}
	kind, _ = optional(kind)
	record, invalid := image.validate(kind, image.known(kind, value), kind)
	if invalid != nil {
		return nil
	}
	return record
}

// known drops the fields a type doesn't have. Services add fields over time, and that shouldn't break an app.
func (image *serverImage) known(kind string, value any) any {
	kind = strings.TrimSuffix(kind, "?")
	if element, ok := image.Arrays[kind]; ok {
		if entries, ok := value.([]any); ok {
			for i := range entries {
				entries[i] = image.known(element, entries[i])
			}
		}
		return value
	}
	record, ok := value.(map[string]any)
	if !ok {
		return value
	}
	if fields, ok := image.RecordTypes[kind]; ok {
		kept := make(map[string]any, len(fields))
		for _, field := range fields {
			if found, ok := record[field.Token.Value]; ok {
				kept[field.Token.Value] = image.known(field.Type, found)
			}
		}
		return kept
	}
	if name, ok := record["case"].(string); ok {
		if variant, ok := image.ChoiceTypes[kind][name]; ok {
			if found, ok := record["value"]; ok {
				record["value"] = image.known(variant.Type, found)
			}
		}
	}
	return record
}

// serviceTicket is a request that a together block has started. Its result is handed over, never left
// waiting, so either the call or the request itself gives back the memory.
type serviceTicket chan serviceResult

func (call *serverCall) start(ctx context.Context, binding wasmImport, args []json.RawMessage) uint64 {
	ticket := make(serviceTicket)
	pool := call.pool
	binding.Name = binding.Field
	go func() {
		result := pool.guardedRequest(ctx, binding, args)
		// Only the result matters now.
		args = nil
		select {
		case ticket <- result:
		case <-ctx.Done():
			pool.memory.held.Add(-result.held)
		}
	}()
	call.tickets = append(call.tickets, ticket)
	return uint64(len(call.tickets) - 1)
}

// guardedRequest keeps a panic from stopping the server. The HTTP server only recovers those on a
// request's own goroutine.
func (pool *requestWorkers) guardedRequest(ctx context.Context, binding wasmImport, args []json.RawMessage) (result serviceResult) {
	defer func() {
		if problem := recover(); problem != nil {
			result = serviceResult{err: fmt.Errorf("%s panicked: %v\n%s", binding.Name, problem, debug.Stack())}
		}
	}()
	return pool.request(ctx, binding, args)
}

func (call *serverCall) finish(ctx context.Context, number uint64) serviceResult {
	<-call.pool.cpu
	defer func() { call.pool.cpu <- struct{}{} }()
	select {
	case result := <-call.tickets[number]:
		return result
	case <-ctx.Done():
		return serviceResult{err: ctx.Err()}
	}
}

// receive copies a result into the call, which counts its own copy.
func (call *serverCall) receive(ctx context.Context, binding wasmImport, result serviceResult) uint64 {
	defer call.pool.memory.held.Add(-result.held)
	return call.place(ctx, binding.Result, call.checked(binding, result.value, result.err))
}
