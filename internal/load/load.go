// Package load simulates the utilization, memory, power and temperature of
// GPUs that are assigned to a pod. Everything is arithmetic: no workload is
// measured and no hardware is touched.
package load

import (
	"fmt"
	"hash/fnv"
	"math"
	"time"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
)

const (
	// heatTime is the time constant of heating and cooling.
	heatTime = 45 * time.Second
	// maxTempC is reached at full power by an average device. With spreadC it
	// stays below the 85 °C of the temperature alert: load alone is not a fault.
	maxTempC = 76
	// spreadC is how much warmer or cooler single devices get.
	spreadC = 4
	// throttle is the share of the clock left while a device is too hot.
	throttle = 0.4
	// leakFull is the time the Leak profile needs to fill the memory.
	leakFull   = 5 * time.Minute
	leakMaxPct = 99
)

// Values are the simulated readings of one device.
type Values struct {
	UtilizationPercent int
	MemoryUtilPercent  int
	ClockMHz           int
	MemoryUsedMiB      int64
	PowerDrawW         int
	TemperatureC       int
}

// profile returns utilization and memory use in percent after running for t.
// The results depend only on t, so tests see repeatable values.
func profile(p v1.LoadProfile, t time.Duration) (util, mem float64) {
	s := t.Seconds()
	switch p {
	case v1.LoadTraining:
		// Almost full, with a pause of 15 s every 2 minutes (checkpoint).
		if s >= 120 && math.Mod(s, 120) < 15 {
			return 8, 80
		}
		return 97, 80
	case v1.LoadInference:
		// Request waves with a period of 3 minutes between 15 % and 75 %.
		return 45 - 30*math.Cos(2*math.Pi*s/180), 60
	case v1.LoadLeak:
		return 50, math.Min(leakMaxPct, 20+(leakMaxPct-20)*s/leakFull.Seconds())
	}
	return 0, 0
}

type device struct {
	owner   string // pod holding the device, "" if free
	profile v1.LoadProfile
	since   time.Time
	last    time.Time
	tempC   float64
}

// Simulator keeps the state that cannot be derived from the current time:
// when a pod got a device and how warm the device is. Not safe for
// concurrent use.
type Simulator struct {
	tel     inventory.Preset
	devices map[string]*device
}

// New returns a simulator for devices with the given telemetry limits.
func New(tel inventory.Preset) *Simulator {
	return &Simulator{tel: tel, devices: map[string]*device{}}
}

// noise returns a repeatable value in [-1, 1) for a device and a moment, so
// that readings vary like measurements but tests stay deterministic.
func noise(id string, seed int64) float64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s/%d", id, seed)
	return float64(h.Sum64()%2000)/1000 - 1
}

// Step returns the readings of a device at now. owner is the pod that holds
// the device; without an owner the device is idle and cools down. A device
// that is too hot lowers its clock: utilization stays high, power drops.
func (s *Simulator) Step(id, owner string, p v1.LoadProfile, hot bool, now time.Time) Values {
	d := s.devices[id]
	if d == nil {
		d = &device{tempC: float64(s.tel.IdleTempC), since: now, last: now}
		s.devices[id] = d
	}
	if d.owner != owner || d.profile != p {
		d.owner, d.profile, d.since = owner, p, now
	}
	var util, mem float64
	if owner != "" {
		util, mem = profile(p, now.Sub(d.since))
	}
	if util > 0 {
		util = min(100, max(0, util+2*noise(id, now.Unix())))
	}
	idleClock, maxClock := float64(s.tel.IdleClockMHz), float64(s.tel.MaxClockMHz)
	clock, speed := idleClock, 1.0
	if util > 0 {
		if hot {
			speed = throttle
		}
		clock = maxClock * speed
	}
	idle, limit := float64(s.tel.IdlePowerW), float64(s.tel.PowerLimitW)
	power := idle + (limit-idle)*0.95*util/100*speed

	target := float64(s.tel.IdleTempC)
	if limit > idle {
		target += (maxTempC + spreadC*noise(id, 0) - target) * (power - idle) / (limit - idle)
	}
	if dt := now.Sub(d.last); dt > 0 {
		d.tempC += (target - d.tempC) * (1 - math.Exp(-dt.Seconds()/heatTime.Seconds()))
	}
	d.last = now
	return Values{
		UtilizationPercent: int(math.Round(util)),
		MemoryUtilPercent:  int(math.Round(util * speed * 0.6)),
		ClockMHz:           int(math.Round(clock)),
		MemoryUsedMiB:      int64(float64(s.tel.MemoryMiB) * mem / 100),
		PowerDrawW:         int(math.Round(power)),
		TemperatureC:       int(math.Round(d.tempC)),
	}
}
