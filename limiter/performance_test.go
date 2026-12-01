package limiter

import (
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/common/format"
)

func TestOnlineLimitPaths(t *testing.T) {
	users := benchUsers(2)
	l := AddLimiter(t.Name(), benchConf(), users, map[int]int{1: 3})
	t.Cleanup(func() { DeleteLimiter(t.Name()) })
	blocked := format.UserTag(t.Name(), users[0].Uuid)
	allowed := format.UserTag(t.Name(), users[1].Uuid)
	if _, reject := l.CheckLimit(blocked, "1.2.3.4", true, true); !reject {
		t.Fatal("device limit must reject new IP")
	}
	for i := 0; i < 3; i++ {
		if bucket, reject := l.CheckLimit(allowed, "::ffff:1.2.3.4", true, true); reject || bucket == nil {
			t.Fatal("known user must retain bucket and allow repeated IP")
		}
	}
	online, _ := l.GetOnlineDevice()
	if !reflect.DeepEqual(*online, []panel.OnlineUser{{UID: 2, IP: "1.2.3.4"}}) {
		t.Fatalf("online = %#v", *online)
	}
	l.SetAliveList(map[int]int{2: 3})
	if _, reject := l.CheckLimit(allowed, "1.2.3.4", true, true); reject {
		t.Fatal("previous period IP must remain allowed")
	}
	if _, reject := l.CheckLimit(allowed, "5.6.7.8", true, true); !reject {
		t.Fatal("new IP must be rejected in existing user map")
	}
	if _, reject := l.CheckLimit("missing", "1.2.3.4", true, true); !reject {
		t.Fatal("unknown user accepted")
	}
}

func TestConcurrentFirstOnlineIP(t *testing.T) {
	users := benchUsers(1)
	l := AddLimiter(t.Name(), benchConf(), users, nil)
	t.Cleanup(func() { DeleteLimiter(t.Name()) })
	key := format.UserTag(t.Name(), users[0].Uuid)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, reject := l.CheckLimit(key, fmt.Sprintf("10.0.0.%d", i), true, true); reject {
				t.Error("unexpected reject")
			}
		}(i)
	}
	wg.Wait()
	online, _ := l.GetOnlineDevice()
	if len(*online) != 32 {
		t.Fatalf("lost concurrent IPs: %d", len(*online))
	}
}

func TestUpdateUserSnapshot(t *testing.T) {
	for _, mode := range []string{"add", "delete", "replace", "noop"} {
		t.Run(mode, func(t *testing.T) {
			users := benchUsers(3)
			l := AddLimiter(t.Name(), benchConf(), users[:2], map[int]int{1: 2, 2: 1})
			t.Cleanup(func() { DeleteLimiter(t.Name()) })
			before := l.UUIDtoUID.Load()
			want := map[string]int{users[0].Uuid: 1, users[1].Uuid: 2}
			var added, deleted []panel.UserInfo
			switch mode {
			case "add":
				added = users[2:]
				want[users[2].Uuid] = 3
			case "delete":
				deleted = users[:1]
				delete(want, users[0].Uuid)
			case "replace":
				deleted = users[:1]
				u := users[0]
				u.Id = 99
				added = []panel.UserInfo{u}
				want[u.Uuid] = 99
			}
			l.UpdateUser(t.Name(), added, deleted)
			if !reflect.DeepEqual(*l.UUIDtoUID.Load(), want) {
				t.Fatalf("index = %v, want %v", *l.UUIDtoUID.Load(), want)
			}
			if len(*before) != 2 || (*before)[users[0].Uuid] != 1 {
				t.Fatal("published old snapshot was mutated")
			}
			if len(deleted) > 0 && (*l.AliveList.Load())[1] != 0 {
				t.Fatal("deleted UID retained in alive list")
			}
		})
	}
}

func BenchmarkCheckLimitScale(b *testing.B) {
	for _, n := range []int{100, 1000, 10000, 50000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			users := benchUsers(n)
			l := AddLimiter(b.Name(), benchConf(), users, nil)
			b.Cleanup(func() { DeleteLimiter(b.Name()) })
			keys := make([]string, n)
			for i := range users {
				keys[i] = format.UserTag(b.Name(), users[i].Uuid)
				l.CheckLimit(keys[i], "1.2.3.4", true, true)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				l.CheckLimit(keys[i%n], "1.2.3.4", true, true)
			}
		})
	}
}

func BenchmarkCheckLimitParallel(b *testing.B) {
	users := benchUsers(1)
	l := AddLimiter(b.Name(), benchConf(), users, nil)
	b.Cleanup(func() { DeleteLimiter(b.Name()) })
	key := format.UserTag(b.Name(), users[0].Uuid)
	l.CheckLimit(key, "1.2.3.4", true, true)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.CheckLimit(key, "1.2.3.4", true, true)
		}
	})
}

func BenchmarkCheckLimitFirstIP(b *testing.B) {
	users := benchUsers(1)
	l := AddLimiter(b.Name(), benchConf(), users, nil)
	b.Cleanup(func() { DeleteLimiter(b.Name()) })
	key := format.UserTag(b.Name(), users[0].Uuid)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.UserOnlineIP.Delete(key)
		l.CheckLimit(key, "1.2.3.4", true, true)
	}
}

func BenchmarkUpdateUserScale(b *testing.B) {
	for _, n := range []int{100, 1000, 10000, 50000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			users := benchUsers(n)
			l := AddLimiter(b.Name(), benchConf(), users, nil)
			b.Cleanup(func() { DeleteLimiter(b.Name()) })
			batch := users[:min(100, n)]
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				l.UpdateUser(b.Name(), batch, batch)
			}
		})
	}
}

func TestRepeatedOnlineIPAllocations(t *testing.T) {
	users := benchUsers(1)
	l := AddLimiter(t.Name(), benchConf(), users, nil)
	t.Cleanup(func() { DeleteLimiter(t.Name()) })
	key := format.UserTag(t.Name(), users[0].Uuid)
	l.CheckLimit(key, "1.2.3.4", true, true)
	allocs := testing.AllocsPerRun(1000, func() {
		l.CheckLimit(key, "1.2.3.4", true, true)
	})
	if allocs != 0 {
		t.Fatalf("repeated online IP allocated %v objects", allocs)
	}
}
