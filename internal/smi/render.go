// Package smi renders SIMULATED device state in formats modelled on the
// nvidia-smi output that lab exercises typically parse. It is a mock: there
// is no driver, no CUDA and no hardware behind any value.
package smi

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

// DriverVersion is reported for every device.
const DriverVersion = "SIMULATED"

// CSVOptions mirrors --format=csv[,noheader][,nounits].
type CSVOptions struct {
	NoHeader bool
	NoUnits  bool
}

// FieldError reports an unsupported --query-gpu field.
type FieldError struct{ Field string }

func (e FieldError) Error() string {
	return fmt.Sprintf("Field %q is not a valid field to query.", e.Field)
}

type field struct {
	unit  string // header unit, e.g. "MiB"; empty for none
	value func(d v1.DeviceStatus) string
}

var fields = map[string]field{
	"index":              {"", func(d v1.DeviceStatus) string { return strconv.Itoa(d.Index) }},
	"uuid":               {"", func(d v1.DeviceStatus) string { return d.UUID }},
	"name":               {"", func(d v1.DeviceStatus) string { return d.Model }},
	"memory.total":       {"MiB", func(d v1.DeviceStatus) string { return strconv.FormatInt(d.MemoryMiB, 10) }},
	"memory.used":        {"MiB", func(d v1.DeviceStatus) string { return strconv.FormatInt(d.MemoryUsedMiB, 10) }},
	"memory.free":        {"MiB", func(d v1.DeviceStatus) string { return strconv.FormatInt(d.MemoryMiB-d.MemoryUsedMiB, 10) }},
	"temperature.gpu":    {"", func(d v1.DeviceStatus) string { return strconv.Itoa(d.TemperatureC) }},
	"power.draw":         {"W", func(d v1.DeviceStatus) string { return fmt.Sprintf("%.2f", float64(d.PowerDrawW)) }},
	"power.limit":        {"W", func(d v1.DeviceStatus) string { return fmt.Sprintf("%.2f", float64(d.PowerLimitW)) }},
	"utilization.memory": {"%", func(d v1.DeviceStatus) string { return strconv.Itoa(d.MemoryUtilPercent) }},
	"clocks.sm":          {"MHz", func(d v1.DeviceStatus) string { return strconv.Itoa(d.ClockMHz) }},
	"utilization.gpu":    {"%", func(d v1.DeviceStatus) string { return strconv.Itoa(d.UtilizationPercent) }},
	"driver_version":     {"", func(v1.DeviceStatus) string { return DriverVersion }},
}

// Filter keeps only the devices whose IDs appear in the comma-separated list
// (the SIM_GPU_IDS container view). An empty list keeps all devices.
func Filter(devs []v1.DeviceStatus, ids string) []v1.DeviceStatus {
	if strings.TrimSpace(ids) == "" {
		return devs
	}
	want := map[string]bool{}
	for _, id := range strings.Split(ids, ",") {
		want[strings.TrimSpace(id)] = true
	}
	var out []v1.DeviceStatus
	for _, d := range devs {
		if want[d.ID] {
			out = append(out, d)
		}
	}
	return out
}

// RenderList prints one "GPU i: name (UUID: ...)" line per device (-L).
func RenderList(w io.Writer, devs []v1.DeviceStatus) error {
	for _, d := range devs {
		if _, err := fmt.Fprintf(w, "GPU %d: %s (UUID: %s)\n", d.Index, d.Model, d.UUID); err != nil {
			return err
		}
	}
	return nil
}

// RenderQuery prints CSV for --query-gpu. All fields are validated before
// anything is written.
func RenderQuery(w io.Writer, devs []v1.DeviceStatus, names []string, opts CSVOptions) error {
	sel := make([]field, len(names))
	for i, n := range names {
		f, ok := fields[n]
		if !ok {
			return FieldError{Field: n}
		}
		sel[i] = f
	}
	var b strings.Builder
	if !opts.NoHeader {
		cols := make([]string, len(names))
		for i, n := range names {
			cols[i] = n
			if sel[i].unit != "" && !opts.NoUnits {
				cols[i] += " [" + sel[i].unit + "]"
			}
		}
		b.WriteString(strings.Join(cols, ", ") + "\n")
	}
	for _, d := range devs {
		cols := make([]string, len(sel))
		for i, f := range sel {
			cols[i] = f.value(d)
			if f.unit != "" && !opts.NoUnits {
				cols[i] += " " + f.unit
			}
		}
		b.WriteString(strings.Join(cols, ", ") + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

const rule = "+------------------------------------------------------------------------------------------+"

// RenderDefault prints a table view of all devices with an explicit
// simulation notice.
func RenderDefault(w io.Writer, devs []v1.DeviceStatus, now time.Time) error {
	var b strings.Builder
	line := func(s string) { fmt.Fprintf(&b, "| %-88s |\n", s) }
	b.WriteString(now.Format("Mon Jan _2 15:04:05 2006") + "\n")
	b.WriteString(rule + "\n")
	line("gpu-sim-smi (gpu-lab-simulator)    Driver Version: " + DriverVersion + "    CUDA Version: N/A")
	line("SIMULATED GPU, no NVIDIA driver, no CUDA")
	b.WriteString(rule + "\n")
	line(fmt.Sprintf("%-3s %-24s %-9s %5s %15s %21s %5s", "GPU", "Name", "Health", "Temp", "Pwr:Usage/Cap", "Memory-Usage", "Util"))
	b.WriteString(rule + "\n")
	for _, d := range devs {
		line(fmt.Sprintf("%-3d %-24s %-9s %4dC %15s %21s %4d%%",
			d.Index, truncate(d.Model, 24), d.Health, d.TemperatureC,
			fmt.Sprintf("%dW / %dW", d.PowerDrawW, d.PowerLimitW),
			fmt.Sprintf("%dMiB / %dMiB", d.MemoryUsedMiB, d.MemoryMiB),
			d.UtilizationPercent))
		if len(d.Faults) > 0 {
			parts := make([]string, len(d.Faults))
			for i, f := range d.Faults {
				parts[i] = string(f)
			}
			line("    " + d.UUID + "  faults: " + strings.Join(parts, ","))
		} else {
			line("    " + d.UUID)
		}
	}
	b.WriteString(rule + "\n")
	if len(devs) == 0 {
		line("No simulated GPUs allocated to this container.")
		b.WriteString(rule + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
