package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type computeRecord struct {
	Name, Context, Namespace, Status, Updated, Profile, Serving string
	Nodes                                                       int    `json:"nodes"`
	Parallelism                                                 string `json:"parallelism"`
	GPUs                                                        int    `json:"gpus"`
	LocalRun                                                    string `json:"local_run"`
	S3Run                                                       string `json:"s3_run"`
}

func computeRecords(prefix string) []computeRecord {
	paths, _ := filepath.Glob(filepath.Join(labRegistryRoot(), "compute", prefix+"-*.json"))
	var result []computeRecord
	for _, p := range paths {
		var item computeRecord
		if labReadJSON(p, 65536, &item) == nil {
			result = append(result, item)
		}
		if len(result) >= 500 {
			break
		}
	}
	if prefix == "job" {
		sort.SliceStable(result, func(i, j int) bool { return result[i].Updated > result[j].Updated })
	}
	return result
}

// A dashboard selection only prefills forms; it never contacts a cluster.
func selectComputeJob(actions []labAction, records []computeRecord, profile, job string) (computeRecord, bool) {
	for _, record := range records {
		if record.Name != job || record.Profile == "" || record.Profile != profile {
			continue
		}
		for i := range actions {
			if !strings.HasPrefix(actions[i].Name, "compute-") || actions[i].Name == "compute-train" {
				continue
			}
			for j := range actions[i].Fields {
				f := &actions[i].Fields[j]
				switch f.Name {
				case "profile":
					f.Default = record.Profile
				case "name":
					if f.Label == "Existing remote job name" {
						f.Default = record.Name
					}
				case "run":
					if record.LocalRun != "" {
						f.Default = record.LocalRun
					}
				}
			}
		}
		return record, true
	}
	return computeRecord{}, false
}

