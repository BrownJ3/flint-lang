package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Run with bench/run. It is skipped by go test because other work on the machine changes the numbers.
func TestBenchmarks(t *testing.T) {
	if os.Getenv("FLINT_BENCH") == "" {
		t.Skip("run bench/run to measure")
	}
	source, err := os.ReadFile("bench/values.fl")
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("node", "bench/browser.js").Output()
	if err != nil {
		t.Fatal(err)
	}
	var browser map[string]map[string]float64
	if err := json.Unmarshal(output, &browser); err != nil {
		t.Fatal(err)
	}
	points := make([]map[string]int, 50000)
	for i := range points {
		points[i] = map[string]int{"x": i, "y": 2}
	}
	many, err := json.Marshal(points)
	if err != nil {
		t.Fatal(err)
	}
	server := map[string]map[string]float64{}
	load := map[string][3]float64{}
	for _, path := range []string{"outside", "memory"} {
		vm := startEngine()
		app, err := prepareSources(vm, appSources{server: string(source), browser: "fn mount() -> Bool { true }\n", memory: path == "memory"})
		vm.close()
		if err != nil {
			t.Fatal(err)
		}
		workers, err := startRequestWorkers(&storage{}, app.image, 4)
		if err != nil {
			t.Fatal(err)
		}
		server[path] = map[string]float64{}
		for _, job := range []struct {
			name, args, want string
			repeat           int
		}{{"empty", "[]", "0", 200}, {"records", "[100000]", "704782704", 1}, {"walk", "[100]", "99900000", 1}, {"words", "[100000]", "1", 1}, {"many", "[50000]", string(many), 1}} {
			var args []json.RawMessage
			if err := json.Unmarshal([]byte(job.args), &args); err != nil {
				t.Fatal(err)
			}
			var times []float64
			for range 15 {
				started := time.Now()
				for range job.repeat {
					reply, err := workers.call(t.Context(), job.name, args)
					if err != nil || string(reply.Result) != job.want {
						t.Fatalf("%s returned %.200s, %v", job.name, reply.Result, err)
					}
				}
				times = append(times, time.Since(started).Seconds()*1000/float64(job.repeat))
			}
			slices.Sort(times)
			server[path][job.name] = times[len(times)/2]
		}
		load[path] = clients(t, workers)
		workers.close()
	}

	fmt.Printf("\n%-36s %12s %12s %12s %12s\n", "Milliseconds (median)", "page before", "page memory", "server before", "server memory")
	for _, row := range [][2]string{{"empty", "Empty call"}, {"records", "Make and read 100,000 records"}, {"walk", "Walk 100,000 records in a list"},
		{"words", "Join and compare 100,000 strings"}, {"many", "Return 50,000 records"}, {"page", "Load 500 issues, without drawing"}} {
		fmt.Printf("%-36s %12.3f %12.3f", row[1], browser["outside"][row[0]], browser["memory"][row[0]])
		if row[0] == "page" {
			fmt.Printf(" %13s %13s\n", "-", "-")
		} else {
			fmt.Printf(" %13.3f %13.3f\n", server["outside"][row[0]], server["memory"][row[0]])
		}
	}
	fmt.Printf("\n%-36s %12s %12s %12s\n", "100 clients, 4 workers, no HTTP", "calls/s", "p99 ms", "busy replies")
	for _, path := range []string{"outside", "memory"} {
		fmt.Printf("%-36s %12.0f %12.2f %11.1f%%\n", path, load[path][0], load[path][1], load[path][2])
	}
}

// clients keeps 100 callers busy for two seconds. A busy reply is tried again after a millisecond,
// and its wait counts toward the call's time.
func clients(t *testing.T, workers *requestWorkers) [3]float64 {
	args := []json.RawMessage{json.RawMessage(`{"x":1,"y":2}`)}
	var busy atomic.Int64
	var wait sync.WaitGroup
	results := make([][]time.Duration, 100)
	finish := time.Now().Add(2 * time.Second)
	for client := range results {
		wait.Go(func() {
			for time.Now().Before(finish) {
				started := time.Now()
				for {
					reply, err := workers.call(t.Context(), "request", args)
					if errors.Is(err, errRuntimeBusy) {
						busy.Add(1)
						time.Sleep(time.Millisecond)
						continue
					}
					if err != nil || string(reply.Result) != `{"case":"move","value":{"x":2,"y":2}}` {
						t.Errorf("request returned %s, %v", reply.Result, err)
						return
					}
					break
				}
				results[client] = append(results[client], time.Since(started))
			}
		})
	}
	wait.Wait()
	times := slices.Concat(results...)
	if len(times) == 0 {
		t.Fatal("no request finished")
	}
	slices.Sort(times)
	refused := float64(busy.Load())
	return [3]float64{float64(len(times)) / 2, times[len(times)*99/100].Seconds() * 1000, 100 * refused / (refused + float64(len(times)))}
}
