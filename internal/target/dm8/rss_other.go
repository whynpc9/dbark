//go:build dm8 && !linux

package dm8

func peakRSS() int64 { return 0 }
