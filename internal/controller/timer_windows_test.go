package controller

import (
	"syscall"
	"time"
	"unsafe"
)

// Use QPC because the Windows test host rounds many sub-ms time.Now deltas to zero.
var counter = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceCounter")
var frequency = func() int64 {
	var n int64
	syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceFrequency").Call(uintptr(unsafe.Pointer(&n)))
	return n
}()

func benchmarkNow() time.Duration {
	var n int64
	counter.Call(uintptr(unsafe.Pointer(&n)))
	return time.Duration(n/frequency)*time.Second + time.Duration(n%frequency)*time.Second/time.Duration(frequency)
}
