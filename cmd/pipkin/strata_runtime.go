package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const strataRuntimeHelp = `Usage: pipkin strata COMMAND [options]

  install    Run an explicitly reviewed, SHA-256-pinned Niko1221/Strata installer
  doctor     Inspect installed runtime and dependencies
  models     List installed models (no downloading)
  downloads  List upstream model download progress
  scan       Inspect existing model files without modifying them
  plan       Preview model setup, hardware choices and download requirements
  start      Download/tune/start a model and optionally connect a Pipkin profile
  status     Check a named launch
  stop       Stop a named launch (requires --confirm)
  monitor    Read a one-shot hardware and serving telemetry snapshot
  recommend  Screen model choices against observed hardware
  benchmark  Compare local Strata and vLLM inference with identical prompts

Run pipkin strata COMMAND --help for options.
Set PIPKIN_STRATA_BIN to an absolute trusted Terminal executable if needed.
`

// Delegate lifecycle to the Niko1221 Terminal rather than signaling arbitrary
// PIDs or duplicating its model downloader and hardware policy.
type strataRunner func(ctx context.Context, args []string, keyEnv string, stdout, stderr io.Writer) error

func strataExecutable() (string, error) {
	if p := strings.TrimSpace(os.Getenv("PIPKIN_STRATA_BIN")); p != "" {
		if !filepath.IsAbs(p) {
			return "", errors.New("PIPKIN_STRATA_BIN must be an absolute path")
		}
		return exec.LookPath(p)
	}
	if p, err := exec.LookPath("strata"); err == nil {
		return p, nil
	} else if errors.Is(err, exec.ErrDot) {
		return "", err
	}
	if home, err := os.UserHomeDir(); err == nil {
		if p, err := exec.LookPath(filepath.Join(home, ".local", "bin", "strata")); err == nil {
			return p, nil
		}
	}
	return "", errors.New("Niko1221/Strata Terminal not found; see pipkin strata install --help")
}

// Do not pass unrelated hosted-model credentials or Pipkin configuration to
// the runtime. Preserve ordinary platform, GPU, model hub and Strata settings.
func strataEnvironment(keyEnv string) []string {
	var env []string
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		allow := keyEnv != "" && key == keyEnv
		switch key {
		case "HOME", "USER", "LOGNAME", "PATH", "SHELL", "TERM", "LANG", "TMPDIR", "TMP", "TEMP", "NO_COLOR",
			"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR":
			allow = true
		}
		for _, prefix := range []string{"LC_", "XDG_", "CUDA_", "NVIDIA_", "HIP_", "ROCM_", "HSA_", "HF_", "HUGGINGFACE_", "STRATA_"} {
			if strings.HasPrefix(key, prefix) {
				allow = true
			}
		}
		if (key == "STRATA_API_KEY" || key == "STRATA_TELEMETRY_KEY") && key != keyEnv {
			allow = false
		}
		if allow {
			env = append(env, pair)
		}
	}
	return env
}

func executeStrata(ctx context.Context, args []string, keyEnv string, stdout, stderr io.Writer) error {
	binary, err := strataExecutable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = strataEnvironment(keyEnv)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("Strata Terminal failed: %w", err)
	}
	return nil
}

func runStrataRuntime(args []string, stdout, stderr io.Writer) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return strataRuntime(ctx, args, stdout, stderr, executeStrata)
}

