// Package inventory loads and validates the simulated GPU inventory.
//
// The inventory is a project-specific configuration file, not a Kubernetes
// CRD. All values are simulation metadata: no host memory is reserved and no
// hardware is probed.
package inventory

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	// DefaultResourceName is the project-owned extended resource name.
	DefaultResourceName = "simulator.itdrills.com/gpu"
	// NvidiaResourceName is only accepted when compatibilityMode is true.
	NvidiaResourceName = "nvidia.com/gpu"
	// AMDResourceName is only accepted when compatibilityMode is true.
	AMDResourceName = "amd.com/gpu"

	// MaxDevices bounds the simulated device count per node.
	MaxDevices = 64
	// MaxMemoryMiB bounds the simulated VRAM per device (1 TiB).
	MaxMemoryMiB = 1024 * 1024
	maxModelLen  = 64
	maxPrefixLen = 40
)

var (
	// DNS-1123 subdomain for the resource domain, DNS-1123-like name part.
	domainRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+$`)
	nameRe   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9_.]*[a-z0-9])?$`)
	prefixRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	modelRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]*$`)
)

// Config is the on-disk inventory schema.
type Config struct {
	// ResourceName is the extended resource advertised to the kubelet.
	ResourceName string `json:"resourceName"`
	// CompatibilityMode must be true to advertise nvidia.com/gpu or
	// amd.com/gpu. It exists so that a vendor name is never used by accident.
	CompatibilityMode bool    `json:"compatibilityMode,omitempty"`
	Devices           Devices `json:"devices"`
}

// Devices describes a homogeneous set of simulated GPUs on one node.
type Devices struct {
	Count int `json:"count"`
	// Preset names a model preset (see presets.go); it fills model and
	// memoryMiB when they are empty.
	Preset    string `json:"preset,omitempty"`
	Model     string `json:"model,omitempty"`
	MemoryMiB int    `json:"memoryMiB,omitempty"`
	IDPrefix  string `json:"idPrefix"`
}

// Device is one simulated GPU. All fields are simulation metadata.
type Device struct {
	ID        string
	Index     int
	Model     string
	MemoryMiB int
}

// Load reads, strictly parses and validates an inventory file.
// Unknown fields are rejected so that typos never fall back to defaults.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is an operator-supplied flag
	if err != nil {
		return nil, fmt.Errorf("read inventory %q: %w", path, err)
	}
	return Parse(data)
}

// Parse strictly parses and validates inventory YAML or JSON.
func Parse(data []byte) (*Config, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errors.New("inventory is empty")
	}
	var cfg Config
	if err := yaml.UnmarshalStrict(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse inventory: %w", err)
	}
	cfg = cfg.Resolve()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate checks every field and returns all problems at once.
func (c *Config) Validate() error {
	var errs []error
	errs = append(errs, validateResourceName(c.ResourceName, c.CompatibilityMode)...)

	d := c.Devices
	if d.Preset != "" {
		if _, ok := presets[d.Preset]; !ok {
			errs = append(errs, fmt.Errorf("devices: unknown preset %q", d.Preset))
		}
	}
	if d.Count < 1 || d.Count > MaxDevices {
		errs = append(errs, fmt.Errorf("devices.count must be between 1 and %d, got %d", MaxDevices, d.Count))
	}
	if d.MemoryMiB < 1 || d.MemoryMiB > MaxMemoryMiB {
		errs = append(errs, fmt.Errorf("devices.memoryMiB must be between 1 and %d, got %d", MaxMemoryMiB, d.MemoryMiB))
	}
	if d.Model == "" {
		errs = append(errs, errors.New("devices.model is required"))
	} else if len(d.Model) > maxModelLen || !modelRe.MatchString(d.Model) {
		errs = append(errs, fmt.Errorf("devices.model %q must be at most %d chars of [A-Za-z0-9 ._-]", d.Model, maxModelLen))
	}
	if d.IDPrefix == "" {
		errs = append(errs, errors.New("devices.idPrefix is required"))
	} else if len(d.IDPrefix) > maxPrefixLen || !prefixRe.MatchString(d.IDPrefix) {
		errs = append(errs, fmt.Errorf("devices.idPrefix %q must be a lowercase DNS label of at most %d chars", d.IDPrefix, maxPrefixLen))
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid inventory: %w", errors.Join(errs...))
	}
	return nil
}

func validateResourceName(name string, compat bool) []error {
	if name == "" {
		return []error{errors.New("resourceName is required")}
	}
	domain, short, ok := strings.Cut(name, "/")
	if !ok || strings.Contains(short, "/") {
		return []error{fmt.Errorf("resourceName %q must have the form <domain>/<name>", name)}
	}
	var errs []error
	if len(domain) > 253 || !domainRe.MatchString(domain) {
		errs = append(errs, fmt.Errorf("resourceName domain %q is not a valid DNS subdomain", domain))
	}
	if len(short) > 63 || !nameRe.MatchString(short) {
		errs = append(errs, fmt.Errorf("resourceName name %q is invalid", short))
	}
	if domain == "kubernetes.io" || strings.HasSuffix(domain, ".kubernetes.io") ||
		domain == "k8s.io" || strings.HasSuffix(domain, ".k8s.io") {
		errs = append(errs, fmt.Errorf("resourceName domain %q is reserved by Kubernetes", domain))
	}
	vendorName := name == NvidiaResourceName || name == AMDResourceName
	switch {
	case vendorName && !compat:
		errs = append(errs, fmt.Errorf("resourceName %q requires compatibilityMode: true", name))
	case !vendorName && compat:
		errs = append(errs, fmt.Errorf("compatibilityMode: true is only valid with resourceName %q or %q", NvidiaResourceName, AMDResourceName))
	case !vendorName && (domain == "nvidia.com" || domain == "amd.com"):
		errs = append(errs, fmt.Errorf("resourceName %q uses the %s domain; only \"%s/gpu\" is supported", name, domain, domain))
	}
	return errs
}

// DeviceList returns the simulated devices with stable, deterministic IDs
// (<idPrefix>-<index>). The same config always yields the same IDs, which
// keeps IDs stable across plugin restarts.
func (c *Config) DeviceList() []Device {
	out := make([]Device, c.Devices.Count)
	for i := range out {
		out[i] = Device{
			ID:        fmt.Sprintf("%s-%d", c.Devices.IDPrefix, i),
			Index:     i,
			Model:     c.Devices.Model,
			MemoryMiB: c.Devices.MemoryMiB,
		}
	}
	return out
}
