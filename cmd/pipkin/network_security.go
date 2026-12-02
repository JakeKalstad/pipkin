package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// API requests may contain credentials and private workspace data. Never replay
// them to a redirect target, even on the same host. Configure the final URL.
var providerHTTP = &http.Client{Timeout: 15 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func validateAPIURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("API URL must be an absolute HTTP(S) URL without credentials, query or fragment")
	}
	// Allow explicitly configured private HTTP gateways for local and container deployments.
	return nil
}

func decodeBoundedJSON(r io.Reader, target any, limit int64) error {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(b)) > limit {
		return fmt.Errorf("API JSON response exceeds %d bytes", limit)
	}
	return json.Unmarshal(b, target)
}

// Host validation protects the unauthenticated local UI against DNS rebinding.
// Compare only the configured listener port and literal loopback hosts.
func localWebHost(addr string, next http.Handler) http.Handler {
	_, expectedPort, _ := net.SplitHostPort(addr)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port, err := net.SplitHostPort(r.Host)
		if err != nil {
			host, port = r.Host, "80"
		}
		ip := net.ParseIP(host)
		if port != expectedPort || !(strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()) {
			http.Error(w, "invalid local web host", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Preserve the Origin of same-origin form POSTs without leaking referrers externally.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// Apply text budgets at the transport boundary as well as context construction.
// This counts actual UTF-8 content bytes, not provider-specific tokens.
func checkTextBudget(cfg Config, system string, messages []chatMessage) error {
	if cfg.MaxContextBytes <= 0 {
		return nil
	}
	remaining := cfg.MaxContextBytes - len(system)
	for _, m := range messages {
		if remaining < len(m.Content) {
			return errors.New("text input exceeds configured context byte budget")
		}
		remaining -= len(m.Content)
	}
	if remaining < 0 {
		return errors.New("system instructions exceed configured context byte budget")
	}
	return nil
}

func validRemoteID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 256 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