func strataRuntime(ctx context.Context, args []string, stdout, stderr io.Writer, run strataRunner) error {
	if zdrActive() {
		return retentionBlocked()
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, strataRuntimeHelp)
		return nil
	}
	action := args[0]
	f := flag.NewFlagSet("strata "+action, flag.ContinueOnError)
	f.SetOutput(stdout)
	if action == "benchmark" {
		return runStrataBenchmark(ctx, args[1:], stdout)
	}
	if action == "recommend" {
		if len(args) > 1 {
			return errors.New("recommend accepts no arguments")
		}
		h := readStrataHardware(ctx)
		return json.NewEncoder(stdout).Encode(map[string]any{"hardware": h, "recommendations": strataRecommendations(h)})
	}
	if action == "install" {
		return strataInstall(ctx, f, args[1:], stdout, stderr)
	}
	var command []string
	var keyEnv string
	var timeout = 2 * time.Minute
	switch action {
	case "plan", "start":
		return strataLaunch(ctx, action, f, args[1:], stdout, stderr, run)
	case "doctor":
		command = []string{"doctor", "--output", "json"}
	case "models":
		command = []string{"models", "list", "--installed", "--output", "json"}
	case "downloads":
		command = []string{"downloads", "list", "--output", "json"}
	case "scan":
		path := f.String("path", "", "absolute path to existing model file or directory")
		verify := f.Bool("verify-sha", false, "verify all model-file hashes (may take a long time)")
		if err := f.Parse(args[1:]); err != nil {
			return flagHelp(err)
		}
		if f.NArg() != 0 || !filepath.IsAbs(*path) {
			return errors.New("scan requires --path with an absolute model path")
		}
		mode := "size"
		if *verify {
			mode = "sha"
			timeout = 2 * time.Hour
		}
		command = []string{"scan", *path, "--verify", mode, "--output", "json"}
	case "status", "stop":
		name := f.String("name", "strata-local", "Pipkin launch name")
		var confirm *bool
		if action == "stop" {
			confirm = f.Bool("confirm", false, "stop this launch and interrupt its running requests")
		}
		if err := f.Parse(args[1:]); err != nil {
			return flagHelp(err)
		}
		if f.NArg() != 0 || !validStrataLaunchName(*name) {
			return errors.New("invalid launch name")
		}
		if confirm != nil && !*confirm {
			return errors.New("stop requires --confirm")
		}
		command = []string{"launch", "--" + action, "--preset", strataPreset(*name), "--output", "json"}
	case "monitor":
		port := f.Int("port", 8080, "local Strata HTTP port")
		key := f.String("key-env", "", "credential environment variable (telemetry or inference key)")
		if err := f.Parse(args[1:]); err != nil {
			return flagHelp(err)
		}
		if f.NArg() != 0 || !validStrataPort(*port) || !validStrataKey(*key) {
			return errors.New("invalid port or missing credential environment variable")
		}
		command = []string{"monitor", "--url", strataRootURL(*port), "--once", "--json"}
		if *key != "" {
			command = append(command, "--credential-env", *key)
			keyEnv = *key
		}
	default:
		return fmt.Errorf("unknown Strata command %q; run pipkin strata --help", action)
	}
	if !f.Parsed() {
		if err := f.Parse(args[1:]); err != nil {
			return flagHelp(err)
		}
		if f.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return run(ctx, command, keyEnv, stdout, stderr)
}

