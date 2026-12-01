package main

import (
	"archive/zip"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

// Exact, non-overlapping replacements against the supplied immutable source.
// No fuzzy matching, line offsets, shell commands, or workspace writes.
type textPatch struct {
	Path  string            `json:"path"`
	Edits []textReplacement `json:"edits"`
}
type textReplacement struct {
	Old string  `json:"old"`
	New *string `json:"new"`
}

func applyTextPatch(f *zip.File, patch textPatch) (string, error) {
	if len(patch.Edits) == 0 || len(patch.Edits) > 1000 {
		return "", fmt.Errorf("invalid edit count for %s", patch.Path)
	}
	r, err := f.Open()
	if err != nil {
		return "", err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, 50001))
	if err != nil {
		return "", err
	}
	if len(data) > 50000 || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", fmt.Errorf("not a patchable text file: %s", patch.Path)
	}
	source := string(data)
	type span struct {
		start, end  int
		replacement string
	}
	spans := make([]span, 0, len(patch.Edits))
	total := len(source)
	for _, edit := range patch.Edits {
		if edit.Old == "" || edit.New == nil {
			return "", fmt.Errorf("patch requires nonempty old and explicit new text: %s", patch.Path)
		}
		if !utf8.ValidString(*edit.New) || strings.ContainsRune(*edit.New, 0) {
			return "", fmt.Errorf("invalid replacement text: %s", patch.Path)
		}
		pos := strings.Index(source, edit.Old)
		// Find overlapping repetitions too (e.g. "aa" in "aaa").
		if pos < 0 || strings.Contains(source[pos+1:], edit.Old) {
			return "", fmt.Errorf("patch anchor must occur exactly once: %s", patch.Path)
		}
		spans = append(spans, span{pos, pos + len(edit.Old), *edit.New})
		total += len(*edit.New) - len(edit.Old)
		if total > 8<<20 {
			return "", fmt.Errorf("patched file exceeds 8 MiB: %s", patch.Path)
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var result strings.Builder
	end := 0
	for _, s := range spans {
		if s.start < end {
			return "", fmt.Errorf("overlapping patches: %s", patch.Path)
		}
		result.WriteString(source[end:s.start])
		result.WriteString(s.replacement)
		end = s.end
	}
	result.WriteString(source[end:])
	return result.String(), nil
}
