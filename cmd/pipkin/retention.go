package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Retention is a process-wide launch policy, not a mutable provider preference.
var zdrSession string
var zdrEndpoint *url.URL

func zdrActive() bool { return zdrSession != "" }
func retentionBlocked() error {
	return errors.New("unavailable in ZDR mode: persistent server writes and external tools are disabled")
}

func retentionEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || validateAPIURL(raw) != nil || u.EscapedPath() != "/v1" || u.Opaque != "" {
		return nil, errors.New("ZDR requires PIPKIN_ZDR_BASE_URL as an exact private HTTP(S) IP endpoint ending in /v1")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !(ip.IsLoopback() || ip.IsPrivate()) {
		return nil, errors.New("ZDR endpoint must be a literal loopback or private IP address")
	}
	return u, nil
}

func validateRetentionConfig(c Config) error {
	if !zdrActive() {
		return nil
	}
	u, err := retentionEndpoint(strings.TrimRight(c.BaseURL, "/"))
	if err != nil || c.Provider != "vllm" || u.String() != zdrEndpoint.String() || strings.TrimSpace(c.Model) == "" {
		return errors.New("ZDR requires vLLM, an explicit model and the approved PIPKIN_ZDR_BASE_URL")
	}
	if len(c.FreePromptTools) != 0 {
		return errors.New("ZDR forbids hosted prompt tools")
	}
	return nil
}

type zdrTransport struct {
	next     http.RoundTripper
	endpoint *url.URL
}

func (t zdrTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	u := r.URL
	if u.Scheme != t.endpoint.Scheme || u.Host != t.endpoint.Host || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" ||
		(u.Path != "/v1/chat/completions" && u.Path != "/v1/models") {
		return nil, errors.New("ZDR blocked request outside the approved inference API")
	}
	return t.next.RoundTrip(r)
}

func activateRetention(root string, endpoint *url.URL) {
	zdrSession, zdrEndpoint = root, endpoint
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	providerHTTP = &http.Client{Transport: zdrTransport{transport, endpoint}, Timeout: providerHTTP.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("ZDR refuses redirects") }}
}

func retentionStatus() {
	valid := !zdrActive() || loadConfig().configError == nil
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"mode":             map[bool]string{true: "zdr", false: "standard"}[zdrActive()],
		"volatile_storage": zdrActive(), "filesystem_write_confinement": zdrActive(),
		"provider_allowlist": zdrActive(), "tracing_disabled": zdrActive(),
		"remote_retention_verified": false, "configuration_valid": valid,
	})
	if !valid {
		os.Exit(2)
	}
}

func retentionWeb(next http.Handler) http.Handler {
	if !zdrActive() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		// Keep same-origin form POST origins intact; never send referrers cross-origin.
		w.Header().Set("Referrer-Policy", "same-origin")
		switch r.URL.Path {
		case "/", "/workspace/import", "/workspace/project", "/workspace/changes", "/copy", "/prompt", "/submit", "/review", "/decision", "/help", "/about", "/overview":
			next.ServeHTTP(w, r)
		case "/retention":
			if r.Method != http.MethodGet {
				http.Error(w, "GET required", 405)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "zdr", "volatile_storage": true, "filesystem_write_confinement": true, "remote_retention_verified": false})
		default:
			http.Error(w, retentionBlocked().Error(), http.StatusForbidden)
		}
	})
}

func retentionLaunch() (bool, int) {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("PIPKIN_RETENTION")))
	switch mode {
	case "", "standard":
		return false, 0
	case "zdr":
		endpoint, err := retentionEndpoint(os.Getenv("PIPKIN_ZDR_BASE_URL"))
		if err == nil {
			return launchVolatileRetention(endpoint)
		}
		fmt.Fprintln(os.Stderr, err)
	default:
		fmt.Fprintln(os.Stderr, "PIPKIN_RETENTION must be standard or zdr")
	}
	return true, 2
}
