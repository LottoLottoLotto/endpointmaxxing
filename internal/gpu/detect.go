package gpu

// Adapted from WS Model Proxy (https://github.com/FlyCockpit/ws-model-proxy), apps/cli/src/host/hardware.rs:
// the AMD sysfs and KFD reading, the APU tables, the GTT/TTM cap, GB10's "[N/A]" memory total and Apple's
// default GPU share. MIT License, Copyright (c) 2026 FlyCockpit LLC, by Christopher Kapic. See NOTICE.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const mib = 1 << 20

// ttmPageBytes is TTM's page size on the x86 APUs the TTM cap applies to.
const ttmPageBytes = 4096

// nvidiaRow is one nvidia-smi row; totalNA is a memory total of exactly "[N/A]".
type nvidiaRow struct {
	GPU
	totalNA bool
}

// amdGPU is one amdgpu device from sysfs and the KFD topology. Memory figures are bytes, -1 when unread.
type amdGPU struct {
	kfdNode  int64 // -1 when KFD does not list it; HIP numbers GPUs in KFD order, integrated ones included
	slot     string
	pciID    string // "1002:1586"
	name     string // sysfs product_name, when the driver reports one
	gfx      string // "gfx1151"
	vram     int64
	gtt      int64
	vramUsed int64
	gttUsed  int64
}

// appleFacts are Apple silicon figures from sysctl and vm_stat.
type appleFacts struct {
	memsize       int64 // bytes
	chip          string
	wiredLimitMiB int64 // iogpu.wired_limit_mb; 0 when unset
	availMiB      int64 // free, inactive, speculative and purgeable pages; -1 when unread
}

// sources is everything assemble reads; gather fills it from this machine.
type sources struct {
	nvidia        []nvidiaRow
	nvidiaErr     error
	amd           []amdGPU // HIP order
	ttmPagesLimit int64
	memTotalMiB   int64 // /proc/meminfo MemTotal; 0 when unread
	memAvailMiB   int64 // MemAvailable; -1 when unread
	apple         *appleFacts
	arm64         bool
}

// gfxTargets that only ship as integrated GPUs.
var apuGfxTargets = []string{"gfx902", "gfx909", "gfx90c", "gfx1013", "gfx1033", "gfx1035", "gfx1036", "gfx1037",
	"gfx1103", "gfx1150", "gfx1151", "gfx1152", "gfx1153"}

// apuDevices are integrated GPUs by PCI device id, with their names.
var apuDevices = map[string]string{
	"1586": "Radeon 8050S/8060S (Strix Halo)",
	"150e": "Radeon 880M/890M (Strix Point)",
	"1114": "Radeon 840M/860M (Krackan Point)",
	"15bf": "Radeon 760M/780M (Phoenix)",
	"15c8": "Radeon 740M (Phoenix 2)",
	"1681": "Radeon 680M (Rembrandt)",
	"164e": "Radeon Graphics (Raphael)",
	"13c0": "Radeon Graphics (Granite Ridge)",
	"1636": "Radeon Graphics (Renoir)",
	"1638": "Radeon Graphics (Cezanne)",
	"164c": "Radeon Graphics (Lucienne)",
	"15d8": "Radeon Vega (Picasso)",
	"15dd": "Radeon Vega (Raven Ridge)",
}

func (g amdGPU) deviceID() string {
	_, id, _ := strings.Cut(g.pciID, ":")
	return id
}

// isAPU reports an integrated GPU, which shares system memory: a known APU target or device id.
func (g amdGPU) isAPU() bool {
	for _, t := range apuGfxTargets {
		if g.gfx == t {
			return true
		}
	}
	_, known := apuDevices[g.deviceID()]
	return known
}

func (g amdGPU) displayName() string {
	switch {
	case g.name != "":
		return g.name
	case apuDevices[g.deviceID()] != "":
		return "AMD " + apuDevices[g.deviceID()]
	case g.gfx != "":
		return "AMD Radeon (" + g.gfx + ")"
	case g.pciID != "":
		return "AMD GPU " + g.pciID
	}
	return "AMD GPU " + g.slot
}

