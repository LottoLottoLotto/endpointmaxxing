package gpu

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

const gib = 1 << 30

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// amdCard writes a card under root: its uevent, memory files and render node, and its KFD node.
func amdCard(t *testing.T, root string, card int, slot, pciID string, kfd, gfxVersion, vram, gtt, vramUsed, gttUsed int64) {
	t.Helper()
	dev := filepath.Join(root, "sys/class/drm", "card"+itoa(card), "device")
	write(t, filepath.Join(dev, "uevent"), "DRIVER=amdgpu\nPCI_ID="+pciID+"\nPCI_SLOT_NAME="+slot+"\n")
	for name, v := range map[string]int64{"mem_info_vram_total": vram, "mem_info_gtt_total": gtt,
		"mem_info_vram_used": vramUsed, "mem_info_gtt_used": gttUsed} {
		write(t, filepath.Join(dev, name), itoa(v)+"\n")
	}
	minor := 128 + int64(card)
	write(t, filepath.Join(dev, "drm", "renderD"+itoa(minor), "dev"), "")
	write(t, filepath.Join(root, "sys/class/kfd/kfd/topology/nodes", itoa(kfd), "properties"),
		"cpu_cores_count 0\ngfx_target_version "+itoa(gfxVersion)+"\ndrm_render_minor "+itoa(minor)+"\n")
	// A connector entry next to the card is not a card.
	write(t, filepath.Join(root, "sys/class/drm", "card"+itoa(card)+"-DP-1", "device", "uevent"), "DRIVER=amdgpu\n")
}

func itoa[T int | int64](v T) string { return strconv.FormatInt(int64(v), 10) }

func TestStrixHaloPoolIsCarveOutPlusCappedGTT(t *testing.T) {
	root := t.TempDir()
	// A common Strix Halo setup: 512 MiB carve-out, GTT 62 GiB, ttm.pages_limit at 60 GiB.
	amdCard(t, root, 0, "0000:c5:00.0", "1002:1586", 1, 110501, 512<<20, 62*gib, 100<<20, 10*gib)
	s := sources{amd: readAMD(root), ttmPagesLimit: 60 * gib / ttmPageBytes, memTotalMiB: 127 * 1024, memAvailMiB: 100 * 1024}
	if len(s.amd) != 1 || s.amd[0].gfx != "gfx1151" || !s.amd[0].isAPU() {
		t.Fatalf("read %+v, want one gfx1151 APU", s.amd)
	}
	gs := assemble(s)
	if len(gs) != 1 {
		t.Fatalf("got %d GPUs, want the APU's pool", len(gs))
	}
	g := gs[0]
	if !g.Unified || g.Vendor != VendorAMD || g.Index != 0 {
		t.Fatalf("got %+v, want unified AMD GPU 0", g)
	}
	if want := int64(512 + 60*1024); g.MemTotalMiB != want {
		t.Fatalf("pool %d MiB, want carve-out + TTM-capped GTT %d", g.MemTotalMiB, want)
	}
	// Free: 412 MiB of carve-out + the 50 GiB of GTT left (less than the 100 GiB of RAM available).
	if want := g.MemTotalMiB - (412 + 50*1024); g.MemUsedMiB != want {
		t.Fatalf("used %d MiB, want %d", g.MemUsedMiB, want)
	}
	if g.Name != "AMD Radeon 8050S/8060S (Strix Halo)" {
		t.Fatalf("name %q", g.Name)
	}
}

func TestAPUFreeIsLimitedByAvailableRAM(t *testing.T) {
	s := sources{amd: []amdGPU{{kfdNode: 1, slot: "0000:c5:00.0", pciID: "1002:1586", vram: 512 << 20, gtt: 62 * gib,
		vramUsed: 0, gttUsed: 0}}, memTotalMiB: 64 * 1024, memAvailMiB: 8 * 1024}
	g := assemble(s)[0]
	if free := g.MemTotalMiB - g.MemUsedMiB; free != 512+8*1024 {
		t.Fatalf("free %d MiB, want the carve-out plus the 8 GiB of RAM other programs leave", free)
	}
	if g.MemTotalMiB != 512+62*1024 {
		t.Fatalf("pool %d MiB: physical (64 GiB + carve-out) caps only above GTT", g.MemTotalMiB)
	}
}

