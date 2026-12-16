package v1alpha1

import (
	"os"
	"reflect"
	"sort"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

func sampleNode() *GPUSimNode {
	n := &GPUSimNode{
		TypeMeta:   metav1.TypeMeta{APIVersion: GroupVersion, Kind: Kind},
		ObjectMeta: metav1.ObjectMeta{Name: "node-a", Namespace: "gpu-lab-simulator", Generation: 3},
		Spec: GPUSimNodeSpec{
			Faults: []Fault{
				{Device: "sim-h100-2", Type: FaultUnhealthy, Reason: "drill"},
				{Device: "sim-h100-5", Type: FaultMemoryPressure},
			},
		},
		Status: GPUSimNodeStatus{
			ObservedGeneration: 3,
			PluginState:        PluginServing,
			ResourceName:       "simulator.itdrills.com/gpu",
		},
	}
	for i := 0; i < 8; i++ {
		n.Status.Devices = append(n.Status.Devices, DeviceStatus{
			ID: "sim-h100-" + string(rune('0'+i)), UUID: "GPU-x", Model: "NVIDIA H100 80GB HBM3",
			Index: i, MemoryMiB: 81920, TemperatureC: 33, PowerDrawW: 70, PowerLimitW: 700,
			Health: HealthHealthy,
		})
	}
	return n
}

func TestRoundTrip(t *testing.T) {
	in := sampleNode()
	u, err := in.ToUnstructured()
	if err != nil {
		t.Fatal(err)
	}
	if got := u.GetKind(); got != Kind {
		t.Fatalf("kind = %q, want %q", got, Kind)
	}
	out, err := FromUnstructured(u)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip mismatch:\n in=%+v\nout=%+v", in, out)
	}
}

// crd is the subset of the CRD manifest the test inspects.
type crd struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Group string `json:"group"`
		Scope string `json:"scope"`
		Names struct {
			Kind       string   `json:"kind"`
			Plural     string   `json:"plural"`
			ShortNames []string `json:"shortNames"`
		} `json:"names"`
		Versions []struct {
			Name   string `json:"name"`
			Schema struct {
				OpenAPIV3Schema struct {
					Properties struct {
						Spec struct {
							Properties struct {
								Faults struct {
									MaxItems int `json:"maxItems"`
									Items    struct {
										Properties struct {
											Type struct {
												Enum []string `json:"enum"`
											} `json:"type"`
										} `json:"properties"`
									} `json:"items"`
								} `json:"faults"`
							} `json:"properties"`
						} `json:"spec"`
					} `json:"properties"`
				} `json:"openAPIV3Schema"`
			} `json:"schema"`
		} `json:"versions"`
	} `json:"spec"`
}

func TestCRDEnumsMatchConstants(t *testing.T) {
	raw, err := os.ReadFile("../../charts/gpu-lab-simulator/crds/gpusimnodes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var c crd
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Metadata.Name != GVR.Resource+"."+GVR.Group || c.Spec.Group != GVR.Group ||
		c.Spec.Names.Plural != GVR.Resource || c.Spec.Names.Kind != Kind || c.Spec.Scope != "Namespaced" {
		t.Fatalf("CRD identity mismatch: %+v", c)
	}
	if len(c.Spec.Versions) != 1 || c.Spec.Versions[0].Name != GVR.Version {
		t.Fatalf("versions = %+v, want only %s", c.Spec.Versions, GVR.Version)
	}
	faults := c.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties.Spec.Properties.Faults
	if faults.MaxItems != MaxFaults {
		t.Fatalf("maxItems = %d, want %d", faults.MaxItems, MaxFaults)
	}
	got := append([]string(nil), faults.Items.Properties.Type.Enum...)
	sort.Strings(got)
	want := []string{string(FaultMemoryPressure), string(FaultOverTemperature), string(FaultUnhealthy)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("enum = %v, want %v", got, want)
	}
	if c.Metadata.Labels["app.kubernetes.io/managed-by"] != "gpu-lab-simulator" {
		t.Fatalf("CRD must carry managed-by label, got %v", c.Metadata.Labels)
	}
}