func computeActions() []labAction {
	demo := labDemoDir()
	stamp := time.Now().UTC().Format("20060102-150405")
	profile := lf("profile", "Saved Kubernetes profile", "")
	profile.Choices = []labChoice{{"", "Choose a saved profile"}}
	for _, p := range computeRecords("profile") {
		profile.Choices = append(profile.Choices, labChoice{p.Name, p.Name + " — " + p.Context + " / " + p.Namespace})
	}
	name := lf("name", "Remote job name", "ticket-"+stamp)
	job := lf("name", "Existing remote job name", "")
	job.Help = "Use the name shown in Remote jobs. Select its matching profile. In the dashboard, Manage prefills both fields."
	run := filepath.Join(labRegistryRoot(), "runs", "container-"+stamp)
	fields := []labField{lf("demo-dir", "Input directory (schema.json, train.jsonl, holdout.jsonl)", demo), lf("model", "Base model", "Qwen/Qwen2.5-0.5B-Instruct"), lf("epochs", "Epochs", "2"), lf("rank", "LoRA rank", "4"), lf("max-length", "Sequence length", "512"), lf("gpus", "GPUs per node", "1"), opt("parallelism", "Parallelism (ddp or fsdp)", "ddp"), toggle("qlora", "Use 4-bit QLoRA (optional)")}
	actions := []labAction{
		{"compute-container-train", "Train in a local Docker container", append([]labField{lf("image", "Training container image", "pipkin-training:demo"), lf("output", "New local run directory", run)}, fields...)},
		{"compute-contexts", "List local kubeconfig contexts", nil},
		{"compute-save-profile", "Save a Kubernetes compute profile", []labField{lf("name", "New profile name", "gpu-cluster"), lf("cluster-context", "Exact kubeconfig context", ""), lf("cluster-namespace", "Approved namespace", "pipkin"), lf("train-image", "Published training image (tag or digest)", ""), lf("vllm-image", "Compatible vLLM image (tag or digest)", ""), opt("default-storage-class", "Storage class (blank uses cluster default)", ""), opt("kubeconfig-file", "Optional absolute kubeconfig path", ""), opt("s3-uri", "Optional S3 run root (s3://bucket/prefix)", ""), opt("s3-endpoint", "Optional S3-compatible endpoint URL (host)", ""), opt("s3-pod-endpoint", "Optional different endpoint URL inside cluster", ""), opt("s3-secret", "Existing namespace Secret containing AWS credential variables", ""), opt("node-selectors-json", "GPU node selector JSON object", ""), opt("tolerations-json", "GPU tolerations JSON array", ""), opt("image-pull-secret", "Existing private image pull Secret", "")}},
		{"compute-profiles", "List saved profiles", nil},
		{"compute-remove-profile", "Remove a saved profile (local record only)", []labField{lf("name", "Existing profile name", "")}},
		{"compute-doctor", "Check cluster permissions and infrastructure", []labField{profile}},
		{"compute-discover", "Discover cluster GPUs, storage and resources", []labField{profile}},
		{"compute-train", "Submit training to Kubernetes GPUs", append(append([]labField{profile, name}, fields...), opt("nodes", "Number of training nodes", "1"), opt("storage-class", "RWX storage class (required for multiple nodes)", ""), lf("storage", "Remote PVC capacity", "20Gi"), lf("deadline", "Job deadline in seconds", "7200"), lf("revision", "Base checkpoint revision", "main"))},
		{"compute-jobs", "List remote job records (offline)", nil},
		{"compute-status", "Refresh a remote job's status", []labField{profile, job}},
		{"compute-logs", "Read remote training logs", []labField{profile, job}},
		{"compute-fetch", "Retrieve a completed adapter", []labField{profile, job, lf("output", "New local run directory", filepath.Join(labRegistryRoot(), "runs", "remote-"+stamp)), toggle("from-s3", "Retrieve verified S3 backup instead of cluster PVC")}},
		{"compute-serve", "Deploy the trained adapter on the cluster", []labField{profile, job, lf("run", "Fetched training run directory", ""), lf("adapter", "Served adapter ID", "ticket-demo")}},
		{"compute-forward", "Forward remote inference to localhost", []labField{profile, job, lf("port", "Local port", "8000")}},
		{"compute-cancel", "Cancel remote training (keep artifacts)", []labField{profile, job}},
		{"compute-stop-serving", "Stop remote inference (keep artifacts)", []labField{profile, job}},
		{"compute-clean-rendezvous", "Delete rendezvous service after training finishes", []labField{profile, job}},
		{"compute-clean-inputs", "Delete staged namespace input Secret", []labField{profile, job}},
		{"compute-delete-storage", "Delete remote volume permanently", []labField{profile, job}},
	}
	for i := range actions {
		for j := range actions[i].Fields {
			f := &actions[i].Fields[j]
			switch f.Name {
			case "gpus":
				f.Help = "GPUs per node. DDP replicates the model; FSDP shards it. FSDP requires unquantized LoRA."
			case "nodes":
				f.Help = "Multiple nodes require distinct GPU hosts, NCCL networking and a ReadWriteMany volume."
			case "parallelism":
				f.Choices = []labChoice{{"ddp", "DDP — replicate model"}, {"fsdp", "FSDP — shard model"}}
				f.Help = "ddp: replicate model; fsdp: shard model, requires at least 2 GPUs and QLoRA off."
			case "rank", "epochs", "max-length", "qlora", "default-storage-class", "kubeconfig-file", "s3-uri", "s3-endpoint", "s3-pod-endpoint", "s3-secret", "node-selectors-json", "tolerations-json", "image-pull-secret", "storage", "deadline", "revision":
				f.Advanced = true
			}
		}
	}
	return actions
}
func computeGuidedArgs(action string, values func(string) string) ([]string, error) {
	for _, a := range computeActions() {
		if a.Name != action {
			continue
		}
		cmd := strings.TrimPrefix(action, "compute-")
		args := []string{"kube"}
		if p := strings.TrimSpace(values("profile")); p != "" {
			args = append(args, "--profile", p)
		}
		args = append(args, cmd)
		for _, f := range a.Fields {
			v := strings.TrimSpace(values(f.Name))
			if f.Flag {
				if v == "yes" {
					args = append(args, "--"+f.Name)
				}
				continue
			}
			if v == "" {
				if f.Optional {
					continue
				}
				return nil, fmt.Errorf("%s required", f.Label)
			}
			if f.Name != "profile" {
				args = append(args, "--"+f.Name, v)
			}
		}
		switch cmd {
		case "train", "container-train", "serve":
			args = append(args, "--confirm-submit")
		case "cancel", "stop-serving", "remove-profile", "clean-inputs", "delete-storage", "clean-rendezvous":
			args = append(args, "--confirm-delete")
		}
		return args, nil
	}
	return nil, fmt.Errorf("unknown compute operation")
}
func computeTUIJobs() {
	for _, j := range computeRecords("job") {
		fmt.Printf("%s — %s / %s — %s (%s) | profile: %s | serving: %s | local run: %s\n", j.Name, j.Context, j.Namespace, j.Status, j.Updated, j.Profile, j.Serving, j.LocalRun)
	}
}

