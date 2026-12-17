// Package dcgmbridge translates the observed GPUSimNode state into the files
// read by NVIDIA's nvml-mock library, so that an unmodified dcgm-exporter
// reports the simulated devices (ADR 0009). Simulation only: no driver, no GPU.
package dcgmbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
)

const (
	mib = 1 << 20
	// xidDoubleBitECC is the Xid reported for FaultUnhealthy.
	xidDoubleBitECC = 48
	// firstPCIBus keeps the synthetic bus IDs unique for up to 64 devices.
	firstPCIBus = 0x10
)

// The types below cover only the fields of the nvml-mock v0.9.0 schema that
// the simulator sets. JSON is valid YAML, which is what nvml-mock parses.

type mockConfig struct {
	Version  string         `json:"version"`
	System   mockSystem     `json:"system"`
	Defaults map[string]any `json:"device_defaults"`
	Devices  []mockIdentity `json:"devices"`
}

type mockSystem struct {
	DriverVersion    string `json:"driver_version"`
	NVMLVersion      string `json:"nvml_version"`
	CUDAVersion      string `json:"cuda_version"`
	CUDAVersionMajor int    `json:"cuda_version_major"`
	CUDAVersionMinor int    `json:"cuda_version_minor"`
}

type mockIdentity struct {
	Index       int     `json:"index"`
	MinorNumber int     `json:"minor_number"`
	UUID        string  `json:"uuid"`
	PCI         mockPCI `json:"pci"`
}

type mockPCI struct {
	BusID string `json:"bus_id"`
}

type mockOverrides struct {
	Version int                     `json:"version"`
	Devices map[string]mockOverride `json:"devices"`
}

type mockOverride struct {
	Thermal     mockThermal     `json:"thermal"`
	Memory      mockMemory      `json:"memory"`
	Power       mockPower       `json:"power"`
	Utilization mockUtilization `json:"utilization"`
	Clocks      mockClocks      `json:"clocks"`
	Failure     *mockFailure    `json:"failure,omitempty"`
}

type mockThermal struct {
	GPU int `json:"temperature_gpu_c"`
}

type mockMemory struct {
	UsedBytes int64 `json:"used_bytes"`
	FreeBytes int64 `json:"free_bytes"`
}

type mockPower struct {
	CurrentDrawMW int `json:"current_draw_mw"`
}

type mockUtilization struct {
	GPU    int `json:"gpu"`
	Memory int `json:"memory"`
}

type mockClocks struct {
	Graphics int `json:"graphics_current"`
	SM       int `json:"sm_current"`
}

type mockFailure struct {
	Mode string  `json:"mode"`
	Xid  mockXid `json:"xid"`
}

type mockXid struct {
	Code int `json:"code"`
}

// RenderConfig returns the static nvml-mock configuration: identity and
// limits. nvml-mock reads it once, when the exporter starts.
func RenderConfig(cfg inventory.Config, devs []v1.DeviceStatus) ([]byte, error) {
	if len(devs) == 0 {
		return nil, errors.New("no devices")
	}
	tel := cfg.Telemetry()
	limitMW := tel.PowerLimitW * 1000
	total := int64(tel.MemoryMiB) * mib
	defaults := map[string]any{
		"name":  tel.Model,
		"brand": "nvidia",
		"memory": map[string]any{
			"total_bytes": total, "free_bytes": total,
		},
		"power": map[string]any{
			"management_supported": true, "management_mode": "enabled",
			"default_limit_mw": limitMW, "enforced_limit_mw": limitMW, "max_limit_mw": limitMW,
			"min_limit_mw": 1000, // low, because nvml-mock clamps the draw to it
		},
		"thermal": map[string]any{"temperature_gpu_c": tel.IdleTempC},
		"clocks": map[string]any{
			"graphics_current": tel.IdleClockMHz, "graphics_max": tel.MaxClockMHz,
			"sm_current": tel.IdleClockMHz, "sm_max": tel.MaxClockMHz,
		},
		// dcgm-exporter does not start without PCIe link data.
		"pcie": map[string]any{
			"max_link_gen": 4, "current_link_gen": 4, "max_link_width": 16, "current_link_width": 16,
		},
		// Enabled for every model, also for those without ECC in reality: the
		// Unhealthy fault is reported through the ECC counters.
		"ecc": map[string]any{"mode_current": "enabled", "mode_pending": "enabled", "default_mode": "enabled"},
	}
	if tel.Architecture != "" {
		defaults["architecture"] = tel.Architecture
	}
	c := mockConfig{
		Version: "1.0",
		System: mockSystem{
			DriverVersion: "580.65.06", NVMLVersion: "13.580.65",
			CUDAVersion: "13.0", CUDAVersionMajor: 13,
		},
		Defaults: defaults,
	}
	for _, d := range devs {
		c.Devices = append(c.Devices, mockIdentity{
			Index: d.Index, MinorNumber: d.Index, UUID: d.UUID,
			PCI: mockPCI{BusID: fmt.Sprintf("0000:%02X:00.0", firstPCIBus+d.Index)},
		})
	}
	return marshal(c)
}

// RenderOverrides returns the changeable values. It always carries absolute
// values for every device, so the result depends only on the given state.
func RenderOverrides(devs []v1.DeviceStatus) ([]byte, error) {
	o := mockOverrides{Version: 1, Devices: make(map[string]mockOverride, len(devs))}
	for _, d := range devs {
		if d.MemoryUsedMiB < 0 || d.MemoryUsedMiB > d.MemoryMiB {
			return nil, fmt.Errorf("device %s: memory used %d MiB of %d MiB", d.ID, d.MemoryUsedMiB, d.MemoryMiB)
		}
		m := mockOverride{
			Thermal:     mockThermal{GPU: d.TemperatureC},
			Memory:      mockMemory{UsedBytes: d.MemoryUsedMiB * mib, FreeBytes: (d.MemoryMiB - d.MemoryUsedMiB) * mib},
			Power:       mockPower{CurrentDrawMW: d.PowerDrawW * 1000},
			Utilization: mockUtilization{GPU: d.UtilizationPercent, Memory: d.MemoryUtilPercent},
			Clocks:      mockClocks{Graphics: d.ClockMHz, SM: d.ClockMHz},
		}
		if slices.Contains(d.Faults, v1.FaultUnhealthy) {
			m.Failure = &mockFailure{Mode: "ecc_uncorrectable", Xid: mockXid{Code: xidDoubleBitECC}}
		}
		o.Devices[strconv.Itoa(d.Index)] = m
	}
	return marshal(o)
}

func marshal(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
