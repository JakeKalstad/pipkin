package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Keep the virtualenv entry point intact: resolving its symlink would bypass it.
func labPython(training bool) (string, string, error) {
	keys := []string{"PIPKIN_MODEL_LAB_PYTHON", "PIPKIN_TRAIN_PYTHON"}
	if training {
		keys = []string{"PIPKIN_TRAIN_PYTHON"}
	}
	for _, key := range keys {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			p, err := exec.LookPath(value)
			if err != nil {
				return value, key, fmt.Errorf("%s: %w", key, err)
			}
			p, err = filepath.Abs(p)
			return p, key, err
		}
	}
	home, _ := os.UserHomeDir()
	dirs := []string{filepath.Join(home, ".config", "pipkin"), filepath.Dir(configPath())}
	// Only discover in the process launch directory, not an arbitrary web workspace.
	cwd, _ := os.Getwd()
	if cwd != "" {
		dirs = append([]string{cwd}, dirs...)
	}
	names := []string{".venv-model-lab-core", "model-lab-core-venv", ".venv-model-lab", "model-lab-venv"}
	if training {
		names = []string{".venv-model-lab", "model-lab-venv"}
	}
	for _, name := range names {
		for _, dir := range dirs {
			p := filepath.Join(dir, name, "bin", "python")
			if _, markerErr := os.Stat(filepath.Join(dir, name, "pyvenv.cfg")); markerErr != nil {
				continue
			}
			if _, err := exec.LookPath(p); err == nil {
				p, err = filepath.Abs(p)
				return p, "discovered virtual environment", err
			}
		}
	}
	p, err := exec.LookPath("python3")
	if err != nil {
		return "python3", "PATH", err
	}
	p, err = filepath.Abs(p)
	return p, "PATH", err
}

const labProbe = `import sys, json, importlib, importlib.util, importlib.metadata, contextlib
from pathlib import Path
mode=sys.argv[1]
result={'version':sys.version.split()[0], 'executable':sys.executable, 'isolated':sys.prefix!=sys.base_prefix, 'packages':{}, 'cuda':'not checked'}
cfg=Path(sys.prefix)/'pyvenv.cfg'
if result['isolated'] and cfg.is_file():
    for line in cfg.read_text().splitlines():
        key, _, value=line.partition('=')
        if key.strip().lower()=='include-system-site-packages' and value.strip().lower()=='true':
            result['error']='Virtual environment inherits system site packages; recreate it without --system-site-packages.'
for name in sys.argv[2:]:
    try:
        if mode=='import':
            with contextlib.redirect_stdout(sys.stderr):
                module=importlib.import_module(name)
                for symbol in {'transformers':['AutoModelForCausalLM','AutoTokenizer','BitsAndBytesConfig'], 'peft':['LoraConfig','prepare_model_for_kbit_training'], 'trl':['SFTConfig','SFTTrainer'], 'datasets':['Dataset']}.get(name,[]):
                    getattr(module,symbol)
        elif importlib.util.find_spec(name) is None:
            raise ModuleNotFoundError(name)
        result['packages'][name]=importlib.metadata.version(name)
    except Exception as e:
        result['packages'][name]='ERROR: '+type(e).__name__+': '+str(e)[:300]
if mode=='import' and 'torch' in sys.argv[2:] and not result['packages']['torch'].startswith('ERROR:'):
    try:
        import torch
        result['cuda']='available' if torch.cuda.is_available() else 'unavailable'
        result['gpu_count']=torch.cuda.device_count()
        result['nccl']=torch.distributed.is_nccl_available()
        if result['cuda']=='available' and 'bitsandbytes' in sys.argv[2:] and not result['packages']['bitsandbytes'].startswith('ERROR:'):
            try:
                import bitsandbytes as bnb
                dtype=torch.bfloat16 if torch.cuda.is_bf16_supported() else torch.float16
                x=torch.randn(128,device='cuda',dtype=dtype)
                q,state=bnb.functional.quantize_4bit(x,quant_type='nf4')
                y=bnb.functional.dequantize_4bit(q,state)
                torch.cuda.synchronize()
                if not torch.isfinite(y).all().item(): raise RuntimeError('nonfinite NF4 result')
                result['nf4']='passed'
            except Exception as e:
                result['packages']['bitsandbytes']='ERROR: CUDA NF4 smoke test failed: '+str(e)[:250]
    except Exception as e:
        result['cuda']='ERROR: '+str(e)[:300]
print(json.dumps(result))`

