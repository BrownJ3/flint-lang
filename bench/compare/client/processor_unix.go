//go:build unix

package main

import "syscall"

// processorTime returns the nanoseconds of processor time this program has used.
func processorTime() int64 {
	var usage syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return usage.Utime.Nano() + usage.Stime.Nano()
}
