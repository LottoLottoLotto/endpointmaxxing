//go:build linux

package tenstorrent

import (
	"os"
	"path/filepath"
	"syscall"
)

func canReadWrite(path string) bool {
	// Check mode bits via access(2) without opening the device file handle, so we never
	// interfere with exclusive KMD device opens held by running workloads.
	return syscall.Access(path, 0x6) == nil // R_OK|W_OK
}

func memlockLimitKiB() int64 {
	const rlimitMemlock = 8 // RLIMIT_MEMLOCK on Linux
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(rlimitMemlock, &rl); err != nil {
		return 0
	}
	if rl.Cur == ^uint64(0) {
		return -1
	}
	return int64(rl.Cur >> 10)
}

func freeDiskGiB(dir string) float64 {
	p := dir
	for {
		if _, err := os.Stat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			return 0
		}
		p = parent
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return 0
	}
	avail := uint64(st.Bavail) * uint64(st.Bsize)
	return float64(avail) / (1024 * 1024 * 1024)
}
