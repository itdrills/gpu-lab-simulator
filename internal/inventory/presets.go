package inventory

// Preset describes a simulated GPU model. All values are simulation metadata
// used for status and smi output; nothing is reserved or probed.
type Preset struct {
	Model       string
	MemoryMiB   int
	IdleTempC   int
	IdlePowerW  int
	PowerLimitW int
	// SM clock when idle and at full load (AMD: GFX clock).
	IdleClockMHz int
	MaxClockMHz  int
	// Architecture is the NVML architecture name shown by DCGM tooling.
	Architecture string
	// Vendor selects the metrics exporter: VendorNVIDIA or VendorAMD.
	Vendor string
}

// GPU vendors.
const (
	VendorNVIDIA = "nvidia"
	VendorAMD    = "amd"
)

// Telemetry defaults for configurations without a preset.
const (
	defaultIdleTempC   = 33
	defaultIdlePowerW  = 50
	defaultPowerLimitW = 300
	defaultIdleClock   = 210
	defaultMaxClock    = 1500
)

var presets = map[string]Preset{
	"h100-80gb": {Model: "NVIDIA H100 80GB HBM3", MemoryMiB: 81920, IdleTempC: 33, IdlePowerW: 70, PowerLimitW: 700, IdleClockMHz: 345, MaxClockMHz: 1980, Architecture: "hopper"},
	"a100-80gb": {Model: "NVIDIA A100-SXM4-80GB", MemoryMiB: 81920, IdleTempC: 32, IdlePowerW: 60, PowerLimitW: 400, IdleClockMHz: 210, MaxClockMHz: 1410, Architecture: "ampere"},
	"a100-40gb": {Model: "NVIDIA A100-SXM4-40GB", MemoryMiB: 40960, IdleTempC: 32, IdlePowerW: 55, PowerLimitW: 400, IdleClockMHz: 210, MaxClockMHz: 1410, Architecture: "ampere"},
	"l40s":      {Model: "NVIDIA L40S", MemoryMiB: 46068, IdleTempC: 30, IdlePowerW: 35, PowerLimitW: 350, IdleClockMHz: 210, MaxClockMHz: 2520, Architecture: "ada_lovelace"},
	"rtx-3090":  {Model: "NVIDIA GeForce RTX 3090", MemoryMiB: 24576, IdleTempC: 35, IdlePowerW: 30, PowerLimitW: 350, IdleClockMHz: 210, MaxClockMHz: 2100, Architecture: "ampere"},
	// The chart recognises AMD presets by the prefix "mi" (templates/_helpers.tpl).
	"mi300x":   {Model: "AMD Instinct MI300X", MemoryMiB: 196608, IdleTempC: 38, IdlePowerW: 120, PowerLimitW: 750, IdleClockMHz: 132, MaxClockMHz: 2100, Vendor: VendorAMD},
	"rtx-3060": {Model: "NVIDIA GeForce RTX 3060", MemoryMiB: 12288, IdleTempC: 34, IdlePowerW: 15, PowerLimitW: 170, IdleClockMHz: 210, MaxClockMHz: 2100, Architecture: "ampere"},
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
	t := Preset{IdleTempC: defaultIdleTempC, IdlePowerW: defaultIdlePowerW, PowerLimitW: defaultPowerLimitW,
		IdleClockMHz: defaultIdleClock, MaxClockMHz: defaultMaxClock}
	if p, ok := presets[c.Devices.Preset]; ok {
		t = p
	}
	if t.Vendor == "" {
		t.Vendor = VendorNVIDIA
	}
	t.Model, t.MemoryMiB = c.Devices.Model, c.Devices.MemoryMiB
	return t
}
