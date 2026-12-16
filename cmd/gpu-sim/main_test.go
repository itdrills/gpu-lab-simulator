package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

const (
	ns   = "gpu-lab-simulator"
	node = "node-a"
)

// observed builds a GPUSimNode as the plugin would have written it.
func observed(t *testing.T, name string, gen int64, spec v1.GPUSimNodeSpec) runtime.Object {
	t.Helper()
	c, err := inventory.Parse([]byte("resourceName: simulator.itdrills.com/gpu\ndevices: {count: 8, preset: h100-80gb, idPrefix: sim-h100}\n"))
	if err != nil {
		t.Fatal(err)
	}
	r := state.Compute(*c, name, spec)
	n := &v1.GPUSimNode{Spec: spec, Status: v1.GPUSimNodeStatus{
		ObservedGeneration: gen, PluginState: v1.PluginServing,
		ResourceName: "simulator.itdrills.com/gpu", Devices: r.Devices,
	}}
	n.Name, n.Namespace, n.Generation = name, ns, gen
	if spec.PluginOutage {
		n.Status.PluginState = v1.PluginOutage
	}
	u, err := n.ToUnstructured()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func withFake(t *testing.T, objs ...runtime.Object) *dynfake.FakeDynamicClient {
	t.Helper()
	c := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{v1.GVR: v1.ListKind}, objs...)
	old := newStore
	newStore = func(g globals) (*state.Store, error) { return state.NewStore(c, g.namespace), nil }
	t.Cleanup(func() { newStore = old })
	return c
}

