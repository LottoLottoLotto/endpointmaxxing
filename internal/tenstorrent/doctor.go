package tenstorrent

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Overridable paths for deterministic unit testing.
var (
	sysModuleVersion = "/sys/module/tenstorrent/version"
	sysClassRoot     = "/sys/class/tenstorrent"
	procMeminfoPath  = "/proc/meminfo"
	hugepages1GRoot  = "/sys/kernel/mm/hugepages/hugepages-1048576kB"
	devHugepages     = "/dev/hugepages"
	devHugepages1G   = "/dev/hugepages-1G"
)

// CheckStatus is the outcome of one bare-metal / Tenstorrent host check.
type CheckStatus string

const (
	CheckOK   CheckStatus = "ok"
	CheckWarn CheckStatus = "warn"
	CheckFail CheckStatus = "fail"
)

// Check is a single actionable preflight finding.
type Check struct {
	Name   string      `json:"name"`
	Status CheckStatus `json:"status"`
	Detail string      `json:"detail"`
	Fix    string      `json:"fix,omitempty"`
}

// ChipInfo summarizes one detected Tenstorrent chip from sysfs, devfs and locks.
type ChipInfo struct {
	Index      int    `json:"index"`
	Arch       string `json:"arch"` // "blackhole", "wormhole_b0", "grayskull", or "unknown"
	VendorID   string `json:"vendor_id,omitempty"`
	DeviceID   string `json:"device_id,omitempty"`
	PCIBDF     string `json:"pci_bdf,omitempty"`
	BAR0MiB    int64  `json:"bar0_mib,omitempty"`
	BAR4MiB    int64  `json:"bar4_mib,omitempty"`
	Accessible bool   `json:"accessible"`
	Lock       string `json:"lock"`
	LockHeld   bool   `json:"lock_held"`
	Users      []int  `json:"users"`
}

// HostReport describes Tenstorrent hardware and host readiness for bare-metal & ttnn workloads.
type HostReport struct {
	KMDVersion      string     `json:"kmd_version,omitempty"`
	Topology        string     `json:"topology"` // "qb2-p300x2", "blackhole-2x", "p150", "wormhole-Nx", "none"
	Arch            string     `json:"arch,omitempty"`
	ChipCount       int        `json:"chip_count"`
	Chips           []ChipInfo `json:"chips"`
	HostRAMTotalGiB float64    `json:"host_ram_total_gib,omitempty"`
	HostRAMAvailGiB float64    `json:"host_ram_avail_gib,omitempty"`
	Hugepages1G     int        `json:"hugepages_1g_total"`
	Hugepages1GFree int        `json:"hugepages_1g_free"`
	MemlockLimitKiB int64      `json:"memlock_limit_kib"` // -1 means unlimited
	DataFreeGiB     float64    `json:"data_free_gib,omitempty"`
	Checks          []Check    `json:"checks"`
}

// Ready reports whether no preflight check failed.
func (r HostReport) Ready() bool {
	for _, c := range r.Checks {
		if c.Status == CheckFail {
			return false
		}
	}
	return r.ChipCount > 0
}

