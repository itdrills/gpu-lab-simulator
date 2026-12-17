package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

func fakeDevices(t *testing.T, err error) {
	t.Helper()
	old := loadDevices
	loadDevices = func(context.Context) ([]v1.DeviceStatus, error) {
		if err != nil {
			return nil, err
		}
		return []v1.DeviceStatus{
			{ID: "sim-h100-0", UUID: "GPU-a", Index: 0, Model: "NVIDIA H100 80GB HBM3", MemoryMiB: 81920, Health: v1.HealthHealthy},
			{ID: "sim-h100-1", UUID: "GPU-b", Index: 1, Model: "NVIDIA H100 80GB HBM3", MemoryMiB: 81920, Health: v1.HealthHealthy},
		}, nil
	}
	t.Cleanup(func() { loadDevices = old })
}

func runSMI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestList(t *testing.T) {
	fakeDevices(t, nil)
	for _, flag := range []string{"-L", "--list-gpus"} {
		code, out, _ := runSMI(flag)
		if code != 0 || out != "GPU 0: NVIDIA H100 80GB HBM3 (UUID: GPU-a)\nGPU 1: NVIDIA H100 80GB HBM3 (UUID: GPU-b)\n" {
			t.Fatalf("%s: exit %d, %q", flag, code, out)
		}
	}
}

func TestContainerViewFiltersBySimGPUIDs(t *testing.T) {
	fakeDevices(t, nil)
	t.Setenv("SIM_GPU_IDS", "sim-h100-1")
	code, out, _ := runSMI("--query-gpu=index,uuid", "--format=csv,noheader")
	if code != 0 || out != "1, GPU-b\n" {
		t.Fatalf("exit %d, %q", code, out)
	}
}

func TestQueryDefaultsToCSV(t *testing.T) {
	fakeDevices(t, nil)
	t.Setenv("SIM_GPU_IDS", "")
	code, out, _ := runSMI("--query-gpu=index,memory.total")
	if code != 0 || out != "index, memory.total [MiB]\n0, 81920 MiB\n1, 81920 MiB\n" {
		t.Fatalf("exit %d, %q", code, out)
	}
}

func TestUnknownQueryFieldExit2(t *testing.T) {
	fakeDevices(t, nil)
	code, out, errOut := runSMI("--query-gpu=index,fan.speed", "--format=csv")
	if code != 2 || out != "" || !strings.Contains(errOut, `Field "fan.speed" is not a valid field to query.`) {
		t.Fatalf("exit %d out=%q err=%q", code, out, errOut)
	}
}

func TestBadFormatExit2(t *testing.T) {
	fakeDevices(t, nil)
	for _, f := range []string{"--format=json", "--format=csv,bogus"} {
		if code, _, _ := runSMI("--query-gpu=index", f); code != 2 {
			t.Errorf("%s: want exit 2, got %d", f, code)
		}
	}
	if code, _, _ := runSMI("--format=csv"); code != 2 {
		t.Error("--format without --query-gpu must be a usage error")
	}
}

func TestDefaultView(t *testing.T) {
	fakeDevices(t, nil)
	code, out, _ := runSMI()
	if code != 0 || !strings.Contains(out, "SIMULATED GPU, no NVIDIA driver, no CUDA") || !strings.Contains(out, "GPU-b") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestSourceErrorExit1(t *testing.T) {
	fakeDevices(t, errors.New("forbidden"))
	code, _, errOut := runSMI("-L")
	if code != 1 || !strings.Contains(errOut, "forbidden") {
		t.Fatalf("exit %d err=%q", code, errOut)
	}
}
