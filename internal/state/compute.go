// Package state computes and stores the shared simulated GPU state
// (GPUSimNode). Compute is pure and deterministic; Store persists it.
package state

import (
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
)

// Simulated fault effects (documented in ADR 0007).
const (
	OverTemperatureC      = 95
	MemoryPressurePct     = 95
	ConditionInvalidFault = "InvalidFault"
)

// Result is the computed device state for one node.
type Result struct {
	Devices []v1.DeviceStatus
	// Healthy maps kubelet device ID -> health; only inventory devices appear.
	Healthy map[string]bool
	Outage  bool
	// Conditions carry no LastTransitionTime (Compute is pure); the caller
	// merges them with meta.SetStatusCondition.
	Conditions []metav1.Condition
}

// Compute derives the observed device state from the inventory and the desired
// faults. Faults on devices that are not in the inventory are ignored and
// reported through the InvalidFault condition.
func Compute(cfg inventory.Config, nodeName string, spec v1.GPUSimNodeSpec) Result {
	tel := cfg.Telemetry()
	devs := cfg.DeviceList()

	byDevice := map[string]map[v1.FaultType]bool{}
	known := make(map[string]bool, len(devs))
	for _, d := range devs {
		known[d.ID] = true
	}
	unknown := map[string]bool{}
	for _, f := range spec.Faults {
		if !known[f.Device] {
			unknown[f.Device] = true
			continue
		}
		if byDevice[f.Device] == nil {
			byDevice[f.Device] = map[v1.FaultType]bool{}
		}
		byDevice[f.Device][f.Type] = true
	}

	r := Result{Healthy: make(map[string]bool, len(devs)), Outage: spec.PluginOutage}
	for _, d := range devs {
		st := v1.DeviceStatus{
			ID:           d.ID,
			UUID:         inventory.DeviceUUID(nodeName, cfg.Devices.IDPrefix, d.Index),
			Index:        d.Index,
			Model:        tel.Model,
			MemoryMiB:    int64(d.MemoryMiB),
			TemperatureC: tel.IdleTempC,
			PowerDrawW:   tel.IdlePowerW,
			PowerLimitW:  tel.PowerLimitW,
			ClockMHz:     tel.IdleClockMHz,
			Health:       v1.HealthHealthy,
		}
		faults := byDevice[d.ID]
		if faults[v1.FaultUnhealthy] {
			st.Health = v1.HealthUnhealthy
		}
		if faults[v1.FaultOverTemperature] {
			st.Health = v1.HealthUnhealthy
			st.TemperatureC = OverTemperatureC
		}
		if faults[v1.FaultMemoryPressure] {
			st.MemoryUsedMiB = st.MemoryMiB * MemoryPressurePct / 100
		}
		for ft := range faults {
			st.Faults = append(st.Faults, ft)
		}
		sort.Slice(st.Faults, func(i, j int) bool { return st.Faults[i] < st.Faults[j] })
		r.Devices = append(r.Devices, st)
		r.Healthy[d.ID] = st.Health == v1.HealthHealthy
	}

	cond := metav1.Condition{
		Type: ConditionInvalidFault, Status: metav1.ConditionFalse,
		Reason: "AllFaultsValid", Message: "all faults reference inventory devices",
	}
	if len(unknown) > 0 {
		ids := make([]string, 0, len(unknown))
		for id := range unknown {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, "UnknownDevice", strings.Join(ids, ",")
	}
	r.Conditions = []metav1.Condition{cond}
	return r
}