// unifiedNvidia is a GPU without dedicated memory: "[N/A]" total on an Arm host, or a GB10 or Thor.
func (s sources) unifiedNvidia(r nvidiaRow) bool {
	return r.totalNA && (s.arm64 || strings.Contains(r.Name, "GB10") || strings.Contains(r.Name, "Thor"))
}

func toMiB(bytes int64) int64 {
	if bytes < 0 {
		return 0
	}
	return bytes / mib
}

// assemble decides what placement sees. Pure.
func assemble(s sources) []GPU {
	var nv, nvUnified []GPU
	for _, r := range s.nvidia {
		if s.unifiedNvidia(r) {
			nvUnified = append(nvUnified, r.GPU)
		} else {
			nv = append(nv, r.GPU)
		}
	}
	// Discrete accelerators decide: NVIDIA first (indices of two vendors would mean two things), then AMD.
	if len(nv) > 0 {
		return nv
	}
	var amd []GPU
	for hip, g := range s.amd {
		if g.isAPU() {
			continue
		}
		amd = append(amd, GPU{Index: hip, Name: g.displayName(), Vendor: VendorAMD, UUID: g.slot, pciSlot: g.slot,
			MemTotalMiB: toMiB(g.vram), MemUsedMiB: toMiB(g.vramUsed)})
	}
	if len(amd) > 0 {
		return amd
	}
	if len(nvUnified) > 0 && s.memTotalMiB > 0 {
		out := make([]GPU, len(nvUnified))
		for i, g := range nvUnified {
			g.Unified, g.MemTotalMiB, g.MemUsedMiB = true, s.memTotalMiB, s.memTotalMiB-max(s.memAvailMiB, 0)
			g.Notes = []string{"unified (NVIDIA, no dedicated memory): the pool is MemTotal, in use is MemTotal - MemAvailable"}
			out[i] = g
		}
		return out
	}
	for hip, g := range s.amd {
		if g.isAPU() {
			return []GPU{assembleAPU(s, hip, g)}
		}
	}
	if s.apple != nil && strings.HasPrefix(s.apple.chip, "Apple") && s.apple.memsize > 0 {
		return []GPU{assembleApple(*s.apple)}
	}
	return nil
}

// assembleAPU is an AMD APU's pool: its VRAM carve-out plus GTT (system memory it maps, capped by
// ttm.pages_limit), at most the physical memory (MemTotal leaves the carve-out out).
func assembleAPU(s sources, hip int, g amdGPU) GPU {
	vram, rawGTT := toMiB(g.vram), toMiB(g.gtt)
	gtt := rawGTT
	if s.ttmPagesLimit > 0 {
		gtt = min(gtt, s.ttmPagesLimit*ttmPageBytes/mib)
	}
	pool := vram + gtt
	physical := s.memTotalMiB + vram
	if s.memTotalMiB > 0 {
		pool = min(pool, physical)
	}
	notes := []string{fmt.Sprintf("unified (AMD APU): pool = min(VRAM carve-out %d MiB + GTT %d MiB, physical %d MiB)", vram, gtt, physical)}
	if gtt < rawGTT {
		notes = append(notes, fmt.Sprintf("GTT is %d MiB but ttm.pages_limit caps allocations at %d MiB", rawGTT, gtt))
	}
	if s.memTotalMiB > 0 && pool < physical {
		notes = append(notes, "the GPU can address less than physical memory (the default GTT/TTM limit is about half of RAM): "+
			"raise the ttm.pages_limit and ttm.page_pool_size kernel parameters (4 KiB pages); amdgpu.gttsize is deprecated on recent kernels")
	}
	// Free is the unused carve-out plus the GTT left, which comes out of the RAM other programs leave.
	free := max(vram-toMiB(g.vramUsed), 0) + max(gtt-toMiB(g.gttUsed), 0)
	if s.memAvailMiB >= 0 {
		free = max(vram-toMiB(g.vramUsed), 0) + min(max(gtt-toMiB(g.gttUsed), 0), s.memAvailMiB)
	}
	free = min(free, pool)
	return GPU{Index: hip, Name: g.displayName(), Vendor: VendorAMD, UUID: g.slot, pciSlot: g.slot, Unified: true,
		MemTotalMiB: pool, MemUsedMiB: pool - free, Notes: notes}
}

