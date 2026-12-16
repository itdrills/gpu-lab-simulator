package inventory

// Preset describes a simulated GPU model. All values are simulation metadata
// used for status and smi output; nothing is reserved or probed.
type Preset struct {
	Model       string
	MemoryMiB   int
	IdleTempC   int
	IdlePowerW  int
	PowerLimitW int
	// Architecture is the NVML architecture name shown by DCGM tooling.
	Architecture string
}

// Telemetry defaults for configurations without a preset.
const (
	defaultIdleTempC   = 33
	defaultIdlePowerW  = 50
	defaultPowerLimitW = 300
)

var presets = map[string]Preset{
	"h100-80gb": {Model: "NVIDIA H100 80GB HBM3", MemoryMiB: 81920, IdleTempC: 33, IdlePowerW: 70, PowerLimitW: 700, Architecture: "hopper"},
	"a100-80gb": {Model: "NVIDIA A100-SXM4-80GB", MemoryMiB: 81920, IdleTempC: 32, IdlePowerW: 60, PowerLimitW: 400, Architecture: "ampere"},
	"a100-40gb": {Model: "NVIDIA A100-SXM4-40GB", MemoryMiB: 40960, IdleTempC: 32, IdlePowerW: 55, PowerLimitW: 400, Architecture: "ampere"},
	"l40s":      {Model: "NVIDIA L40S", MemoryMiB: 46068, IdleTempC: 30, IdlePowerW: 35, PowerLimitW: 350, Architecture: "ada_lovelace"},
	"rtx-3090":  {Model: "NVIDIA GeForce RTX 3090", MemoryMiB: 24576, IdleTempC: 35, IdlePowerW: 30, PowerLimitW: 350, Architecture: "ampere"},
	"rtx-3060":  {Model: "NVIDIA GeForce RTX 3060", MemoryMiB: 12288, IdleTempC: 34, IdlePowerW: 15, PowerLimitW: 170, Architecture: "ampere"},
}

// LookupPreset returns the named model preset.
func LookupPreset(name string) (Preset, bool) {
	p, ok := presets[name]
	return p, ok
}

// Resolve returns a copy of the config with model and memoryMiB filled from the
// preset where they are empty. Explicit fields always win. An unknown preset is
// left for Validate to report.
func (c Config) Resolve() Config {
	p, ok := presets[c.Devices.Preset]
	if !ok {
		return c
	}
	if c.Devices.Model == "" {
		c.Devices.Model = p.Model
	}
	if c.Devices.MemoryMiB == 0 {
		c.Devices.MemoryMiB = p.MemoryMiB
	}
	return c
}

// Telemetry returns the model and idle telemetry used for simulated status:
// preset values when a preset is set, otherwise the documented defaults.
func (c *Config) Telemetry() Preset {
	t := Preset{IdleTempC: defaultIdleTempC, IdlePowerW: defaultIdlePowerW, PowerLimitW: defaultPowerLimitW}
	if p, ok := presets[c.Devices.Preset]; ok {
		t = p
	}
	t.Model, t.MemoryMiB = c.Devices.Model, c.Devices.MemoryMiB
	return t
}
