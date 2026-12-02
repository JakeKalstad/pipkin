package main

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"time"
)

func (a *App) browseCatalog(reader *bufio.Reader) {
	query, status := "", ""
	var c modelCatalog
	var rows []catalogRow
	reload := func() {
		v, e := readCatalog(catalogPath())
		if e != nil {
			status = "No readable catalogue. Press r to refresh, or use pipkin models refresh."
			rows = nil
			return
		}
		c = v
		rows = catalogRows(c, "", query)
		if !catalogFresh(c) {
			status = "Cached prices are stale. Press r to refresh."
		} else {
			status = "Published estimates; not account access. USD / million tokens."
		}
	}
	reload()
	index := 0
	searching := false
	for {
		h, _ := size()
		lines := []string{" PIPKIN / MODEL CATALOGUE", " ↑↓ browse  / filter  r refresh  Enter create profile  Esc back", " Filter: " + query, " " + safeDisplayLine(status)}
		if searching {
			lines = append(lines, " Type search terms, Enter to finish, Esc cancel")
		}
		start := max(0, index-max(1, h-len(lines)-1)+1)
		for i := start; i < len(rows) && len(lines) < h; i++ {
			r := rows[i]
			prefix := "  "
			if i == index {
				prefix = "> "
			}
			lines = append(lines, safeDisplayLine(fmt.Sprintf("%s%s/%s · in/out %s/%s · %d ctx", prefix, r.Provider, r.Model, r.InputPrice, r.OutputPrice, r.Metadata.Limit.Context)))
		}
		screenLines(lines)
		key := readKey(reader)
		if searching {
			switch key {
			case "enter", "esc":
				searching = false
			case "\x7f", "\b":
				if len(query) > 0 {
					rs := []rune(query)
					query = string(rs[:len(rs)-1])
				}
			default:
				if len([]rune(key)) == 1 && len(query) < 200 {
					query += key
				}
			}
			rows = catalogRows(c, "", query)
			index = 0
			continue
		}
		switch key {
		case "q", "b", "esc":
			return
		case "/":
			searching = true
			query = ""
			rows = catalogRows(c, "", query)
			index = 0
		case "up", "k":
			index = max(0, index-1)
		case "down", "j":
			index = min(max(0, len(rows)-1), index+1)
		case "r":
			screenLines([]string{" Refreshing public model catalogue…"})
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			_, err := refreshCatalog(ctx, providerHTTP, catalogURL, catalogPath())
			cancel()
			if err != nil {
				status = safeDisplayLine(err.Error())
			} else {
				reload()
				index = 0
			}
		case "enter":
			if len(rows) == 0 {
				continue
			}
			r := rows[index]
			if !r.CanAdd {
				status = "Not a supported active direct text model; configure a custom endpoint in Profiles."
				continue
			}
			// Use a deterministic name and do not overwrite existing profiles. Explicit confirmation.
			var name strings.Builder
			for _, v := range r.Provider + "-" + r.Model {
				if v >= 'a' && v <= 'z' || v >= 'A' && v <= 'Z' || v >= '0' && v <= '9' || strings.ContainsRune("._-", v) {
					name.WriteRune(v)
				} else {
					name.WriteByte('-')
				}
			}
			n := name.String()
			if len(n) > 256 {
				status = "Model ID too long for generated profile name; use the CLI or web UI."
				continue
			}
			screenLines([]string{" Create profile " + safeDisplayLine(n) + "?", " " + safeDisplayLine(r.Provider+" / "+r.Model), " Y confirm · any other key cancels"})
			if readKey(reader) != "Y" {
				continue
			}
			if err := addPublishedProfile(c, r.Provider, r.Model, n); err != nil {
				status = safeDisplayLine(err.Error())
				continue
			}
			cfg := loadProviderConfig(n)
			if cfg.configError != nil {
				a.status = safeDisplayLine(cfg.configError.Error())
				return
			}
			cfg.instructionRequest = a.cfg.instructionRequest
			a.cfg = cfg
			a.providerChoice = n
			a.status = "Created and selected " + n + " for this session"
			return
		}
	}
}
