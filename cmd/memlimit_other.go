//go:build !linux

package cmd

func hostMemoryBytes() int64 { return 0 }
