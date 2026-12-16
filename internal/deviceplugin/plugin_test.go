package deviceplugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
)

func testConfig(t *testing.T) *inventory.Config {
	t.Helper()
	cfg, err := inventory.Parse([]byte(`
resourceName: simulator.itdrills.com/gpu
devices: {count: 8, model: NVIDIA H100, memoryMiB: 81920, idPrefix: sim-h100}
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// shortDir returns a temp dir short enough for unix socket paths (macOS
// limits them to 104 bytes and its default TMPDIR is long).
func shortDir(t *testing.T) string {
	t.Helper()
	base := ""
	if len(os.TempDir()) > 40 {
		base = "/tmp"
	}
	d, err := os.MkdirTemp(base, "gs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

const testNode = "node-a"

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newTestPlugin(t *testing.T, dir string) *Plugin {
	t.Helper()
	p, err := New(Options{
		Config:        testConfig(t),
		NodeName:      testNode,
		PluginDir:     dir,
		SocketName:    "gpu-sim.sock",
		ReadyFile:     filepath.Join(dir, "ready"),
		Logger:        quietLogger(),
		WatchInterval: 50 * time.Millisecond,
		BackoffMin:    20 * time.Millisecond,
		BackoffMax:    100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewRejectsBadOptions(t *testing.T) {
	cfg := testConfig(t)
	cases := map[string]Options{
		"nil config":       {PluginDir: "/x", SocketName: "a.sock"},
		"relative dir":     {Config: cfg, PluginDir: "x", SocketName: "a.sock"},
		"slash in socket":  {Config: cfg, PluginDir: "/x", SocketName: "../a.sock"},
		"no .sock suffix":  {Config: cfg, PluginDir: "/x", SocketName: "a"},
		"kubelet.sock":     {Config: cfg, PluginDir: "/x", SocketName: "kubelet.sock"},
		"invalid config":   {Config: &inventory.Config{}, PluginDir: "/x", SocketName: "a.sock"},
		"empty socketname": {Config: cfg, PluginDir: "/x"},
		"no node name":     {Config: cfg, PluginDir: "/x", SocketName: "a.sock"},
	}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New(o); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestAllocate(t *testing.T) {
	p := newTestPlugin(t, shortDir(t))
	resp, err := p.Allocate(context.Background(), &pluginapi.AllocateRequest{
		ContainerRequests: []*pluginapi.ContainerAllocateRequest{
			{DevicesIds: []string{"sim-h100-3", "sim-h100-1"}},
			{DevicesIds: []string{"sim-h100-7"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ContainerResponses) != 2 {
		t.Fatalf("want 2 container responses, got %d", len(resp.ContainerResponses))
	}
	c0 := resp.ContainerResponses[0]
	want := map[string]string{
		EnvIDs: "sim-h100-1,sim-h100-3", EnvCount: "2", EnvModel: "NVIDIA H100",
		EnvMemoryMiB: "81920", EnvResourceName: "simulator.itdrills.com/gpu", EnvSimulated: "true",
	}
	for k, v := range want {
		if c0.Envs[k] != v {
			t.Errorf("env %s: want %q, got %q", k, v, c0.Envs[k])
		}
	}
	if len(c0.Devices) != 0 || len(c0.Mounts) != 0 || len(c0.CdiDevices) != 0 {
		t.Error("Allocate must not return device nodes, mounts or CDI devices")
	}
	if resp.ContainerResponses[1].Envs[EnvIDs] != "sim-h100-7" {
		t.Errorf("second container got %q", resp.ContainerResponses[1].Envs[EnvIDs])
	}
}

func TestAllocateRejects(t *testing.T) {
	p := newTestPlugin(t, shortDir(t))
	cases := map[string]*pluginapi.AllocateRequest{
		"nil":       nil,
		"empty":     {},
		"no ids":    {ContainerRequests: []*pluginapi.ContainerAllocateRequest{{}}},
		"unknown":   {ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIds: []string{"sim-h100-8"}}}},
		"duplicate": {ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIds: []string{"sim-h100-1", "sim-h100-1"}}}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := p.Allocate(context.Background(), req)
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("want InvalidArgument, got %v", err)
			}
		})
	}
}

func TestGetDevicePluginOptions(t *testing.T) {
	p := newTestPlugin(t, shortDir(t))
	o, err := p.GetDevicePluginOptions(context.Background(), &pluginapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if o.PreStartRequired || o.GetPreferredAllocationAvailable {
		t.Error("no optional RPCs should be advertised")
	}
}

// fakeKubelet implements the kubelet Registration service on a unix socket.
type fakeKubelet struct {
	pluginapi.UnimplementedRegistrationServer
	srv  *grpc.Server
	path string
	reqs chan *pluginapi.RegisterRequest
}

func startFakeKubelet(t *testing.T, path string, reqs chan *pluginapi.RegisterRequest) *fakeKubelet {
	t.Helper()
	_ = os.Remove(path)
	lis, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	k := &fakeKubelet{srv: grpc.NewServer(), path: path, reqs: reqs}
	pluginapi.RegisterRegistrationServer(k.srv, k)
	go func() { _ = k.srv.Serve(lis) }()
	return k
}

func (k *fakeKubelet) Register(_ context.Context, r *pluginapi.RegisterRequest) (*pluginapi.Empty, error) {
	k.reqs <- r
	return &pluginapi.Empty{}, nil
}

func (k *fakeKubelet) stop() {
	k.srv.Stop()
	_ = os.Remove(k.path)
}

func waitRegistration(t *testing.T, reqs chan *pluginapi.RegisterRequest) *pluginapi.RegisterRequest {
	t.Helper()
	select {
	case r := <-reqs:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for registration")
		return nil
	}
}

func listDevices(t *testing.T, sock string) []*pluginapi.Device {
	t.Helper()
	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := pluginapi.NewDevicePluginClient(conn).ListAndWatch(ctx, &pluginapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return resp.Devices
}

func TestRegistrationLifecycle(t *testing.T) {
	dir := shortDir(t)
	kubeletSock := filepath.Join(dir, "kubelet.sock")
	reqs := make(chan *pluginapi.RegisterRequest, 4)
	k := startFakeKubelet(t, kubeletSock, reqs)

	p := newTestPlugin(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	r := waitRegistration(t, reqs)
	if r.Version != pluginapi.Version || r.Endpoint != "gpu-sim.sock" || r.ResourceName != "simulator.itdrills.com/gpu" {
		t.Fatalf("unexpected register request: %+v", r)
	}
	first := listDevices(t, p.SocketPath())
	if len(first) != 8 {
		t.Fatalf("want 8 devices, got %d", len(first))
	}
	for _, d := range first {
		if d.Health != pluginapi.Healthy {
			t.Errorf("device %s not healthy", d.ID)
		}
	}
	waitFile(t, filepath.Join(dir, "ready"), true)

	// Simulate a kubelet restart: the kubelet removes plugin sockets and
	// recreates its own registration socket.
	k.stop()
	_ = os.Remove(p.SocketPath())
	k = startFakeKubelet(t, kubeletSock, reqs)
	r2 := waitRegistration(t, reqs)
	if r2.Endpoint != r.Endpoint || r2.ResourceName != r.ResourceName {
		t.Fatalf("re-registration differs: %+v vs %+v", r2, r)
	}
	second := listDevices(t, p.SocketPath())
	if len(second) != len(first) {
		t.Fatalf("device count changed after re-registration: %d vs %d", len(second), len(first))
	}
	for i := range first {
		if first[i].ID != second[i].ID {
			t.Errorf("ID %d not stable: %s vs %s", i, first[i].ID, second[i].ID)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
	if _, err := os.Stat(p.SocketPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("plugin socket should be removed on shutdown")
	}
	waitFile(t, filepath.Join(dir, "ready"), false)
	k.stop()
}

func TestRegistersWhenKubeletAppearsLater(t *testing.T) {
	dir := shortDir(t)
	p := newTestPlugin(t, dir)
	p.opts.RegisterTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	time.Sleep(300 * time.Millisecond) // several failed attempts with backoff
	if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
		t.Fatal("must not be ready without kubelet")
	}
	reqs := make(chan *pluginapi.RegisterRequest, 4)
	k := startFakeKubelet(t, filepath.Join(dir, "kubelet.sock"), reqs)
	defer k.stop()
	waitRegistration(t, reqs)
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// TestConcurrentClients exercises Allocate and ListAndWatch in parallel to
// let the race detector catch unsynchronised state.
func TestConcurrentClients(t *testing.T) {
	dir := shortDir(t)
	reqs := make(chan *pluginapi.RegisterRequest, 4)
	k := startFakeKubelet(t, filepath.Join(dir, "kubelet.sock"), reqs)
	defer k.stop()
	p := newTestPlugin(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	waitRegistration(t, reqs)

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if n := len(listDevices(t, p.SocketPath())); n != 8 {
				t.Errorf("want 8 devices, got %d", n)
			}
		}()
		go func() {
			defer wg.Done()
			id := []string{"sim-h100-" + string(rune('0'+i%8))}
			if _, err := p.Allocate(context.Background(), &pluginapi.AllocateRequest{
				ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIds: id}},
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v", err)
	}
}

func waitFile(t *testing.T, path string, exists bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, err := os.Stat(path)
		if (err == nil) == exists {
			if exists {
				b, _ := os.ReadFile(path)
				if !strings.HasPrefix(string(b), "registered ") {
					t.Fatalf("unexpected ready file content %q", b)
				}
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("file %s exists=%v not reached", path, exists)
}

// startPlugin runs a plugin against a fake kubelet and waits for registration.
func startPlugin(t *testing.T) (*Plugin, chan *pluginapi.RegisterRequest, func()) {
	t.Helper()
	dir := shortDir(t)
	reqs := make(chan *pluginapi.RegisterRequest, 8)
	k := startFakeKubelet(t, filepath.Join(dir, "kubelet.sock"), reqs)
	p := newTestPlugin(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	waitRegistration(t, reqs)
	return p, reqs, func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
		k.stop()
	}
}

func TestListAndWatchSendsHealthChange(t *testing.T) {
	p, _, stop := startPlugin(t)
	defer stop()
	conn, err := grpc.NewClient("unix://"+p.SocketPath(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := pluginapi.NewDevicePluginClient(conn).ListAndWatch(ctx, &pluginapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	p.SetHealth(map[string]bool{"sim-h100-3": false, "not-a-device": false})
	got := make(chan *pluginapi.ListAndWatchResponse, 1)
	go func() {
		r, err := stream.Recv()
		if err != nil {
			t.Error(err)
			return
		}
		got <- r
	}()
	select {
	case r := <-got:
		if len(r.Devices) != 8 {
			t.Fatalf("want 8 devices, got %d", len(r.Devices))
		}
		for _, d := range r.Devices {
			want := pluginapi.Healthy
			if d.ID == "sim-h100-3" {
				want = pluginapi.Unhealthy
			}
			if d.Health != want {
				t.Errorf("%s health=%s want %s", d.ID, d.Health, want)
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no ListAndWatch update within 2s after SetHealth")
	}
	// A new stream starts with the current health, too.
	for _, d := range listDevices(t, p.SocketPath()) {
		if d.ID == "sim-h100-3" && d.Health != pluginapi.Unhealthy {
			t.Fatal("new stream must report current health")
		}
	}
}

func TestAllocateRejectsUnhealthy(t *testing.T) {
	p := newTestPlugin(t, shortDir(t))
	p.SetHealth(map[string]bool{"sim-h100-2": false})
	_, err := p.Allocate(context.Background(), &pluginapi.AllocateRequest{ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIds: []string{"sim-h100-1", "sim-h100-2"}}}})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
	p.SetHealth(map[string]bool{"sim-h100-2": true})
	if _, err := p.Allocate(context.Background(), &pluginapi.AllocateRequest{ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIds: []string{"sim-h100-2"}}}}); err != nil {
		t.Fatalf("recovered device must be allocatable: %v", err)
	}
}

func TestAllocateSetsUUIDs(t *testing.T) {
	p := newTestPlugin(t, shortDir(t))
	resp, err := p.Allocate(context.Background(), &pluginapi.AllocateRequest{ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIds: []string{"sim-h100-5", "sim-h100-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	env := resp.ContainerResponses[0].Envs
	want := inventory.DeviceUUID(testNode, "sim-h100", 1) + "," + inventory.DeviceUUID(testNode, "sim-h100", 5)
	if env[EnvIDs] != "sim-h100-1,sim-h100-5" || env[EnvUUIDs] != want {
		t.Fatalf("ids=%q uuids=%q want %q", env[EnvIDs], env[EnvUUIDs], want)
	}
}

func TestOutageDeregistersAndRecovers(t *testing.T) {
	p, reqs, stop := startPlugin(t)
	defer stop()
	waitFile(t, p.opts.ReadyFile, true)
	p.SetOutage(true)
	waitFile(t, p.opts.ReadyFile, false)
	waitFile(t, p.SocketPath(), false)
	// Stays out: no re-registration while the outage is active.
	select {
	case r := <-reqs:
		t.Fatalf("registered during outage: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	p.SetOutage(false)
	waitRegistration(t, reqs)
	waitFile(t, p.opts.ReadyFile, true)
	if n := len(listDevices(t, p.SocketPath())); n != 8 {
		t.Fatalf("after recovery want 8 devices, got %d", n)
	}
}

func TestAllocateLogsUUIDs(t *testing.T) {
	var buf bytes.Buffer
	p := newTestPlugin(t, shortDir(t))
	p.log = slog.New(slog.NewTextHandler(&buf, nil))
	if _, err := p.Allocate(context.Background(), &pluginapi.AllocateRequest{ContainerRequests: []*pluginapi.ContainerAllocateRequest{{DevicesIds: []string{"sim-h100-2"}}}}); err != nil {
		t.Fatal(err)
	}
	if want := inventory.DeviceUUID(testNode, "sim-h100", 2); !strings.Contains(buf.String(), want) {
		t.Fatalf("Allocate log must contain the UUID %s for audit: %q", want, buf.String())
	}
}

// Review I-2: registration state is observable for status.pluginState.
func TestRegisteredFollowsKubeletRegistration(t *testing.T) {
	p, _, stop := startPlugin(t)
	defer stop()
	waitRegistered := func(want bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			got, changed := p.Registered()
			if got == want {
				return
			}
			select {
			case <-changed:
			case <-deadline:
				t.Fatalf("Registered() never became %v", want)
			}
		}
	}
	waitRegistered(true)
	p.SetOutage(true)
	waitRegistered(false)
	p.SetOutage(false)
	waitRegistered(true)
}
