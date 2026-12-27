//go:build !windows

package controller

import "time"

var benchmarkEpoch = time.Now()

func benchmarkNow() time.Duration { return time.Since(benchmarkEpoch) }