func TestDiscreteAMDKeepsHIPOrdinalsAndSkipsTheIGPU(t *testing.T) {
	root := t.TempDir()
	// KFD node order: the desktop iGPU first, then two cards. HIP counts the iGPU too.
	amdCard(t, root, 0, "0000:10:00.0", "1002:164e", 1, 100306, 512<<20, 16*gib, 0, 0)
	amdCard(t, root, 1, "0000:03:00.0", "1002:744c", 2, 110000, 24*gib, 16*gib, 2*gib, 0)
	amdCard(t, root, 2, "0000:07:00.0", "1002:744c", 3, 110000, 24*gib, 16*gib, 0, 0)
	gs := assemble(sources{amd: readAMD(root), memTotalMiB: 64 * 1024, memAvailMiB: 32 * 1024})
	if len(gs) != 2 {
		t.Fatalf("got %+v, want the two discrete cards", gs)
	}
	if gs[0].Index != 1 || gs[1].Index != 2 || gs[0].pciSlot != "0000:03:00.0" {
		t.Fatalf("indices %d,%d (slot %s), want HIP ordinals 1,2", gs[0].Index, gs[1].Index, gs[0].pciSlot)
	}
	if gs[0].Unified || gs[0].MemTotalMiB != 24*1024 || gs[0].MemUsedMiB != 2*1024 {
		t.Fatalf("card 1: %+v, want 24 GiB dedicated with 2 GiB used", gs[0])
	}
}

func TestDiscreteNVIDIAWinsOverAMD(t *testing.T) {
	s := sources{
		nvidia: []nvidiaRow{parseNvidiaRow([]string{"0", "GPU-1", "NVIDIA GeForce RTX 3090", "100", "24576", "0", "30.5"})},
		amd:    []amdGPU{{kfdNode: 1, slot: "0000:07:00.0", pciID: "1002:744c", vram: 24 * gib}},
	}
	gs := assemble(s)
	if len(gs) != 1 || gs[0].Vendor != VendorNVIDIA || gs[0].MemTotalMiB != 24576 {
		t.Fatalf("got %+v, want only the NVIDIA card (one vendor's indices)", gs)
	}
}

func TestGB10IsAUnifiedPoolOfMemTotal(t *testing.T) {
	row := parseNvidiaRow([]string{"0", "GPU-1", "NVIDIA GB10", "[N/A]", "[N/A]", "3", "[N/A]"})
	gs := assemble(sources{nvidia: []nvidiaRow{row}, memTotalMiB: 119 * 1024, memAvailMiB: 100 * 1024})
	if len(gs) != 1 || !gs[0].Unified || gs[0].MemTotalMiB != 119*1024 || gs[0].MemUsedMiB != 19*1024 {
		t.Fatalf("got %+v, want a 119 GiB unified pool with 19 GiB in use", gs)
	}
	// An error text on a discrete card is not a unified GPU.
	broken := parseNvidiaRow([]string{"0", "GPU-1", "NVIDIA GeForce RTX 4090", "0", "[Unknown Error]", "0", "0"})
	if gs := assemble(sources{nvidia: []nvidiaRow{broken}, memTotalMiB: 64 * 1024}); gs[0].Unified {
		t.Fatalf("a discrete card with an error became unified: %+v", gs[0])
	}
}

