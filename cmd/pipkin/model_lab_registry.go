package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var labRegistryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$`)

type labRegistryEntry struct{ Kind, Name, Path, Description, Schema, Model, Run, Data string }
type labRegistryView struct {
	Root                               string
	Entries                            []labRegistryEntry
	Schemas, Models, Runs, Names, Data []string
	Detail, Error, SchemaDraft         string
	Selected                           labRegistryEntry
	Endpoints, ServedModels            []string
	ServedEndpoint                     string
}

func labRegistryRoot() string {
	home, _ := os.UserHomeDir()
	root := os.Getenv("PIPKIN_MODEL_LAB_HOME")
	if root == "" {
		root = filepath.Join(home, "pipkin", "model-lab")
	}
	if strings.HasPrefix(root, "~/") {
		root = filepath.Join(home, root[2:])
	}
	root, _ = filepath.Abs(root)
	return root
}
func labReadJSON(path string, limit int64, dest any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return fmt.Errorf("not a regular JSON file within the %d-byte display limit", limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("registry file too large")
	}
	return json.Unmarshal(raw, dest)
}
func labRegistrySnapshot(kind, name string) labRegistryView {
	v := labRegistryView{Root: labRegistryRoot(), Schemas: []string{"examples/model-lab/schema.json", "examples/model-lab/pipkin-edits.schema.json", "examples/model-lab/text-choice.schema.json", "examples/model-lab/text-grammar.schema.json"}, Models: []string{"Qwen/Qwen3-0.6B", "active"}, Data: []string{"examples/model-lab/examples.jsonl"}}
	if dir := labDemoDir(); dir != "" {
		v.Schemas = append(v.Schemas, filepath.Join(dir, "schema.json"))
		v.Data = append(v.Data, filepath.Join(dir, "train.jsonl"), filepath.Join(dir, "holdout.jsonl"))
		v.Models = append(v.Models, "Qwen/Qwen2.5-0.5B-Instruct")
	}
	v.Endpoints = []string{"http://127.0.0.1:8000/v1"}
	cfg := loadConfig()
	if cfg.BaseURL != "" && cfg.Provider != "anthropic" {
		v.Endpoints = append(v.Endpoints, cfg.BaseURL)
	}
	if cfg.Model != "" {
		v.Models = append(v.Models, cfg.Model)
	}
	for _, p := range cfg.ProviderProfiles {
		if p.Model != "" {
			v.Models = append(v.Models, p.Model)
		}
		if p.BaseURL != "" && p.Provider != "anthropic" {
			v.Endpoints = append(v.Endpoints, p.BaseURL)
		}
	}
	for _, k := range []string{"contracts", "datasets", "models", "active"} {
		dir := filepath.Join(v.Root, k)
		if info, e := os.Lstat(dir); e != nil || !info.IsDir() {
			continue
		}
		files, e := os.ReadDir(dir)
		if e != nil {
			v.Error = e.Error()
			continue
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !labRegistryName.MatchString(f.Name()) {
				continue
			}
			if len(v.Entries) >= 500 {
				v.Error = "Showing first 500 registry entries."
				break
			}
			entry := labRegistryEntry{Kind: k, Name: f.Name(), Path: filepath.Join(dir, f.Name())}
			var doc map[string]any
			if k == "datasets" && (kind != k || name != entry.Name) {
				entry.Description = "Reviewed dataset; open to inspect or export to train"
				v.Names = append(v.Names, entry.Name)
				v.Entries = append(v.Entries, entry)
				continue
			}
			limit := int64(1 << 20)
			if k == "datasets" {
				limit = 32 << 20
			}
			err := labReadJSON(entry.Path, limit, &doc)
			if err != nil {
				entry.Description = err.Error()
			} else {
				switch k {
				case "contracts":
					entry.Description = "Output contract"
					entry.Schema = entry.Path
					v.Schemas = append(v.Schemas, entry.Path)
				case "datasets":
					rows, _ := doc["rows"].([]any)
					entry.Description = fmt.Sprintf("%d reviewed examples; export to train", len(rows))
				case "models":
					entry.Model = entry.Name
					entry.Run, _ = doc["run"].(string)
					entry.Description = "Registered adapter"
					if entry.Run != "" {
						var manifest map[string]any
						if e := labReadJSON(filepath.Join(entry.Run, "manifest.json"), 1<<20, &manifest); e == nil {
							entry.Description = fmt.Sprintf("Base: %v · rank %v · %v", manifest["base_model"], manifest["rank"], manifest["status"])
							if base, ok := manifest["base_model"].(string); ok {
								v.Models = append(v.Models, base)
							}
						}
						entry.Schema = filepath.Join(entry.Run, "schema.json")
						entry.Data = filepath.Join(entry.Run, "holdout.jsonl")
						v.Schemas = append(v.Schemas, entry.Schema)
						v.Data = append(v.Data, entry.Data)
						v.Runs = append(v.Runs, entry.Run)
					}
					v.Models = append(v.Models, entry.Model)
				case "active":
					entry.Model, _ = doc["model"].(string)
					entry.Description = "Active adapter: " + entry.Model
				}
			}
			v.Names = append(v.Names, entry.Name)
			v.Entries = append(v.Entries, entry)
			if kind == k && name == entry.Name {
				v.Selected = entry
				if err != nil {
					v.Error = err.Error()
				} else {
					if k == "datasets" {
						if rows, ok := doc["rows"].([]any); ok {
							doc["row_count"] = len(rows)
							doc["rows"] = rows[:min(5, len(rows))]
						}
					}
					if k == "models" && entry.Run != "" {
						var manifest any
						if labReadJSON(filepath.Join(entry.Run, "manifest.json"), 1<<20, &manifest) == nil {
							doc["manifest"] = manifest
						}
					}
					raw, _ := json.MarshalIndent(doc, "", "  ")
					if len(raw) > 65536 {
						v.Detail = string(raw[:65536]) + "\n… display truncated"
					} else {
						v.Detail = string(raw)
						if k == "contracts" {
							v.SchemaDraft = v.Detail
						}
					}
				}
			}
		}
	}
	if kind != "" && v.Detail == "" && v.Error == "" {
		v.Error = "Registry entry not found."
	}
	return v
}

// Only prefill fields whose meanings match the selected entry. New names and
// output paths remain empty so choosing a saved object cannot overwrite it.
func labActionsFor(v labRegistryView) []labAction {
	out := make([]labAction, len(labActions))
	for i, a := range labActions {
		out[i] = a
		out[i].Fields = append([]labField(nil), a.Fields...)
		e := v.Selected
		for j, f := range out[i].Fields {
			value := ""
			switch f.Name {
			case "schema":
				if a.Name != "contract" {
					value = e.Schema
				}
			case "model":
				if a.Name == "infer" || a.Name == "evaluate" {
					value = e.Model
				}
			case "data":
				if a.Name == "evaluate" {
					value = e.Data
				}
			case "contract":
				if e.Kind == "active" && a.Name == "active" {
					value = e.Name
				}
			case "run":
				if a.Name == "register" {
					value = e.Run
				}
			case "name":
				if (e.Kind == "datasets" && a.Name == "dataset-export") || (e.Kind == "models" && (a.Name == "serve-command" || a.Name == "benchmark-promote" || a.Name == "promote")) {
					value = e.Name
				}
			}
			if value != "" {
				out[i].Fields[j].Default = value
			}
		}
	}
	return out
}
