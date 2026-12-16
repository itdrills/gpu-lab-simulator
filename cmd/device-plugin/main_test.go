package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"validate", "-config", "../../config/examples/h100-8x.yaml"}, &out, &errb); code != 0 {
		t.Fatalf("valid config: exit %d, stderr %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "OK: 8 x NVIDIA H100") {
		t.Errorf("unexpected output %q", out.String())
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"validate", "-config", "../../config/examples/invalid-zero-devices.yaml"}, &out, &errb); code != 1 {
		t.Fatalf("invalid config: want exit 1, got %d", code)
	}
	if !strings.Contains(errb.String(), "devices.count") {
		t.Errorf("rejection should explain the problem: %q", errb.String())
	}
}

func TestRunRejectsInvalidConfig(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"run", "-config", "../../config/examples/invalid-zero-devices.yaml", "-plugin-dir", t.TempDir()}, &out, &errb)
	if code != 1 {
		t.Fatalf("want exit 1, got %d", code)
	}
	if !strings.Contains(errb.String(), "rejecting configuration") {
		t.Errorf("missing clear rejection log: %q", errb.String())
	}
}

func TestProbe(t *testing.T) {
	f := filepath.Join(t.TempDir(), "ready")
	var out, errb bytes.Buffer
	if code := run([]string{"probe", "-ready-file", f}, &out, &errb); code != 1 {
		t.Fatalf("missing ready file: want 1, got %d", code)
	}
	if err := os.WriteFile(f, []byte("registered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"probe", "-ready-file", f}, &out, &errb); code != 0 {
		t.Fatalf("present ready file: want 0, got %d", code)
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"bogus"}, &out, &errb); code != 2 {
		t.Fatalf("want 2, got %d", code)
	}
}

func TestRunRejectsBadStateMode(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"run", "-state", "etcd", "-config", "../../config/examples/h100-8x.yaml", "-plugin-dir", t.TempDir()}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "-state") {
		t.Fatalf("want exit 2 mentioning -state, got %d: %q", code, errb.String())
	}
}

func TestRunCRDModeRequiresNodeAndNamespace(t *testing.T) {
	t.Setenv("NODE_NAME", "")
	t.Setenv("POD_NAMESPACE", "")
	var out, errb bytes.Buffer
	code := run([]string{"run", "-state", "crd", "-config", "../../config/examples/h100-8x.yaml", "-plugin-dir", t.TempDir()}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "node name") {
		t.Fatalf("want exit 1 mentioning node name, got %d: %q", code, errb.String())
	}
	t.Setenv("NODE_NAME", "node-a")
	errb.Reset()
	code = run([]string{"run", "-state", "crd", "-config", "../../config/examples/h100-8x.yaml", "-plugin-dir", t.TempDir()}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "namespace") {
		t.Fatalf("want exit 1 mentioning namespace, got %d: %q", code, errb.String())
	}
}

func TestRunCRDModeOutsideClusterFailsClearly(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	t.Setenv("POD_NAMESPACE", "gpu-lab-simulator")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	var out, errb bytes.Buffer
	code := run([]string{"run", "-state", "crd", "-config", "../../config/examples/h100-8x.yaml", "-plugin-dir", t.TempDir()}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "in-cluster") {
		t.Fatalf("want exit 1 mentioning in-cluster config, got %d: %q", code, errb.String())
	}
}
