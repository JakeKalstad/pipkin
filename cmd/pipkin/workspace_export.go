package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func downloadWorkspaceZIP(w http.ResponseWriter, filename string, data []byte) {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename="+filename)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

func projectWorkspaceZIP(root, name string) ([]byte, error) {
	if !managedWorkspaceProject(root, name) {
		return nil, errors.New("not an imported project")
	}
	base := filepath.Join(root, name, "files")
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	total, count := 0, 0
	err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == base {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !safeArchivePath(rel, false) || entry.Type()&os.ModeSymlink != 0 {
			return errors.New("project contains an unsafe path")
		}
		if entry.IsDir() {
			return nil
		}
		data, err := readSafeWorkspaceFile(base, rel)
		if err != nil {
			return err
		}
		total += len(data)
		count++
		if total > workspaceExpandedLimit || count > workspaceEntryLimit {
			return errors.New("project exceeds export limit")
		}
		f, err := z.Create(rel)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err = z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// A changes bundle contains just explicitly approved changes. Deleted files
// are represented by the manifest, never by empty replacement files.
func approvedWorkspaceZIP(dir string, rv ReviewResult, d reviewDecisions) ([]byte, error) {
	var job WorkflowJob
	if err := readConsoleJSON(filepath.Join(dir, "job.json"), &job, 8<<20); err != nil {
		return nil, err
	}
	for name, want := range map[string]string{"input.zip": job.InputSHA256, "result.zip": job.OutputSHA256} {
		got, err := shaFile(filepath.Join(dir, name))
		if err != nil || want == "" || got != want {
			return nil, errors.New("delivery archive integrity cannot be verified")
		}
	}
	archive, err := readArchive(filepath.Join(dir, "result.zip"))
	if err != nil {
		return nil, err
	}
	type change struct {
		Path           string `json:"path"`
		Operation      string `json:"operation"`
		OriginalSHA256 string `json:"original_sha256,omitempty"`
	}
	var changes []change
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	total := 0
	for _, f := range reviewableFiles(rv) {
		switch d.Decisions[f.Path] {
		case decisionRejected:
			continue
		case decisionApproved:
		default:
			return nil, errors.New("review all changes before exporting")
		}
		if !safeArchivePath(f.Path, false) {
			return nil, errors.New("unsafe reviewed path")
		}
		changes = append(changes, change{f.Path, f.Status, f.ExpectedSHA})
		if f.Status == "deleted" {
			continue
		}
		data, ok := archive[f.Path]
		total += len(data)
		if !ok || total > workspaceExpandedLimit || len(changes) > workspaceEntryLimit {
			return nil, errors.New("approved export exceeds limits or contains a missing file")
		}
		file, err := z.Create("files/" + f.Path)
		if err != nil {
			return nil, err
		}
		if _, err = file.Write(data); err != nil {
			return nil, err
		}
	}
	if len(changes) == 0 || len(changes) > workspaceEntryLimit {
		return nil, errors.New("no approved changes or too many changes")
	}
	manifest, err := json.MarshalIndent(changes, "", "  ")
	if err != nil {
		return nil, err
	}
	file, err := z.Create("changes.json")
	if err != nil {
		return nil, err
	}
	if _, err = file.Write(manifest); err != nil {
		return nil, err
	}
	if err = z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func removedImportedPath(root, path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[1] != "files" || !importedProjectName.MatchString(parts[0]) {
		return false
	}
	_, err := os.Lstat(filepath.Join(root, parts[0]))
	return err != nil
}

func strictSessionJob(dir string) bool {
	if !zdrActive() {
		return true
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != filepath.Clean(dir) {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(zdrSession, "outputs"), resolved)
	return err == nil && safeRel(rel)
}
