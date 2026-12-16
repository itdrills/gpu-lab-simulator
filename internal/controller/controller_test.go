package controller

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

// sink records HealthSink calls and the plugin start in order.
type sink struct {
	mu         sync.Mutex
	events     []string
	health     map[string]bool
	outage     bool
	noRegister bool // start does not register (kubelet unreachable)
	registered bool
	regC       chan struct{}
}

func (s *sink) Registered() (bool, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.regC == nil {
		s.regC = make(chan struct{})
	}
	return s.registered, s.regC
}

func (s *sink) setRegistered(r bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.regC == nil {
		s.regC = make(chan struct{})
	}
	if s.registered != r {
		s.registered = r
		close(s.regC)
		s.regC = make(chan struct{})
	}
}

func (s *sink) SetHealth(h map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, "health")
	s.health = map[string]bool{}
	for k, v := range h {
		s.health[k] = v
	}
}

func (s *sink) SetOutage(out bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if out {
		s.events = append(s.events, "outage=true")
	} else {
		s.events = append(s.events, "outage=false")
	}
	s.outage = out
}

func (s *sink) start(ctx context.Context) error {
	s.mu.Lock()
	s.events = append(s.events, "start")
	reg := !s.noRegister
	s.mu.Unlock()
	if reg {
		s.setRegistered(true)
	}
	<-ctx.Done()
	return nil
}

func (s *sink) snapshot() ([]string, map[string]bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := map[string]bool{}
	for k, v := range s.health {
		h[k] = v
	}
	return append([]string(nil), s.events...), h, s.outage
}

