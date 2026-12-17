package load

import (
	"testing"
	"time"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
)

var (
	t0  = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tel = inventory.Preset{MemoryMiB: 80000, IdleTempC: 33, IdlePowerW: 70, PowerLimitW: 700, IdleClockMHz: 345, MaxClockMHz: 1980}
)

func run(s *Simulator, owner string, p v1.LoadProfile, from, to time.Duration) (v Values) {
	for d := from; d <= to; d += 10 * time.Second {
		v = s.Step("a", owner, p, false, t0.Add(d))
	}
	return v
}

func TestFreeDeviceIsIdle(t *testing.T) {
	want := Values{PowerDrawW: 70, TemperatureC: 33, ClockMHz: 345}
	if got := run(New(tel), "", v1.LoadTraining, 0, 10*time.Minute); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestTrainingHeatsUpAndCoolsDown(t *testing.T) {
	s := New(tel)
	first := run(s, "ns/p", v1.LoadTraining, 0, 0)
	if first.UtilizationPercent < 95 || first.ClockMHz != 1980 || first.TemperatureC != 33 || first.MemoryUsedMiB != 64000 {
		t.Errorf("first = %+v", first)
	}
	warm := run(s, "ns/p", v1.LoadTraining, 10*time.Second, 110*time.Second)
	if warm.TemperatureC < 65 || warm.TemperatureC > maxTempC+spreadC || warm.PowerDrawW < 600 || warm.PowerDrawW > 700 {
		t.Errorf("warm = %+v", warm)
	}
	if c := run(s, "ns/p", v1.LoadTraining, 120*time.Second, 120*time.Second); c.UtilizationPercent > 10 {
		t.Errorf("checkpoint = %+v", c)
	}
	cooling := run(s, "", v1.LoadTraining, 130*time.Second, 130*time.Second)
	if cooling.UtilizationPercent != 0 || cooling.MemoryUsedMiB != 0 || cooling.TemperatureC <= 33 {
		t.Errorf("just released = %+v", cooling)
	}
	if cold := run(s, "", v1.LoadTraining, 140*time.Second, 10*time.Minute); cold.TemperatureC != 33 {
		t.Errorf("cold = %+v", cold)
	}
}

// Load must never look like a fault: the alerts fire above 85 °C and 90 % memory.
func TestNormalProfilesStayBelowAlerts(t *testing.T) {
	for _, p := range []v1.LoadProfile{v1.LoadTraining, v1.LoadInference} {
		s := New(tel)
		lo, hi := 100, 0
		for d := time.Duration(0); d < 30*time.Minute; d += 5 * time.Second {
			v := s.Step("a", "ns/p", p, false, t0.Add(d))
			if v.TemperatureC > 84 || v.MemoryUsedMiB*100 > 90*80000 || v.PowerDrawW > 700 {
				t.Fatalf("%s at %s: %+v", p, d, v)
			}
			lo, hi = min(lo, v.UtilizationPercent), max(hi, v.UtilizationPercent)
		}
		if hi-lo < 50 {
			t.Errorf("%s: utilization %d..%d is too flat", p, lo, hi)
		}
	}
}

func TestLeakFillsMemoryAndRestartsWithNewPod(t *testing.T) {
	s := New(tel)
	if v := run(s, "ns/a", v1.LoadLeak, 0, 10*time.Minute); v.MemoryUsedMiB != 79200 {
		t.Errorf("full = %+v", v)
	}
	if v := run(s, "ns/b", v1.LoadLeak, 610*time.Second, 610*time.Second); v.MemoryUsedMiB != 16000 {
		t.Errorf("new pod = %+v", v)
	}
}

func TestHotDeviceThrottles(t *testing.T) {
	s := New(tel)
	cool := s.Step("a", "ns/p", v1.LoadTraining, false, t0)
	hot := s.Step("a", "ns/p", v1.LoadTraining, true, t0)
	if hot.UtilizationPercent != cool.UtilizationPercent || hot.ClockMHz != 792 || hot.PowerDrawW > cool.PowerDrawW*6/10 {
		t.Errorf("cool %+v, hot %+v", cool, hot)
	}
}

func TestDevicesDifferAndValuesRepeat(t *testing.T) {
	temps := map[int]bool{}
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		var last [2]Values
		for i := range last {
			s := New(tel)
			for d := time.Duration(0); d < 110*time.Second; d += 10 * time.Second {
				last[i] = s.Step(id, "ns/p", v1.LoadTraining, false, t0.Add(d))
			}
		}
		if last[0] != last[1] {
			t.Errorf("%s: not repeatable: %+v %+v", id, last[0], last[1])
		}
		temps[last[0].TemperatureC] = true
	}
	if len(temps) < 3 {
		t.Errorf("all devices are equally warm: %v", temps)
	}
}
