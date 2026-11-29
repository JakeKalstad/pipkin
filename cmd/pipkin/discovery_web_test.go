package main

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestSpreadsheetWebDiscoveryAndSave(t *testing.T) {
	root := t.TempDir()
	original := "Item,Quantity\nTea,2\n"
	for name, content := range map[string]string{"inventory.csv": original, ".hidden.csv": "secret\n", ".env": "secret"} {
		if e := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); e != nil {
			t.Fatal(e)
		}
	}
	h := webHandlerForRoot(root)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	if w := get("/"); w.Code != 200 || !strings.Contains(w.Body.String(), "Open spreadsheet") {
		t.Fatal("missing file picker link", w.Code)
	}
	w := get("/workbook")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "inventory.csv") || strings.Contains(w.Body.String(), ".hidden.csv") {
		t.Fatal("spreadsheet discovery failed", w.Code)
	}
	w = get("/workbook?file=inventory.csv")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "<table") || !strings.Contains(body, "Tea") || !strings.Contains(body, "Add to changes") {
		t.Fatal("preview failed", w.Code, body)
	}
	if w = get("/workbook?file=../outside.csv"); w.Code != 422 {
		t.Fatal("unsafe path accepted", w.Code)
	}
	if w = get("/workbook?file=.hidden.csv"); w.Code != 422 {
		t.Fatal("hidden path accepted", w.Code)
	}
	token := regexp.MustCompile(`name="csrf" value="([a-f0-9]+)"`).FindStringSubmatch(body)[1]
	post := func(output, csrf string) *httptest.ResponseRecorder {
		form := url.Values{"csrf": {csrf}, "file": {"inventory.csv"}, "output": {output}, "edits": {`[{"cell":"B2","value":42}]`}, "action": {"save"}}
		req := httptest.NewRequest("POST", "/workbook", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		return r
	}
	if w = post("copy.csv", "bad"); w.Code != 403 {
		t.Fatal("csrf not enforced", w.Code)
	}
	if w = post("inventory.csv", token); w.Code != 422 {
		t.Fatal("source overwrite accepted", w.Code)
	}
	if w = post("copy.csv", token); w.Code != 200 || !strings.Contains(w.Body.String(), "Saved a separate spreadsheet copy") {
		t.Fatal("copy failed", w.Code, w.Body.String())
	}
	b, _ := os.ReadFile(filepath.Join(root, "inventory.csv"))
	if string(b) != original {
		t.Fatal("original changed")
	}
	b, _ = os.ReadFile(filepath.Join(root, "copy.csv"))
	if !strings.Contains(string(b), "Tea,42") {
		t.Fatal("copy incorrect", string(b))
	}
}

func TestModelLabRegistryBrowser(t *testing.T) {
	registry := t.TempDir()
	t.Setenv("PIPKIN_MODEL_LAB_HOME", registry)
	t.Setenv("PIPKIN_MODEL_LAB_WEB", "1")
	t.Setenv("PIPKIN_WEB_CONTAINER", "0")
	for kind, body := range map[string]string{"contracts": `{"type":"object","description":"<script>alert(1)</script>"}`, "datasets": `{"schema":{},"rows":[{"prompt":"example","output":{}}]}`, "active": `{"model":"adapter-v1"}`} {
		dir := filepath.Join(registry, kind)
		if e := os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(dir, "tickets-v1"), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	run := t.TempDir()
	if e := os.WriteFile(filepath.Join(run, "manifest.json"), []byte(`{"base_model":"local-base","rank":4,"status":"complete"}`), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(filepath.Join(registry, "models"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(registry, "models", "adapter-v1"), []byte(`{"run":`+strconv.Quote(run)+`}`), 0600); e != nil {
		t.Fatal(e)
	}
	h := webHandlerForRoot(t.TempDir())
	get := func(path string) string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	if body := get("/model-lab"); !strings.Contains(body, "tickets-v1") || !strings.Contains(body, "local-base") || !strings.Contains(body, "adapter-v1") {
		t.Fatal("missing registry entries")
	}
	body := get("/model-lab?kind=contracts&name=tickets-v1")
	if !strings.Contains(body, "Create a new version of this schema") || strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatal("schema inspection/escaping failed")
	}
	body = get("/model-lab?kind=datasets&name=tickets-v1")
	if !strings.Contains(body, "row_count") || !strings.Contains(body, "example") {
		t.Fatal("dataset preview missing")
	}
	view := labRegistrySnapshot("models", "adapter-v1")
	if view.Selected.Model != "adapter-v1" || view.Selected.Run != run {
		t.Fatal("model selection missing", view.Selected)
	}
	for _, a := range labActionsFor(view) {
		if a.Name == "serve-command" && a.Fields[0].Default != "adapter-v1" {
			t.Fatal("model name not prefilled")
		}
	}
	if body := get("/model-lab?kind=contracts&name=../secret"); !strings.Contains(body, "Registry entry not found") {
		t.Fatal("unsafe lookup not rejected")
	}
	t.Setenv("PIPKIN_MODEL_LAB_WEB", "0")
	if body := get("/model-lab?kind=contracts&name=tickets-v1"); strings.Contains(body, "tickets-v1") {
		t.Fatal("disabled registry exposed")
	}
}