func cfg(t *testing.T) inventory.Config {
	t.Helper()
	c, err := inventory.Parse([]byte("resourceName: simulator.itdrills.com/gpu\ndevices: {count: 8, preset: h100-80gb, idPrefix: sim-h100}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

func object(t *testing.T, generation int64, spec v1.GPUSimNodeSpec) *unstructured.Unstructured {
	t.Helper()
	n := &v1.GPUSimNode{Spec: spec}
	n.Name, n.Namespace, n.Generation = node, ns, generation
	u, err := n.ToUnstructured()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newFake(objs ...runtime.Object) *dynfake.FakeDynamicClient {
	return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{v1.GVR: v1.ListKind}, objs...)
}

func runController(t *testing.T, c *dynfake.FakeDynamicClient) (*sink, *state.Store, func()) {
	t.Helper()
	return runControllerWith(t, c, &sink{})
}

func runControllerWith(t *testing.T, c *dynfake.FakeDynamicClient, s *sink) (*sink, *state.Store, func()) {
	t.Helper()
	store := state.NewStore(c, ns)
	ctl := New(store, s, cfg(t), node, slog.New(slog.NewTextHandler(io.Discard, nil)), s.start)
	ctl.RetryInterval = 20 * time.Millisecond
	ctl.Resync = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ctl.Run(ctx) }()
	return s, store, func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("controller did not stop")
		}
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func indexOf(events []string, e string) int {
	for i, x := range events {
		if x == e {
			return i
		}
	}
	return -1
}

func TestControllerWaitsForFirstRead(t *testing.T) {
	c := newFake()
	var mu sync.Mutex
	failures := 3
	c.PrependReactor("get", v1.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if failures > 0 {
			failures--
			return true, nil, apierrors.NewInternalError(errors.New("api down"))
		}
		return false, nil, nil
	})
	s, _, stop := runController(t, c)
	defer stop()
	eventually(t, "plugin start", func() bool { ev, _, _ := s.snapshot(); return indexOf(ev, "start") >= 0 })
	ev, _, _ := s.snapshot()
	mu.Lock()
	left := failures
	mu.Unlock()
	if left != 0 {
		t.Fatalf("started with %d failed reads still pending", left)
	}
	if h := indexOf(ev, "health"); h < 0 || h > indexOf(ev, "start") {
		t.Fatalf("health must be applied before the plugin starts: %v", ev)
	}
}

func TestControllerAppliesFaultAndStatus(t *testing.T) {
	c := newFake(object(t, 5, v1.GPUSimNodeSpec{Faults: []v1.Fault{{Device: "sim-h100-2", Type: v1.FaultUnhealthy}}}))
	s, store, stop := runController(t, c)
	defer stop()
	eventually(t, "status written", func() bool {
		n, err := store.Get(context.Background(), node)
		return err == nil && n.Status.ObservedGeneration == 5 && len(n.Status.Devices) == 8
	})
	_, h, _ := s.snapshot()
	if h["sim-h100-2"] || !h["sim-h100-1"] {
		t.Fatalf("health = %v", h)
	}
	n, _ := store.Get(context.Background(), node)
	if n.Status.Devices[2].Health != v1.HealthUnhealthy || n.Status.PluginState != v1.PluginServing ||
		n.Status.ResourceName != "simulator.itdrills.com/gpu" {
		t.Fatalf("status = %+v", n.Status)
	}
	if len(n.Status.Conditions) != 1 || n.Status.Conditions[0].LastTransitionTime.IsZero() {
		t.Fatalf("conditions must carry a transition time: %+v", n.Status.Conditions)
	}
}

func TestControllerOutagePersistsAcrossRestart(t *testing.T) {
	c := newFake(object(t, 2, v1.GPUSimNodeSpec{PluginOutage: true}))
	s, store, stop := runController(t, c)
	defer stop()
	eventually(t, "plugin start", func() bool { ev, _, _ := s.snapshot(); return indexOf(ev, "start") >= 0 })
	ev, _, out := s.snapshot()
	if o := indexOf(ev, "outage=true"); o < 0 || o > indexOf(ev, "start") || !out {
		t.Fatalf("outage must be set before the plugin starts: %v", ev)
	}
	eventually(t, "status Outage", func() bool {
		n, err := store.Get(context.Background(), node)
		return err == nil && n.Status.PluginState == v1.PluginOutage
	})
}

func TestControllerRecovery(t *testing.T) {
	c := newFake(object(t, 1, v1.GPUSimNodeSpec{Faults: []v1.Fault{{Device: "sim-h100-4", Type: v1.FaultOverTemperature}}}))
	s, store, stop := runController(t, c)
	defer stop()
	eventually(t, "fault applied", func() bool { _, h, _ := s.snapshot(); v, ok := h["sim-h100-4"]; return ok && !v })
	if _, err := store.MutateSpec(context.Background(), node, func(sp *v1.GPUSimNodeSpec) error {
		sp.Faults = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "recovery", func() bool { _, h, _ := s.snapshot(); return h["sim-h100-4"] })
	eventually(t, "status recovered", func() bool {
		n, err := store.Get(context.Background(), node)
		return err == nil && len(n.Status.Devices) == 8 && n.Status.Devices[4].Health == v1.HealthHealthy && n.Status.Devices[4].TemperatureC == 33
	})
}

func TestControllerRecreatesDeletedObject(t *testing.T) {
	c := newFake()
	_, store, stop := runController(t, c)
	defer stop()
	eventually(t, "object created", func() bool { _, err := store.Get(context.Background(), node); return err == nil })
	if err := c.Resource(v1.GVR).Namespace(ns).Delete(context.Background(), node, metaDelete()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "object recreated by resync", func() bool {
		n, err := store.Get(context.Background(), node)
		return err == nil && len(n.Status.Devices) == 8
	})
}

func metaDelete() metav1.DeleteOptions { return metav1.DeleteOptions{} }

// Review I-2: status.pluginState is observed, not asserted.
func TestControllerReportsStartingUntilRegistered(t *testing.T) {
	c := newFake(object(t, 1, v1.GPUSimNodeSpec{}))
	s, store, stop := runControllerWith(t, c, &sink{noRegister: true})
	defer stop()
	state := func() string {
		n, err := store.Get(context.Background(), node)
		if err != nil {
			return ""
		}
		return n.Status.PluginState
	}
	eventually(t, "status Starting", func() bool { return state() == v1.PluginStarting })
	time.Sleep(250 * time.Millisecond) // several resyncs: must not flip to Serving
	if got := state(); got != v1.PluginStarting {
		t.Fatalf("pluginState = %q while unregistered", got)
	}
	s.setRegistered(true)
	eventually(t, "status Serving", func() bool { return state() == v1.PluginServing })
	s.setRegistered(false)
	eventually(t, "status Starting again", func() bool { return state() == v1.PluginStarting })
}
