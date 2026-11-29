package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type labChoice struct{ Value, Label string }
type labTask struct {
	labAction
	Help, Result    string
	Stage           string
	Basic, Advanced []labField
}
type labGroup struct {
	ID, Title, Help string
	Commands        []string
	Tasks           []labTask
}

var labGroups = []labGroup{
	{ID: "use", Title: "1. Try a model", Help: "Connect to a running inference server and ask for a structured answer. No GPU training dependencies needed.", Commands: []string{"model-ids", "infer"}},
	{ID: "data", Title: "2. Prepare examples", Help: "Define the output contract, check labelled examples and register a reusable dataset. Teacher generation is optional.", Commands: []string{"contract", "validate", "dataset", "dataset-export", "generate", "synthesize", "review-plan", "review", "merge", "export-reviewed"}},
	{ID: "train", Title: "3. Fine-tune and serve", Help: "Train a small adapter on a CUDA GPU, register it, then start vLLM using the generated command. Stop competing GPU processes before training.", Commands: []string{"train", "register", "serve-command"}},
	{ID: "evaluate", Title: "4. Evaluate and promote", Help: "Compare on untouched holdout examples. Promotion is optional and changes only a local registry pointer, not the serving process.", Commands: []string{"evaluate", "benchmark-promote", "promote", "active"}},
	{ID: "setup", Title: "Setup and diagnostics", Help: "Core dependencies are sufficient for validation and inference. Local training needs CUDA. Optional remote GPU compute: pipkin model-lab kube --help (see docs/kubernetes.md).", Commands: []string{"doctor", "list"}},
	{ID: "compute", Title: "Optional compute", Help: "Native training is still the default. Use a local Docker GPU or explicitly select a Kubernetes profile. Remote submissions transfer data and may incur charges. Cancelling the local command does not cancel a submitted cluster job.", Commands: []string{"compute-container-train", "compute-contexts", "compute-save-profile", "compute-profiles", "compute-remove-profile", "compute-doctor", "compute-discover", "compute-train", "compute-jobs", "compute-status", "compute-logs", "compute-fetch", "compute-serve", "compute-forward", "compute-cancel", "compute-stop-serving", "compute-clean-rendezvous", "compute-clean-inputs", "compute-delete-storage"}},
}
var labTaskHelp = map[string][2]string{
	"doctor":            {"Check both Python environments, installed packages and CUDA. The default exit code checks core readiness.", "A diagnostic JSON report and installation hints. Use --training for a strict training readiness check."},
	"list":              {"List saved contracts, datasets, adapters and active pointers.", "Registry IDs, not a list of deployed models."},
	"model-ids":         {"Ask an OpenAI-compatible server which models it is currently serving. Start vLLM first; this does not download or load a model.", "Copy an exact served ID into inference/evaluation. The browser remembers IDs for this server session."},
	"infer":             {"Send one prompt, enforce the selected contract when supported, and validate the response. Use text OR a file, never both. Inline text is passed as a process argument; use a file for private or long prompts.", "A validated answer in the job log, or an explicit error. This does not train anything."},
	"contract":          {"Save a JSON Schema that defines the required output shape. A contract is not training data.", "A new immutable registry entry and its contract hash."},
	"validate":          {"Check that each JSONL row has a prompt and an output matching the schema. Check label meaning yourself.", "Validation counts or an explanation of the invalid row."},
	"dataset":           {"Save examples you have personally checked. Each line contains prompt and output; system is optional.", "A versioned dataset entry. Export it before using it as a training file."},
	"dataset-export":    {"Materialize a registered dataset as ordinary files for training or reuse.", "A new directory containing schema.json and examples.jsonl."},
	"generate":          {"Give a teacher model an existing JSONL list of prompts to label. Review the generated answers before training.", "A candidate JSONL file, possibly partial on failure."},
	"synthesize":        {"Ask a teacher model to invent example prompts and answers from a task description and contract. Hosted endpoints may charge and receive your task.", "Candidate JSONL requiring human review."},
	"review-plan":       {"Make a checklist tied to the exact candidate file. Inspect the source rows and edit the decisions JSON in your editor.", "A decisions file with pending entries. Replace each with approve or reject."},
	"review":            {"Apply the completed decisions file to the original candidate dataset.", "A new JSONL containing only approved examples."},
	"merge":             {"Combine two reviewed datasets with the same schema. Conflicting labels fail; duplicates are removed.", "A new merged JSONL. For more than two files, repeat or use advanced CLI arguments."},
	"export-reviewed":   {"Turn a completed, fully approved and applied Pipkin delivery into a training example. Archived source text will be copied locally; inspect for secrets.", "A new JSONL record for the Pipkin edit contract."},
	"train":             {"Fine-tune an existing base model with LoRA/QLoRA. Use original weights, not AWQ. The small defaults are for short demonstrations, not production quality.", "A run directory with adapter, manifest, schema and frozen holdout. Register only after completion."},
	"register":          {"Give a completed training run a stable adapter ID. This does not copy weights or start inference.", "A registry record referencing the original run directory. Keep that directory intact."},
	"serve-command":     {"Build the shell command for serving the registered adapter alongside its base model. Run it manually in the vLLM environment after training.", "A command in the job log; it is not executed by Pipkin. Append the safe GPU flags from the Quickstart if needed."},
	"evaluate":          {"Score a served model against examples it never trained on. Start with constraints off to see learned behaviour; repeat with structured mode.", "A report of contract compliance and exact match. The model may produce valid but incorrect JSON."},
	"benchmark-promote": {"Evaluate base and adapter on the same frozen holdout and update the active pointer only if all gates pass. Not for the 12-example demo.", "Baseline and candidate reports and, if qualified, an active selection. No deployment occurs."},
	"promote":           {"Use existing comparable benchmark reports to apply the same quality gates without new model calls.", "An updated local active pointer on success; previous selection remains if gates fail."},
	"active":            {"Inspect the selected adapter for a contract hash (shown by contract registration or in the registry).", "Active model and its evaluation metadata, if any."},
}
var labFieldHelp = map[string]string{
	"schema": "JSON Schema file on this machine. Choose a registry contract or a bundled example.", "data": "JSONL file with one prompt/output record per line; not the dataset registry ID.", "data-second": "Another reviewed JSONL file using the same contract.", "name": "A registry ID, not a filesystem path. Use a new version for new artifacts.", "model": "Exact model ID. For inference/evaluation it must be served by the endpoint; for training use original model weights.", "base-url": "API base ending in /v1. Loopback may be a tunnel to remote compute; check the actual destination before sending.", "api-key-env": "Name of an exported environment variable, never the key itself.", "mode": "Structured enforces the schema at generation; off tests learned behaviour without decoder constraints.", "output": "A new path; existing artifacts are not overwritten. Parent directory must exist for file outputs.", "report": "A new JSON report path in an existing directory.", "run": "Directory produced by a successful training operation, containing manifest.json and adapter/.", "prompt-file": "A UTF-8 text file. Leave empty if typing the prompt below.", "prompt": "Optional inline prompt; visible to local process inspection. Leave empty when using a prompt file.", "holdout-data": "Independent evaluation JSONL. Leave empty to reserve a deterministic fraction of training examples.", "holdout": "Fraction reserved if no independent holdout file is supplied.", "rank": "Adapter capacity. Small ranks need less memory.", "epochs": "Passes over the training dataset. More is not always better.", "max-length": "Maximum training sequence tokens; long examples may be rejected.", "accumulation": "Number of steps accumulated before an update. Effective batch = GPUs × accumulation (one example per GPU).", "gpus": "Default 1. DDP replicates the model; FSDP shards it across GPUs. Choose unquantized LoRA with FSDP.", "parallelism": "ddp replicates the model; fsdp shards it. FSDP requires unquantized LoRA and at least two GPUs.", "revision": "Base checkpoint revision; use a pinned commit for reproducibility.", "max-model-len": "Serving context length, independent of training sequence length.", "min-examples": "Minimum independent holdout size; keep at least 30 for a real promotion.", "min-schema": "Required contract compliance from 0 to 1.", "min-exact": "Required exact match from 0 to 1.", "prompts": "JSONL rows containing prompt and optional system, without output labels.", "task-file": "Text file describing the task, policy and desired example diversity.", "decisions": "Checklist JSON with every row approved or rejected.", "baseline": "Saved evaluation report for the original base model.", "candidate": "Saved evaluation report for the trained adapter.", "job": "Absolute saved Pipkin delivery directory, not just its short ID.", "contract": "SHA-256 hash of the canonical contract, not its friendly registry name.", "max-tokens": "Maximum generated tokens per answer.", "count": "Number of synthetic candidate examples to request.", "batch-size": "Number of examples requested per teacher call.", "port": "Local vLLM HTTP port.",
}
var labAdvancedFields = map[string]bool{"revision": true, "holdout": true, "accumulation": true, "full-precision": true, "api-key-env": true, "max-tokens": true, "batch-size": true, "port": true, "max-model-len": true}