// ProbeHost inspects the host's Tenstorrent devices, KMD driver, PCIe BARs,
// hugepages, memlock ulimit, DDR5 capacity and data disk space without opening
// any hardware device handles exclusively.
func ProbeHost(cfg Config, dataDir string) HostReport {
	r := HostReport{
		Topology: "none",
		Chips:    []ChipInfo{},
		Checks:   []Check{},
	}

	if b, err := os.ReadFile(sysModuleVersion); err == nil {
		r.KMDVersion = strings.TrimSpace(string(b))
	}

	indices := Chips()
	r.ChipCount = len(indices)
	archCounts := map[string]int{}
	var minBAR4 int64 = -1
	allAccessible := true

	for _, idx := range indices {
		ci := ChipInfo{
			Index:    idx,
			Arch:     "unknown",
			Lock:     cfg.LockPath(idx),
			LockHeld: cfg.Held(idx),
			Users:    Users(idx),
		}
		if ci.Users == nil {
			ci.Users = []int{}
		}
		devPath := filepath.Join(root, strconv.Itoa(idx))
		if canReadWrite(devPath) {
			ci.Accessible = true
		} else {
			allAccessible = false
		}
		probeSysfsChip(idx, &ci)
		if ci.Arch != "unknown" {
			archCounts[ci.Arch]++
		}
		if ci.BAR4MiB > 0 && (minBAR4 < 0 || ci.BAR4MiB < minBAR4) {
			minBAR4 = ci.BAR4MiB
		}
		r.Chips = append(r.Chips, ci)
	}

	r.Arch, r.Topology = classifyTopology(r.ChipCount, archCounts)
	r.HostRAMTotalGiB, r.HostRAMAvailGiB = readMeminfoGiB(procMeminfoPath)
	r.Hugepages1G = readIntFile(filepath.Join(hugepages1GRoot, "nr_hugepages"))
	r.Hugepages1GFree = readIntFile(filepath.Join(hugepages1GRoot, "free_hugepages"))
	r.MemlockLimitKiB = memlockLimitKiB()
	if dataDir != "" {
		r.DataFreeGiB = freeDiskGiB(dataDir)
	}

	// Build actionable checks.
	if r.ChipCount == 0 {
		r.Checks = append(r.Checks, Check{
			Name:   "devices",
			Status: CheckFail,
			Detail: "no /dev/tenstorrent/* chips detected",
			Fix:    "verify PCIe seating and tt-kmd driver (sudo modprobe tenstorrent)",
		})
	} else if !allAccessible {
		r.Checks = append(r.Checks, Check{
			Name:   "devices",
			Status: CheckFail,
			Detail: fmt.Sprintf("%d chip(s) found (%s), but one or more /dev/tenstorrent/* nodes are not read/writable", r.ChipCount, r.Topology),
			Fix:    "add your user to the tenstorrent udev group or chmod 0666 /dev/tenstorrent/*",
		})
	} else {
		r.Checks = append(r.Checks, Check{
			Name:   "devices",
			Status: CheckOK,
			Detail: fmt.Sprintf("%d chip(s) accessible (%s)", r.ChipCount, r.Topology),
		})
	}

	switch {
	case r.KMDVersion == "":
		r.Checks = append(r.Checks, Check{
			Name:   "tt-kmd",
			Status: CheckFail,
			Detail: "tenstorrent kernel module version not found in /sys/module/tenstorrent/version",
			Fix:    "install tt-kmd >= 2.11.0 from https://github.com/tenstorrent/tt-kmd",
		})
	case VersionAtLeast(r.KMDVersion, "2.11.0"):
		r.Checks = append(r.Checks, Check{
			Name:   "tt-kmd",
			Status: CheckOK,
			Detail: fmt.Sprintf("v%s (>= 2.11.0 bare-metal WC/DMA supported)", r.KMDVersion),
		})
	default:
		r.Checks = append(r.Checks, Check{
			Name:   "tt-kmd",
			Status: CheckWarn,
			Detail: fmt.Sprintf("v%s (< 2.11.0; bare-metal Blackhole BAR4 WC/DMA requires >= 2.11.0)", r.KMDVersion),
			Fix:    "upgrade tt-kmd to >= 2.11.0",
		})
	}

	if r.Arch == "blackhole" && r.ChipCount > 0 {
		switch {
		case minBAR4 >= 8192:
			r.Checks = append(r.Checks, Check{
				Name:   "pcie-bar4",
				Status: CheckOK,
				Detail: fmt.Sprintf("%d MiB BAR4 aperture per chip (fast WC GDDR6 streaming ready)", minBAR4),
			})
		case minBAR4 > 0:
			r.Checks = append(r.Checks, Check{
				Name:   "pcie-bar4",
				Status: CheckWarn,
				Detail: fmt.Sprintf("BAR4 aperture is %d MiB (< 8192 MiB; host-to-device streaming may be slower)", minBAR4),
				Fix:    "enable Above 4G Decoding & Resizable BAR in BIOS",
			})
		}
	}

	if r.Hugepages1G >= max(1, r.ChipCount) && dirExists(devHugepages1G) {
		r.Checks = append(r.Checks, Check{
			Name:   "hugepages-1g",
			Status: CheckOK,
			Detail: fmt.Sprintf("%d/%d free 1 GiB hugepages mounted at %s", r.Hugepages1GFree, r.Hugepages1G, devHugepages1G),
		})
	} else {
		r.Checks = append(r.Checks, Check{
			Name:   "hugepages-1g",
			Status: CheckWarn,
			Detail: fmt.Sprintf("%d 1 GiB hugepages configured (recommended >= %d for DMA/tt-metal)", r.Hugepages1G, max(1, r.ChipCount)),
			Fix:    fmt.Sprintf("configure %d x 1G hugepages in GRUB (default_hugepagesz=1G hugepagesz=1G hugepages=%d) or via tt-installer", max(4, r.ChipCount), max(4, r.ChipCount)),
		})
	}

	switch {
	case r.MemlockLimitKiB < 0:
		r.Checks = append(r.Checks, Check{
			Name:   "memlock",
			Status: CheckOK,
			Detail: "unlimited (RLIMIT_MEMLOCK)",
		})
	case r.MemlockLimitKiB >= 4*1024*1024: // >= 4 GiB
		r.Checks = append(r.Checks, Check{
			Name:   "memlock",
			Status: CheckOK,
			Detail: fmt.Sprintf("%.1f GiB soft RLIMIT_MEMLOCK", float64(r.MemlockLimitKiB)/(1024*1024)),
		})
	default:
		r.Checks = append(r.Checks, Check{
			Name:   "memlock",
			Status: CheckWarn,
			Detail: fmt.Sprintf("%d KiB RLIMIT_MEMLOCK (low for pinned DMA buffers)", r.MemlockLimitKiB),
			Fix:    "set 'ulimit -l unlimited' or add '* soft memlock unlimited' in /etc/security/limits.d/tenstorrent.conf",
		})
	}

	if r.HostRAMTotalGiB > 0 {
		tier := "GDDR6-resident models (e.g. NemoChonk-95B, Glimmer-30B, Qwen4-35B)"
		if r.HostRAMTotalGiB >= 200 {
			tier = "all tiers including 564B-671B DDR5-hybrid MoE (Ling-3.3-Flash, DeepSeek-V4.1-Flash)"
		} else if r.HostRAMTotalGiB >= 120 {
			tier = "GDDR6-resident + medium DDR5-hybrid models"
		}
		r.Checks = append(r.Checks, Check{
			Name:   "host-ram",
			Status: CheckOK,
			Detail: fmt.Sprintf("%.1f GiB total (%.1f GiB avail) — supports %s", r.HostRAMTotalGiB, r.HostRAMAvailGiB, tier),
		})
	}

	if dataDir != "" && r.DataFreeGiB > 0 {
		status := CheckOK
		fix := ""
		if r.DataFreeGiB < 60 {
			status = CheckWarn
			fix = "free disk space or point XDG_DATA_HOME / cache to a larger NVMe volume"
		}
		r.Checks = append(r.Checks, Check{
			Name:   "disk",
			Status: status,
			Detail: fmt.Sprintf("%.1f GiB free on %s", r.DataFreeGiB, dataDir),
			Fix:    fix,
		})
	}

	return r
}

