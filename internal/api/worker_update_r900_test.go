package api

import "testing"

func TestR900_WorkerUpdateTagAndImage(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"r900-sm86", "r900-sm86", true},
		{"gpu-r900-sm86", "r900-sm86", true},
		{"  r900-plan2  ", "r900-plan2", true},
		{"", "", false},
		{"bad tag", "", false},
		{"../escape", "", false},
	}
	for _, tc := range cases {
		got, ok := normalizeWorkerUpdateTagR900(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("normalize(%q)=(%q,%v), want (%q,%v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	cfg := loadWorkerUpdateConfigR900()
	cfg.ImageRepo = "ollama-legion/cppworker"
	cfg.Prefix = "gpu-"
	if got := workerUpdateImageR900(cfg, "r900-sm86"); got != "ollama-legion/cppworker:gpu-r900-sm86" {
		t.Fatalf("image=%q", got)
	}
}

func TestR900_WorkerUpdateComposeArgs(t *testing.T) {
	cfg := workerUpdateConfigR900{
		Compose: "/opt/proj/deployments/docker-compose.stack.yml",
		EnvFile: "/opt/proj/deployments/.env",
		Profile: "full", Service: "cppworker-gpu",
	}
	args := workerUpdateComposeArgsR900(cfg)
	if len(args) == 0 || args[0] != "compose" {
		t.Fatalf("args=%v", args)
	}
	for _, want := range []string{"--no-build", "--force-recreate", "cppworker-gpu", "full"} {
		found := false
		for _, a := range args {
			if a == want {
				found = true
			}
		}
		if !found {
			t.Errorf("args не содержат %q: %v", want, args)
		}
	}
}
