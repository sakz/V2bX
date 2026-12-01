package cmd

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/InazumaV/V2bX/conf"
	log "github.com/sirupsen/logrus"
)

// applyPerformanceTuning bounds the Go heap for small VPSes. Go's default
// GOGC=100 only collects when the heap doubles, which wastes up to half the
// RAM (or OOMs) on memory-constrained machines. Explicit operator choices
// win over auto-detection: a set GOMEMLIMIT env var is already honored by the
// runtime, and Performance.MemoryLimitMB overrides detection.
func applyPerformanceTuning(cfg conf.PerformanceConfig) {
	if os.Getenv("GOMEMLIMIT") == "" {
		limit := int64(cfg.MemoryLimitMB) << 20
		source := "config"
		if limit <= 0 {
			limit = autoMemoryLimit()
			source = "auto"
		}
		if limit > 0 {
			old := debug.SetMemoryLimit(limit)
			log.WithFields(log.Fields{
				"oldBytes": old,
				"newBytes": limit,
				"source":   source,
			}).Info("Applied soft memory limit (GOMEMLIMIT)")
		} else {
			log.Info("No memory limit detected (bare host without cgroup?), skipping soft memory limit")
		}
	}
	if cfg.GCPercent > 0 {
		old := debug.SetGCPercent(cfg.GCPercent)
		log.WithFields(log.Fields{
			"old": old,
			"new": cfg.GCPercent,
		}).Info("Applied GC percent")
	}
}

// autoMemoryLimit picks a soft limit from the cgroup the process runs in, or
// falls back to host memory.
func autoMemoryLimit() int64 {
	if l := cgroupMemoryLimit(); l > 0 {
		return l * 9 / 10
	}
	if l := hostMemoryBytes(); l > 0 {
		return l * 85 / 100
	}
	return 0
}

// cgroupMemoryLimit returns the effective memory.max of the process's cgroup
// v2 hierarchy (the smallest concrete limit from the leaf to the root;
// "max" leaves defer to ancestors), or the cgroup v1 limit. 0 = unlimited or
// undetectable.
func cgroupMemoryLimit() int64 {
	rel, ok := procSelfCgroupV2()
	if !ok {
		return cgroupV1MemoryLimit()
	}
	return cgroupV2LimitAt("/sys/fs/cgroup", rel)
}

func cgroupV2LimitAt(root, rel string) int64 {
	if rel == "" {
		rel = "."
	}
	best := int64(0)
	for path := rel; ; path = filepath.Dir(path) {
		if v, err := readMemoryMax(filepath.Join(root, path, "memory.max")); err == nil {
			if best == 0 || (v > 0 && v < best) {
				best = v
			}
		}
		if path == "." || path == "/" {
			break
		}
	}
	return best
}

// procSelfCgroupV2 returns the process's cgroup v2 path relative to the mount
// point. On cgroup v1 systems the unified hierarchy entry is absent.
func procSelfCgroupV2() (string, bool) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", false
	}
	return parseCgroupV2(string(data))
}

func parseCgroupV2(data string) (string, bool) {
	for _, line := range strings.Split(data, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) == 3 && parts[0] == "0" && parts[1] == "" {
			return strings.Trim(parts[2], "/"), true
		}
	}
	return "", false
}

// readMemoryMax parses a memory.max file: a byte count, or "max" (unlimited)
// which maps to 0.
func readMemoryMax(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(data))
	if s == "max" {
		return 0, nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return 0, strconv.ErrSyntax
	}
	return v, nil
}

func cgroupV1MemoryLimit() int64 {
	v, err := readMemoryMax("/sys/fs/cgroup/memory/memory.limit_in_bytes")
	if err != nil {
		return 0
	}
	// The v1 "unlimited" value is a huge sentinel close to 2^63.
	if v > 1<<50 {
		return 0
	}
	return v
}