func flagHelp(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func validStrataLaunchName(name string) bool {
	return len(name) <= 64 && validRemoteID(name)
}
func strataPreset(name string) string { return "pipkin-" + name }
func validStrataPort(port int) bool   { return port >= 1024 && port <= 65535 }
func strataRootURL(port int) string {
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}
func validStrataKey(name string) bool {
	return name == "" || validEnvKey(name) && os.Getenv(name) != ""
}

func strataLaunch(ctx context.Context, action string, f *flag.FlagSet, args []string, stdout, stderr io.Writer, run strataRunner) error {
	name := f.String("name", "strata-local", "Pipkin provider/launch name")
	family := f.String("family", "", "Strata model family (e.g. qwen)")
	model := f.String("model", "", "Strata model variant (e.g. q2_0)")
	modelPath := f.String("model-path", "", "absolute path to existing model files")
	preset := f.String("preset", "", "existing upstream launch preset")
	dataDir := f.String("data-dir", "", "absolute directory for new downloads")
	contextTokens := f.Int("context", 8192, "runtime context in tokens")
	parallel := f.Int("parallel", 1, "concurrent requests")
	port := f.Int("port", 8080, "local HTTP port")
	gpu := f.String("gpu", "", "upstream GPU selection (optional)")
	vision := f.String("vision", "off", "picture input: off, on, gpu or cpu")
	keyEnv := f.String("key-env", "", "environment variable containing an optional local API key")
	apiModel := f.String("api-model", "", "exact API model ID if the server advertises several")
	contextBytes := f.Int("context-bytes", 16000, "Pipkin text context ceiling in bytes")
	outputTokens := f.Int("output-tokens", 2048, "Pipkin maximum generated tokens")
	noConnect := f.Bool("no-connect", false, "start only; do not create or verify a Pipkin provider profile")
	confirm := f.Bool("confirm-download", false, "authorize model downloads, tuning and server launch")
	if err := f.Parse(args); err != nil {
		return flagHelp(err)
	}
	choices := 0
	for _, s := range []string{*model, *modelPath, *preset} {
		if s != "" {
			choices++
		}
	}
	if f.NArg() != 0 || choices != 1 || (*family != "" && *model == "") || !validStrataLaunchName(*name) ||
		(*model != "" && !validCatalogModelID(*model)) || (*family != "" && !validRemoteID(*family)) ||
		(*preset != "" && !validCatalogModelID(*preset)) || (*modelPath != "" && !filepath.IsAbs(*modelPath)) ||
		(*dataDir != "" && !filepath.IsAbs(*dataDir)) || !validStrataPort(*port) || !validStrataKey(*keyEnv) ||
		*contextTokens < 1024 || *contextTokens > 1<<20 || *parallel < 1 || *parallel > 64 ||
		*contextBytes <= 0 || *contextBytes > 1<<28 || *outputTokens <= 0 || *outputTokens >= *contextTokens ||
		(*apiModel != "" && !validCatalogModelID(*apiModel)) ||
		(*vision != "off" && *vision != "on" && *vision != "gpu" && *vision != "cpu") {
		return errors.New("invalid launch options: choose one of --model, --model-path or --preset; check paths, context, limits and credentials")
	}
	if *gpu != "" {
		for _, id := range strings.Split(*gpu, ",") {
			if n, e := strconv.Atoi(id); e != nil || n < 0 || n > 255 {
				return errors.New("--gpu must be a comma-separated list of device indices")
			}
		}
	}
	if action == "start" && !*confirm {
		return errors.New("run pipkin strata plan first; start requires --confirm-download")
	}
	command := []string{"launch", "--access", "local", "--port", strconv.Itoa(*port), "--context", strconv.Itoa(*contextTokens),
		"--parallel", strconv.Itoa(*parallel), "--vision", *vision, "--yes", "--no-tui"}
	for _, v := range [][2]string{{"--family", *family}, {"--model", *model}, {"--model-path", *modelPath},
		{"--preset", *preset}, {"--data-dir", *dataDir}, {"--gpu", *gpu}} {
		if v[1] != "" {
			command = append(command, v[0]+"="+v[1])
		}
	}
	if *keyEnv == "" {
		command = append(command, "--no-api-key")
	} else {
		command = append(command, "--api-key-env", *keyEnv)
	}
	plan := func() error {
		planCommand := append(append([]string(nil), command...), "--plan", "--output", "json")
		planCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		return run(planCtx, planCommand, *keyEnv, stdout, stderr)
	}
	if action == "plan" {
		return plan()
	}
	base := strataRootURL(*port) + "/v1"
	if !*noConnect {
		// Reject an incompatible pre-existing profile before a potentially huge
		// download. Reuse an existing matching one on repeated starts.
		if _, err := existingStrataProfile(*name, base, *keyEnv, *apiModel); err != nil {
			return err
		}
	}
	// Run the upstream preflight against identical model and hardware settings
	// before starting; exit on failure rather than attempting a download/load.
	if err := plan(); err != nil {
		return fmt.Errorf("Strata launch plan failed; nothing started: %w", err)
	}
	// Never request --restart or --move-data: upstream refuses incompatible live
	// launches; the operator must stop them explicitly.
	command = append(command, "--save-preset", strataPreset(*name))
	ctx, cancel := context.WithTimeout(ctx, 8*time.Hour)
	defer cancel()
	if err := run(ctx, command, *keyEnv, stdout, stderr); err != nil {
		return fmt.Errorf("launch did not complete; inspect pipkin strata status --name %s: %w", *name, err)
	}
	if *noConnect {
		return nil
	}
	if err := connectRunningStrata(ctx, *name, base, *keyEnv, *apiModel, *contextBytes, *outputTokens, stdout); err != nil {
		return fmt.Errorf("Strata launch completed but profile connection failed (server may still be running); retry pipkin models connect-strata: %w", err)
	}
	return nil
}

func existingStrataProfile(name, base, keyEnv, model string) (*ProviderProfile, error) {
	raw, err := readProfileConfig(configPath())
	if err != nil {
		return nil, err
	}
	var settings profileSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, err
	}
	p, ok := settings.ProviderProfiles[name]
	if !ok {
		return nil, nil
	}
	route, err := consoleProfileRoute(p)
	if err != nil || route.Provider != "strata" || strings.TrimRight(route.BaseURL, "/") != base || route.APIKeyEnv != keyEnv || (model != "" && p.Model != model) {
		return nil, fmt.Errorf("profile %q exists with a different route; choose another --name or --no-connect", name)
	}
	return &p, nil
}

