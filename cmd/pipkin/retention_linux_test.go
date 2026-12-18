//go:build linux

package main

import (
	"os"
	"testing"
)

func TestRetentionRejectsDiskScratch(t *testing.T) {
	// The checkout is on a regular filesystem on standard CI. If the test
	// runner itself uses tmpfs, /proc remains a non-tmpfs negative control.
	if err := volatileDirectory("/proc"); err == nil {
		t.Fatal("accepted non-tmpfs scratch")
	}
	if _, err := os.Stat("/dev/shm"); err == nil {
		if err = volatileDirectory("/dev/shm"); err != nil {
			t.Log("runner does not provide suitable /dev/shm:", err)
		}
	}
	if err := volatileDirectory("relative"); err == nil {
		t.Fatal("accepted relative scratch")
	}
}
