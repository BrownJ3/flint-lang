//go:build !unix

package main

// processorTime isn't measured on this system, so the client reports 0 cores.
func processorTime() int64 { return 0 }