func probeSysfsChip(idx int, ci *ChipInfo) {
	// Linux tenstorrent KMD exposes /sys/class/tenstorrent/tenstorrent!<idx>/device/
	devDir := filepath.Join(sysClassRoot, fmt.Sprintf("tenstorrent!%d", idx), "device")
	if _, err := os.Stat(devDir); err != nil {
		// Fallback layout without bang prefix if used by older/mock KMD.
		devDir = filepath.Join(sysClassRoot, fmt.Sprintf("tenstorrent%d", idx), "device")
		if _, err := os.Stat(devDir); err != nil {
			return
		}
	}
	if resolved, err := filepath.EvalSymlinks(devDir); err == nil {
		base := filepath.Base(resolved)
		if strings.Count(base, ":") == 2 {
			ci.PCIBDF = base
		}
	}
	ci.VendorID = strings.TrimSpace(readTextFile(filepath.Join(devDir, "vendor")))
	ci.DeviceID = strings.TrimSpace(readTextFile(filepath.Join(devDir, "device")))
	ci.Arch = archFromPCI(ci.VendorID, ci.DeviceID)
	ci.BAR0MiB, ci.BAR4MiB = parsePCIResourceBARs(filepath.Join(devDir, "resource"))
}

func archFromPCI(vendor, device string) string {
	v := strings.ToLower(strings.TrimSpace(vendor))
	d := strings.ToLower(strings.TrimSpace(device))
	if v != "" && v != "0x1e52" {
		return "unknown"
	}
	switch d {
	case "0xb140":
		return "blackhole"
	case "0x401e":
		return "wormhole_b0"
	case "0xfaca":
		return "grayskull"
	default:
		return "unknown"
	}
}

