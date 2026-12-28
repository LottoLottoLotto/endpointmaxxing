package gpu

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/proc"
)

// Usage is the GPU memory processes hold; Of sums it for a set of processes.
type Usage struct {
	byPID map[int]map[int]int64 // NVIDIA: pid -> GPU index -> MiB, from nvidia-smi
	amd   map[string]amdSlot    // AMD: PCI slot -> GPU, read per process from /proc/<pid>/fdinfo
	// rssGPU is a unified pool whose processes are measured by their resident memory (Apple silicon, and a
	// GB10 when nvidia-smi does not report per-process memory); -1 when none.
	rssGPU int
}

type amdSlot struct {
	index   int
	unified bool
}

// ProcessUsage prepares per-process readings for gpus (from List).
func ProcessUsage(gpus []GPU) (Usage, error) {
	u := Usage{rssGPU: -1}
	for _, g := range gpus {
		switch {
		case g.Vendor == VendorAMD:
			if u.amd == nil {
				u.amd = map[string]amdSlot{}
			}
			u.amd[g.pciSlot] = amdSlot{index: g.Index, unified: g.Unified}
		case g.Unified:
			u.rssGPU = g.Index
		}
	}
	hasNVIDIA := false
	for _, g := range gpus {
		if g.Vendor == VendorNVIDIA {
			hasNVIDIA = true
			break
		}
	}
	if !hasNVIDIA || !Available() {
		return u, nil
	}
	rows, err := query("--query-compute-apps=pid,gpu_uuid,used_memory")
	if err != nil {
		return u, err
	}
	idx := map[string]int{}
	for _, g := range gpus {
		idx[g.UUID] = g.Index
	}
	u.byPID = map[int]map[int]int64{}
	for _, f := range rows {
		if len(f) != 3 {
			continue
		}
		mem, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			continue // "[N/A]" on a unified GPU: measured by RSS instead
		}
		pid := int(i64(f[0]))
		if u.byPID[pid] == nil {
			u.byPID[pid] = map[int]int64{}
		}
		u.byPID[pid][idx[f[1]]] += mem
	}
	return u, nil
}

// Of sums the memory of pids per GPU index.
func (u Usage) Of(pids []int) map[int]int64 {
	out := map[int]int64{}
	for _, p := range pids {
		if held, ok := u.byPID[p]; ok {
			for g, m := range held {
				out[g] += m
			}
			continue
		}
		if len(u.amd) > 0 {
			for slot, m := range amdProcess(fmt.Sprintf("/proc/%d/fdinfo", p)) {
				if s, ok := u.amd[slot]; ok {
					if s.unified {
						out[s.index] += (m.vram + m.gtt) / mib
					} else {
						out[s.index] += m.vram / mib
					}
				}
			}
			continue
		}
		if u.rssGPU >= 0 {
			if m := proc.RSSMiB([]int{p}); m > 0 {
				out[u.rssGPU] += m
			}
		}
	}
	for g, m := range out {
		if m <= 0 {
			delete(out, g)
		}
	}
	return out
}

// amdMem is one process's memory on one amdgpu device, in bytes.
type amdMem struct{ vram, gtt int64 }

// amdProcess reads a process's amdgpu memory per PCI slot from its DRM fdinfo. A DRM client open on several
// descriptors (dup, fork) is counted once.
func amdProcess(dir string) map[string]amdMem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := map[string]amdMem{}
	seen := map[string]bool{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil || !strings.Contains(string(data), "drm-driver:") {
			continue
		}
		c, ok := parseFdinfo(string(data))
		if !ok {
			continue
		}
		key := c.pdev + "/" + c.client
		if seen[key] {
			continue
		}
		seen[key] = true
		m := out[c.pdev]
		m.vram += c.vram
		m.gtt += c.gtt
		out[c.pdev] = m
	}
	return out
}

type drmClient struct {
	pdev, client string
	vram, gtt    int64
}

// parseFdinfo reads one amdgpu DRM fdinfo file. Resident sizes (drm-resident-*) are used where the kernel
// reports them, else the older drm-memory-* keys, which mean the same.
func parseFdinfo(text string) (drmClient, bool) {
	var c drmClient
	var driver string
	sizes := map[string]int64{}
	for _, l := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k = strings.TrimSpace(k); k {
		case "drm-driver":
			driver = v
		case "drm-pdev":
			c.pdev = strings.ToLower(v)
		case "drm-client-id":
			c.client = v
		default:
			if strings.HasPrefix(k, "drm-resident-") || strings.HasPrefix(k, "drm-memory-") {
				sizes[k] = parseSize(v)
			}
		}
	}
	if driver != "amdgpu" || c.pdev == "" {
		return c, false
	}
	pick := func(region string) int64 {
		if v, ok := sizes["drm-resident-"+region]; ok {
			return v
		}
		return sizes["drm-memory-"+region]
	}
	c.vram, c.gtt = pick("vram"), pick("gtt")
	return c, true
}

// parseSize reads "12288 KiB" (or MiB, GiB, or bare bytes) as bytes.
func parseSize(v string) int64 {
	f := strings.Fields(v)
	if len(f) == 0 {
		return 0
	}
	n, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return 0
	}
	if len(f) > 1 {
		switch f[1] {
		case "KiB":
			n <<= 10
		case "MiB":
			n <<= 20
		case "GiB":
			n <<= 30
		}
	}
	return n
}
