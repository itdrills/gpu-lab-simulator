package controller

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

func loadController(t *testing.T) *Controller {
	t.Helper()
	ctl := New(state.NewStore(newFake(), ns), &sink{}, cfg(t), node, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	ctl.EnableLoad(nil, time.Second)
	return ctl
}

func TestApplyLoad(t *testing.T) {
	ctl := loadController(t)
	ctl.owners = map[string]string{"sim-h100-0": "ns/a", "sim-h100-1": "ns/b", "sim-h100-2": "ns/c", "sim-h100-4": "ns/d"}
	spec := v1.GPUSimNodeSpec{
		Loads: []v1.Load{
			{Device: "sim-h100-0", Profile: v1.LoadTraining}, {Device: "sim-h100-1", Profile: v1.LoadTraining},
			{Device: "sim-h100-2", Profile: v1.LoadTraining}, {Device: "sim-h100-3", Profile: v1.LoadTraining},
			{Device: "sim-h100-9", Profile: v1.LoadTraining},
		},
		Faults: []v1.Fault{
			{Device: "sim-h100-1", Type: v1.FaultOverTemperature}, {Device: "sim-h100-2", Type: v1.FaultMemoryPressure},
		},
	}
	devs := state.Compute(ctl.cfg, node, spec).Devices
	cond := ctl.applyLoad(devs, spec, time.Now())

	if d := devs[0]; d.UtilizationPercent < 95 || d.Pod != "ns/a" || d.Load != v1.LoadTraining || d.MemoryUsedMiB != 65536 {
		t.Errorf("loaded device: %+v", d)
	}
	if devs[1].ClockMHz >= devs[0].ClockMHz || devs[1].UtilizationPercent < 95 {
		t.Errorf("hot device is not throttled: %+v", devs[1])
	}
	if devs[1].TemperatureC != state.OverTemperatureC || devs[2].MemoryUsedMiB != 77824 {
		t.Errorf("load hides a fault: %+v %+v", devs[1], devs[2])
	}
	if d := devs[3]; d.UtilizationPercent != 0 || d.Pod != "" || d.Load != "" {
		t.Errorf("free device has load: %+v", d)
	}
	if d := devs[4]; d.UtilizationPercent != 0 || d.Pod != "ns/d" || d.Load != "" {
		t.Errorf("device without profile: %+v", d)
	}
	if cond.Reason != "UnknownDevice" || cond.Message != "sim-h100-9" {
		t.Errorf("condition = %+v", cond)
	}
}

func TestControllerLoadFollowsPods(t *testing.T) {
	c := newFake(object(t, 1, v1.GPUSimNodeSpec{Loads: []v1.Load{{Device: "sim-h100-0", Profile: v1.LoadInference}}}))
	store := state.NewStore(c, ns)
	s := &sink{}
	ctl := New(store, s, cfg(t), node, slog.New(slog.NewTextHandler(io.Discard, nil)), s.start)
	var mode atomic.Int32 // 0 free, 1 pod, 2 kubelet error
	ctl.EnableLoad(func(context.Context) (map[string]string, error) {
		switch mode.Load() {
		case 1:
			return map[string]string{"sim-h100-0": "ns/p"}, nil
		case 2:
			return nil, errors.New("kubelet down")
		}
		return nil, nil
	}, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ctl.Run(ctx) }()
	pod := func() string {
		n, err := store.Get(ctx, node)
		if err != nil || len(n.Status.Devices) == 0 {
			return "?"
		}
		return n.Status.Devices[0].Pod
	}
	eventually(t, "free", func() bool { return pod() == "" })
	mode.Store(1)
	eventually(t, "pod", func() bool { return pod() == "ns/p" })
	mode.Store(2)
	time.Sleep(50 * time.Millisecond)
	if p := pod(); p != "ns/p" {
		t.Errorf("assignment lost on kubelet error: %q", p)
	}
	mode.Store(0)
	eventually(t, "released", func() bool { return pod() == "" })
	n, _ := store.Get(ctx, node)
	if !apimeta.IsStatusConditionTrue(n.Status.Conditions, ConditionLoad) {
		t.Error("LoadSimulation condition missing")
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}
