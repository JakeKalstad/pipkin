package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The wire protocol is intentionally distinct from a complete review archive.
// Omitted paths are unchanged; only explicit deletion entries remove files.
const deltaManifestName = "pipkin-delta.json"
const deltaPrefix = "files/"
const deltaResultName = "pipkin-delta.zip"

type archiveDeltaManifest struct {
	Version int      `json:"version"`
	Delete  []string `json:"delete"`
}

type archivePassStats struct {
	Stage            string `json:"stage"`
	ProjectFiles     int    `json:"project_files"`
	CandidateChanges int    `json:"candidate_changes,omitempty"`
	UploadedBytes    int64  `json:"uploaded_bytes"`
	DownloadedBytes  int64  `json:"downloaded_bytes"`
	Format           string `json:"format,omitempty"`
	ChangedFiles     int    `json:"changed_files"`
}

func archiveSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// Copy compressed entries without inflating/recompressing their payloads. All
// sources are validated before publication; no archive contents are extracted.
func rawZipCopy(w *zip.Writer, entry *zip.File, name string) error {
	header := entry.FileHeader
	if header.Name != name {
		header.Extra = nil
	}
	header.Name = name
	dst, err := w.CreateRaw(&header)
	if err != nil {
		return err
	}
	src, err := entry.OpenRaw()
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, src)
	if err != nil {
		return err
	}
	if uint64(n) != entry.CompressedSize64 {
		return fmt.Errorf("truncated ZIP entry %s", name)
	}
	return nil
}

func zipEntries(r *zip.ReadCloser) map[string]*zip.File {
	m := make(map[string]*zip.File, len(r.File))
	for _, f := range r.File {
		if !f.FileInfo().IsDir() {
			m[f.Name] = f
		}
	}
	return m
}

