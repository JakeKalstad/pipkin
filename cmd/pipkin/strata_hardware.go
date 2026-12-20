package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type strataGPU struct {
	Name                                                 string
	TotalMiB, FreeMiB, UsedMiB, Utilization, Temperature *int64
}

type strataHardware struct {
	Observed                                  string
	CPUThreads                                int
	RAMTotalMiB, RAMAvailableMiB, DiskFreeMiB *int64
	DiskPath                                  string
	GPUs                                      []strataGPU
	Warning                                   string
}

func numericMetric(raw string) *int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

func readStrataHardware(ctx context.Context) strataHardware {
	h := strataHardware{Observed: time.Now().UTC().Format(time.RFC3339), CPUThreads: runtime.NumCPU()}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			n := numericMetric(f[1])
			if n == nil {
				continue
			}
			v := *n / 1024
			switch f[0] {
			case "MemTotal:":
				h.RAMTotalMiB = &v
			case "MemAvailable:":
				h.RAMAvailableMiB = &v
			}
		}
	}
	h.DiskPath, _ = os.UserHomeDir()
	if h.DiskPath != "" {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		if b, e := exec.CommandContext(probe, "df", "-Pk", h.DiskPath).Output(); e == nil {
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(lines) >= 2 {
				f := strings.Fields(lines[len(lines)-1])
				if len(f) >= 4 {
					if n := numericMetric(f[3]); n != nil {
						v := *n / 1024
						h.DiskFreeMiB = &v
					}
				}
			}
		}
		cancel()
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if b, e := exec.CommandContext(probe, "nvidia-smi", "--query-gpu=name,memory.total,memory.free,memory.used,utilization.gpu,temperature.gpu", "--format=csv,noheader,nounits").Output(); e == nil {
		r := csv.NewReader(strings.NewReader(string(b)))
		r.TrimLeadingSpace = true
		rows, e := r.ReadAll()
		if e == nil {
			for _, row := range rows {
				if len(row) == 6 && len(h.GPUs) < 16 {
					h.GPUs = append(h.GPUs, strataGPU{strings.TrimSpace(row[0]), numericMetric(row[1]), numericMetric(row[2]), numericMetric(row[3]), numericMetric(row[4]), numericMetric(row[5])})
				}
			}
		}
	}
	if len(h.GPUs) == 0 {
		h.Warning = "NVIDIA GPU sensors unavailable; use Strata's upstream planner for AMD, Intel, Apple or unreported hardware."
	}
	return h
}

type strataCandidate struct {
	Family, Model, Label, Note string
	RAMGiB, VRAMGiB, DiskGiB   int
}

// Conservative *screening* thresholds based on upstream MODELS.md. Disk values
// round upward, allowing working space/drafter. No claims of actual admission.
var strataCandidates = []strataCandidate{
	{"inkling-2-mini", "SQ-10", "Inkling compact", "Small hybrid option.", 16, 4, 16},
	{"inkling-2-mini", "SQ-15", "Inkling balanced", "Hybrid or larger GPU.", 24, 12, 24},
	{"inkling-2-mini", "SQ-20", "Inkling full", "24 GiB GPU tier.", 32, 24, 32},
	{"qwen36", "UD-Q4_K_XL", "Qwen 3.6 35B", "General-purpose 4-bit MoE.", 32, 6, 32},
	{"coder", "IQ1_M", "Qwen Coder", "Coding-focused, weaker outside code.", 32, 12, 75},
	{"qwen", "Q2_0", "Qwen Flash-Next Q2", "Larger MoE, lower precision.", 48, 6, 80},
	{"qwen", "IQ3_XXS", "Qwen Flash-Next IQ3", "Larger MoE, higher memory tier.", 64, 6, 90},
}

type strataRecommendation struct {
	strataCandidate
	Verdict, Reason string
	Eligible        bool
}

func strataRecommendations(h strataHardware) []strataRecommendation {
	var vram int64
	var gpuKnown bool
	for _, g := range h.GPUs {
		if g.TotalMiB != nil && g.FreeMiB != nil {
			gpuKnown = true
			if *g.FreeMiB > vram {
				vram = *g.FreeMiB
			}
		}
	}
	var out []strataRecommendation
	for _, c := range strataCandidates {
		r := strataRecommendation{strataCandidate: c, Verdict: "Needs upstream plan", Reason: "One or more hardware measurements are unavailable."}
		if h.RAMTotalMiB != nil && h.RAMAvailableMiB != nil && h.DiskFreeMiB != nil && gpuKnown {
			// Total RAM tier plus available RAM headroom to avoid treating occupied
			// memory as free. One GPU only; never sum unrelated devices.
			okRAM := *h.RAMTotalMiB >= int64(c.RAMGiB-1)*1024 && *h.RAMAvailableMiB >= int64(c.RAMGiB-6)*1024
			okGPU := vram >= int64(c.VRAMGiB)*1024-256
			okDisk := *h.DiskFreeMiB >= int64(c.DiskGiB)*1024
			if okRAM && okGPU && okDisk {
				r.Eligible = true
				r.Verdict = "Suggested to preview"
				r.Reason = "Passes conservative local screening; upstream plan still required."
			} else {
				var reasons []string
				if !okRAM {
					reasons = append(reasons, "RAM tier or free RAM")
				}
				if !okGPU {
					reasons = append(reasons, "free GPU memory")
				}
				if !okDisk {
					reasons = append(reasons, "home filesystem free space")
				}
				r.Verdict = "Below screening threshold"
				r.Reason = strings.Join(reasons, ", ") + ". Existing files or disk streaming may change the upstream plan."
			}
		}
		out = append(out, r)
	}
	return out
}

func formatMiB(n *int64) string {
	if n == nil {
		return "Unavailable"
	}
	return fmt.Sprintf("%.1f GiB", float64(*n)/1024)
}
func formatMetric(n *int64, suffix string) string {
	if n == nil {
		return "—"
	}
	return fmt.Sprintf("%d%s", *n, suffix)
}
func formatRate(n *float64) string {
	if n == nil || math.IsNaN(*n) || math.IsInf(*n, 0) || *n < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f", *n)
}
