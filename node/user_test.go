package node

import (
	"fmt"
	"testing"

	"github.com/InazumaV/V2bX/api/panel"
)

func TestCompareUserList(t *testing.T) {
	oldUsers := []panel.UserInfo{
		{Id: 1, Uuid: "u1", SpeedLimit: 100, DeviceLimit: 2},
		{Id: 2, Uuid: "u2", SpeedLimit: 50, DeviceLimit: 1},
		{Id: 3, Uuid: "u3", SpeedLimit: 0, DeviceLimit: 0},
	}
	newUsers := []panel.UserInfo{
		{Id: 2, Uuid: "u2", SpeedLimit: 50, DeviceLimit: 1},  // unchanged
		{Id: 3, Uuid: "u3", SpeedLimit: 200, DeviceLimit: 0}, // speed limit changed -> re-added
		{Id: 4, Uuid: "u4", SpeedLimit: 100, DeviceLimit: 3}, // newly added
	}

	deleted, added := compareUserList(oldUsers, newUsers)

	if len(deleted) != 2 {
		t.Fatalf("expected 2 deleted users, got %d", len(deleted))
	}
	if len(added) != 2 {
		t.Fatalf("expected 2 added users, got %d", len(added))
	}

	// Test device limit change triggers diff
	oldDevice := []panel.UserInfo{{Id: 1, Uuid: "u1", SpeedLimit: 100, DeviceLimit: 2}}
	newDevice := []panel.UserInfo{{Id: 1, Uuid: "u1", SpeedLimit: 100, DeviceLimit: 5}}
	delD, addD := compareUserList(oldDevice, newDevice)
	if len(delD) != 1 || len(addD) != 1 {
		t.Fatalf("device limit change must trigger diff, got del=%d, add=%d", len(delD), len(addD))
	}
}

func BenchmarkCompareUserList10k(b *testing.B) {
	const n = 10000
	oldUsers := make([]panel.UserInfo, n)
	newUsers := make([]panel.UserInfo, n)
	for i := 0; i < n; i++ {
		u := panel.UserInfo{
			Id:          i + 1,
			Uuid:        fmt.Sprintf("user-%08d-bench-uuid-testing", i),
			SpeedLimit:  100,
			DeviceLimit: 2,
		}
		oldUsers[i] = u
		newUsers[i] = u
	}
	// Change 100 users in newUsers
	for i := 0; i < 100; i++ {
		newUsers[i].SpeedLimit = 200
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		del, add := compareUserList(oldUsers, newUsers)
		if len(del) != 100 || len(add) != 100 {
			b.Fatalf("unexpected diff result")
		}
	}
}
