package dcgmbridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

// File names inside the shared directory. nvml-mock finds them through
// MOCK_NVML_CONFIG and MOCK_NVML_OVERRIDES.
const (
	ConfigFile    = "config.yaml"
	OverridesFile = "overrides.yaml"
)

// Bridge writes the state of one node into dir.
type Bridge struct {
	store *state.Store
	cfg   inventory.Config
	node  string
	dir   string
	log   *slog.Logger
	want  []v1.DeviceStatus

	// PollInterval is the wait between reads in Init (default 2s).
	PollInterval time.Duration
}

// New returns a bridge for the devices that cfg defines on nodeName.
func New(store *state.Store, cfg inventory.Config, nodeName, dir string, log *slog.Logger) *Bridge {
	return &Bridge{
		store: store, cfg: cfg, node: nodeName, dir: dir,
		log:          log.With("component", "dcgm-bridge", "node", nodeName),
		want:         state.Compute(cfg, nodeName, v1.GPUSimNodeSpec{}).Devices,
		PollInterval: 2 * time.Second,
	}
}

// Init waits until the plugin has published the devices of this inventory and
// writes both files. It must finish before the exporter starts, so that the
// exporter never reports a faulted device as healthy.
func (b *Bridge) Init(ctx context.Context) error {
	for {
		err := b.initOnce(ctx)
		if err == nil {
			return nil
		}
		b.log.Info("waiting for usable device status", "reason", err.Error())
		select {
		case <-ctx.Done():
			return fmt.Errorf("no usable device status: %w", err)
		case <-time.After(b.PollInterval):
		}
	}
}

func (b *Bridge) initOnce(ctx context.Context) error {
	n, err := b.store.Get(ctx, b.node)
	if err != nil {
		return err
	}
	if err := b.apply(n.Status.Devices); err != nil {
		return err
	}
	c, err := RenderConfig(b.cfg, b.want)
	if err != nil {
		return err
	}
	_, err = writeIfChanged(filepath.Join(b.dir, ConfigFile), c)
	return err
}

// Run follows the device status until ctx ends. While the API is unreachable
// the last written state stays in place.
func (b *Bridge) Run(ctx context.Context) error {
	events, err := b.store.WatchStatus(ctx, b.node)
	if err != nil {
		return err
	}
	for n := range events {
		if err := b.apply(n.Status.Devices); err != nil {
			b.log.Warn("state not applied; keeping the last one", "error", err.Error())
		}
	}
	return nil // closed only when ctx ended
}

// apply writes the overrides for devs if they are the devices of this inventory.
func (b *Bridge) apply(devs []v1.DeviceStatus) error {
	if err := b.checkIdentity(devs); err != nil {
		return err
	}
	o, err := RenderOverrides(devs)
	if err != nil {
		return err
	}
	changed, err := writeIfChanged(filepath.Join(b.dir, OverridesFile), o)
	if err != nil {
		return err
	}
	if changed {
		b.log.Info("overrides written")
	}
	return nil
}

// checkIdentity rejects a status that belongs to another inventory, e.g. the
// old one right after an upgrade. nvml-mock cannot change identities at runtime.
func (b *Bridge) checkIdentity(devs []v1.DeviceStatus) error {
	if len(devs) == 0 {
		return errors.New("status has no devices yet")
	}
	if len(devs) != len(b.want) {
		return fmt.Errorf("status has %d devices, inventory has %d", len(devs), len(b.want))
	}
	for i, d := range devs {
		w := b.want[i]
		if d.ID != w.ID || d.Index != w.Index || d.UUID != w.UUID || d.Model != w.Model ||
			d.MemoryMiB != w.MemoryMiB || d.PowerLimitW != w.PowerLimitW {
			return fmt.Errorf("device %d in status does not match the inventory", i)
		}
	}
	return nil
}

// writeIfChanged replaces path atomically, so nvml-mock never reads half a
// file. The files are mode 0600: all containers of the pod share one UID.
func writeIfChanged(path string, data []byte) (bool, error) {
	old, err := os.ReadFile(path) //nolint:gosec // path is a fixed name in the configured directory
	if err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(f.Name()) }() // fails after a successful rename
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(f.Name(), path)
}
