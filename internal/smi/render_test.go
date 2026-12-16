package smi

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

var update = flag.Bool("update", false, "rewrite golden files")

func devices() []v1.DeviceStatus {
	return []v1.DeviceStatus{
		{ID: "sim-h100-0", UUID: "GPU-0fd0c71a-c03b-5214-bdc9-d541bdb98a53", Index: 0, Model: "NVIDIA H100 80GB HBM3",
			MemoryMiB: 81920, MemoryUsedMiB: 0, TemperatureC: 33, PowerDrawW: 70, PowerLimitW: 700, UtilizationPercent: 0, Health: v1.HealthHealthy},
		{ID: "sim-h100-1", UUID: "GPU-11111111-2222-5333-8444-555555555555", Index: 1, Model: "NVIDIA H100 80GB HBM3",
			MemoryMiB: 81920, MemoryUsedMiB: 77824, TemperatureC: 95, PowerDrawW: 70, PowerLimitW: 700, UtilizationPercent: 0,
			Health: v1.HealthUnhealthy, Faults: []v1.FaultType{v1.FaultOverTemperature, v1.FaultMemoryPressure}},
	}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read golden (run with -update once and review): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("output differs from %s:\n--- got\n%s\n--- want\n%s", p, got, want)
	}
}

func TestRenderDefault(t *testing.T) {
	var b bytes.Buffer
	if err := RenderDefault(&b, devices(), time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b.Bytes(), []byte("SIMULATED GPU, no NVIDIA driver, no CUDA")) {
		t.Fatalf("default view must state the simulation:\n%s", b.String())
	}
	golden(t, "default.golden", b.Bytes())
}

func TestRenderList(t *testing.T) {
	var b bytes.Buffer
	if err := RenderList(&b, devices()); err != nil {
		t.Fatal(err)
	}
	want := "GPU 0: NVIDIA H100 80GB HBM3 (UUID: GPU-0fd0c71a-c03b-5214-bdc9-d541bdb98a53)\n" +
		"GPU 1: NVIDIA H100 80GB HBM3 (UUID: GPU-11111111-2222-5333-8444-555555555555)\n"
	if b.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

var allFields = []string{"index", "uuid", "name", "memory.total", "memory.used", "memory.free",
	"temperature.gpu", "power.draw", "power.limit", "utilization.gpu", "driver_version"}

func TestRenderQueryUnits(t *testing.T) {
	var b bytes.Buffer
	if err := RenderQuery(&b, devices(), allFields, CSVOptions{}); err != nil {
		t.Fatal(err)
	}
	want := "index, uuid, name, memory.total [MiB], memory.used [MiB], memory.free [MiB], temperature.gpu, power.draw [W], power.limit [W], utilization.gpu [%], driver_version\n" +
		"0, GPU-0fd0c71a-c03b-5214-bdc9-d541bdb98a53, NVIDIA H100 80GB HBM3, 81920 MiB, 0 MiB, 81920 MiB, 33, 70.00 W, 700.00 W, 0 %, SIMULATED\n" +
		"1, GPU-11111111-2222-5333-8444-555555555555, NVIDIA H100 80GB HBM3, 81920 MiB, 77824 MiB, 4096 MiB, 95, 70.00 W, 700.00 W, 0 %, SIMULATED\n"
	if b.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestRenderQueryNoHeaderNoUnits(t *testing.T) {
	var b bytes.Buffer
	if err := RenderQuery(&b, devices(), []string{"index", "memory.used", "power.draw", "utilization.gpu"}, CSVOptions{NoHeader: true, NoUnits: true}); err != nil {
		t.Fatal(err)
	}
	if want := "0, 0, 70.00, 0\n1, 77824, 70.00, 0\n"; b.String() != want {
		t.Fatalf("got %q want %q", b.String(), want)
	}
}

func TestUnknownQueryField(t *testing.T) {
	var b bytes.Buffer
	err := RenderQuery(&b, devices(), []string{"index", "clocks.sm"}, CSVOptions{})
	var fe FieldError
	if !errors.As(err, &fe) || err.Error() != `Field "clocks.sm" is not a valid field to query.` {
		t.Fatalf("err = %v", err)
	}
	if b.Len() != 0 {
		t.Fatalf("nothing may be printed on an invalid query: %q", b.String())
	}
}

func TestFilterBySimGPUIDs(t *testing.T) {
	if got := Filter(devices(), ""); len(got) != 2 {
		t.Fatalf("empty filter must keep all, got %d", len(got))
	}
	got := Filter(devices(), "sim-h100-1, sim-h100-9")
	if len(got) != 1 || got[0].ID != "sim-h100-1" {
		t.Fatalf("filtered = %+v", got)
	}
}
