package conf

import (
	"fmt"
	"io"
	"os"

	"github.com/InazumaV/V2bX/common/json5"

	"encoding/json"
)

// PerformanceConfig tunes the Go runtime for small VPSes.
type PerformanceConfig struct {
	// MemoryLimitMB is a soft Go memory limit in MB. Zero enables
	// auto-detection (cgroup limit or host memory based).
	MemoryLimitMB int `json:"MemoryLimitMB"`
	// GCPercent overrides the garbage collection target percentage.
	// Zero keeps the Go default (100).
	GCPercent int `json:"GCPercent"`
}

type Conf struct {
	LogConfig   LogConfig         `json:"Log"`
	CoresConfig []CoreConfig      `json:"Cores"`
	NodeConfig  []NodeConfig      `json:"Nodes"`
	Performance PerformanceConfig `json:"Performance"`
}

func New() *Conf {
	return &Conf{
		LogConfig: LogConfig{
			Level:  "info",
			Output: "",
		},
	}
}

func (p *Conf) LoadFromPath(filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open config file error: %s", err)
	}
	defer f.Close()

	reader := json5.NewTrimNodeReader(f)
	data, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("read config file error: %s", err)
	}

	err = json.Unmarshal(data, p)
	if err != nil {
		return fmt.Errorf("unmarshal config error: %s", err)
	}

	return nil
}