func connectRunningStrata(ctx context.Context, name, base, keyEnv, model string, contextBytes, outputTokens int, w io.Writer) error {
	existing, err := existingStrataProfile(name, base, keyEnv, model)
	if err != nil {
		return err
	}
	if existing != nil {
		model = existing.Model
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cfg := Config{Provider: "strata", BaseURL: base, APIKeyEnv: keyEnv}
	// Upstream launch owns readiness, but verify the exact API/model before
	// persisting a profile. Use a direct loopback client, never an HTTP proxy.
	client := *providerHTTP
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client.Transport = transport
	models, err := discoverModels(ctx, cfg, &client)
	if err != nil {
		return err
	}
	if model == "" {
		if len(models) != 1 {
			return fmt.Errorf("server advertised %d model IDs; specify --api-model", len(models))
		}
		model = models[0].ID
	}
	for _, m := range models {
		if m.ID != model {
			continue
		}
		if existing != nil {
			fmt.Fprintf(w, "Verified existing Strata profile %q (saved limits unchanged).\n", name)
			return nil
		}
		p := ProviderProfile{Provider: "strata", BaseURL: base, APIKeyEnv: keyEnv, Model: model, MaxContextBytes: contextBytes, MaxOutputTokens: outputTokens}
		if m.MaxOutput > 0 {
			p.MaxOutputTokens = min(p.MaxOutputTokens, m.MaxOutput)
		}
		if err := addNamedProviderProfile(name, p); err != nil {
			return err
		}
		fmt.Fprintf(w, "Created Strata profile %q. Use pipkin --provider-profile %s --web .\n", name, name)
		return nil
	}
	return fmt.Errorf("model %q was not advertised by Strata", model)
}

func strataInstall(ctx context.Context, f *flag.FlagSet, args []string, stdout, stderr io.Writer) error {
	script := f.String("script", "", "path to the reviewed official install.sh")
	digest := f.String("sha256", "", "expected SHA-256 of the reviewed installer")
	confirm := f.Bool("confirm", false, "execute the reviewed script as the current user")
	if err := f.Parse(args); err != nil {
		return flagHelp(err)
	}
	if f.NArg() != 0 || *script == "" || !*confirm {
		return errors.New("download and review https://github.com/Niko1221/Strata/releases/latest/download/install.sh, then supply --script, --sha256 and --confirm")
	}
	expected, err := hex.DecodeString(*digest)
	if err != nil || len(expected) != sha256.Size {
		return errors.New("expected a 64-digit SHA-256")
	}
	// Read once, verify and execute those exact bytes in a private temporary
	// directory, avoiding an installer path substitution between check and use.
	info, err := os.Stat(*script)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("installer must be a regular file")
	}
	file, err := os.Open(*script)
	if err != nil {
		return err
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		file.Close()
		return errors.New("installer changed before it could be opened")
	}
	data, err := readLimited(file, 2<<20)
	file.Close()
	if err != nil {
		return err
	}
	actual := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(actual[:]), *digest) {
		return errors.New("installer SHA-256 does not match; nothing executed")
	}
	if os.Geteuid() == 0 {
		return errors.New("run the Strata installer as your ordinary user, not root")
	}
	dir, err := os.MkdirTemp("", "pipkin-strata-install-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", path)
	cmd.Env = strataEnvironment("")
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Strata installer failed: %w", err)
	}
	fmt.Fprintln(stdout, "Installer completed. Run pipkin strata doctor to check the Terminal installation.")
	return nil
}

// Model Lab intentionally exposes only explicitly requested read-only diagnostics.
// Raw advanced Model Lab commands cannot invoke this adapter, install or launch.
func guidedStrataDiagnostics(action string, values func(string) string) ([]string, error) {
	switch action {
	case "strata-doctor", "strata-models", "strata-downloads":
		return []string{"strata", strings.TrimPrefix(action, "strata-")}, nil
	case "strata-monitor":
		port, err := strconv.Atoi(strings.TrimSpace(values("port")))
		key := strings.TrimSpace(values("key-env"))
		if err != nil || !validStrataPort(port) || !validStrataKey(key) {
			return nil, errors.New("invalid local Strata port or missing credential environment variable")
		}
		args := []string{"strata", "monitor", "--port", strconv.Itoa(port)}
		if key != "" {
			args = append(args, "--key-env", key)
		}
		return args, nil
	default:
		return nil, errors.New("unknown Strata diagnostic")
	}
}