// appleGPULimitMiB is the memory the GPU may wire: iogpu.wired_limit_mb when set, else macOS's default
// (about two thirds of memory up to 36 GiB, three quarters above: Metal's recommended working set).
func appleGPULimitMiB(memsizeMiB, wiredLimitMiB int64) int64 {
	switch {
	case wiredLimitMiB > 0:
		return min(wiredLimitMiB, memsizeMiB)
	case memsizeMiB <= 36*1024:
		return memsizeMiB * 2 / 3
	}
	return memsizeMiB * 3 / 4
}

func assembleApple(a appleFacts) GPU {
	physical := toMiB(a.memsize)
	pool := appleGPULimitMiB(physical, a.wiredLimitMiB)
	note := "unified (Apple): pool = macOS default GPU share (2/3 up to 36 GiB, 3/4 above); set iogpu.wired_limit_mb to change it"
	if a.wiredLimitMiB > 0 {
		note = fmt.Sprintf("unified (Apple): pool = iogpu.wired_limit_mb (%d MiB)", a.wiredLimitMiB)
	}
	free := pool
	if a.availMiB >= 0 {
		free = min(pool, a.availMiB)
	}
	return GPU{Index: 0, Name: a.chip, Vendor: VendorApple, Unified: true, MemTotalMiB: pool, MemUsedMiB: pool - free,
		Notes: []string{note}}
}

// gather reads this machine.
func gather() sources {
	s := sources{memAvailMiB: -1, arm64: runtime.GOARCH == "arm64"}
	s.nvidia, s.nvidiaErr = nvidiaRows()
	if runtime.GOOS == "linux" {
		s.amd = readAMD("/")
		s.ttmPagesLimit = sysfsNumber("/sys/module/ttm/parameters/pages_limit")
		if data, err := os.ReadFile("/proc/meminfo"); err == nil {
			m := parseMeminfo(string(data))
			s.memTotalMiB = m["MemTotal"]
			if v, ok := m["MemAvailable"]; ok {
				s.memAvailMiB = v
			}
		}
	}
	if runtime.GOOS == "darwin" {
		s.apple = readApple()
	}
	return s
}

