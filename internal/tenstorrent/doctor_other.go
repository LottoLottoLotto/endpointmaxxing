//go:build !linux

package tenstorrent

import "os"

func canReadWrite(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func memlockLimitKiB() int64 { return 0 }

func freeDiskGiB(string) float64 { return 0 }
