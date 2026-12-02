package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var candidateName = regexp.MustCompile(`^(draft|review-[1-3]|result)\.zip$`)

func rememberReviewCandidate(job *WorkflowJob, path string) error {
	hash, err := shaFile(path)
	if err != nil {
		return err
	}
	job.RecoveryCandidate, job.RecoverySHA256 = filepath.Base(path), hash
	if job.ID != "" && job.Status == "running" {
		return saveJob(filepath.Dir(path), *job)
	}
	return nil
}

// Recovery creates a new, independently reviewable job. It never converts a
// failed review into a successful agentic run or applies any workspace files.
func recoverCandidate(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	unlock, err := lockDirectory(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	data, err := os.ReadFile(filepath.Join(dir, "job.json"))
	if err != nil {
		return "", err
	}
	var job WorkflowJob
	if err = json.Unmarshal(data, &job); err != nil {
		return "", err
	}
	if job.Status != "failed" || !job.Agentic || !candidateName.MatchString(job.RecoveryCandidate) || job.RecoverySHA256 == "" || job.InputSHA256 == "" {
		return "", fmt.Errorf("no verified candidate to recover from this failed agentic delivery")
	}
	input, candidate := filepath.Join(dir, "input.zip"), filepath.Join(dir, job.RecoveryCandidate)
	for path, want := range map[string]string{input: job.InputSHA256, candidate: job.RecoverySHA256} {
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("invalid recovery archive: %s", path)
		}
		actual, e := shaFile(path)
		if e != nil || actual != want {
			return "", fmt.Errorf("recovery archive integrity mismatch: %s", path)
		}
		if e = validateZipStrict(path); e != nil {
			return "", e
		}
		if _, e = zipChecksums(path); e != nil {
			return "", e
		}
	}
	recovered, err := os.MkdirTemp(filepath.Dir(dir), "job-")
	if err != nil {
		return "", err
	}
	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(recovered)
		}
	}()
	for src, name := range map[string]string{input: "input.zip", candidate: "result.zip"} {
		if err = copyFile(src, filepath.Join(recovered, name)); err != nil {
			return "", err
		}
	}
	for name, want := range map[string]string{"input.zip": job.InputSHA256, "result.zip": job.RecoverySHA256} {
		actual, e := shaFile(filepath.Join(recovered, name))
		if e != nil || actual != want {
			return "", fmt.Errorf("recovery copy integrity mismatch: %s", name)
		}
	}
	if prompt, e := os.ReadFile(filepath.Join(dir, "prompt.txt")); e == nil {
		if err = atomicFile(filepath.Join(recovered, "prompt.txt"), prompt, 0600); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(e) {
		return "", e
	}
	before, err := zipChecksums(filepath.Join(recovered, "input.zip"))
	if err != nil {
		return "", err
	}
	after, err := zipChecksums(filepath.Join(recovered, "result.zip"))
	if err != nil {
		return "", err
	}
	originalID := job.ID
	job.ID, job.Created, job.Status = filepath.Base(recovered), time.Now().UTC().Format(time.RFC3339), "completed"
	job.Operation = "candidate-recovery"
	job.ReviewWarning = fmt.Sprintf("Recovered %s from failed delivery %s. Agentic review did not complete; inspect every change manually. No model call was made during recovery.", job.RecoveryCandidate, originalID)
	job.OutputSHA256 = job.RecoverySHA256
	job.Files = before
	job.Unchanged = maps.Equal(before, after)
	job.Error, job.RecoveryCandidate, job.RecoverySHA256 = "", "", ""
	job.InputTokens, job.OutputTokens, job.CachedTokens = 0, 0, 0
	job.ArchivePasses = nil
	job.ModelCalls = nil
	job.Budget = nil
	job.CacheWriteTokens = 0
	job.LangfuseStatus = ""
	if err = saveJob(recovered, job); err != nil {
		return "", err
	}
	success = true
	return recovered, nil
}
