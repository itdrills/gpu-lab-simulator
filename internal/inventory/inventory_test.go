package inventory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validYAML = `
resourceName: simulator.itdrills.com/gpu
devices:
  count: 8
  model: NVIDIA H100
  memoryMiB: 81920
  idPrefix: sim-h100
`

func TestParseValid(t *testing.T) {
	cfg, err := Parse([]byte(validYAML))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	devs := cfg.DeviceList()
	if len(devs) != 8 {
		t.Fatalf("want 8 devices, got %d", len(devs))
	}
	seen := map[string]bool{}
	for i, d := range devs {
		want := "sim-h100-" + string(rune('0'+i))
		if d.ID != want {
			t.Errorf("device %d: want ID %q, got %q", i, want, d.ID)
		}
		if seen[d.ID] {
			t.Errorf("duplicate ID %q", d.ID)
		}
		seen[d.ID] = true
		if d.Model != "NVIDIA H100" || d.MemoryMiB != 81920 || d.Index != i {
			t.Errorf("device %d metadata wrong: %+v", i, d)
		}
	}
}

func TestDeviceListStable(t *testing.T) {
	a, _ := Parse([]byte(validYAML))
	b, _ := Parse([]byte(validYAML))
	da, db := a.DeviceList(), b.DeviceList()
	for i := range da {
		if da[i] != db[i] {
			t.Fatalf("IDs not stable: %+v vs %+v", da[i], db[i])
		}
	}
}

func TestParseCompatibilityMode(t *testing.T) {
	y := strings.Replace(validYAML, "simulator.itdrills.com/gpu", "nvidia.com/gpu\ncompatibilityMode: true", 1)
	if _, err := Parse([]byte(y)); err != nil {
		t.Fatalf("compat mode should be accepted: %v", err)
	}
}

func TestParseInvalid(t *testing.T) {
	cases := map[string]struct {
		yaml    string
		wantErr string
	}{
		"empty":               {"", "empty"},
		"unknown field":       {validYAML + "extra: 1\n", "unknown field"},
		"typo in device":      {strings.Replace(validYAML, "memoryMiB", "memoryMB", 1), "unknown field"},
		"zero count":          {strings.Replace(validYAML, "count: 8", "count: 0", 1), "devices.count"},
		"negative count":      {strings.Replace(validYAML, "count: 8", "count: -1", 1), "devices.count"},
		"too many":            {strings.Replace(validYAML, "count: 8", "count: 65", 1), "devices.count"},
		"count as string":     {strings.Replace(validYAML, "count: 8", "count: eight", 1), "parse inventory"},
		"zero memory":         {strings.Replace(validYAML, "memoryMiB: 81920", "memoryMiB: 0", 1), "devices.memoryMiB"},
		"missing model":       {strings.Replace(validYAML, "model: NVIDIA H100", "", 1), "devices.model is required"},
		"bad model":           {strings.Replace(validYAML, "NVIDIA H100", "\"H100;rm -rf\"", 1), "devices.model"},
		"missing prefix":      {strings.Replace(validYAML, "idPrefix: sim-h100", "", 1), "idPrefix is required"},
		"uppercase prefix":    {strings.Replace(validYAML, "sim-h100", "SIM-H100", 1), "idPrefix"},
		"missing resource":    {strings.Replace(validYAML, "resourceName: simulator.itdrills.com/gpu", "", 1), "resourceName is required"},
		"no slash":            {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "gpu", 1), "<domain>/<name>"},
		"two slashes":         {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "a.com/b/c", 1), "<domain>/<name>"},
		"bad domain":          {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "Bad_Domain/gpu", 1), "DNS subdomain"},
		"reserved domain":     {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "kubernetes.io/gpu", 1), "reserved"},
		"nvidia without flag": {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "nvidia.com/gpu", 1), "requires compatibilityMode"},
		"amd without flag":    {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "amd.com/gpu", 1), "requires compatibilityMode"},
		"other amd name":      {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "amd.com/cpu", 1), "only \"amd.com/gpu\""},
		"flag without nvidia": {validYAML + "compatibilityMode: true\n", "only valid with"},
		"other nvidia name":   {strings.Replace(validYAML, "simulator.itdrills.com/gpu", "nvidia.com/mig-1g.10gb", 1), "nvidia.com domain"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateReportsAllErrors(t *testing.T) {
	c := &Config{}
	err := c.Validate()
	if err == nil {
		t.Fatal("expected error")
	}
	for _, s := range []string{"resourceName", "devices.count", "devices.memoryMiB", "devices.model", "devices.idPrefix"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error should mention %q: %v", s, err)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "inv.yaml")
	if err := os.WriteFile(p, []byte(validYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestExampleConfigsValid(t *testing.T) {
	for _, p := range []string{
		"../../config/examples/h100-8x.yaml",
		"../../config/examples/h100-8x-nvidia-compat.yaml",
		"../../config/examples/a100-4x.yaml",
		"../../config/examples/l40s-4x.yaml",
	} {
		if _, err := Load(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := Load("../../config/examples/invalid-zero-devices.yaml"); err == nil {
		t.Error("invalid example must be rejected")
	}
}