func computeHelp(name string) [2]string {
	switch name {
	case "compute-container-train":
		return [2]string{"Use Docker and one or more local NVIDIA GPUs. Build the training image first; stop vLLM to release VRAM. Inputs stay on this machine except normal base-model downloads.", "A local run directory ready to register."}
	case "compute-save-profile":
		return [2]string{"Copy the exact context from kubectl config get-contexts. Use an administrator-approved namespace and compatible images. Saving does not contact the cluster.", "An immutable local profile; choose it explicitly for subsequent operations."}
	case "compute-train":
		return [2]string{"Submit a job on one or more GPU nodes. DDP replicates the model; FSDP shards it. Multi-node requires RWX storage and NCCL networking. This uploads the three files to your chosen cluster or S3 store. Review the profile and confirm. Resources may incur costs.", "A persistent remote job record; use status to monitor."}
	case "compute-contexts":
		return [2]string{"List contexts from the local kubeconfig, without connecting to the cluster.", "Exact context names for a new profile."}
	case "compute-forward":
		return [2]string{"Keep the command running to access the remote service locally. Prompts still travel to the remote cluster. In the web UI use Stop tunnel; in the terminal use a separate shell for inference and Ctrl+C to close the tunnel. Neither stops the deployment.", "A localhost endpoint for existing provider profiles."}
	case "compute-delete-storage":
		return [2]string{"Permanently request deletion of the remote PVC. Stop serving, finish training, and retrieve a verified copy first. Underlying storage reclaim policy controls physical deletion.", "PVC deletion requested; S3 copies are retained."}
	case "compute-clean-rendezvous":
		return [2]string{"Remove the private rendezvous service after a multi-node job has finished.", "Rendezvous service removed; artifacts retained."}
	case "compute-clean-inputs":
		return [2]string{"Delete only the per-run input Secret after training is finished. S3-staged runs have no per-run Secret; their objects are managed separately.", "Input Secret removed."}
	case "compute-cancel", "compute-stop-serving":
		return [2]string{"Explicitly stop the selected remote workload. Storage is retained and may still cost money.", "Remote GPU workload stopped."}
	case "compute-fetch":
		return [2]string{"Retrieve the completed run to a new local folder. Register it using Fine-tune and serve.", "Local adapter and training manifest."}
	case "compute-doctor", "compute-discover":
		return [2]string{"Check the explicitly selected cluster using your existing kubectl credentials. No resource creation.", "Permission, GPU and storage diagnostics."}
	case "compute-serve":
		return [2]string{"Deploy vLLM with the completed run's adapter. Uses one remote GPU until explicitly stopped.", "An internal cluster service; use Forward to connect."}
	default:
		return [2]string{"Inspect the selected local records or remote job. No automatic cluster polling.", "Status or logs in the command output."}
	}
}

func computeStage(name string) string {
	switch name {
	case "compute-container-train":
		return "Local container"
	case "compute-contexts", "compute-save-profile", "compute-profiles", "compute-remove-profile", "compute-doctor", "compute-discover":
		return "Connect a cluster"
	case "compute-train", "compute-jobs", "compute-status", "compute-logs", "compute-fetch":
		return "Train and retrieve"
	case "compute-serve", "compute-forward", "compute-cancel", "compute-stop-serving", "compute-clean-rendezvous", "compute-clean-inputs", "compute-delete-storage":
		return "Serve and clean up"
	}
	return ""
}