func readText(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// sysfsNumber reads a number file; -1 when absent or not a number.
func sysfsNumber(path string) int64 {
	n, err := strconv.ParseInt(readText(path), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// gfxTarget is the LLVM target of a KFD gfx_target_version: 110501 is gfx1151, 90012 is gfx90c.
func gfxTarget(version int64) string {
	major, minor, step := version/10000, (version/100)%100, version%100
	if major < 1 || major > 99 || minor > 15 || step > 15 {
		return ""
	}
	return fmt.Sprintf("gfx%d%x%x", major, minor, step)
}

type kfdNode struct {
	node int64
	gfx  string
}

// kfdNodes maps DRM render minors to their KFD topology node and gfx target.
func kfdNodes(root string) map[int64]kfdNode {
	dir := filepath.Join(root, "sys/class/kfd/kfd/topology/nodes")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := map[int64]kfdNode{}
	for _, e := range entries {
		node, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil {
			continue
		}
		props := map[string]int64{}
		for _, l := range strings.Split(readText(filepath.Join(dir, e.Name(), "properties")), "\n") {
			if k, v, ok := strings.Cut(l, " "); ok {
				if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
					props[k] = n
				}
			}
		}
		if minor := props["drm_render_minor"]; minor > 0 {
			out[minor] = kfdNode{node: node, gfx: gfxTarget(props["gfx_target_version"])}
		}
	}
	return out
}

// renderMinor is a DRM card's render node number (device/drm/renderD<minor>).
func renderMinor(device string) int64 {
	entries, err := os.ReadDir(filepath.Join(device, "drm"))
	if err != nil {
		return -1
	}
	for _, e := range entries {
		if n, ok := strings.CutPrefix(e.Name(), "renderD"); ok {
			if v, err := strconv.ParseInt(n, 10, 64); err == nil {
				return v
			}
		}
	}
	return -1
}

// readAMD lists every amdgpu device under root/sys/class/drm in HIP's order: KFD nodes, then PCI slot.
func readAMD(root string) []amdGPU {
	entries, err := os.ReadDir(filepath.Join(root, "sys/class/drm"))
	if err != nil {
		return nil
	}
	kfd := kfdNodes(root)
	bySlot := map[string]amdGPU{}
	for _, e := range entries {
		card, ok := strings.CutPrefix(e.Name(), "card")
		if !ok || card == "" || strings.Trim(card, "0123456789") != "" {
			continue // card1-DP-1 and the like are connectors
		}
		device := filepath.Join(root, "sys/class/drm", e.Name(), "device")
		fields := map[string]string{}
		for _, l := range strings.Split(readText(filepath.Join(device, "uevent")), "\n") {
			if k, v, ok := strings.Cut(l, "="); ok {
				fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		slot := strings.ToLower(fields["PCI_SLOT_NAME"])
		if fields["DRIVER"] != "amdgpu" || slot == "" {
			continue
		}
		if _, seen := bySlot[slot]; seen {
			continue
		}
		g := amdGPU{kfdNode: -1, slot: slot, pciID: strings.ToLower(fields["PCI_ID"]), name: readText(filepath.Join(device, "product_name")),
			vram: sysfsNumber(filepath.Join(device, "mem_info_vram_total")), gtt: sysfsNumber(filepath.Join(device, "mem_info_gtt_total")),
			vramUsed: sysfsNumber(filepath.Join(device, "mem_info_vram_used")), gttUsed: sysfsNumber(filepath.Join(device, "mem_info_gtt_used"))}
		if k, ok := kfd[renderMinor(device)]; ok {
			g.kfdNode, g.gfx = k.node, k.gfx
		}
		bySlot[slot] = g
	}
	out := make([]amdGPU, 0, len(bySlot))
	for _, g := range bySlot {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		ki, kj := out[i].kfdNode, out[j].kfdNode
		if ki < 0 {
			ki = 1 << 62
		}
		if kj < 0 {
			kj = 1 << 62
		}
		if ki != kj {
			return ki < kj
		}
		return out[i].slot < out[j].slot
	})
	return out
}

// parseMeminfo reads /proc/meminfo in MiB.
func parseMeminfo(text string) map[string]int64 {
	out := map[string]int64{}
	for _, l := range strings.Split(text, "\n") {
		k, rest, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		if kib, err := strconv.ParseInt(f[0], 10, 64); err == nil {
			out[strings.TrimSpace(k)] = kib / 1024
		}
	}
	return out
}

// readApple reads Apple silicon's memory figures; nil off Apple silicon.
func readApple() *appleFacts {
	out, err := exec.Command("sysctl", "hw.memsize", "machdep.cpu.brand_string", "iogpu.wired_limit_mb").Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	a := parseSysctl(string(out))
	a.availMiB = -1
	if vm, err := exec.Command("vm_stat").Output(); err == nil {
		a.availMiB = parseVMStat(string(vm))
	}
	return &a
}

// parseSysctl reads `sysctl` "name: value" lines.
func parseSysctl(text string) appleFacts {
	var a appleFacts
	for _, l := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "hw.memsize":
			a.memsize, _ = strconv.ParseInt(v, 10, 64)
		case "machdep.cpu.brand_string":
			a.chip = v
		case "iogpu.wired_limit_mb":
			a.wiredLimitMiB, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return a
}

// parseVMStat is the memory macOS can hand out now, in MiB: free, inactive, speculative and purgeable pages.
func parseVMStat(text string) int64 {
	page := int64(4096)
	if i := strings.Index(text, "page size of "); i >= 0 {
		if f := strings.Fields(text[i+len("page size of "):]); len(f) > 0 {
			if n, err := strconv.ParseInt(f[0], 10, 64); err == nil && n > 0 {
				page = n
			}
		}
	}
	var pages int64
	for _, l := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "Pages free", "Pages inactive", "Pages speculative", "Pages purgeable":
			n, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), "."), 10, 64)
			pages += n
		}
	}
	return pages * page / mib
}
