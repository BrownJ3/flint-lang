package main

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
)

// maxVisitorCalls is how many calls one visitor may have running or waiting. An office or a school can
// share one address, so this is far more than one person needs.
const maxVisitorCalls = 1024

// visitors tracks who has calls running, so one visitor can't take the whole server.
type visitors struct {
	// header names the header a proxy puts the visitor's address in, from FLINT_VISITOR_HEADER.
	header string
	lock   sync.Mutex
	active map[string]*visitor
}

// visitor is one address with calls running. A nil visitor has no limits of its own.
type visitor struct {
	calls int
	held  atomic.Int64
	// readers limits the database reads that this visitor has running.
	readers chan struct{}
}

type visitorContextKey struct{}

func visitorFrom(ctx context.Context) *visitor {
	found, _ := ctx.Value(visitorContextKey{}).(*visitor)
	return found
}

// address returns who sent a request, or nothing for this computer itself. That is either you or a proxy
// that stands for everyone, and a limit would be wrong for both.
func (visitors *visitors) address(r *http.Request) string {
	text, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		text = r.RemoteAddr
	}
	if visitors.header != "" {
		if values := r.Header.Values(visitors.header); len(values) > 0 {
			// A visitor can send this header too. A proxy adds to its end, so only the last part is its own.
			last := values[len(values)-1]
			text = strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])
		}
	}
	address, err := netip.ParseAddr(strings.Trim(text, "[]"))
	if err != nil {
		// Some proxies add the visitor's port, which is different for every connection.
		var withPort netip.AddrPort
		withPort, err = netip.ParseAddrPort(text)
		address = withPort.Addr()
	}
	if err != nil {
		return text
	}
	address = address.Unmap().WithZone("")
	if address.IsLoopback() {
		return ""
	}
	if address.Is6() {
		// One home or phone usually has a whole /64 of addresses.
		if network, err := address.Prefix(64); err == nil {
			return network.String()
		}
	}
	return address.String()
}

// enter counts calls for a visitor, or returns false when that would pass the limit. leave undoes it.
func (visitors *visitors) enter(address string, calls, readers int) (*visitor, bool) {
	if address == "" {
		return nil, true
	}
	visitors.lock.Lock()
	defer visitors.lock.Unlock()
	found := visitors.active[address]
	if found == nil {
		found = &visitor{readers: make(chan struct{}, max(1, readers/2))}
	}
	if found.calls+calls > maxVisitorCalls {
		return nil, false
	}
	found.calls += calls
	if visitors.active == nil {
		visitors.active = map[string]*visitor{}
	}
	visitors.active[address] = found
	return found, true
}

func (visitors *visitors) leave(address string, calls int) {
	if address == "" {
		return
	}
	visitors.lock.Lock()
	defer visitors.lock.Unlock()
	if found := visitors.active[address]; found != nil {
		if found.calls -= calls; found.calls <= 0 {
			delete(visitors.active, address)
		}
	}
}

// charge counts memory against half of what all calls may use.
func (visitor *visitor) charge(size, limit int64) bool {
	if visitor == nil || size <= 0 {
		return true
	}
	if visitor.held.Add(size) > limit/2 {
		visitor.held.Add(-size)
		return false
	}
	return true
}

func (visitor *visitor) give(size int64) {
	if visitor != nil {
		visitor.held.Add(-size)
	}
}
