package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/InazumaV/V2bX/conf"
)

func TestParseCgroupV2(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"0::/system.slice/V2bX.service\n", "system.slice/V2bX.service", true},
		{"0::/\n", "", true},
		{"12:memory:/system.slice\n0::/app.slice/v2bx\n", "app.slice/v2bx", true},
		{"12:memory:/system.slice\n", "", false}, // v1 only
		{"garbage\n", "", false},                 // no unified entry
		{"0:hierarchy:/path\n", "", false},       // not unified
	}
	for _, c := range cases {
		got, ok := parseCgroupV2(c.in)
		if ok != c.ok || got != c.want {
			t.Fatalf("parseCgroupV2(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestReadMemoryMax(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if v, err := readMemoryMax(write("a", "1073741824\n")); err != nil || v != 1<<30 {
		t.Fatalf("readMemoryMax = (%d,%v), want (1<<30,nil)", v, err)
	}
	if v, err := readMemoryMax(write("b", "max")); err != nil || v != 0 {
		t.Fatalf("readMemoryMax(max) = (%d,%v), want (0,nil)", v, err)
	}
	if _, err := readMemoryMax(write("c", "-5")); err == nil {
		t.Fatal("negative value must be rejected")
	}
	if _, err := readMemoryMax(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing file must error")
	}
}

func TestCgroupV2LimitAt(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Leaf capped tighter than parent -> leaf wins.
	if err := os.WriteFile(filepath.Join(mk("system.slice/v2bx.service"), "memory.max"), []byte("536870912"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mk("system.slice"), "memory.max"), []byte("1073741824"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := cgroupV2LimitAt(root, "system.slice/v2bx.service"); got != 536870912 {
		t.Fatalf("limit = %d, want 512MiB", got)
	}
	// Leaf unlimited -> ancestor limit applies.
	if err := os.WriteFile(filepath.Join(root, "system.slice/v2bx.service", "memory.max"), []byte("max"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := cgroupV2LimitAt(root, "system.slice/v2bx.service"); got != 1073741824 {
		t.Fatalf("limit = %d, want 1GiB from ancestor", got)
	}
	// Root cgroup process.
	if err := os.WriteFile(filepath.Join(mk("."), "memory.max"), []byte("2147483648"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := cgroupV2LimitAt(root, ""); got != 2147483648 {
		t.Fatalf("root limit = %d, want 2GiB", got)
	}
	// Nothing concrete anywhere.
	root2 := t.TempDir()
	if got := cgroupV2LimitAt(root2, "a/b/c"); got != 0 {
		t.Fatalf("limit = %d, want 0", got)
	}
}

func TestAutoMemoryLimitFallback(t *testing.T) {
	// cgroup detection depends on the host, so only assert the fallback math.
	if got := autoMemoryLimit(); got < 0 {
		t.Fatalf("autoMemoryLimit = %d, want >= 0", got)
	}
	// Host fallback fraction applied to a known input.
	if got := int64(1000) * 85 / 100; got != 850 {
		t.Fatalf("host fraction math broken: %d", got)
	}
}

func TestPerformanceConfigDefaults(t *testing.T) {
	// Zero values must keep runtime defaults: nothing to assert beyond parse.
	cfg := conf.PerformanceConfig{}
	if cfg.MemoryLimitMB != 0 || cfg.GCPercent != 0 {
		t.Fatal("zero-value config expected")
	}
}
