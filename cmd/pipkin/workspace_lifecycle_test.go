package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestWorkspaceLifecycle(t *testing.T) {
	for _, volatile := range []bool{false, true} {
		t.Run(map[bool]string{false: "standard", true: "zdr"}[volatile], func(t *testing.T) {
			session := t.TempDir()
			root := filepath.Join(session, "workspace")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PIPKIN_OUTPUT_DIR", filepath.Join(session, "outputs"))
			old := zdrSession
			if volatile {
				zdrSession = session
			}
			defer func() { zdrSession = old }()
			h := webHandlerForRoot(root)
			tokenFor := func(path string) string {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
				m := regexp.MustCompile(`name="csrf" value="([a-f0-9]+)"`).FindStringSubmatch(w.Body.String())
				if w.Code != 200 || len(m) != 2 {
					t.Fatalf("GET %s: %d", path, w.Code)
				}
				return m[1]
			}
			token := tokenFor("/")
			post := func(path string, v url.Values) *httptest.ResponseRecorder {
				v.Set("csrf", token)
				r := httptest.NewRequest("POST", path, strings.NewReader(v.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", "http://example.com")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			upload := func(paths ...string) int {
				var b bytes.Buffer
				m := multipart.NewWriter(&b)
				_ = m.WriteField("csrf", token)
				for _, path := range paths {
					f, e := m.CreateFormFile("files", path)
					if e != nil {
						t.Fatal(e)
					}
					_, _ = f.Write([]byte("old"))
				}
				_ = m.Close()
				r := httptest.NewRequest("POST", "/workspace/import", &b)
				r.Header.Set("Content-Type", m.FormDataContentType())
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w.Code
			}
			for _, paths := range [][]string{{"a.go", "../outside"}, {"a.go", "a.go"}, {"folder/.env"}, {"f", "f/child"}} {
				if got := upload(paths...); got != 400 {
					t.Fatalf("invalid upload %v: %d", paths, got)
				}
			}
			if got := upload("folder/main.go", "folder/delete.go", "folder/reject.go"); got != 303 {
				t.Fatal(got)
			}
			projects := workspaceProjects(root)
			if len(projects) != 1 {
				t.Fatal(projects)
			}
			project := projects[0]
			path := project + "/files/folder/"
			dir := filepath.Join(outputDirectory(), "jobs", "workspace", "job-test")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			mkzip := func(name string, entries map[string]string) {
				f, e := os.Create(filepath.Join(dir, name))
				if e != nil {
					t.Fatal(e)
				}
				z := zip.NewWriter(f)
				for p, c := range entries {
					w, e := z.Create(p)
					if e != nil {
						t.Fatal(e)
					}
					_, _ = io.WriteString(w, c)
				}
				if e = z.Close(); e != nil {
					t.Fatal(e)
				}
				_ = f.Close()
			}
			mkzip("input.zip", map[string]string{path + "main.go": "old", path + "delete.go": "old", path + "reject.go": "old"})
			mkzip("result.zip", map[string]string{path + "main.go": "new", path + "added.go": "added", path + "reject.go": "rejected"})
			// Record the immutable archive identities used by review and export.
			job := WorkflowJob{Root: root, Status: "completed", ID: "job-test"}
			job.InputSHA256, _ = shaFile(filepath.Join(dir, "input.zip"))
			job.OutputSHA256, _ = shaFile(filepath.Join(dir, "result.zip"))
			job.Files, _ = zipChecksums(filepath.Join(dir, "input.zip"))
			if e := saveJob(dir, job); e != nil {
				t.Fatal(e)
			}
			rel := "workspace/job-test"
			token = tokenFor("/review?job=" + rel)
			if w := post("/decision", url.Values{"job": {rel}, "action": {"approve-all"}, "revision": {"0"}}); w.Code != 303 {
				t.Fatal(w.Code, w.Body.String())
			}
			if w := post("/decision", url.Values{"job": {rel}, "path": {path + "reject.go"}, "action": {"reject"}, "revision": {"1"}}); w.Code != 303 {
				t.Fatal(w.Code, w.Body.String())
			}
			if w := post("/workspace/changes", url.Values{"job": {rel}, "confirm": {"EXPORT"}, "revision": {"1"}}); w.Code != 409 {
				t.Fatal(w.Code)
			}
			w := post("/workspace/changes", url.Values{"job": {rel}, "confirm": {"EXPORT"}, "revision": {"2"}})
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(w.Code, w.Body.String())
			}
			z, e := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
			if e != nil {
				t.Fatal(e)
			}
			seen := map[string]bool{}
			for _, f := range z.File {
				seen[f.Name] = true
				if f.Name == "changes.json" {
					r, _ := f.Open()
					b, _ := io.ReadAll(r)
					r.Close()
					var entries []map[string]string
					if json.Unmarshal(b, &entries) != nil || len(entries) != 3 || !strings.Contains(string(b), "deleted") {
						t.Fatal(string(b))
					}
				}
			}
			if !seen["files/"+path+"main.go"] || !seen["files/"+path+"added.go"] || seen["files/"+path+"reject.go"] || seen["files/"+path+"delete.go"] {
				t.Fatal(seen)
			}
			if w := post("/copy", url.Values{"job": {rel}, "confirm": {"COPY"}, "revision": {"2"}}); w.Code != 303 {
				t.Fatal(w.Code, w.Body.String())
			}
			for p, want := range map[string]string{"main.go": "new", "added.go": "added", "reject.go": "old"} {
				b, e := os.ReadFile(filepath.Join(root, path, p))
				if e != nil || string(b) != want {
					t.Fatal(p, e, string(b))
				}
			}
			if _, e := os.Stat(filepath.Join(root, path, "delete.go")); !os.IsNotExist(e) {
				t.Fatal("not deleted")
			}
			if w := post("/workspace/project", url.Values{"action": {"download"}, "project": {project}}); w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			if w := post("/workspace/project", url.Values{"action": {"remove"}, "project": {project}, "confirm": {"wrong"}}); w.Code != 400 {
				t.Fatal(w.Code)
			}
			if w := post("/workspace/project", url.Values{"action": {"remove"}, "project": {project}, "confirm": {project}}); w.Code != 303 {
				t.Fatal(w.Code, w.Body.String())
			}
			if len(workspaceProjects(root)) != 0 {
				t.Fatal("project retained")
			}
			if _, e := os.Stat(dir); e != nil {
				t.Fatal("review history unexpectedly removed")
			}
		})
	}
}

func TestWorkspaceZDRScope(t *testing.T) {
	session := t.TempDir()
	root := filepath.Join(session, "workspace")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := zdrSession
	zdrSession = session
	defer func() { zdrSession = old }()
	name, err := importWorkspaceZIP(root, importFixture(t, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !managedWorkspacePath(root, name+"/files/new.go") || managedWorkspacePath(root, "new.go") ||
		managedWorkspacePath(root, name+"/.pipkin/import") || workspaceImportAllowed(session) ||
		workspaceImportAllowed(filepath.Join(session, "outputs")) {
		t.Fatal("scope check failed")
	}
	if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	if managedWorkspacePath(root, name+"/files/new.go") || !removedImportedPath(root, name+"/files/new.go") {
		t.Fatal("removed project became writable")
	}
}