func validLabGroup(s string) string {
	for _, g := range labGroups {
		if s == g.ID {
			return s
		}
	}
	return ""
}
func validLabDemo(s string) string {
	if strings.HasPrefix(s, "ticket-demo-") && labRegistryName.MatchString(s) {
		return s
	}
	return ""
}
func labReturnURL(group, demo string, selection ...string) string {
	q := url.Values{}
	if g := validLabGroup(group); g != "" {
		q.Set("group", g)
	}
	if d := validLabDemo(demo); d != "" {
		q.Set("demo", d)
	}
	if len(selection) == 2 && labRegistryName.MatchString(selection[1]) {
		for _, kind := range []string{"contracts", "datasets", "models", "active"} {
			if selection[0] == kind {
				q.Set("kind", kind)
				q.Set("name", selection[1])
				break
			}
		}
	}
	if len(q) == 0 {
		return "/model-lab"
	}
	return "/model-lab?" + q.Encode()
}

// Discover bundled examples in the source checkout, even when launched from a subdirectory.
func labDemoDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		p := filepath.Join(dir, "examples", "model-lab", "ticket-demo")
		ok := true
		for _, n := range []string{"schema.json", "train.jsonl", "holdout.jsonl", "prompt.txt"} {
			if i, e := os.Stat(filepath.Join(p, n)); e != nil || !i.Mode().IsRegular() {
				ok = false
				break
			}
		}
		if ok {
			return p
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return ""
}
func labNewDemo() string {
	return "ticket-demo-" + time.Now().UTC().Format("20060102-150405.000000000")
}

