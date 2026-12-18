//go:build !linux

package main

import (
	"fmt"
	"net/url"
	"os"
)

func launchVolatileRetention(_ *url.URL) (bool, int) {
	fmt.Fprintln(os.Stderr, "Pipkin ZDR requires Linux tmpfs and Landlock; no disk fallback")
	return true, 2
}
