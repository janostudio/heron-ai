package metrics

import (
	"runtime"
	"runtime/pprof"
)

// MemStatsSample is the subset of runtime.MemStats the memory acceptance
// checks read: HeapInuse is the steady-state resident heap, TotalAlloc the
// cumulative allocation a request adds to.
type MemStatsSample struct {
	HeapAlloc   uint64
	HeapInuse   uint64
	HeapObjects uint64
	TotalAlloc  uint64
	Sys         uint64
	NumGC       uint32
}

// SampleMemStats reads runtime.MemStats.
func SampleMemStats() MemStatsSample {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return MemStatsSample{
		HeapAlloc:   stats.HeapAlloc,
		HeapInuse:   stats.HeapInuse,
		HeapObjects: stats.HeapObjects,
		TotalAlloc:  stats.TotalAlloc,
		Sys:         stats.Sys,
		NumGC:       stats.NumGC,
	}
}

// HeapProfile writes the live heap profile to w (e.g. pprof.Lookup("heap").WriteTo).
func HeapProfile(w interface{ Write([]byte) (int, error) }, debug int) error {
	return pprof.Lookup("heap").WriteTo(w, debug)
}
