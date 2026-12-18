//go:build linux

package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Linux Landlock ABI 3 (or newer) confines file writes and directory entry changes, including
// truncation and cross-directory rename, to the private session. The locked
// bootstrap thread execs a fresh Go runtime so every new thread inherits it.
const (
	landlockCreate      = 444
	landlockAdd         = 445
	landlockRestrict    = 446
	landlockWriteRights = uint64(1<<1 | 0x1ff<<4 | 1<<13 | 1<<14)
)

func restrictRetentionWrites(root string) error {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return errors.New("ZDR requires Linux amd64 or arm64")
	}
	abi, _, errno := syscall.Syscall(landlockCreate, 0, 0, 1)
	if errno != 0 || abi < 3 {
		return fmt.Errorf("ZDR requires Linux Landlock ABI 3+ (kernel 6.2+ with Landlock enabled); ABI=%d, syscall=%v", abi, errno)
	}
	rights := uint64(landlockWriteRights)
	fd, _, errno := syscall.Syscall(landlockCreate, uintptr(unsafe.Pointer(&rights)), 8, 0)
	if errno != 0 {
		return fmt.Errorf("ZDR create Landlock ruleset: %w", errno)
	}
	defer syscall.Close(int(fd))
	dir, err := syscall.Open(root, syscall.O_DIRECTORY|syscall.O_CLOEXEC|0x200000, 0) // O_PATH
	if err != nil {
		return err
	}
	defer syscall.Close(dir)
	attr := struct {
		Access  uint64
		Parent  int32
		Padding int32
	}{rights, int32(dir), 0}
	if _, _, errno = syscall.Syscall6(landlockAdd, fd, 1, uintptr(unsafe.Pointer(&attr)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("ZDR add Landlock rule: %w", errno)
	}
	if _, _, errno = syscall.Syscall6(syscall.SYS_PRCTL, 38, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("ZDR no-new-privileges: %w", errno)
	}
	if _, _, errno = syscall.Syscall(landlockRestrict, fd, 0, 0); errno != 0 {
		return fmt.Errorf("ZDR restrict writes: %w", errno)
	}
	return nil
}
func volatileDirectory(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("ZDR scratch must be an absolute tmpfs directory")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != filepath.Clean(path) {
		return errors.New("ZDR scratch must exist without symlinks")
	}
	var fs syscall.Statfs_t
	if err = syscall.Statfs(path, &fs); err != nil || fs.Type != 0x01021994 {
		return errors.New("ZDR scratch is not tmpfs; refusing disk fallback")
	}
	st, err := os.Stat(path)
	if err != nil || !st.IsDir() {
		return errors.New("ZDR scratch is not a directory")
	}
	return nil
}
func retentionNoSwap() bool {
	b, err := os.ReadFile("/proc/swaps")
	if err == nil && len(strings.Fields(string(b))) == 5 {
		return true
	} // header only
	b, err = os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "0::/") {
			continue
		}
		p := filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(line, "0::/"))
		for {
			if v, e := os.ReadFile(filepath.Join(p, "memory.swap.max")); e == nil && strings.TrimSpace(string(v)) == "0" {
				return true
			}
			if p == "/sys/fs/cgroup" {
				break
			}
			p = filepath.Dir(p)
		}
	}
	return false
}
func launchVolatileRetention(endpoint *url.URL) (handled bool, code int) {
	fail := func(err error) (bool, int) { fmt.Fprintln(os.Stderr, "Pipkin ZDR:", err); return true, 2 }
	if !retentionNoSwap() {
		return fail(errors.New("disable swap or use a cgroup with memory.swap.max=0"))
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{}); err != nil {
		return fail(err)
	}
	phase := os.Getenv("_PIPKIN_ZDR_PHASE")
	if phase != "" {
		root := os.Getenv("_PIPKIN_ZDR_SESSION")
		if err := volatileDirectory(root); err != nil {
			return fail(err)
		}
		st, err := os.Stat(root)
		if err != nil || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return fail(errors.New("invalid ZDR session ownership or permissions"))
		}
		if phase == "lock" {
			exe, err := os.Executable()
			if err != nil {
				return fail(err)
			}
			runtime.LockOSThread()
			if err = restrictRetentionWrites(root); err != nil {
				return fail(err)
			}
			_ = os.Setenv("_PIPKIN_ZDR_PHASE", "run")
			return fail(syscall.Exec(exe, os.Args, os.Environ()))
		}
		if phase != "run" {
			return fail(errors.New("invalid ZDR bootstrap state"))
		}
		// Verify inherited write confinement against an existing writable base
		// directory outside the session, not merely an environment marker.
		probe, err := os.CreateTemp(filepath.Dir(root), ".pipkin-zdr-probe-")
		if err == nil {
			probe.Close()
			os.Remove(probe.Name())
			return fail(errors.New("missing ZDR write confinement"))
		}
		if !errors.Is(err, syscall.EACCES) {
			return fail(errors.New("could not verify ZDR write confinement"))
		}
		_ = os.Unsetenv("_PIPKIN_ZDR_PHASE")
		_ = os.Unsetenv("_PIPKIN_ZDR_SESSION")
		// Exec resets dumpability, so disable it again before reading any
		// request data (also protects against piped core-dump handlers).
		if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, 4, 0, 0, 0, 0, 0); errno != 0 {
			return fail(errno)
		}
		activateRetention(root, endpoint)
		if os.Getenv("PIPKIN_PROVIDER") == "" {
			_ = os.Setenv("PIPKIN_PROVIDER", "vllm")
		}
		if os.Getenv("PIPKIN_BASE_URL") == "" {
			_ = os.Setenv("PIPKIN_BASE_URL", endpoint.String())
		}
		return false, 0
	}
	base := os.Getenv("PIPKIN_ZDR_TMPFS")
	if base == "" {
		base = "/dev/shm"
	}
	if err := volatileDirectory(base); err != nil {
		return fail(err)
	}
	ttl := 8 * time.Hour
	if raw := os.Getenv("PIPKIN_ZDR_SESSION_TTL"); raw != "" {
		var err error
		ttl, err = time.ParseDuration(raw)
		if err != nil || ttl < time.Minute || ttl > 24*time.Hour {
			return fail(errors.New("PIPKIN_ZDR_SESSION_TTL must be between 1m and 24h"))
		}
	}
	root, err := os.MkdirTemp(base, "pipkin-zdr-")
	if err != nil {
		return fail(err)
	}
	defer func() {
		if err := os.RemoveAll(root); err != nil {
			fmt.Fprintln(os.Stderr, "Pipkin ZDR cleanup failed; retire the private tmpfs session")
			code = 2
		}
	}()
	// No old history/configuration is imported. Deployment supplies inference
	// settings explicitly; existing user configuration remains undisturbed.
	for key, value := range map[string]string{
		"HOME": root, "XDG_CONFIG_HOME": filepath.Join(root, "config"), "XDG_DATA_HOME": filepath.Join(root, "data"),
		"XDG_CACHE_HOME": filepath.Join(root, "cache"), "TMPDIR": root, "TMP": root, "TEMP": root,
		"PIPKIN_CONFIG": filepath.Join(root, "config.json"), "PIPKIN_OUTPUT_DIR": filepath.Join(root, "outputs"),
		"_PIPKIN_ZDR_PHASE": "lock", "_PIPKIN_ZDR_SESSION": root,
		"GIT_OPTIONAL_LOCKS": "0", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_COUNT": "0",
	} {
		if err = os.Setenv(key, value); err != nil {
			return fail(err)
		}
	}
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_EXTERNAL_DIFF", "GIT_PAGER"} {
		_ = os.Unsetenv(key)
	}
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// Stop the worker if the supervisor is killed. A hard kill can still
	// leave volatile files until the enclosing tmpfs is destroyed.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err = cmd.Start(); err != nil {
		return fail(err)
	}
	timer := time.NewTimer(ttl)
	defer timer.Stop()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case <-timer.C:
			_ = cmd.Process.Kill()
			<-done
			fmt.Fprintln(os.Stderr, "Pipkin ZDR session expired")
			return true, 1
		case sig := <-signals:
			_ = cmd.Process.Signal(sig)
			// A running delivery may catch SIGTERM to cancel its request
			// without stopping the web server. Bound supervisor shutdown.
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
			return true, 1
		case err = <-done:
			if err == nil {
				return true, 0
			}
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				if n := exit.ExitCode(); n >= 0 {
					return true, n
				}
				return true, 1
			}
			return fail(err)
		}
	}
}