func sortedArchivePaths[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Publish only a completely closed, validated ZIP, and never overwrite an
// existing delivery. Using a same-directory hard link makes publication atomic.
func publishZIP(output string, write func(*zip.Writer) error) (err error) {
	f, err := os.CreateTemp(filepath.Dir(output), ".pipkin-archive-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	w := zip.NewWriter(f)
	if err = errors.Join(write(w), w.Close()); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = validateZipStrict(f.Name()); err != nil {
		return err
	}
	return os.Link(f.Name(), output)
}

// Produce a cumulative sparse candidate against the immutable original, even
// when the candidate came from a text provider or a legacy full ZIP.
func makeArchiveDelta(base, candidate, output string) (int, error) {
	if err := validateZipStrict(base); err != nil {
		return 0, err
	}
	if err := validateZipStrict(candidate); err != nil {
		return 0, err
	}
	before, err := zipChecksums(base)
	if err != nil {
		return 0, err
	}
	after, err := zipChecksums(candidate)
	if err != nil {
		return 0, err
	}
	r, err := zip.OpenReader(candidate)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	entries := zipEntries(r)
	manifest := archiveDeltaManifest{Version: 1, Delete: []string{}}
	changed := map[string]*zip.File{}
	for _, name := range sortedArchivePaths(before) {
		if _, ok := after[name]; !ok {
			manifest.Delete = append(manifest.Delete, name)
		}
	}
	for name, hash := range after {
		if before[name] != hash {
			changed[name] = entries[name]
		}
	}
	err = publishZIP(output, func(w *zip.Writer) error {
		m, err := w.Create(deltaManifestName)
		if err != nil {
			return err
		}
		if err := json.NewEncoder(m).Encode(manifest); err != nil {
			return err
		}
		for _, name := range sortedArchivePaths(changed) {
			if err := rawZipCopy(w, changed[name], deltaPrefix+name); err != nil {
				return err
			}
		}
		return nil
	})
	return len(changed) + len(manifest.Delete), err
}

func parseArchiveDelta(entries map[string]*zip.File, base map[string]*zip.File) (map[string]*zip.File, map[string]bool, error) {
	manifestFile, ok := entries[deltaManifestName]
	if !ok {
		return nil, nil, errors.New("delta ZIP lacks pipkin-delta.json")
	}
	if manifestFile.UncompressedSize64 > 1<<20 {
		return nil, nil, errors.New("delta manifest exceeds 1 MiB")
	}
	r, err := manifestFile.Open()
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	dec := json.NewDecoder(io.LimitReader(r, (1<<20)+1))
	var manifest archiveDeltaManifest
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') {
		return nil, nil, errors.New("delta manifest must be a JSON object")
	}
	seenKeys := map[string]bool{}
	for dec.More() {
		key, e := dec.Token()
		name, ok := key.(string)
		if e != nil || !ok || seenKeys[name] {
			return nil, nil, errors.New("invalid or duplicate delta manifest field")
		}
		seenKeys[name] = true
		switch name {
		case "version":
			e = dec.Decode(&manifest.Version)
		case "delete":
			e = dec.Decode(&manifest.Delete)
		default:
			return nil, nil, fmt.Errorf("unknown delta manifest field: %s", name)
		}
		if e != nil {
			return nil, nil, fmt.Errorf("invalid delta manifest: %w", e)
		}
	}
	if last, e := dec.Token(); e != nil || last != json.Delim('}') {
		return nil, nil, errors.New("invalid delta manifest end")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, nil, errors.New("trailing delta manifest data")
	}

	if manifest.Version != 1 || manifest.Delete == nil {
		return nil, nil, errors.New("delta requires version 1 and an explicit delete array")
	}
	deleted := map[string]bool{}
	for _, name := range manifest.Delete {
		if !safeArchivePath(name, false) || base[name] == nil || deleted[name] {
			return nil, nil, fmt.Errorf("invalid or duplicate deletion: %q", name)
		}
		deleted[name] = true
	}
	changed := map[string]*zip.File{}
	for name, f := range entries {
		if name == deltaManifestName {
			continue
		}
		path, ok := strings.CutPrefix(name, deltaPrefix)
		if !ok || !safeArchivePath(path, false) || deleted[path] {
			return nil, nil, fmt.Errorf("invalid or conflicting delta path: %q", name)
		}
		changed[path] = f
	}
	return changed, deleted, nil
}

// Legacy responses are overlaid, not treated as proof of deletion. A model
// asked for sparse output may return a partial ZIP with the old name.
func mergeArchiveResult(base, response, output string, delta bool) (int, error) {
	if err := validateZipStrict(base); err != nil {
		return 0, err
	}
	if err := validateZipStrict(response); err != nil {
		return 0, err
	}
	before, err := zipChecksums(base)
	if err != nil {
		return 0, err
	}
	wireHashes, err := zipChecksums(response)
	if err != nil {
		return 0, err
	}
	b, err := zip.OpenReader(base)
	if err != nil {
		return 0, err
	}
	defer b.Close()
	r, err := zip.OpenReader(response)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	original, changes := zipEntries(b), zipEntries(r)
	deleted := map[string]bool{}
	if !delta && changes[deltaManifestName] != nil && original[deltaManifestName] == nil {
		return 0, errors.New("sparse protocol manifest in legacy archive; expected pipkin-delta.zip")
	}
	if delta {
		for _, f := range r.File {
			if f.FileInfo().IsDir() {
				return 0, fmt.Errorf("unexpected directory entry in sparse delta: %s", f.Name)
			}
		}
		changes, deleted, err = parseArchiveDelta(changes, original)
		if err != nil {
			return 0, err
		}
	}
	final := map[string]*zip.File{}
	for name, f := range original {
		if !deleted[name] {
			final[name] = f
		}
	}
	count := len(deleted)
	for name, f := range changes {
		if before[name] != wireHashes[f.Name] {
			count++
			final[name] = f
		}
	}
	err = publishZIP(output, func(w *zip.Writer) error {
		for _, name := range sortedArchivePaths(final) {
			if err := rawZipCopy(w, final[name], name); err != nil {
				return err
			}
		}
		return nil
	})
	return count, err
}
