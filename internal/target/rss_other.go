//go:build !linux

package target

func PeakRSS() int64 { return 0 }
