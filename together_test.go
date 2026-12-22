package main

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

// tests/together.test.js runs the same fixture in the browser runtime.
func TestTogetherMatchesSeparateCalls(t *testing.T) {
	source, err := os.ReadFile("tests/fixtures/together.fl")
	if err != nil {
		t.Fatal(err)
	}
	for _, memory := range []bool{false, true} {
		// An engine loads the compiler only once.
		vm := startEngine()
		app, err := prepareSources(vm, appSources{memory: memory, server: string(source), browser: "fn mount() -> Bool { true }\n"})
		vm.close()
		if err != nil {
			t.Fatal(err)
		}
		workers, err := startRequestWorkers(&storage{}, app.image, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range []int{-2, 0, 1, 7} {
			args := []json.RawMessage{json.RawMessage(strconv.Itoa(x))}
			apart, err := workers.call(t.Context(), "apart", args)
			if err != nil {
				t.Fatal(err)
			}
			joined, err := workers.call(t.Context(), "joined", args)
			if err != nil {
				t.Fatal(err)
			}
			var a, j string
			if err := json.Unmarshal(apart.Result, &a); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(joined.Result, &j); err != nil {
				t.Fatal(err)
			}
			if strings.TrimPrefix(a, "<apart>") != strings.TrimPrefix(j, "<joined>") || !strings.HasPrefix(j, "<joined>") {
				t.Errorf("memory %v, x %d: separate calls gave %q, together gave %q", memory, x, a, j)
			}
		}
		workers.close()
	}
}
