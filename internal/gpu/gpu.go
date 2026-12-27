// Package gpu reads the accelerators placement can put models on: NVIDIA GPUs through nvidia-smi, AMD
// GPUs through sysfs, and the unified memory pool of an NVIDIA GB10, an AMD APU or Apple silicon.
//
// One vendor is listed per machine, so indices mean one thing: NVIDIA's are nvidia-smi's (PCI bus order;
// launches set CUDA_DEVICE_ORDER=PCI_BUS_ID so CUDA_VISIBLE_DEVICES means the same numbers), AMD's are
// HIP's (KFD topology order, which HIP_VISIBLE_DEVICES uses). Discrete GPUs win over a unified pool: an
// integrated GPU beside a discrete one is not where models go.
//
// The AMD, APU, GB10 and Apple memory rules are adapted from WS Model Proxy's node hardware detection
// (https://github.com/FlyCockpit/ws-model-proxy, apps/cli/src/host/hardware.rs; MIT, Copyright (c) 2026
// FlyCockpit LLC, by Christopher Kapic). See NOTICE.
package gpu

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Vendors.
const (
	VendorNVIDIA = "nvidia"
	VendorAMD    = "amd"
	VendorApple  = "apple"
)

// GPU is one device reading.
type GPU struct {
	Index       int     `json:"index"`
	UUID        string  `json:"uuid"`
	Name        string  `json:"name"`
	MemUsedMiB  int64   `json:"memory_used_mib"`
	MemTotalMiB int64   `json:"memory_total_mib"`
	UtilPct     int64   `json:"utilization_pct"`
	PowerW      float64 `json:"power_w"`
	Vendor      string  `json:"vendor"`
	// Unified is a GPU that shares system memory (GB10, an AMD APU, Apple silicon): MemTotalMiB is the
	// memory it can address and MemUsedMiB counts what other programs hold of it too.
	Unified bool `json:"unified,omitempty"`
	// Notes say how the memory figures were derived (unified pools, caps that limit them).
	Notes []string `json:"notes,omitempty"`

	pciSlot string // AMD: the PCI address, which matches drm-pdev in /proc/<pid>/fdinfo
}

// FreeMiB is total minus used.
func (g GPU) FreeMiB() int64 { return g.MemTotalMiB - g.MemUsedMiB }

// Available reports whether nvidia-smi is on PATH.
func Available() bool {
	_, err := exec.LookPath("nvidia-smi")
	return err == nil
}

func query(args ...string) ([][]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", append(args, "--format=csv,noheader,nounits")...).Output()
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l == "" {
			continue
		}
		f := strings.Split(l, ",")
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		rows = append(rows, f)
	}
	return rows, nil
}

func i64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// List reads the GPUs placement may use; nil when there are none. An nvidia-smi failure is returned only
// when nothing else was found (a machine with the tool but no working driver may still have AMD GPUs).
func List() ([]GPU, error) {
	s := gather()
	gs := assemble(s)
	if len(gs) == 0 && s.nvidiaErr != nil {
		return nil, s.nvidiaErr
	}
	return gs, nil
}

// nvidiaRows reads nvidia-smi; nil without the tool.
func nvidiaRows() ([]nvidiaRow, error) {
	if !Available() {
		return nil, nil
	}
	rows, err := query("--query-gpu=index,uuid,name,memory.used,memory.total,utilization.gpu,power.draw")
	if err != nil {
		return nil, err
	}
	var out []nvidiaRow
	for _, f := range rows {
		if len(f) != 7 {
			continue
		}
		out = append(out, parseNvidiaRow(f))
	}
	return out, nil
}

// parseNvidiaRow reads one nvidia-smi row. A memory total of exactly "[N/A]" marks a GPU without
// dedicated memory (GB10, Thor); an error text on a discrete card does not.
func parseNvidiaRow(f []string) nvidiaRow {
	p, _ := strconv.ParseFloat(f[6], 64) // "[N/A]" on some boards
	return nvidiaRow{GPU: GPU{Index: int(i64(f[0])), UUID: f[1], Name: f[2], MemUsedMiB: i64(f[3]),
		MemTotalMiB: i64(f[4]), UtilPct: i64(f[5]), PowerW: p, Vendor: VendorNVIDIA},
		totalNA: f[4] == "[N/A]"}
}
