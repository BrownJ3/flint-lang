package main

import (
	"errors"
	"strings"
	"testing"
)

// tests/text.test.js runs the same calls on the browser runtime.
func TestTextMatchesTheBrowserRuntime(t *testing.T) {
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			workers := checkFixture(t, "text", `contains(upper("a"), "A")`, memory)
			for _, value := range []string{"3e9", "-3e9"} {
				if _, err := workers.call(t.Context(), "whole", raw(value)); err == nil || !strings.Contains(err.Error(), "past the largest or smallest Int") {
					t.Errorf("a Float that doesn't fit an Int returned %v", err)
				}
			}
			long := string(mustJSON(strings.Repeat("a", 1<<20+1)))
			// A short text with many pieces, or with a long replacement, must not fill the server's memory.
			if _, err := workers.call(t.Context(), "pieces", raw(long, `""`)); err == nil || !strings.Contains(err.Error(), "too large") {
				t.Errorf("splitting into a million pieces returned %v", err)
			}
			if _, err := workers.call(t.Context(), "swap", raw(long, `"a"`, string(mustJSON(strings.Repeat("b", 300))))); err == nil || !strings.Contains(err.Error(), "memory") {
				t.Errorf("a replacement of 300 MB returned %v", err)
			}
		})
	}
}

func TestSplitCountsAgainstTheMemoryLimit(t *testing.T) {
	const source = `fn long(size: Int) -> String {
  var text = "ab"
  while length(text) < size { text = text + text }
  text
}
server fn pieces(size: Int) -> Int { array_count(split(long(size), "")) }
server fn joined(size: Int) -> Int { length(join(split(long(size), ""), "")) }
`
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			builder := &appBuilder{directory: t.TempDir(), count: 1}
			defer builder.close()
			app, err := builder.build(appSources{memory: memory, serverMemory: memory, server: source, browser: "fn mount() -> Bool { true }\n"})
			if err != nil {
				t.Fatal(err)
			}
			defer app.workers.close()
			for _, call := range []string{"pieces", "joined"} {
				reply, err := app.workers.call(t.Context(), call, raw("500000"))
				if err != nil || string(reply.Result) != "524288" {
					t.Errorf("%s returned %s, %v", call, reply.Result, err)
				}
			}
			app.workers.memory.limit = 64 << 20
			if _, err := app.workers.call(t.Context(), "pieces", raw("500000")); !errors.Is(err, errServerMemory) {
				t.Errorf("a split past the server's memory returned %v", err)
			}
			if reply, err := app.workers.call(t.Context(), "pieces", raw("1000")); err != nil || string(reply.Result) != "1024" {
				t.Errorf("a small split returned %s, %v", reply.Result, err)
			}
		})
	}
}
