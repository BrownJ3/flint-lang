package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// systemPages returns zeroed memory outside the Go heap. It takes real memory only where it is touched.
func systemPages(size int) ([]byte, error) {
	address, err := windows.VirtualAlloc(0, uintptr(size), windows.MEM_RESERVE|windows.MEM_COMMIT, windows.PAGE_READWRITE)
	if err != nil {
		return nil, err
	}
	return unsafe.Slice(*(**byte)(unsafe.Pointer(&address)), size), nil
}

func freeSystemPages(bytes []byte) {
	_ = windows.VirtualFree(uintptr(unsafe.Pointer(unsafe.SliceData(bytes))), 0, windows.MEM_RELEASE)
}
