package dcgmbridge

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

type env struct {
	store *state.Store
	b     *Bridge
	dir   string
	cfg   inventory.Config
}

func newEnv(t *testing.T) *env {
	t.Helper()
	c := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{v1.GVR: v1.ListKind})
	e := &env{store: state.NewStore(c, "ns"), dir: t.TempDir(), cfg: testConfig("h100-80gb", 4)}
	e.b = New(e.store, e.cfg, node, e.dir, slog.New(slog.DiscardHandler))
	e.b.PollInterval = 10 * time.Millisecond
	return e
}

func (e *env) setStatus(t *testing.T, cfg inventory.Config, faults ...v1.Fault) {
	t.Helper()
	ctx := context.Background()
	n, err := e.store.Ensure(ctx, node, nil)
	if err != nil {
		t.Fatal(err)
	}
	n.Status.Devices = devices(cfg, faults...)
	if err := e.store.UpdateStatus(ctx, n); err != nil {
		t.Fatal(err)
	}
}

func (e *env) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(e.dir, name))
	return string(b)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func TestInitWritesNothingWithoutStatus(t *testing.T) {
	e := newEnv(t)
	if _, err := e.store.Ensure(context.Background(), node, nil); err != nil { // object without status
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := e.b.Init(ctx); err == nil {
		t.Fatal("Init returned without a usable status")
	}
	if files, _ := os.ReadDir(e.dir); len(files) != 0 {
		t.Fatalf("files written: %v", files)
	}
}

// After an inventory change the plugin needs a moment to publish the new
// devices; the old ones must not end up in the exporter configuration.
func TestInitWaitsForMatchingInventory(t *testing.T) {
	e := newEnv(t)
	e.setStatus(t, testConfig("a100-40gb", 2))
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { done <- e.b.Init(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("Init accepted the old inventory (err = %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	e.setStatus(t, e.cfg)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.read(ConfigFile), "H100") {
		t.Fatalf("config = %s", e.read(ConfigFile))
	}
}

func TestInitDuringFaultWritesFault(t *testing.T) {
	e := newEnv(t)
	e.setStatus(t, e.cfg, v1.Fault{Device: "sim-gpu-3", Type: v1.FaultUnhealthy})
	if err := e.b.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.read(OverridesFile), "ecc_uncorrectable") {
		t.Fatalf("overrides = %s", e.read(OverridesFile))
	}
}

func TestRunFollowsFaultAndRecovery(t *testing.T) {
	e := newEnv(t)
	e.setStatus(t, e.cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := e.b.Init(ctx); err != nil {
		t.Fatal(err)
	}
	healthy := e.read(OverridesFile)
	done := make(chan error, 1)
	go func() { done <- e.b.Run(ctx) }()

	e.setStatus(t, e.cfg, v1.Fault{Device: "sim-gpu-1", Type: v1.FaultOverTemperature})
	eventually(t, "fault written", func() bool { return strings.Contains(e.read(OverridesFile), "95") })
	e.setStatus(t, e.cfg)
	eventually(t, "recovery written", func() bool { return e.read(OverridesFile) == healthy })

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
	files, _ := os.ReadDir(e.dir)
	if len(files) != 2 {
		t.Fatalf("temporary files left behind: %v", files)
	}
}

// A changed inventory or an emptied status keeps the last good file.
func TestApplyIgnoresForeignDevices(t *testing.T) {
	e := newEnv(t)
	e.setStatus(t, e.cfg)
	if err := e.b.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := e.read(OverridesFile)
	for _, devs := range [][]v1.DeviceStatus{nil, devices(testConfig("a100-40gb", 4))} {
		if err := e.b.apply(devs); err == nil {
			t.Error("foreign devices accepted")
		}
	}
	if e.read(OverridesFile) != before {
		t.Error("overrides changed")
	}
}

// nvml-mock re-reads the file when its mtime changes, so an unchanged state
// must not touch it.
func TestApplySkipsUnchangedContent(t *testing.T) {
	e := newEnv(t)
	if err := e.b.apply(devices(e.cfg)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.dir, OverridesFile)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if err := e.b.apply(devices(e.cfg)); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); !fi.ModTime().Equal(old) {
		t.Error("unchanged file was rewritten")
	}
}
