package tenstorrent

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		have, want string
		ok         bool
	}{
		{"2.13.0", "2.11.0", true},
		{"2.11.0", "2.11.0", true},
		{"2.10.9", "2.11.0", false},
		{"v2.12.1-rc1", "2.11.0", true},
		{"3.0", "2.11.0", true},
		{"", "2.11.0", false},
		{"2.0.0", "", true},
	}
	for _, c := range cases {
		if got := VersionAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("VersionAtLeast(%q, %q) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}

func TestProbeHostQuietBox2(t *testing.T) {
	tmp := t.TempDir()
	oldRoot, oldProc := root, procRoot
	oldVer, oldSys := sysModuleVersion, sysClassRoot
	oldMem, oldHP, oldHPDev := procMeminfoPath, hugepages1GRoot, devHugepages1G
	t.Cleanup(func() {
		root, procRoot = oldRoot, oldProc
		sysModuleVersion, sysClassRoot = oldVer, oldSys
		procMeminfoPath, hugepages1GRoot, devHugepages1G = oldMem, oldHP, oldHPDev
	})

	root = filepath.Join(tmp, "dev-tt")
	procRoot = filepath.Join(tmp, "proc-tt")
	sysModuleVersion = filepath.Join(tmp, "kmd-version")
	sysClassRoot = filepath.Join(tmp, "sys-tt")
	procMeminfoPath = filepath.Join(tmp, "meminfo")
	hugepages1GRoot = filepath.Join(tmp, "hp-1g")
	devHugepages1G = filepath.Join(tmp, "dev-hp-1g")

	for _, d := range []string{root, procRoot, sysClassRoot, hugepages1GRoot, devHugepages1G} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(sysModuleVersion, []byte("2.13.0\n"), 0o644)
	_ = os.WriteFile(procMeminfoPath, []byte("MemTotal:       261423104 kB\nMemAvailable:   240000000 kB\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hugepages1GRoot, "nr_hugepages"), []byte("4\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hugepages1GRoot, "free_hugepages"), []byte("4\n"), 0o644)

	resource := "0x000000f800000000 0x000000f81fffffff 0x000000000014220c\n" +
		"0x0000000000000000 0x0000000000000000 0x0000000000000000\n" +
		"0x000000f820000000 0x000000f8200fffff 0x000000000014220c\n" +
		"0x0000000000000000 0x0000000000000000 0x0000000000000000\n" +
		"0x000000f000000000 0x000000f7ffffffff 0x000000000014220c\n"
	for i := 0; i < 4; i++ {
		_ = os.WriteFile(filepath.Join(root, fmt.Sprintf("%d", i)), nil, 0o666)
		pciDir := filepath.Join(tmp, fmt.Sprintf("0000:0%d:00.0", i+1))
		_ = os.MkdirAll(pciDir, 0o755)
		_ = os.WriteFile(filepath.Join(pciDir, "vendor"), []byte("0x1e52\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pciDir, "device"), []byte("0xb140\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pciDir, "resource"), []byte(resource), 0o644)
		clsDir := filepath.Join(sysClassRoot, fmt.Sprintf("tenstorrent!%d", i))
		_ = os.MkdirAll(clsDir, 0o755)
		_ = os.Symlink(pciDir, filepath.Join(clsDir, "device"))
	}

	cfg := Config{Lock: filepath.Join(tmp, "locks", "chip-{n}.lock")}
	rep := ProbeHost(cfg, tmp)
	if rep.ChipCount != 4 || rep.Arch != "blackhole" || rep.Topology != "qb2-p300x2" {
		t.Fatalf("unexpected topology: %+v", rep)
	}
	if rep.KMDVersion != "2.13.0" || !rep.Ready() {
		t.Fatalf("expected ready QB2 report, got %+v", rep)
	}
	if rep.Chips[0].BAR0MiB != 512 || rep.Chips[0].BAR4MiB != 32768 || rep.Chips[0].PCIBDF != "0000:01:00.0" {
		t.Fatalf("unexpected chip 0 sysfs info: %+v", rep.Chips[0])
	}
	if rep.HostRAMTotalGiB < 248 || rep.HostRAMTotalGiB > 250 {
		t.Fatalf("unexpected HostRAMTotalGiB: %v", rep.HostRAMTotalGiB)
	}
}

func TestProbeHostNoChipsAndOldKMD(t *testing.T) {
	tmp := t.TempDir()
	oldRoot, oldVer := root, sysModuleVersion
	t.Cleanup(func() { root, sysModuleVersion = oldRoot, oldVer })
	root = filepath.Join(tmp, "missing-dev")
	sysModuleVersion = filepath.Join(tmp, "kmd-ver")
	_ = os.WriteFile(sysModuleVersion, []byte("2.9.0\n"), 0o644)

	rep := ProbeHost(Config{Lock: filepath.Join(tmp, "chip-{n}.lock")}, tmp)
	if rep.Ready() || rep.Topology != "none" || rep.ChipCount != 0 {
		t.Fatalf("expected not ready report, got %+v", rep)
	}
}
