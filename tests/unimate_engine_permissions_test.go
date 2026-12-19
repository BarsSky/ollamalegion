package tests

import (
	"os"
	"strings"
	"testing"
)

// R912: the UniMate bridge runs rig_preprocess as root and writes its work
// tree into the worker-owned temporary asset directory. With root:root and
// umask 022 the worker (uid 10001) cannot remove a failed preprocess and the
// asset DELETE fails with permission denied. Keep the engine root but give it
// the worker's gid and group-writable umask; the worker then cleans up its own
// temporary output directory.
func TestR912UnimateEngineRunsWithWorkerGIDForCleanup(t *testing.T) {
	compose, err := os.ReadFile("../deployments/docker-compose.stack.yml")
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	src := string(compose)
	start := strings.Index(src, "\n  unimate-engine:\n")
	if start < 0 {
		t.Fatal("unimate-engine service is missing from docker-compose.stack.yml")
	}
	rest := src[start+1:]
	end := strings.Index(rest, "\n  gguf-reexport:\n")
	if end < 0 {
		t.Fatal("cannot find the end of the unimate-engine service block")
	}
	block := rest[:end]

	if !strings.Contains(block, `user: "0:10001"`) {
		t.Error(`unimate-engine must run as uid 0 with the worker's gid 10001 ("user: \"0:10001\"") so its files are removable by unimateworker`)
	}
	if !strings.Contains(block, "umask 002") {
		t.Error("unimate-engine entrypoint must set umask 002; otherwise the worker gid still has no write permission on engine-created directories")
	}
	if !strings.Contains(block, "exec python3 /opt/bridge/server.py") {
		t.Error("unimate-engine entrypoint must preserve the image bridge command")
	}

	worker, err := os.ReadFile("../docker/unimateworker/Dockerfile")
	if err != nil {
		t.Fatalf("read worker Dockerfile: %v", err)
	}
	w := string(worker)
	if !strings.Contains(w, "adduser -D -u 10001 app") || !strings.Contains(w, "USER app") {
		t.Error("unimateworker UID changed; update unimate-engine user/GID and this guard together")
	}
}
