// The Go version of app/server.fl, written the usual way with net/http.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

type point struct {
	X int32 `json:"x"`
	Y int32 `json:"y"`
}

type step struct {
	Case  string `json:"case"`
	Value any    `json:"value"`
}

func handle[T any](run func(T) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var args []T
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&args); err != nil || len(args) != 1 {
			http.Error(w, "Send one argument.", 422)
			return
		}
		reply, err := json.Marshal(run(args[0]))
		if err != nil {
			http.Error(w, "Could not reply.", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Write(reply)
	}
}

func move(p point) step {
	if p.X < 0 {
		return step{"stop", true}
	}
	return step{"move", point{p.X + 1, p.Y}}
}

type choice struct {
	move    bool
	point   point
	stopped bool
}

func records(rounds int32) int32 {
	var total int32
	for i := range rounds {
		if c := (choice{move: true, point: point{i, 2}}); c.move {
			total = c.point.X - c.point.Y - total
		} else {
			total = 0
		}
	}
	return total
}

func walk(rounds int32) int32 {
	var points []point
	for i := range int32(1000) {
		points = append(points, point{i, 2})
	}
	var total int32
	for range rounds {
		for _, p := range points {
			total += p.X * p.Y
		}
	}
	return total
}

func words(rounds int32) int32 {
	var total int32
	for i := range rounds {
		if "item "+strconv.Itoa(int(i)) == "item 7" {
			total++
		}
	}
	return total
}

type item struct {
	ID    int32    `json:"id"`
	Name  string   `json:"name"`
	Price float64  `json:"price"`
	Tags  []string `json:"tags"`
}

// Go keeps only two connections open to a service unless told otherwise.
var client = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{MaxIdleConns: 1024, MaxIdleConnsPerHost: 1024}}

func itemName(id int32) string {
	reply, err := client.Get(os.Getenv("SERVICE") + "?id=" + strconv.Itoa(int(id)))
	if err != nil {
		return err.Error()
	}
	defer reply.Body.Close()
	var found item
	if err := json.NewDecoder(reply.Body).Decode(&found); err != nil {
		return err.Error()
	}
	return found.Name
}

func main() {
	http.HandleFunc("POST /rpc/fetch", handle(func(id int32) any { return itemName(id) }))
	http.HandleFunc("POST /rpc/fetch_two", handle(func(id int32) any {
		var first, second string
		var both sync.WaitGroup
		both.Go(func() { first = itemName(id) })
		both.Go(func() { second = itemName(id) })
		both.Wait()
		return first + " " + second
	}))
	http.HandleFunc("POST /rpc/request", handle(func(p point) any { return move(p) }))
	http.HandleFunc("POST /rpc/records", handle(func(rounds int32) any { return records(rounds) }))
	http.HandleFunc("POST /rpc/walk", handle(func(rounds int32) any { return walk(rounds) }))
	http.HandleFunc("POST /rpc/words", handle(func(rounds int32) any { return words(rounds) }))
	http.HandleFunc("POST /rpc/wait", handle(func(ms int32) any {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return true
	}))
	log.Fatal(http.ListenAndServe("127.0.0.1:"+os.Args[1], nil))
}