func parsePCIResourceBARs(path string) (bar0MiB, bar4MiB int64) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for line := 0; sc.Scan() && line <= 5; line++ {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		start, err1 := strconv.ParseUint(strings.TrimPrefix(fields[0], "0x"), 16, 64)
		end, err2 := strconv.ParseUint(strings.TrimPrefix(fields[1], "0x"), 16, 64)
		if err1 != nil || err2 != nil || end <= start {
			continue
		}
		sizeMiB := int64((end - start + 1) >> 20)
		if line == 0 {
			bar0MiB = sizeMiB
		} else if line == 4 {
			bar4MiB = sizeMiB
		}
	}
	return bar0MiB, bar4MiB
}

func classifyTopology(total int, archCounts map[string]int) (arch, topology string) {
	if total == 0 {
		return "", "none"
	}
	bestArch, bestCount := "unknown", 0
	for a, c := range archCounts {
		if c > bestCount {
			bestArch, bestCount = a, c
		}
	}
	switch bestArch {
	case "blackhole":
		switch total {
		case 1:
			return "blackhole", "p150"
		case 2:
			return "blackhole", "p300"
		case 4:
			return "blackhole", "qb2-p300x2"
		default:
			return "blackhole", fmt.Sprintf("blackhole-%dx", total)
		}
	case "wormhole_b0":
		switch total {
		case 1:
			return "wormhole_b0", "n150"
		case 2:
			return "wormhole_b0", "n300"
		case 8:
			return "wormhole_b0", "t3000-n300x4"
		default:
			return "wormhole_b0", fmt.Sprintf("wormhole-%dx", total)
		}
	default:
		return bestArch, fmt.Sprintf("tenstorrent-%dx", total)
	}
}

// VersionAtLeast compares dotted numeric version strings (e.g. "2.13.0" >= "2.11.0").
func VersionAtLeast(have, want string) bool {
	if want == "" {
		return true
	}
	if have == "" {
		return false
	}
	parse := func(s string) []int {
		s = strings.TrimPrefix(strings.TrimSpace(s), "v")
		if i := strings.IndexAny(s, "-+"); i >= 0 {
			s = s[:i]
		}
		parts := strings.Split(s, ".")
		out := make([]int, len(parts))
		for i, p := range parts {
			n, _ := strconv.Atoi(p)
			out[i] = n
		}
		return out
	}
	a, b := parse(have), parse(want)
	n := max(len(a), len(b))
	for i := 0; i < n; i++ {
		var av, bv int
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			return av > bv
		}
	}
	return true
}

func readMeminfoGiB(path string) (totalGiB, availGiB float64) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		var kb int64
		if _, err := fmt.Sscanf(line, "MemTotal: %d kB", &kb); err == nil {
			totalGiB = float64(kb) / (1024 * 1024)
		} else if _, err := fmt.Sscanf(line, "MemAvailable: %d kB", &kb); err == nil {
			availGiB = float64(kb) / (1024 * 1024)
		}
	}
	return totalGiB, availGiB
}

func readTextFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func readIntFile(path string) int {
	n, err := strconv.Atoi(strings.TrimSpace(readTextFile(path)))
	if err != nil {
		return 0
	}
	return n
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
