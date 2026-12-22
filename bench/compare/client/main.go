// Client keeps many connections busy with one call and prints what came back as JSON.
// It speaks just enough HTTP to stay cheap, because it shares the machine with the server.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	address := flag.String("address", "127.0.0.1:8900", "server")
	route := flag.String("route", "request", "function name")
	body := flag.String("body", "[]", "arguments")
	want := flag.String("want", "", "exact reply")
	count := flag.Int("clients", 100, "connections, each with one call at a time")
	length := flag.Duration("time", 3*time.Second, "measured time")
	warm := flag.Duration("warm", time.Second, "time before measuring")
	pause := flag.Duration("pause", time.Millisecond, "wait before trying again after a busy reply")
	flag.Parse()

	request := []byte(fmt.Sprintf("POST /rpc/%s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", *route, *address, len(*body), *body))
	connections := make([]net.Conn, *count)
	for i := range connections {
		var err error
		if connections[i], err = net.Dial("tcp", *address); err != nil {
			fmt.Fprintf(os.Stderr, "connection %d: %v\n", i, err)
			os.Exit(1)
		}
		// Closing at once frees the port. Otherwise a few large tests in a row use up every local port.
		connections[i].(*net.TCPConn).SetLinger(0)
	}

	var busy, failed atomic.Int64
	var problem atomic.Value
	var wait sync.WaitGroup
	times := make([][]time.Duration, *count)
	begin := time.Now().Add(*warm)
	finish := begin.Add(*length)
	for i, connection := range connections {
		wait.Go(func() {
			defer connection.Close()
			reader := bufio.NewReaderSize(connection, 1024)
			for time.Now().Before(finish) {
				// A call's time includes any busy replies before its answer.
				started := time.Now()
				for {
					status, reply, err := exchange(connection, reader, request)
					if err == nil && status == 503 {
						if now := time.Now(); now.After(begin) && now.Before(finish) {
							busy.Add(1)
						}
						if time.Now().After(finish) {
							return
						}
						time.Sleep(*pause)
						continue
					}
					if err != nil || status != 200 || reply != *want {
						failed.Add(1)
						problem.CompareAndSwap(nil, fmt.Sprintf("status %d, reply %.100q, error %v", status, reply, err))
						return
					}
					break
				}
				if done := time.Now(); done.After(begin) && done.Before(finish) {
					times[i] = append(times[i], done.Sub(started))
				}
			}
		})
	}
	wait.Wait()

	all := slices.Concat(times...)
	slices.Sort(all)
	at := func(share float64) float64 {
		if len(all) == 0 {
			return 0
		}
		return float64(all[min(len(all)-1, int(share*float64(len(all))))].Microseconds()) / 1000
	}
	json.NewEncoder(os.Stdout).Encode(map[string]any{
		"calls": float64(len(all)) / length.Seconds(), "p50": at(.5), "p99": at(.99),
		"count": len(all), "busy": busy.Load(), "failed": failed.Load(), "problem": problem.Load(),
		"cores": float64(processorTime()) / float64((*warm + *length).Nanoseconds()),
	})
}

func exchange(connection net.Conn, reader *bufio.Reader, request []byte) (int, string, error) {
	connection.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := connection.Write(request); err != nil {
		return 0, "", err
	}
	line, err := reader.ReadString('\n')
	if err != nil || len(line) < 12 {
		return 0, "", fmt.Errorf("reading the status: %w", err)
	}
	status, err := strconv.Atoi(line[9:12])
	if err != nil {
		return 0, "", err
	}
	size := -1
	for {
		header, err := reader.ReadString('\n')
		if err != nil {
			return status, "", err
		}
		if header = strings.TrimSpace(header); header == "" {
			break
		}
		if name, value, _ := strings.Cut(header, ":"); strings.EqualFold(name, "Content-Length") {
			if size, err = strconv.Atoi(strings.TrimSpace(value)); err != nil {
				return status, "", err
			}
		}
	}
	if size < 0 {
		return status, "", fmt.Errorf("the reply has no Content-Length")
	}
	body := make([]byte, size)
	_, err = io.ReadFull(reader, body)
	return status, string(body), err
}