// Use a consistent demo ID across stages; never choose it for a custom task.
func labGuidedActions(v labRegistryView, demo string) []labAction {
	actions := append(labActionsFor(v), computeActions()...)
	dir := labDemoDir()
	demo = validLabDemo(demo)
	stamp := time.Now().UTC().Format("20060102-150405.000000000")
	cwd, _ := os.Getwd()
	for i := range actions {
		a := &actions[i]
		for j := range a.Fields {
			f := &a.Fields[j]
			if strings.HasPrefix(a.Name, "compute-") {
				continue
			}
			f.Help = labFieldHelp[f.Name]
			f.Advanced = labAdvancedFields[f.Name]
			if f.Name == "output" && f.Default == "" {
				switch a.Name {
				case "train":
					f.Default = filepath.Join(v.Root, "runs", "run-"+stamp)
				case "dataset-export":
					f.Default = filepath.Join(v.Root, "exports", "dataset-"+stamp)
				case "benchmark-promote":
					f.Default = filepath.Join(v.Root, "benchmarks", "benchmark-"+stamp)
				case "review-plan":
					f.Default = filepath.Join(cwd, "decisions-"+stamp+".json")
				default:
					f.Default = filepath.Join(cwd, a.Name+"-"+stamp+".jsonl")
				}
			}
			if f.Name == "report" && f.Default == "" {
				f.Default = filepath.Join(cwd, "evaluation-"+stamp+".json")
			}
			if f.Name == "base-url" && v.ServedEndpoint != "" && (a.Name == "infer" || a.Name == "evaluate" || a.Name == "model-ids") {
				f.Default = v.ServedEndpoint
			}
			if f.Name == "model" && f.Default == "" && len(v.ServedModels) == 1 && (a.Name == "infer" || a.Name == "evaluate") {
				f.Default = v.ServedModels[0]
			}
			if f.Name == "mode" {
				f.Choices = []labChoice{{"structured", "Structured outputs (modern vLLM)"}, {"json_schema", "JSON Schema (response_format)"}, {"guided_json", "Legacy guided JSON"}, {"off", "Off — test learned behaviour"}}
			}
			if demo == "" || dir == "" || v.Selected.Name != "" {
				continue
			}
			run := filepath.Join(v.Root, "runs", demo)
			schema := filepath.Join(dir, "schema.json")
			train := filepath.Join(dir, "train.jsonl")
			holdout := filepath.Join(dir, "holdout.jsonl")
			switch f.Name {
			case "base-url":
				f.Default = "http://127.0.0.1:8000/v1"
			case "schema":
				if a.Name == "contract" || a.Name == "validate" || a.Name == "dataset" || a.Name == "train" || a.Name == "infer" || a.Name == "evaluate" {
					f.Default = schema
				}
			case "data":
				if a.Name == "validate" || a.Name == "dataset" || a.Name == "train" {
					f.Default = train
				}
				if a.Name == "evaluate" {
					f.Default = holdout
				}
			case "holdout-data":
				if a.Name == "train" {
					f.Default = holdout
				}
			case "model":
				if a.Name == "train" || a.Name == "infer" || a.Name == "evaluate" {
					f.Default = "Qwen/Qwen2.5-0.5B-Instruct"
					if a.Name != "train" {
						for _, e := range v.Entries {
							if e.Kind == "models" && e.Name == demo {
								f.Default = demo
								break
							}
						}
					}
				}
			case "name":
				if a.Name == "contract" || a.Name == "dataset" || a.Name == "dataset-export" || a.Name == "register" || a.Name == "serve-command" {
					f.Default = demo
				}
			case "run":
				if a.Name == "register" {
					f.Default = run
				}
			case "output":
				if a.Name == "train" {
					f.Default = run
				}
				if a.Name == "dataset-export" {
					f.Default = filepath.Join(v.Root, "exports", demo)
				}
			case "prompt":
				if a.Name == "infer" {
					if b, e := os.ReadFile(filepath.Join(dir, "prompt.txt")); e == nil {
						f.Default = strings.TrimSpace(string(b))
					}
				}
			case "report":
				if a.Name == "evaluate" {
					f.Default = filepath.Join(cwd, demo+"-evaluation-"+stamp+".json")
				}
			}
		}
	}
	return actions
}
func labGroupsFor(actions []labAction) []labGroup {
	out := append([]labGroup(nil), labGroups...)
	for i := range out {
		for _, name := range out[i].Commands {
			for _, a := range actions {
				if a.Name != name {
					continue
				}
				h := labTaskHelp[name]
				if strings.HasPrefix(name, "compute-") {
					h = computeHelp(name)
				}
				t := labTask{labAction: a, Help: h[0], Result: h[1]}
				if stage := computeStage(a.Name); stage != "" && (len(out[i].Tasks) == 0 || computeStage(out[i].Tasks[len(out[i].Tasks)-1].Name) != stage) {
					t.Stage = stage
				}
				for _, f := range a.Fields {
					if f.Advanced {
						t.Advanced = append(t.Advanced, f)
					} else {
						t.Basic = append(t.Basic, f)
					}
				}
				out[i].Tasks = append(out[i].Tasks, t)
			}
		}
	}
	return out
}

