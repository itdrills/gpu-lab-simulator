package main

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/controller"
)

func withLoad(t *testing.T, spec v1.GPUSimNodeSpec) *unstructured.Unstructured {
	t.Helper()
	n, err := v1.FromUnstructured(observed(t, node, 1, spec).(*unstructured.Unstructured))
	if err != nil {
		t.Fatal(err)
	}
	n.Status.Conditions = []metav1.Condition{{Type: controller.ConditionLoad, Status: metav1.ConditionTrue, Reason: "Enabled"}}
	n.Status.Devices[0].Pod, n.Status.Devices[0].Load, n.Status.Devices[0].UtilizationPercent = "ns/p", v1.LoadTraining, 97
	u, err := n.ToUnstructured()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestLoadSetAndClear(t *testing.T) {
	c := withFake(t, withLoad(t, v1.GPUSimNodeSpec{}))
	if code, _, e := gpuSim("load", "set", "--node", node, "--all", "--profile", "training", "--wait=false"); code != 0 {
		t.Fatal(e)
	}
	if code, _, e := gpuSim("load", "set", "--node", node, "--device", "sim-h100-2", "--profile", "leak", "--wait=false"); code != 0 {
		t.Fatal(e)
	}
	l := getNode(t, c).Spec.Loads
	if len(l) != 8 || l[2].Profile != v1.LoadLeak || l[3].Profile != v1.LoadTraining {
		t.Errorf("loads = %+v", l)
	}
	if _, out, _ := gpuSim("load", "set", "--node", node, "--device", "sim-h100-2", "--profile", "leak"); !strings.Contains(out, "nothing to set") {
		t.Errorf("not idempotent: %s", out)
	}
	gpuSim("load", "clear", "--node", node, "--device", "sim-h100-2", "--wait=false")
	if l := getNode(t, c).Spec.Loads; len(l) != 7 {
		t.Errorf("loads = %+v", l)
	}
	gpuSim("load", "clear", "--node", node, "--all", "--wait=false")
	if l := getNode(t, c).Spec.Loads; len(l) != 0 {
		t.Errorf("loads = %+v", l)
	}
}

func TestLoadUsageErrors(t *testing.T) {
	withFake(t, withLoad(t, v1.GPUSimNodeSpec{}))
	for _, args := range [][]string{
		{"load"}, {"load", "start"}, {"load", "set", "--all", "--profile", "training"},
		{"load", "set", "--node", node, "--profile", "training"},
		{"load", "set", "--node", node, "--all", "--device", "sim-h100-0", "--profile", "training"},
		{"load", "set", "--node", node, "--all", "--profile", "mining"},
		{"load", "set", "--node", node, "--device", "nope", "--profile", "training"},
		{"load", "clear", "--node", "nope", "--all"},
	} {
		if code, _, _ := gpuSim(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestLoadSetNeedsEnabledSimulation(t *testing.T) {
	withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	if code, _, e := gpuSim("load", "set", "--node", node, "--all", "--profile", "training"); code != 2 || !strings.Contains(e, "load.enabled") {
		t.Errorf("exit %d: %s", code, e)
	}
}

func TestStatusShowsLoad(t *testing.T) {
	withFake(t, withLoad(t, v1.GPUSimNodeSpec{}))
	_, out, _ := gpuSim("status", node)
	for _, want := range []string{"UTIL(%)", "ns/p", "Training", "97"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q missing in:\n%s", want, out)
		}
	}
}
