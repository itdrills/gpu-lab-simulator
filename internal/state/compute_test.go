package state

import (
	"reflect"
	"testing"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
)

const node = "gpu-sim-worker-01"

func h100(t *testing.T) inventory.Config {
	t.Helper()
	c, err := inventory.Parse([]byte("resourceName: simulator.itdrills.com/gpu\ndevices: {count: 8, preset: h100-80gb, idPrefix: sim-h100}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

func TestComputeHealthy(t *testing.T) {
	r := Compute(h100(t), node, v1.GPUSimNodeSpec{})
	if len(r.Devices) != 8 || len(r.Healthy) != 8 || r.Outage {
		t.Fatalf("got %d devices, %d health entries, outage=%v", len(r.Devices), len(r.Healthy), r.Outage)
	}
	seen := map[string]bool{}
	for i, d := range r.Devices {
		if d.Index != i || d.ID != "sim-h100-"+string(rune('0'+i)) || d.Health != v1.HealthHealthy || !r.Healthy[d.ID] {
			t.Fatalf("device %d: %+v", i, d)
		}
		if d.TemperatureC != 33 || d.PowerDrawW != 70 || d.PowerLimitW != 700 || d.MemoryMiB != 81920 ||
			d.MemoryUsedMiB != 0 || d.UtilizationPercent != 0 || d.Model != "NVIDIA H100 80GB HBM3" || len(d.Faults) != 0 {
			t.Fatalf("device %d telemetry: %+v", i, d)
		}
		if d.UUID != inventory.DeviceUUID(node, "sim-h100", i) || seen[d.UUID] {
			t.Fatalf("device %d uuid %q", i, d.UUID)
		}
		seen[d.UUID] = true
	}
	assertCondition(t, r, "False", "AllFaultsValid")
}

func TestComputeFaultMatrix(t *testing.T) {
	cases := []struct {
		name     string
		faults   []v1.FaultType
		health   string
		tempC    int
		memUsed  int64
		wantList []v1.FaultType
	}{
		{"unhealthy", []v1.FaultType{v1.FaultUnhealthy}, v1.HealthUnhealthy, 33, 0, []v1.FaultType{v1.FaultUnhealthy}},
		{"overtemp", []v1.FaultType{v1.FaultOverTemperature}, v1.HealthUnhealthy, 95, 0, []v1.FaultType{v1.FaultOverTemperature}},
		{"mempressure", []v1.FaultType{v1.FaultMemoryPressure}, v1.HealthHealthy, 33, 77824, []v1.FaultType{v1.FaultMemoryPressure}},
		{"combined", []v1.FaultType{v1.FaultUnhealthy, v1.FaultMemoryPressure, v1.FaultOverTemperature}, v1.HealthUnhealthy, 95, 77824,
			[]v1.FaultType{v1.FaultMemoryPressure, v1.FaultOverTemperature, v1.FaultUnhealthy}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var spec v1.GPUSimNodeSpec
			for _, f := range tc.faults {
				spec.Faults = append(spec.Faults, v1.Fault{Device: "sim-h100-3", Type: f})
			}
			r := Compute(h100(t), node, spec)
			d := r.Devices[3]
			if d.Health != tc.health || d.TemperatureC != tc.tempC || d.MemoryUsedMiB != tc.memUsed ||
				!reflect.DeepEqual(d.Faults, tc.wantList) {
				t.Fatalf("got %+v", d)
			}
			if r.Healthy["sim-h100-3"] != (tc.health == v1.HealthHealthy) {
				t.Fatalf("Healthy map disagrees with status: %v", r.Healthy["sim-h100-3"])
			}
			for i, o := range r.Devices {
				if i != 3 && (o.Health != v1.HealthHealthy || len(o.Faults) != 0) {
					t.Fatalf("fault leaked to device %d: %+v", i, o)
				}
			}
		})
	}
}

func TestComputeUnknownDevice(t *testing.T) {
	spec := v1.GPUSimNodeSpec{Faults: []v1.Fault{
		{Device: "sim-h100-99", Type: v1.FaultUnhealthy},
		{Device: "sim-h100-1", Type: v1.FaultUnhealthy},
	}}
	r := Compute(h100(t), node, spec)
	if r.Healthy["sim-h100-1"] || r.Devices[1].Health != v1.HealthUnhealthy {
		t.Fatal("valid fault next to an invalid one must still apply")
	}
	if _, ok := r.Healthy["sim-h100-99"]; ok {
		t.Fatal("unknown device must not appear in the health map")
	}
	c := assertCondition(t, r, "True", "UnknownDevice")
	if c.Message != "sim-h100-99" {
		t.Fatalf("message = %q", c.Message)
	}
}

func TestComputeOutage(t *testing.T) {
	if r := Compute(h100(t), node, v1.GPUSimNodeSpec{PluginOutage: true}); !r.Outage {
		t.Fatal("pluginOutage must set Outage")
	}
}

func TestComputeDeterministic(t *testing.T) {
	spec := v1.GPUSimNodeSpec{Faults: []v1.Fault{{Device: "sim-h100-2", Type: v1.FaultOverTemperature}, {Device: "x-1", Type: v1.FaultUnhealthy}}}
	if a, b := Compute(h100(t), node, spec), Compute(h100(t), node, spec); !reflect.DeepEqual(a, b) {
		t.Fatalf("not deterministic:\n%+v\n%+v", a, b)
	}
}

func assertCondition(t *testing.T, r Result, status, reason string) (c struct{ Message string }) {
	t.Helper()
	for _, x := range r.Conditions {
		if x.Type == ConditionInvalidFault {
			if string(x.Status) != status || x.Reason != reason {
				t.Fatalf("condition = %+v, want status %s reason %s", x, status, reason)
			}
			c.Message = x.Message
			return c
		}
	}
	t.Fatalf("no %s condition in %+v", ConditionInvalidFault, r.Conditions)
	return c
}