func TestApplePool(t *testing.T) {
	a := parseSysctl("hw.memsize: 68719476736\nmachdep.cpu.brand_string: Apple M3 Max\n")
	a.availMiB = parseVMStat("Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:  65536.\n" +
		"Pages inactive:  131072.\nPages speculative:  0.\nPages purgeable:  65536.\nPages wired down: 1.\n")
	if a.availMiB != 4096 {
		t.Fatalf("available %d MiB, want 4096", a.availMiB)
	}
	g := assemble(sources{apple: &a})[0]
	if g.Vendor != VendorApple || !g.Unified || g.MemTotalMiB != 64*1024*3/4 || g.MemUsedMiB != g.MemTotalMiB-4096 {
		t.Fatalf("got %+v, want 3/4 of 64 GiB with 4 GiB free", g)
	}
	a.wiredLimitMiB = 56 * 1024
	if g := assemble(sources{apple: &a})[0]; g.MemTotalMiB != 56*1024 {
		t.Fatalf("pool %d MiB, want iogpu.wired_limit_mb", g.MemTotalMiB)
	}
	small := appleFacts{memsize: 16 * gib, chip: "Apple M2", availMiB: -1}
	if g := assemble(sources{apple: &small})[0]; g.MemTotalMiB != 16*1024*2/3 || g.MemUsedMiB != 0 {
		t.Fatalf("16 GiB Mac: %+v, want 2/3 of memory", g)
	}
	intel := appleFacts{memsize: 16 * gib, chip: "Intel(R) Core(TM) i9"}
	if gs := assemble(sources{apple: &intel}); gs != nil {
		t.Fatalf("an Intel Mac has no unified GPU pool: %+v", gs)
	}
}

func TestGfxTarget(t *testing.T) {
	for v, want := range map[int64]string{110501: "gfx1151", 90012: "gfx90c", 100300: "gfx1030", 0: "", 1001600: ""} {
		if got := gfxTarget(v); got != want {
			t.Errorf("gfxTarget(%d) = %q, want %q", v, got, want)
		}
	}
}

func TestAMDProcessMemoryFromFdinfo(t *testing.T) {
	dir := t.TempDir()
	client := "pos:\t0\nflags:\t02100002\ndrm-driver:\tamdgpu\ndrm-client-id:\t17\ndrm-pdev:\t0000:C5:00.0\n" +
		"drm-memory-vram:\t1048576 KiB\ndrm-memory-gtt:\t2048 MiB\ndrm-memory-cpu:\t0 KiB\n"
	write(t, filepath.Join(dir, "5"), client)
	write(t, filepath.Join(dir, "6"), client) // the same client on a dup'd descriptor
	write(t, filepath.Join(dir, "7"), "drm-driver:\tamdgpu\ndrm-client-id:\t18\ndrm-pdev:\t0000:c5:00.0\n"+
		"drm-total-vram:\t9 GiB\ndrm-resident-vram:\t1 GiB\ndrm-resident-gtt:\t0\n")
	write(t, filepath.Join(dir, "8"), "drm-driver:\ti915\ndrm-client-id:\t1\ndrm-pdev:\t0000:00:02.0\ndrm-memory-system:\t1 GiB\n")
	write(t, filepath.Join(dir, "3"), "pos:\t0\nflags:\t0100000\n")
	got := amdProcess(dir)
	m := got["0000:c5:00.0"]
	if len(got) != 1 || m.vram != 2*gib || m.gtt != 2*gib {
		t.Fatalf("got %+v, want 2 GiB VRAM (1 + resident 1) and 2 GiB GTT on one device", got)
	}
}

func TestUsageOfAMDAndRSSPools(t *testing.T) {
	pid := os.Getpid()
	u := Usage{rssGPU: -1, amd: map[string]amdSlot{"0000:03:00.0": {index: 1}}}
	// This process has no amdgpu descriptors: nothing is attributed.
	if got := u.Of([]int{pid}); len(got) != 0 {
		t.Fatalf("got %v for a process without GPU memory", got)
	}
	r := Usage{rssGPU: 0}
	if got := r.Of([]int{pid}); got[0] <= 0 {
		t.Fatalf("unified pool by RSS: got %v, want this process's resident memory on GPU 0", got)
	}
}
