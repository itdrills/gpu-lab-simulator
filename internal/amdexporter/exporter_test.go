package amdexporter

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

func devices(t *testing.T, faults ...v1.Fault) []v1.DeviceStatus {
	t.Helper()
	c, err := inventory.Parse([]byte("resourceName: simulator.itdrills.com/gpu\ndevices: {count: 2, preset: mi300x, idPrefix: sim-mi300x}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return state.Compute(*c, "n1", v1.GPUSimNodeSpec{Faults: faults}).Devices
}

func value(t *testing.T, body, name, gpu string) string {
	t.Helper()
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, name+`{gpu_id="`+gpu+`",`) {
			return l[strings.LastIndex(l, " ")+1:]
		}
	}
	t.Fatalf("%s for gpu %s missing in\n%s", name, gpu, body)
	return ""
}

func TestRender(t *testing.T) {
	d := devices(t, v1.Fault{Device: "sim-mi300x-1", Type: v1.FaultUnhealthy}, v1.Fault{Device: "sim-mi300x-0", Type: v1.FaultOverTemperature})
	d[0].Pod = "ns/train"
	out := string(Render("n1", d))
	for _, c := range [][3]string{
		{"gpu_health", "0", "0"}, {"gpu_health", "1", "0"}, {"gpu_junction_temperature", "0", "95"},
		{"gpu_total_vram", "1", "196608"}, {"gpu_free_vram", "1", "196608"}, {"gpu_used_vram", "1", "0"},
		{"gpu_ecc_uncorrect_total", "0", "0"}, {"gpu_ecc_uncorrect_total", "1", "1"}, {"gpu_gfx_activity", "0", "0"},
	} {
		if got := value(t, out, c[0], c[1]); got != c[2] {
			t.Errorf("%s gpu %s = %s, want %s", c[0], c[1], got, c[2])
		}
	}
	for _, want := range []string{`namespace="ns",pod="train"} 95`, `card_vendor="AMD"`, `card_series="AMD Instinct MI300X"`, "# HELP gpu_health SIMULATED"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q missing", want)
		}
	}
}

func TestNotReadyBeforeFirstState(t *testing.T) {
	e := New("n1")
	get := func() int {
		r := httptest.NewRecorder()
		e.ServeHTTP(r, httptest.NewRequest("GET", "/metrics", nil))
		return r.Code
	}
	if c := get(); c != 503 {
		t.Errorf("code = %d, want 503", c)
	}
	ch := make(chan *v1.GPUSimNode, 2)
	ch <- &v1.GPUSimNode{} // no status yet
	ch <- &v1.GPUSimNode{Status: v1.GPUSimNodeStatus{Devices: devices(t)}}
	close(ch)
	e.Follow(context.Background(), ch)
	if c := get(); c != 200 {
		t.Errorf("code = %d, want 200", c)
	}
}
