package memfit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApplyMeminfoRAM_WorkerVisibleBudgetAndSwap(t *testing.T) {
	pr := RAMProbe{}
	applyMeminfoRAM(&pr, "MemTotal:       20484192 kB\nMemAvailable:   18484892 kB\nSwapTotal:       6291456 kB\nSwapFree:        6000000 kB\n")
	if !pr.Known || pr.Available != Bytes(18484892)*KiB {
		t.Fatalf("MemAvailable не разобран: known=%v available=%v", pr.Known, pr.Available)
	}
	if pr.Total != Bytes(20484192)*KiB {
		t.Fatalf("MemTotal не разобран: %v", pr.Total)
	}
	if !pr.SwapKnown || pr.SwapTotal != Bytes(6291456)*KiB || pr.SwapFree != Bytes(6000000)*KiB {
		t.Fatalf("swap не разобран: known=%v total=%v free=%v", pr.SwapKnown, pr.SwapTotal, pr.SwapFree)
	}
	if pr.Source != "meminfo:MemAvailable" {
		t.Fatalf("source = %q", pr.Source)
	}
}

func TestApplyMeminfoRAM_FallbackFreePlusCached(t *testing.T) {
	pr := RAMProbe{}
	applyMeminfoRAM(&pr, "MemTotal: 2048000 kB\nMemFree: 500000 kB\nCached: 700000 kB\n")
	if !pr.Known || pr.Available != Bytes(1200000)*KiB {
		t.Fatalf("fallback MemFree+Cached: known=%v available=%v", pr.Known, pr.Available)
	}
}

func writeCgroupFixture(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestReadCgroupRAMAt_HeadroomAndFailClosed(t *testing.T) {
	t.Run("finite headroom", func(t *testing.T) {
		root := t.TempDir()
		writeCgroupFixture(t, root, "memory.max", "8589934592\n")
		writeCgroupFixture(t, root, "memory.current", "3221225472\n")
		limit, cur, limitKnown, currentKnown := readCgroupRAMAt(root)
		if !limitKnown || !currentKnown || limit != Bytes(8589934592) || cur != Bytes(3221225472) {
			t.Fatalf("got limit=%v cur=%v limitKnown=%v currentKnown=%v", limit, cur, limitKnown, currentKnown)
		}
	})
	t.Run("at limit is known zero, not unknown", func(t *testing.T) {
		root := t.TempDir()
		writeCgroupFixture(t, root, "memory.max", "1024\n")
		writeCgroupFixture(t, root, "memory.current", "1024\n")
		_, _, limitKnown, currentKnown := readCgroupRAMAt(root)
		if !limitKnown || !currentKnown {
			t.Fatalf("at-limit must be known: limitKnown=%v currentKnown=%v", limitKnown, currentKnown)
		}
	})
	t.Run("missing current fails closed", func(t *testing.T) {
		root := t.TempDir()
		writeCgroupFixture(t, root, "memory.max", "1024\n")
		_, _, limitKnown, currentKnown := readCgroupRAMAt(root)
		if !limitKnown || currentKnown {
			t.Fatalf("missing current: limitKnown=%v currentKnown=%v", limitKnown, currentKnown)
		}
	})
	t.Run("max means unlimited", func(t *testing.T) {
		root := t.TempDir()
		writeCgroupFixture(t, root, "memory.max", "max\n")
		_, _, limitKnown, currentKnown := readCgroupRAMAt(root)
		if limitKnown || currentKnown {
			t.Fatalf("max must be unlimited: limitKnown=%v currentKnown=%v", limitKnown, currentKnown)
		}
	})
}
