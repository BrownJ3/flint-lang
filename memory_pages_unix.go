//go:build unix

package main

import "syscall"

// systemPages returns zeroed memory outside the Go heap. It takes real memory only where it is touched.
func systemPages(size int) ([]byte, error) {
	return syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
}

func freeSystemPages(bytes []byte) { _ = syscall.Munmap(bytes) }
