package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const workspaceUploadLimit = 16 << 20
const workspaceExpandedLimit = 32 << 20
const workspaceFileLimit = 8 << 20
const workspaceEntryLimit = 1000

var importedProjectName = regexp.MustCompile(`^project-[0-9]+$`)

// The marker is outside the selectable files tree and is never accepted from uploads.
const workspaceMarker = "pipkin-import-v1\n"

func publishWorkspace(root, stage string) (string, error) {
	if zdrActive() {
		// Bound imported data, in addition to the runtime's memory and TTL limits.
		var total int64
		count := 0
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return errors.New("unsafe session workspace")
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				return errors.New("unsafe session workspace")
			}
			total += info.Size()
			count++
			if total > 128<<20 || count > 4000 {
				return errors.New("session workspace limit reached; remove an unused project")
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	dest, err := os.MkdirTemp(root, "project-")
	if err != nil {
		return "", err
	}
	if err = os.Mkdir(filepath.Join(dest, ".pipkin"), 0700); err == nil {
		err = os.WriteFile(filepath.Join(dest, ".pipkin", "import"), []byte(workspaceMarker), 0600)
	}
	if err == nil {
		err = os.Rename(stage, filepath.Join(dest, "files"))
	}
	if err != nil {
		os.RemoveAll(dest)
		return "", err
	}
	return filepath.Base(dest), nil
}

func writeWorkspaceEntry(stage, name string, src io.Reader, size int64) error {
	if !safeArchivePath(name, false) || strings.Contains(name, ":") || len(name) > 1024 {
		return errors.New("unsafe upload path")
	}
	target := filepath.Join(stage, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, io.LimitReader(src, size+1))
	closeErr := dst.Close()
	if err != nil || closeErr != nil || n != size {
		return errors.New("upload entry failed integrity or size check")
	}
	return nil
}

func importWorkspaceZIP(root string, data []byte) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", errors.New("invalid ZIP archive")
	}
	if err = validateZipEntries(z); err != nil {
		return "", err
	}
	if len(z.File) > workspaceEntryLimit {
		return "", errors.New("too many ZIP entries")
	}
	var total uint64
	for _, f := range z.File {
		total += f.UncompressedSize64
		if total > workspaceExpandedLimit {
			return "", errors.New("expanded ZIP exceeds 32 MiB")
		}
	}
	stage, err := os.MkdirTemp(root, ".import-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	count := 0
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		src, e := f.Open()
		if e != nil {
			return "", e
		}
		e = writeWorkspaceEntry(stage, f.Name, src, int64(f.UncompressedSize64))
		src.Close()
		if e != nil {
			return "", e
		}
		count++
	}
	if count == 0 {
		return "", errors.New("no files in archive")
	}
	return publishWorkspace(root, stage)
}

func workspaceImportAllowed(root string) bool {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != filepath.Clean(root) {
		return false
	}
	if !zdrActive() {
		return true
	}
	return resolved == filepath.Join(zdrSession, "workspace")
}

func managedWorkspaceProject(root, name string) bool {
	if !workspaceImportAllowed(root) || !importedProjectName.MatchString(name) {
		return false
	}
	base := filepath.Join(root, name)
	for _, dir := range []string{base, filepath.Join(base, "files"), filepath.Join(base, ".pipkin")} {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	marker := filepath.Join(base, ".pipkin", "import")
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(workspaceMarker)) {
		return false
	}
	b, err := os.ReadFile(marker)
	return err == nil && string(b) == workspaceMarker
}

func workspaceProjects(root string) []string {
	entries, _ := os.ReadDir(root)
	var names []string
	for _, entry := range entries {
		if managedWorkspaceProject(root, entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func managedWorkspacePath(root, path string) bool {
	parts := strings.Split(path, "/")
	return len(parts) >= 3 && parts[1] == "files" && safeArchivePath(path, false) && managedWorkspaceProject(root, parts[0])
}

func workspaceImportHandler(root, token string, originOK func(http.ResponseWriter, *http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !workspaceImportAllowed(root) {
			http.Error(w, "Import requires a private session workspace", 403)
			return
		}
		if !originOK(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, workspaceUploadLimit+(1<<20))
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "Multipart upload required", 400)
			return
		}
		p, err := mr.NextPart()
		if err != nil {
			http.Error(w, "missing request token", 403)
			return
		}
		b, err := io.ReadAll(io.LimitReader(p, 129))
		if err != nil || p.FormName() != "csrf" || p.FileName() != "" || string(b) != token {
			http.Error(w, "invalid request token", 403)
			return
		}
		p.Close()
		unlock, err := lockDirectory(root)
		if err != nil {
			http.Error(w, "Workspace unavailable", 409)
			return
		}
		defer unlock()
		p, err = mr.NextPart()
		if err != nil {
			http.Error(w, "Choose files to upload", 400)
			return
		}
		var name string
		if p.FormName() == "archive" && strings.HasSuffix(strings.ToLower(p.FileName()), ".zip") {
			b, err = io.ReadAll(io.LimitReader(p, workspaceUploadLimit+1))
			if err != nil || len(b) > workspaceUploadLimit {
				http.Error(w, "ZIP exceeds 16 MiB or upload failed", 413)
				return
			}
			if _, err = mr.NextPart(); err != io.EOF {
				http.Error(w, "unexpected upload fields", 400)
				return
			}
			name, err = importWorkspaceZIP(root, b)
		} else {
			stage, e := os.MkdirTemp(root, ".import-")
			if e != nil {
				http.Error(w, "Workspace unavailable", 409)
				return
			}
			defer os.RemoveAll(stage)
			total, count := 0, 0
			for {
				// Part.FileName strips directory components; use the raw MIME
				// filename for directory picker uploads, then validate strictly.
				_, params, e := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
				path := params["filename"]
				if e != nil || p.FormName() != "files" || path == "" || count >= workspaceEntryLimit {
					err = errors.New("invalid file upload or too many files")
					break
				}
				b, e := io.ReadAll(io.LimitReader(p, workspaceFileLimit+1))
				total += len(b)
				if e != nil || len(b) > workspaceFileLimit || total > workspaceUploadLimit {
					err = errors.New("upload exceeds 8 MiB per file or 16 MiB total")
					break
				}
				if err = writeWorkspaceEntry(stage, path, bytes.NewReader(b), int64(len(b))); err != nil {
					break
				}
				count++
				p, err = mr.NextPart()
				if err == io.EOF {
					name, err = publishWorkspace(root, stage)
					break
				}
				if err != nil {
					break
				}
			}
		}
		if err != nil {
			http.Error(w, "Import refused: "+err.Error(), 400)
			return
		}
		http.Redirect(w, r, "/?notice="+url.QueryEscape("Imported "+name), http.StatusSeeOther)
	}
}