func labReadLine(r *bufio.Reader, prompt string) (string, error) {
	fmt.Print(prompt)
	s, e := r.ReadString('\n')
	return strings.TrimSpace(s), e
}
func labPick(r *bufio.Reader, n int) (int, error) {
	v, e := labReadLine(r, "Choose a number (Enter = back): ")
	if e != nil || v == "" {
		return -1, e
	}
	i, e := strconv.Atoi(v)
	if e != nil || i < 1 || i > n {
		return -2, nil
	}
	return i - 1, nil
}
func labSuggestions(v labRegistryView, f labField) []string {
	var list []string
	switch f.Name {
	case "schema":
		list = v.Schemas
	case "data", "data-second", "holdout-data":
		list = v.Data
	case "model":
		list = v.Models
	case "run":
		list = v.Runs
	case "base-url":
		list = v.Endpoints
	case "name":
		list = v.Names
	}
	result := []string{}
	seen := map[string]bool{}
	for _, item := range list {
		if item != "" && !seen[item] {
			result = append(result, item)
			seen[item] = true
		}
	}
	return result
}
func labAskFields(r *bufio.Reader, fields []labField, values map[string]string, registry labRegistryView) bool {
	for _, f := range fields {
		if f.Name == "prompt" && values["prompt-file"] != "" {
			continue
		}
		suggestions := labSuggestions(registry, f)
		for {
			fmt.Printf("\n%s\n  %s\n", f.Label, f.Help)
			if len(f.Choices) > 0 {
				for _, c := range f.Choices {
					fmt.Printf("  %s — %s\n", c.Value, c.Label)
				}
			}
			prompt := "Value"
			if f.Flag {
				prompt = "Type yes to enable (Enter = no)"
			} else if f.Default != "" {
				prompt += " [" + f.Default + "]"
			} else if f.Optional {
				prompt += " (optional)"
			}
			if len(suggestions) > 0 {
				prompt += "; /pick lists saved choices"
			}
			v, e := labReadLine(r, prompt+"; /back cancels, /clear leaves blank: ")
			if e != nil || v == "/back" {
				return false
			}
			if v == "/pick" && len(suggestions) > 0 {
				for i, item := range suggestions {
					fmt.Printf("%d. %s\n", i+1, item)
				}
				k, e := labPick(r, len(suggestions))
				if e != nil {
					return false
				}
				if k < 0 {
					continue
				}
				v = suggestions[k]
			}
			if v == "/clear" {
				v = ""
			} else if v == "" {
				v = f.Default
			}
			if v == "" && !f.Optional && !f.Flag {
				fmt.Println("This field is required.")
				continue
			}
			if f.Flag && v != "" && v != "yes" && v != "no" {
				fmt.Println("Type yes or no.")
				continue
			}
			if len(f.Choices) > 0 {
				ok := false
				for _, c := range f.Choices {
					if v == c.Value {
						ok = true
					}
				}
				if !ok {
					fmt.Println("Choose a listed value.")
					continue
				}
			}
			values[f.Name] = v
			break
		}
	}
	return true
}
func (a *App) modelLabTUI(reader *bufio.Reader, restore func()) {
	restore()
	defer func() { _, _ = stty("raw", "-echo"); fmt.Print("\x1b[?25l") }()
	demo := ""
	var servedModels []string
	servedEndpoint := ""
	kind, name := "", ""
	for {
		registry := labRegistrySnapshot(kind, name)
		registry.ServedModels = servedModels
		registry.ServedEndpoint = servedEndpoint
		registry.Models = append(registry.Models, servedModels...)
		if servedEndpoint != "" {
			registry.Endpoints = append(registry.Endpoints, servedEndpoint)
		}
		v := registry
		groups := labGroupsFor(labGuidedActions(v, demo))
		fmt.Print("\nPIPKIN / MODEL LAB\nChoose a goal. Core inference does not require training.\n")
		if demo != "" {
			fmt.Println("Demo preset:", demo)
		}
		if name != "" {
			fmt.Println("Selected registry entry:", kind, name)
		}
		for i, g := range groups {
			fmt.Printf("%d. %s\n   %s\n", i+1, g.Title, g.Help)
		}
		fmt.Printf("%d. Browse saved registry\n%d. Start a fresh ticket demo (fill example paths)\n%d. Clear preset / registry selection\n%d. Advanced CLI arguments\n", len(groups)+1, len(groups)+2, len(groups)+3, len(groups)+4)
		n, e := labPick(reader, len(groups)+4)
		if e != nil || n == -1 {
			return
		}
		if n == -2 {
			fmt.Println("Invalid choice.")
			continue
		}
		switch n {
		case len(groups):
			if len(v.Entries) == 0 {
				fmt.Println("No saved entries. Start with Prepare examples.")
				continue
			}
			for i, x := range v.Entries {
				fmt.Printf("%d. %s / %s — %s\n", i+1, x.Kind, x.Name, x.Description)
			}
			k, e := labPick(reader, len(v.Entries))
			if e != nil {
				return
			}
			if k >= 0 {
				kind, name = v.Entries[k].Kind, v.Entries[k].Name
				selected := labRegistrySnapshot(kind, name)
				fmt.Println(selected.Detail)
				fmt.Println("Matching forms are prefilled; select a task next.")
			}
			continue
		case len(groups) + 1:
			if labDemoDir() == "" {
				fmt.Println("Demo files not found. Launch Pipkin from its source checkout.")
				continue
			}
			demo = labNewDemo()
			kind, name = "", ""
			fmt.Println("Start with Try a model or Prepare examples. Train only after stopping vLLM. Demo holdout is too small for promotion.")
			continue
		case len(groups) + 2:
			demo, kind, name = "", "", ""
			continue
		case len(groups) + 3:
			raw, e := labReadLine(reader, "JSON argument array (Enter = back): ")
			if e != nil {
				return
			}
			if raw == "" {
				continue
			}
			args, e := labArgs(raw)
			if e == nil {
				e = runModelLab(args)
			}
			if e != nil {
				fmt.Println("Model Lab:", e)
			}
			continue
		}
		g := groups[n]
		if g.ID == "compute" {
			computeTUIJobs()
			stages := []string{"Local container", "Connect a cluster", "Train and retrieve", "Serve and clean up"}
			fmt.Println("Choose a compute workflow:")
			for i, s := range stages {
				fmt.Printf("%d. %s\n", i+1, s)
			}
			index, e := labPick(reader, len(stages))
			if e != nil {
				return
			}
			if index < 0 {
				continue
			}
			var tasks []labTask
			for _, t := range g.Tasks {
				if computeStage(t.Name) == stages[index] {
					tasks = append(tasks, t)
				}
			}
			g.Tasks = tasks
		}
		if g.ID == "data" {
			g.Tasks = append([]labTask{{labAction: labAction{Name: "contract-inline", Title: "Create schema from JSON", Fields: []labField{lf("name", "New contract ID", ""), lf("schema-json", "JSON Schema (one line)", "")}}, Help: "Paste a JSON Schema on one line. This registers an immutable contract.", Result: "New contract and canonical hash.", Basic: []labField{{Name: "name", Label: "New contract ID", Help: labFieldHelp["name"]}, {Name: "schema-json", Label: "JSON Schema (one line)", Help: "Paste a complete JSON Schema object, for example {\"type\":\"object\"}."}}}}, g.Tasks...)
		}
		fmt.Printf("\n%s\n%s\n", g.Title, g.Help)
		for i, t := range g.Tasks {
			fmt.Printf("%d. %s\n", i+1, t.Title)
		}
		k, e := labPick(reader, len(g.Tasks))
		if e != nil {
			return
		}
		if k < 0 {
			continue
		}
		t := g.Tasks[k]
		fmt.Printf("\n%s\n%s\nResult: %s\n", t.Title, t.Help, t.Result)
		values := map[string]string{}
		if !labAskFields(reader, t.Basic, values, v) {
			continue
		}
		for _, f := range t.Advanced {
			values[f.Name] = f.Default
		}
		if len(t.Advanced) > 0 {
			v, e := labReadLine(reader, "Change advanced settings? [no/yes]: ")
			if e != nil {
				return
			}
			if v == "yes" && !labAskFields(reader, t.Advanced, values, registry) {
				continue
			}
		}
		args, e := guidedLabArgs(t.Name, func(k string) string { return values[k] })
		if e != nil {
			fmt.Println("Model Lab:", e)
			continue
		}
		fmt.Println("Review:", t.Title)
		for _, f := range t.Fields {
			if val := values[f.Name]; val != "" {
				if f.Name == "prompt" {
					val = "(inline prompt)"
				}
				fmt.Printf("  %s: %s\n", f.Label, val)
			}
		}
		yes, e := labReadLine(reader, "Run this operation? [type yes]: ")
		if e != nil {
			return
		}
		if yes != "yes" {
			continue
		}
		if t.Name == "model-ids" {
			var b []byte
			cmd, err := checkedLabCommand(context.Background(), args)
			if err == nil {
				b, err = cmd.CombinedOutput()
			}
			fmt.Print(string(b))
			if err == nil {
				var result struct {
					Endpoint string   `json:"endpoint"`
					Models   []string `json:"models"`
				}
				if json.Unmarshal(b, &result) == nil {
					servedEndpoint = result.Endpoint
					servedModels = result.Models
				}
			}
			e = err
		} else {
			e = runModelLab(args)
		}
		if e != nil {
			fmt.Println("Model Lab:", e)
		} else {
			fmt.Println("Operation completed. Continue with the next stage or inspect the registry.")
		}
	}
}