type labHealth struct {
	Path, Source, Version, Executable, CUDA, Error, Install string
	Tier                                                    string
	Isolated                                                bool
	NF4                                                     string `json:"nf4,omitempty"`
	GPUCount                                                int    `json:"gpu_count"`
	NCCL                                                    bool   `json:"nccl"`
	Packages                                                map[string]string
}

func (h labHealth) Ready() bool {
	if h.Error != "" {
		return false
	}
	for _, v := range h.Packages {
		if strings.HasPrefix(v, "ERROR:") {
			return false
		}
	}
	return true
}
func labPythonCmd(ctx context.Context, python string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, python, append([]string{"-I"}, args...)...)
	return cmd
}
func probeLab(ctx context.Context, training, full, imports bool, packages bool) labHealth {
	p, source, err := labPython(training)
	h := labHealth{Path: p, Source: source, Install: "make install-model-lab-core", Tier: "Core inference and validation"}
	if training {
		h.Install = "make install-model-lab"
		h.Tier = "Training (QLoRA)"
	}
	if err != nil {
		h.Error = err.Error()
		return h
	}
	mods := []string{}
	if packages {
		mods = append(mods, "jsonschema", "lark")
	}
	if training {
		mods = append(mods, "torch", "datasets", "transformers", "peft", "trl", "accelerate")
		if !full {
			mods = append(mods, "bitsandbytes")
		}
	}
	mode := "discover"
	timeout := 5 * time.Second
	if imports {
		mode = "import"
		if training {
			timeout = 90 * time.Second
		} else {
			timeout = 15 * time.Second
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := labPythonCmd(ctx, p, append([]string{"-c", labProbe, mode}, mods...)...).Output()
	if err != nil {
		h.Error = fmt.Sprintf("Python probe failed: %v", err)
		return h
	}
	if err = json.Unmarshal(out, &h); err != nil {
		h.Error = "Invalid Python health response: " + err.Error()
	}
	return h
}
func labNeedsCore(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if a == "--help" || a == "-h" {
			return false
		}
	}
	switch args[0] {
	case "list", "model-ids", "register", "serve-command", "active", "dataset-export", "promote":
		return false
	}
	return true
}
func labTraining(args []string) bool {
	return len(args) > 0 && args[0] == "train" && labNeedsCore(args)
}
func labFull(args []string) bool {
	for _, a := range args {
		if a == "--full-precision" {
			return true
		}
	}
	return false
}
func checkedLabCommand(ctx context.Context, args []string) (*exec.Cmd, error) {
	training := labTraining(args)
	h := probeLab(ctx, training, labFull(args), true, labNeedsCore(args))
	if !h.Ready() || (training && h.CUDA != "available") {
		return nil, fmt.Errorf("interpreter %s (%s): %s; packages: %v; CUDA: %s. Run %s and pipkin model-lab doctor; check explicit interpreter overrides", h.Path, h.Source, h.Error, h.Packages, h.CUDA, h.Install)
	}
	source := modelLabScript
	if training {
		source = "PIPKIN_EMBEDDED_SOURCE = " + strconv.Quote(modelLabScript) + "\n" + modelLabScript
	}
	return labPythonCmd(ctx, h.Path, append([]string{"-u", "-c", source}, args...)...), nil
}
func labDoctor(ctx context.Context, args []string, out io.Writer) error {
	strict, full := false, false
	for _, a := range args {
		switch a {
		case "--help", "-h":
			fmt.Fprintln(out, "Usage: pipkin model-lab doctor [--training] [--full-precision]\nExit nonzero if core is unavailable, or with --training if CUDA/training dependencies are unavailable.")
			return nil
		case "--training":
			strict = true
		case "--full-precision":
			full = true
		default:
			return errors.New("unknown doctor option: " + a)
		}
	}
	core := probeLab(ctx, false, false, true, true)
	training := probeLab(ctx, true, full, true, true)
	report := map[string]any{"core": core, "training": training, "core_ready": core.Ready(), "training_ready": training.Ready() && training.CUDA == "available"}
	b, _ := json.MarshalIndent(report, "", "  ")
	fmt.Fprintln(out, string(b))
	if !core.Ready() {
		return fmt.Errorf("core dependencies unavailable; %s", core.Install)
	}
	if strict && (!training.Ready() || training.CUDA != "available") {
		return fmt.Errorf("training unavailable; %s and verify CUDA", training.Install)
	}
	return nil
}
