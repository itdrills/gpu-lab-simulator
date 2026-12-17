package controller

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/load"
)

// ConditionLoad reports whether this plugin simulates load.
const ConditionLoad = "LoadSimulation"

// EnableLoad turns on the load simulation. assigned returns device ID ->
// "namespace/pod"; the readings are refreshed every interval.
func (c *Controller) EnableLoad(assigned func(context.Context) (map[string]string, error), interval time.Duration) {
	c.assigned, c.loadInterval = assigned, interval
	c.sim = load.New(c.cfg.Telemetry())
}

// refreshAssigned keeps the last known assignment while the kubelet does not answer.
func (c *Controller) refreshAssigned(ctx context.Context) {
	m, err := c.assigned(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Warn("cannot read device assignment; keeping the last one", "error", err.Error())
		}
		return
	}
	c.owners = m
}

// applyLoad puts the simulated load into devs. Faults win over load.
func (c *Controller) applyLoad(devs []v1.DeviceStatus, spec v1.GPUSimNodeSpec, now time.Time) metav1.Condition {
	profiles := make(map[string]v1.LoadProfile, len(spec.Loads))
	for _, l := range spec.Loads {
		profiles[l.Device] = l.Profile
	}
	for i := range devs {
		d := &devs[i]
		p := profiles[d.ID]
		delete(profiles, d.ID)
		d.Pod = c.owners[d.ID]
		hot := slices.Contains(d.Faults, v1.FaultOverTemperature)
		v := c.sim.Step(d.ID, d.Pod, p, hot, now)
		if d.Pod != "" {
			d.Load = p
		}
		d.UtilizationPercent, d.PowerDrawW = v.UtilizationPercent, v.PowerDrawW
		d.MemoryUtilPercent, d.ClockMHz = v.MemoryUtilPercent, v.ClockMHz
		if !hot {
			d.TemperatureC = v.TemperatureC
		}
		d.MemoryUsedMiB = max(d.MemoryUsedMiB, v.MemoryUsedMiB) // MemoryPressure is the minimum
	}
	cond := metav1.Condition{
		Type: ConditionLoad, Status: metav1.ConditionTrue,
		Reason: "Enabled", Message: "load follows spec.loads while a pod holds the device",
	}
	if len(profiles) > 0 { // left over: not in the inventory
		ids := make([]string, 0, len(profiles))
		for id := range profiles {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		cond.Reason, cond.Message = "UnknownDevice", strings.Join(ids, ",")
	}
	return cond
}
