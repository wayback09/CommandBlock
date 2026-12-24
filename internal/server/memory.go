package server

import (
	"os"
	"strings"
)

// systemMemoryMB returns this computer's RAM, or 0 where it cannot be read cheaply.
func systemMemoryMB() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			return leadingInt(strings.TrimSpace(rest)) / 1024
		}
	}
	return 0
}

// localMemory limits a server's heap to what this computer can give without
// freezing: Java needs memory beyond the heap, and so does the desktop.
func localMemory(wantMB, totalMB int) int {
	if totalMB <= 0 {
		return wantMB
	}
	return min(wantMB, max(totalMB-max(768, totalMB/4), 512))
}
