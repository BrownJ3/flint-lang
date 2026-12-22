package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxBatchCalls = 16
	maxCallBytes  = 16384
	// Room for each call's name and punctuation.
	maxBatchBytes = maxBatchCalls * (maxCallBytes + 256)
)

type batchCall struct {
	route string
	args  []json.RawMessage
}

// readBatch reads [["name", [arguments]], ...].
func readBatch(payload []byte) (calls []batchCall, status int, message string) {
	const shape = "Send a list of 1 to 16 calls, each a function name and a list of arguments."
	var entries []json.RawMessage
	if json.Unmarshal(payload, &entries) != nil || len(entries) == 0 || len(entries) > maxBatchCalls {
		return nil, 422, shape
	}
	for _, entry := range entries {
		var parts []json.RawMessage
		var route *string
		var args []json.RawMessage
		if json.Unmarshal(entry, &parts) != nil || len(parts) != 2 ||
			json.Unmarshal(parts[0], &route) != nil || route == nil ||
			json.Unmarshal(parts[1], &args) != nil || args == nil {
			return nil, 422, shape
		}
		if len(parts[1]) > maxCallBytes {
			return nil, 413, "Request is too large."
		}
		calls = append(calls, batchCall{*route, args})
	}
	return calls, 0, ""
}

// batch runs independent calls at the same time and replies with a list of their results, in the order given.
// A busy server turns the whole batch away before any call runs. If a call fails, the others are told to stop,
// and its failure is the reply.
func (pool *requestWorkers) batch(ctx context.Context, calls []batchCall) (rpcReply, error) {
	// More calls at once than execution slots would only wait for each other, and a small server
	// could never hold a ticket for each call of a large batch.
	width := min(len(calls), cap(pool.cpu))
	if !pool.admit(width) {
		return rpcReply{}, errRuntimeBusy
	}
	defer func() {
		for range width {
			<-pool.tickets
		}
	}()
	if err := pool.firstSlot(ctx); err != nil {
		return rpcReply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var (
		once    sync.Once
		refused rpcReply
		failed  error
		stopped bool
		next    atomic.Int64
		size    atomic.Int64
		wait    sync.WaitGroup
	)
	stop := func(reply rpcReply, err error) {
		once.Do(func() {
			refused, failed = reply, err
			stopped = true
			cancel()
		})
	}
	results := make([]json.RawMessage, len(calls))
	for lane := range width {
		wait.Go(func() {
			// The first lane starts with the slot taken above.
			holding := lane == 0
			for {
				index := int(next.Add(1)) - 1
				if index >= len(calls) {
					if holding {
						<-pool.cpu
					}
					return
				}
				if !holding {
					pool.waiting.Add(1)
					select {
					case pool.cpu <- struct{}{}:
						pool.waiting.Add(-1)
					case <-ctx.Done():
						pool.waiting.Add(-1)
						stop(rpcReply{}, ctx.Err())
						return
					}
				}
				holding = false
				if err := ctx.Err(); err != nil {
					<-pool.cpu
					stop(rpcReply{}, err)
					return
				}
				reply, err := pool.guarded(ctx, calls[index])
				<-pool.cpu
				if err == nil && size.Add(int64(len(reply.Result))) > maxValueSize {
					err = errValueSize
				}
				if err != nil || !reply.Typed {
					stop(reply, err)
					return
				}
				results[index] = reply.Result
			}
		})
	}
	wait.Wait()
	if stopped {
		return refused, failed
	}
	var body bytes.Buffer
	body.WriteByte('[')
	for i, result := range results {
		if i > 0 {
			body.WriteByte(',')
		}
		body.Write(result)
	}
	body.WriteByte(']')
	return rpcReply{Status: 200, Result: body.Bytes(), Typed: true}, nil
}

// guarded turns a panic into an error. The HTTP server recovers panics only on a request's own goroutine,
// so without this one call in a batch could stop the whole server.
func (pool *requestWorkers) guarded(ctx context.Context, call batchCall) (reply rpcReply, err error) {
	defer func() {
		if problem := recover(); problem != nil {
			reply, err = rpcReply{}, fmt.Errorf("Flint call panicked: %v\n%s", problem, debug.Stack())
		}
	}()
	// A call with no memory to start fails the batch, not as busy, because others in it may have saved data.
	return pool.invoke(ctx, call.route, call.args)
}
