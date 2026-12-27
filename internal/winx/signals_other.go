//go:build !linux

package winx

// KeepSignalsOnStack is for Linux only.
func KeepSignalsOnStack() {}
