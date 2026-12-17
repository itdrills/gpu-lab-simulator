package dcgmbridge

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

var update = flag.Bool("update", false, "rewrite golden files")

const node = "sim-node-1"

func testConfig(preset string, count int) inventory.Config {
	return inventory.Config{
		ResourceName: "simulator.itdrills.com/gpu",
		Devices:      inventory.Devices{Count: count, Preset: preset, IDPrefix: "sim-gpu"},
	}.Resolve()
}

func devices(cfg inventory.Config, faults ...v1.Fault) []v1.DeviceStatus {
	return state.Compute(cfg, node, v1.GPUSimNodeSpec{Faults: faults}).Devices
}

// The golden files are also the input of tests/contract/dcgm.sh, which feeds
// them to the real dcgm-exporter.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("%s differs (run with -update after review)\ngot:\n%s", name, got)
	}
}

func TestGolden(t *testing.T) {
	for _, preset := range []string{"h100-80gb", "rtx-3060"} {
		cfg := testConfig(preset, 4)
		c, err := RenderConfig(cfg, devices(cfg))
		if err != nil {
			t.Fatal(err)
		}
		golden(t, preset+".config.yaml", c)
		busy := devices(cfg)
		busy[0].UtilizationPercent, busy[0].MemoryUtilPercent, busy[0].ClockMHz = 97, 58, 1900
		o, err := RenderOverrides(busy)
		if err != nil {
			t.Fatal(err)
		}
		golden(t, preset+".load.yaml", o)
		for name, faults := range map[string][]v1.Fault{
			"healthy": nil,
			"faults": {
				{Device: "sim-gpu-1", Type: v1.FaultOverTemperature},
				{Device: "sim-gpu-2", Type: v1.FaultMemoryPressure},
				{Device: "sim-gpu-3", Type: v1.FaultUnhealthy},
			},
		} {
			o, err := RenderOverrides(devices(cfg, faults...))
			if err != nil {
				t.Fatal(err)
			}
			golden(t, preset+"."+name+".yaml", o)
		}
	}
}

func parse(t *testing.T, b []byte) map[string]map[string]any {
	t.Helper()
	var d struct {
		Devices map[string]map[string]any `json:"devices"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d.Devices
}

// A bridge that starts during a fault must not turn faulted values into the
// baseline: overrides carry absolute values for every device.
func TestOverridesAreAbsoluteForEveryDevice(t *testing.T) {
	cfg := testConfig("h100-80gb", 2)
	b, err := RenderOverrides(devices(cfg))
	if err != nil {
		t.Fatal(err)
	}
	d := parse(t, b)
	if len(d) != 2 {
		t.Fatalf("devices = %d, want 2", len(d))
	}
	if got := d["1"]["thermal"].(map[string]any)["temperature_gpu_c"]; got != float64(33) {
		t.Errorf("idle temperature = %v, want 33", got)
	}
	if _, ok := d["1"]["failure"]; ok {
		t.Error("healthy device has a failure block")
	}
}

// OverTemperature also makes the device unhealthy, but it is not a memory error.
func TestOnlyUnhealthyFaultInjectsFailure(t *testing.T) {
	cfg := testConfig("h100-80gb", 3)
	b, err := RenderOverrides(devices(cfg,
		v1.Fault{Device: "sim-gpu-0", Type: v1.FaultOverTemperature},
		v1.Fault{Device: "sim-gpu-1", Type: v1.FaultOverTemperature},
		v1.Fault{Device: "sim-gpu-1", Type: v1.FaultUnhealthy}))
	if err != nil {
		t.Fatal(err)
	}
	d := parse(t, b)
	for idx, want := range map[string]bool{"0": false, "1": true, "2": false} {
		if _, got := d[idx]["failure"]; got != want {
			t.Errorf("gpu %s failure = %v, want %v", idx, got, want)
		}
	}
}

func TestMemoryPressureKeepsTotal(t *testing.T) {
	cfg := testConfig("h100-80gb", 1)
	b, err := RenderOverrides(devices(cfg, v1.Fault{Device: "sim-gpu-0", Type: v1.FaultMemoryPressure}))
	if err != nil {
		t.Fatal(err)
	}
	m := parse(t, b)["0"]["memory"].(map[string]any)
	if used, free := m["used_bytes"].(float64), m["free_bytes"].(float64); used != 77824<<20 || used+free != 81920<<20 {
		t.Errorf("used = %v free = %v", used, free)
	}
}

func TestRenderRejectsImpossibleStatus(t *testing.T) {
	cfg := testConfig("h100-80gb", 1)
	if _, err := RenderConfig(cfg, nil); err == nil {
		t.Error("empty device list accepted")
	}
	d := devices(cfg)
	d[0].MemoryUsedMiB = d[0].MemoryMiB + 1
	if _, err := RenderOverrides(d); err == nil {
		t.Error("used > total accepted")
	}
}
