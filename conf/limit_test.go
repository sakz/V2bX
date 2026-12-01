package conf

import "testing"

func TestDynamicSpeedLimitConfigValid(t *testing.T) {
	var nilCfg *DynamicSpeedLimitConfig
	if nilCfg.Valid() {
		t.Fatal("nil config must be invalid")
	}
	if (&DynamicSpeedLimitConfig{}).Valid() {
		t.Fatal("zero config must be invalid")
	}
	cfg := &DynamicSpeedLimitConfig{Periodic: 60, Traffic: 1000, SpeedLimit: 10, ExpireTime: 5}
	if !cfg.Valid() {
		t.Fatal("valid config rejected")
	}
	for _, invalid := range []*DynamicSpeedLimitConfig{
		{Periodic: 0, Traffic: 1000, SpeedLimit: 10, ExpireTime: 5},
		{Periodic: 60, Traffic: 0, SpeedLimit: 10, ExpireTime: 5},
		{Periodic: 60, Traffic: 1000, SpeedLimit: 0, ExpireTime: 5},
		{Periodic: 60, Traffic: 1000, SpeedLimit: 10, ExpireTime: 0},
	} {
		if invalid.Valid() {
			t.Fatalf("invalid config accepted: %#v", invalid)
		}
	}
}
