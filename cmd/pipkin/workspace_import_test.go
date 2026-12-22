package main

import (
	"archive/zip"
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func importFixture(t *testing.T, name string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, e := z.Create(name)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.Write([]byte("hello")); e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func TestWorkspaceImport(t *testing.T) {
	for _, zdr := range []bool{false, true} {
		t.Run(map[bool]string{true: "ZDR", false: "standard"}[zdr], func(t *testing.T) {
			root := t.TempDir()
			old := zdrSession
			if zdr {
				zdrSession = root
				root = filepath.Join(root, "workspace")
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
			}
			defer func() { zdrSession = old }()
			h := webHandlerForRoot(root)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			token := regexp.MustCompile(`name="csrf" value="([a-f0-9]+)"`).FindStringSubmatch(w.Body.String())[1]
			post := func(name, csrf, origin string) int {
				var b bytes.Buffer
				m := multipart.NewWriter(&b)
				m.WriteField("csrf", csrf)
				f, _ := m.CreateFormFile("archive", "project.zip")
				f.Write(importFixture(t, name))
				m.Close()
				r := httptest.NewRequest("POST", "/workspace/import", &b)
				r.Header.Set("Content-Type", m.FormDataContentType())
				r.Header.Set("Origin", origin)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code == 400 {
					t.Log(w.Body.String())
				}
				return w.Code
			}
			for _, name := range []string{"../escape", ".env", "a/.git/config"} {
				if c := post(name, token, "http://example.com"); c != 400 {
					t.Fatalf("unsafe %s: %d", name, c)
				}
			}
			if c := post("main.go", "bad", "http://example.com"); c != 403 {
				t.Fatal(c)
			}
			if c := post("main.go", token, "http://foreign.example"); c != 403 {
				t.Fatal(c)
			}
			if c := post("src/main.go", token, "http://example.com"); c != 303 {
				t.Fatal(c)
			}
			if c := post("src/main.go", token, "http://example.com"); c != 303 {
				t.Fatal(c)
			}
			dirs, e := os.ReadDir(root)
			if e != nil || len(dirs) != 2 {
				t.Fatalf("expected two independent imports: %v %v", dirs, e)
			}
			for _, d := range dirs {
				b, e := os.ReadFile(filepath.Join(root, d.Name(), "files", "src/main.go"))
				if e != nil || string(b) != "hello" {
					t.Fatal(e)
				}
			}
			w = httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			if !strings.Contains(w.Body.String(), "src/main.go") {
				t.Fatal("import not visible")
			}
		})
	}
}
