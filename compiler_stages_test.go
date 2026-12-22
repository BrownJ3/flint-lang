package main

import (
	"bytes"
	"os"
	"testing"
)

// After changing the compiler, run: FLINT_UPDATE_STAGES=1 go test -run TestShippedStages .
func TestShippedStages(t *testing.T) {
	built, err := buildStages()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("FLINT_UPDATE_STAGES") != "" {
		if err := os.WriteFile("runtime/stages.json", built, 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(built, mustEmbed("runtime/stages.json")) {
		t.Fatal("runtime/stages.json is out of date. Run: FLINT_UPDATE_STAGES=1 go test -run TestShippedStages .")
	}
}
