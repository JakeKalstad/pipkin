package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed model_lab.py
var modelLabScript string

type outputSchemaKey struct{}

var editOutputSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["changes"],"properties":{"changes":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["path","content","delete"],"properties":{"path":{"type":"string"},"content":{"type":"string"},"delete":{"type":"boolean"}}}}}}`)

func applyLocalOutputSchema(ctx context.Context, cfg Config, payload map[string]any) error {
	if cfg.Provider != "vllm" {
		return nil
	}
	schema, ok := ctx.Value(outputSchemaKey{}).(json.RawMessage)
	if !ok {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PIPKIN_VLLM_SCHEMA_MODE"))) {
	case "", "json_schema":
		payload["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "pipkin_output", "schema": schema, "strict": true}}
	case "structured":
		payload["structured_outputs"] = map[string]any{"json": schema}
	case "guided_json":
		payload["guided_json"] = schema
	case "off":
	default:
		return fmt.Errorf("PIPKIN_VLLM_SCHEMA_MODE must be json_schema, structured, guided_json or off")
	}
	return nil
}

func runModelLab(args []string) error {
	if len(args) > 0 && args[0] == "kube" {
		return runModelLabKube(args[1:])
	}
	if len(args) > 0 && args[0] == "export-reviewed" {
		if len(args) != 6 || args[1] != "--job" || args[3] != "--output" || args[5] != "--confirm-export" {
			return fmt.Errorf("usage: model-lab export-reviewed --job DIR --output FILE --confirm-export")
		}
		return exportReviewedExample(args[2], args[4])
	}
	if len(args) > 0 && args[0] == "doctor" {
		return labDoctor(context.Background(), args[1:], os.Stdout)
	}
	cmd, err := checkedLabCommand(context.Background(), args)
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// Active routing is opt-in and only applies to the built-in file edit contract.
// vLLM must already be serving the selected model ID; no deployment is attempted.
func activeEditModel(cfg Config) (Config, error) {
	if cfg.explicitStageModel || cfg.Provider != "vllm" || os.Getenv("PIPKIN_MODEL_LAB_USE_ACTIVE_EDITS") != "1" {
		return cfg, nil
	}
	var schema any
	if err := json.Unmarshal(editOutputSchema, &schema); err != nil {
		return cfg, err
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return cfg, err
	}
	sum := sha256.Sum256(raw)
	key := hex.EncodeToString(sum[:])
	root := os.Getenv("PIPKIN_MODEL_LAB_HOME")
	if root == "" {
		home, e := os.UserHomeDir()
		if e != nil {
			return cfg, e
		}
		root = filepath.Join(home, "pipkin", "model-lab")
	}
	if strings.HasPrefix(root, "~/") {
		home, e := os.UserHomeDir()
		if e != nil {
			return cfg, e
		}
		root = filepath.Join(home, root[2:])
	}
	b, err := os.ReadFile(filepath.Join(root, "active", key))
	if err != nil {
		return cfg, fmt.Errorf("active edit model unavailable: %w", err)
	}
	var entry struct {
		Model     string `json:"model"`
		Candidate struct {
			Contract string `json:"contract_sha256"`
			Model    string `json:"model"`
		} `json:"candidate"`
	}
	if err = json.Unmarshal(b, &entry); err != nil {
		return cfg, err
	}
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$`).MatchString(entry.Model) || entry.Candidate.Contract != key || entry.Candidate.Model != entry.Model {
		return cfg, fmt.Errorf("invalid active edit registry entry")
	}
	cfg.Model = entry.Model
	return cfg, nil
}
