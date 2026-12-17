package inventory

import (
	"regexp"
	"strings"
	"testing"
)

var uuidRe = regexp.MustCompile(`^GPU-[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestDeviceUUIDStable(t *testing.T) {
	a := DeviceUUID("gpu-sim-worker-01", "sim-h100", 3)
	if a != DeviceUUID("gpu-sim-worker-01", "sim-h100", 3) {
		t.Fatal("same input must give the same UUID")
	}
	if !uuidRe.MatchString(a) {
		t.Fatalf("%q is not a GPU-<uuidv5>", a)
	}
	if a == DeviceUUID("gpu-sim-worker-02", "sim-h100", 3) {
		t.Fatal("different node must give a different UUID")
	}
	if a == DeviceUUID("gpu-sim-worker-01", "sim-h100", 4) {
		t.Fatal("different index must give a different UUID")
	}
}

// Pins the algorithm: changing the namespace UUID or the name format changes
// every simulated GPU identity, which must be a deliberate decision.
func TestDeviceUUIDGolden(t *testing.T) {
	// Independently computed: python3 uuid.uuid5(UUID("6f1c1b7e-2d4a-5b8e-9c3f-0a1b2c3d4e5f"), "node-a/sim-h100/0")
	const want = "GPU-0fd0c71a-c03b-5214-bdc9-d541bdb98a53"
	if got := DeviceUUID("node-a", "sim-h100", 0); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func parse(t *testing.T, y string) (*Config, error) {
	t.Helper()
	return Parse([]byte(y))
}

func TestPresetFill(t *testing.T) {
	c, err := parse(t, "resourceName: simulator.itdrills.com/gpu\ndevices: {count: 4, preset: a100-40gb, idPrefix: sim-a100}\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Devices.Model != "NVIDIA A100-SXM4-40GB" || c.Devices.MemoryMiB != 40960 {
		t.Fatalf("got model=%q mem=%d", c.Devices.Model, c.Devices.MemoryMiB)
	}
}

func TestPresetUnknownRejected(t *testing.T) {
	_, err := parse(t, "resourceName: simulator.itdrills.com/gpu\ndevices: {count: 4, preset: v100, idPrefix: sim}\n")
	if err == nil || !strings.Contains(err.Error(), `unknown preset "v100"`) {
		t.Fatalf("want unknown preset error, got %v", err)
	}
}

func TestExplicitOverridesPreset(t *testing.T) {
	c, err := parse(t, "resourceName: simulator.itdrills.com/gpu\ndevices: {count: 2, preset: h100-80gb, model: Custom H100, memoryMiB: 1024, idPrefix: sim}\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Devices.Model != "Custom H100" || c.Devices.MemoryMiB != 1024 {
		t.Fatalf("explicit fields must win, got %q %d", c.Devices.Model, c.Devices.MemoryMiB)
	}
}

func TestPresetTable(t *testing.T) {
	want := map[string]Preset{
		"h100-80gb": {"NVIDIA H100 80GB HBM3", 81920, 33, 70, 700, 345, 1980, "hopper", ""},
		"a100-80gb": {"NVIDIA A100-SXM4-80GB", 81920, 32, 60, 400, 210, 1410, "ampere", ""},
		"a100-40gb": {"NVIDIA A100-SXM4-40GB", 40960, 32, 55, 400, 210, 1410, "ampere", ""},
		"l40s":      {"NVIDIA L40S", 46068, 30, 35, 350, 210, 2520, "ada_lovelace", ""},
		"rtx-3090":  {"NVIDIA GeForce RTX 3090", 24576, 35, 30, 350, 210, 2100, "ampere", ""},
		"rtx-3060":  {"NVIDIA GeForce RTX 3060", 12288, 34, 15, 170, 210, 2100, "ampere", ""},
		"mi300x":    {"AMD Instinct MI300X", 196608, 38, 120, 750, 132, 2100, "", VendorAMD},
	}
	if len(want) != len(presets) {
		t.Errorf("%d presets, %d tested", len(presets), len(want))
	}
	for name, w := range want {
		if strings.HasPrefix(name, "mi") != (w.Vendor == VendorAMD) {
			t.Errorf("preset %s: the chart selects the AMD exporter by the prefix mi", name)
		}
		got, ok := LookupPreset(name)
		if !ok || got != w {
			t.Errorf("preset %s = %+v (ok=%v), want %+v", name, got, ok, w)
		}
	}
	if _, ok := LookupPreset("v100"); ok {
		t.Error("v100 must not exist")
	}
}

func TestTelemetryDefaults(t *testing.T) {
	c, err := parse(t, "resourceName: simulator.itdrills.com/gpu\ndevices: {count: 1, model: NVIDIA H100, memoryMiB: 81920, idPrefix: sim-h100}\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Telemetry(); got != (Preset{Model: "NVIDIA H100", MemoryMiB: 81920, IdleTempC: 33, IdlePowerW: 50, PowerLimitW: 300, IdleClockMHz: 210, MaxClockMHz: 1500, Vendor: VendorNVIDIA}) {
		t.Fatalf("defaults without preset: %+v", got)
	}
	c2, _ := parse(t, "resourceName: simulator.itdrills.com/gpu\ndevices: {count: 1, preset: l40s, idPrefix: sim}\n")
	if got := c2.Telemetry(); got.IdlePowerW != 35 || got.PowerLimitW != 350 || got.IdleTempC != 30 {
		t.Fatalf("preset telemetry: %+v", got)
	}
}
