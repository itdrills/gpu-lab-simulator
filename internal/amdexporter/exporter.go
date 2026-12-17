// Package amdexporter serves the observed GPUSimNode state under the metric
// names of AMD's Device Metrics Exporter (ADR 0011). AMD's own exporter needs
// AMD libraries and cannot follow the simulated state. Simulation only.
package amdexporter

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

// DefaultPort is the port of AMD's exporter.
const DefaultPort = 5000

type metric struct {
	name, kind, help string
	value            func(v1.DeviceStatus) int64
}

// Units as documented by AMD: MB for memory (the simulator passes MiB), W and °C.
var metrics = []metric{
	{"gpu_health", "gauge", "Computed GPU health flag (1 = healthy, 0 = unhealthy)", func(d v1.DeviceStatus) int64 {
		if d.Health == v1.HealthHealthy {
			return 1
		}
		return 0
	}},
	{"gpu_junction_temperature", "gauge", "Junction temperature in Celsius", func(d v1.DeviceStatus) int64 { return int64(d.TemperatureC) }},
	{"gpu_package_power", "gauge", "Current socket power in Watts", func(d v1.DeviceStatus) int64 { return int64(d.PowerDrawW) }},
	{"gpu_gfx_activity", "gauge", "Graphics engine usage percentage (0 - 100)", func(d v1.DeviceStatus) int64 { return int64(d.UtilizationPercent) }},
	{"gpu_umc_activity", "gauge", "Memory engine usage percentage (0 - 100)", func(d v1.DeviceStatus) int64 { return int64(d.MemoryUtilPercent) }},
	{"gpu_total_vram", "gauge", "Total VRAM available in MB", func(d v1.DeviceStatus) int64 { return d.MemoryMiB }},
	{"gpu_used_vram", "gauge", "Total VRAM memory used in MB", func(d v1.DeviceStatus) int64 { return d.MemoryUsedMiB }},
	{"gpu_free_vram", "gauge", "Total VRAM memory free in MB", func(d v1.DeviceStatus) int64 { return d.MemoryMiB - d.MemoryUsedMiB }},
	{"gpu_ecc_uncorrect_total", "gauge", "Total uncorrectable ECC error count", func(d v1.DeviceStatus) int64 {
		if slices.Contains(d.Faults, v1.FaultUnhealthy) {
			return 1
		}
		return 0
	}},
}

// Render returns the Prometheus text format for the devices of one node.
func Render(node string, devs []v1.DeviceStatus) []byte {
	var b bytes.Buffer
	for _, m := range metrics {
		fmt.Fprintf(&b, "# HELP %s SIMULATED: %s\n# TYPE %s %s\n", m.name, m.help, m.name, m.kind)
		for _, d := range devs {
			labels := [][2]string{
				{"gpu_id", strconv.Itoa(d.Index)}, {"gpu_uuid", d.UUID}, {"hostname", node},
				{"card_series", d.Model}, {"card_vendor", "AMD"}, {"driver_version", "SIMULATED"},
			}
			if ns, pod, ok := strings.Cut(d.Pod, "/"); ok {
				labels = append(labels, [2]string{"namespace", ns}, [2]string{"pod", pod})
			}
			b.WriteString(m.name)
			for i, l := range labels {
				sep := ","
				if i == 0 {
					sep = "{"
				}
				fmt.Fprintf(&b, "%s%s=%q", sep, l[0], l[1])
			}
			fmt.Fprintf(&b, "} %d\n", m.value(d))
		}
	}
	return b.Bytes()
}

// Exporter serves the last known state of one node.
type Exporter struct {
	node string
	mu   sync.RWMutex
	body []byte
}

// New returns an exporter for node. It is not ready before the first state.
func New(node string) *Exporter { return &Exporter{node: node} }

// Follow applies states from events until the channel closes or ctx ends.
func (e *Exporter) Follow(ctx context.Context, events <-chan *v1.GPUSimNode) {
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-events:
			if !ok {
				return
			}
			if len(n.Status.Devices) == 0 {
				continue
			}
			body := Render(e.node, n.Status.Devices)
			e.mu.Lock()
			e.body = body
			e.mu.Unlock()
		}
	}
}

// ServeHTTP serves /metrics; 503 until the first state is known, so that
// missing data never looks like healthy GPUs.
func (e *Exporter) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	e.mu.RLock()
	body := e.body
	e.mu.RUnlock()
	if body == nil {
		http.Error(w, "no simulated device state yet", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write(body)
}