func gpuSim(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func getNode(t *testing.T, c *dynfake.FakeDynamicClient) *v1.GPUSimNode {
	t.Helper()
	n, err := state.NewStore(c, ns).Get(context.Background(), node)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestListTable(t *testing.T) {
	withFake(t,
		observed(t, node, 3, v1.GPUSimNodeSpec{Faults: []v1.Fault{{Device: "sim-h100-7", Type: v1.FaultUnhealthy}}}),
		observed(t, "node-b", 1, v1.GPUSimNodeSpec{PluginOutage: true}),
	)
	code, out, errOut := gpuSim("list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	want := `# SIMULATED GPUs (gpu-lab-simulator), no real hardware
NODE    MODEL                  DEVICES  HEALTHY  UNHEALTHY  PLUGIN   SYNCED
node-a  NVIDIA H100 80GB HBM3  8        7        1          Serving  true
node-b  NVIDIA H100 80GB HBM3  8        8        0          Outage   true
`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestStatusTable(t *testing.T) {
	withFake(t, observed(t, node, 2, v1.GPUSimNodeSpec{Faults: []v1.Fault{{Device: "sim-h100-1", Type: v1.FaultOverTemperature}}}))
	code, out, _ := gpuSim("status", node)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if lines[0] != "# SIMULATED GPUs (gpu-lab-simulator), no real hardware" ||
		!strings.HasPrefix(lines[2], "INDEX") || len(lines) != 3+8 {
		t.Fatalf("unexpected layout:\n%s", out)
	}
	if f := strings.Fields(lines[4]); f[1] != "sim-h100-1" || f[3] != "Unhealthy" || f[4] != "95" || f[7] != "OverTemperature" {
		t.Fatalf("device row = %v", f)
	}
}

func TestStatusJSONMatchesCR(t *testing.T) {
	c := withFake(t, observed(t, node, 4, v1.GPUSimNodeSpec{Faults: []v1.Fault{{Device: "sim-h100-2", Type: v1.FaultMemoryPressure}}}))
	code, out, _ := gpuSim("-o", "json", "status", node)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var got v1.GPUSimNode
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	want := getNode(t, c)
	if got.Status.Devices[2].MemoryUsedMiB != want.Status.Devices[2].MemoryUsedMiB || got.Status.ObservedGeneration != 4 ||
		got.Status.Devices[2].UUID != want.Status.Devices[2].UUID {
		t.Fatalf("JSON does not match CR: %+v", got.Status.Devices[2])
	}
}

func TestFaultInjectIdempotent(t *testing.T) {
	c := withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	for _, reason := range []string{"first", "second"} {
		if code, _, errOut := gpuSim("fault", "inject", "--node", node, "--device", "sim-h100-3", "--type", "unhealthy", "--reason", reason, "--wait=false"); code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
	}
	f := getNode(t, c).Spec.Faults
	if len(f) != 1 || f[0] != (v1.Fault{Device: "sim-h100-3", Type: v1.FaultUnhealthy, Reason: "second"}) {
		t.Fatalf("faults = %+v", f)
	}
}

func TestFaultInjectTypes(t *testing.T) {
	c := withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	for flag, want := range map[string]v1.FaultType{"overtemp": v1.FaultOverTemperature, "mempressure": v1.FaultMemoryPressure} {
		if code, _, errOut := gpuSim("fault", "inject", "--node", node, "--device", "sim-h100-0", "--type", flag, "--wait=false"); code != 0 {
			t.Fatalf("%s: exit %d: %s", flag, code, errOut)
		}
		found := false
		for _, f := range getNode(t, c).Spec.Faults {
			found = found || (f.Device == "sim-h100-0" && f.Type == want)
		}
		if !found {
			t.Fatalf("%s not stored", flag)
		}
	}
}

func TestFaultInjectRetriesOnConflict(t *testing.T) {
	c := withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	var mu sync.Mutex
	conflicts := 1
	c.PrependReactor("update", v1.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if conflicts > 0 {
			conflicts--
			// A concurrent writer added another fault before our update.
			return true, nil, apierrors.NewConflict(v1.GVR.GroupResource(), node, nil)
		}
		return false, nil, nil
	})
	if code, _, errOut := gpuSim("fault", "inject", "--node", node, "--device", "sim-h100-5", "--type", "unhealthy", "--wait=false"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if f := getNode(t, c).Spec.Faults; len(f) != 1 || f[0].Device != "sim-h100-5" {
		t.Fatalf("faults = %+v", f)
	}
}

func TestFaultInjectUnknownDeviceExit2(t *testing.T) {
	c := withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	code, _, errOut := gpuSim("fault", "inject", "--node", node, "--device", "sim-h100-99", "--type", "unhealthy")
	if code != 2 || !strings.Contains(errOut, "sim-h100-99") {
		t.Fatalf("want exit 2 naming the device, got %d: %s", code, errOut)
	}
	if len(getNode(t, c).Spec.Faults) != 0 {
		t.Fatal("nothing must be written for an unknown device")
	}
}

func TestFaultUsageErrors(t *testing.T) {
	withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	cases := [][]string{
		{"fault", "inject", "--device", "sim-h100-1", "--type", "unhealthy"},                     // no node
		{"fault", "inject", "--node", node, "--type", "unhealthy"},                               // no device
		{"fault", "inject", "--node", node, "--device", "sim-h100-1", "--type", "melted"},        // bad type
		{"fault", "inject", "--node", node, "--device", "sim-h100-1", "--type", "plugin-outage"}, // outage takes no device
		{"fault", "clear", "--node", node},                                                       // nothing selected
		{"fault", "explode"},
		{"bogus"},
	}
	for _, args := range cases {
		if code, _, _ := gpuSim(args...); code != 2 {
			t.Errorf("%v: want exit 2, got %d", args, code)
		}
	}
}

func TestFaultClearAll(t *testing.T) {
	c := withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{PluginOutage: true, Faults: []v1.Fault{
		{Device: "sim-h100-1", Type: v1.FaultUnhealthy}, {Device: "sim-h100-2", Type: v1.FaultMemoryPressure},
	}}))
	if code, _, errOut := gpuSim("fault", "clear", "--node", node, "--all", "--wait=false"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if sp := getNode(t, c).Spec; len(sp.Faults) != 0 || sp.PluginOutage {
		t.Fatalf("spec after clear --all = %+v", sp)
	}
}

func TestFaultClearDevice(t *testing.T) {
	c := withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{Faults: []v1.Fault{
		{Device: "sim-h100-1", Type: v1.FaultUnhealthy}, {Device: "sim-h100-1", Type: v1.FaultMemoryPressure}, {Device: "sim-h100-2", Type: v1.FaultUnhealthy},
	}}))
	if code, _, _ := gpuSim("fault", "clear", "--node", node, "--device", "sim-h100-1", "--type", "mempressure", "--wait=false"); code != 0 {
		t.Fatal("clear by device+type failed")
	}
	if f := getNode(t, c).Spec.Faults; len(f) != 2 {
		t.Fatalf("after device+type clear: %+v", f)
	}
	if code, _, _ := gpuSim("fault", "clear", "--node", node, "--device", "sim-h100-1", "--wait=false"); code != 0 {
		t.Fatal("clear by device failed")
	}
	if f := getNode(t, c).Spec.Faults; len(f) != 1 || f[0].Device != "sim-h100-2" {
		t.Fatalf("after device clear: %+v", f)
	}
	code, out, _ := gpuSim("fault", "clear", "--node", node, "--device", "sim-h100-5", "--wait=false")
	if code != 0 || !strings.Contains(out, "nothing to clear") {
		t.Fatalf("clearing a missing fault: exit %d, %q", code, out)
	}
}

func TestPluginOutageFlag(t *testing.T) {
	c := withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	if code, _, errOut := gpuSim("fault", "inject", "--node", node, "--type", "plugin-outage", "--wait=false"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !getNode(t, c).Spec.PluginOutage {
		t.Fatal("pluginOutage not set")
	}
	if code, _, _ := gpuSim("fault", "clear", "--node", node, "--type", "plugin-outage", "--wait=false"); code != 0 {
		t.Fatal("clear plugin-outage failed")
	}
	if getNode(t, c).Spec.PluginOutage {
		t.Fatal("pluginOutage not cleared")
	}
}

func TestFaultWaitsForObservedGeneration(t *testing.T) {
	// The fake client never bumps generation, so observedGeneration (1) >= generation (1)
	// holds immediately; this pins that --wait succeeds once the plugin caught up.
	withFake(t, observed(t, node, 1, v1.GPUSimNodeSpec{}))
	if code, out, errOut := gpuSim("fault", "inject", "--node", node, "--device", "sim-h100-0", "--type", "unhealthy", "--timeout", "2s"); code != 0 || !strings.Contains(out, "observed") {
		t.Fatalf("exit %d out=%q err=%q", code, out, errOut)
	}
}
