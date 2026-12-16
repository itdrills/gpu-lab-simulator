// Package deviceplugin implements the Kubernetes Device Plugin API (v1beta1)
// for simulated GPUs.
//
// The plugin only advertises device IDs and answers Allocate with harmless
// environment variables. It mounts no device nodes, loads no drivers and
// performs no scheduling or bookkeeping of its own: the kubelet owns the
// actual assignment and the real scheduler owns placement.
package deviceplugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
)

// Environment variables injected into containers that were allocated
// simulated GPUs. None of them is interpreted by any real GPU runtime.
const (
	EnvIDs          = "SIM_GPU_IDS"
	EnvCount        = "SIM_GPU_COUNT"
	EnvModel        = "SIM_GPU_MODEL"
	EnvMemoryMiB    = "SIM_GPU_MEMORY_MIB"
	EnvResourceName = "SIM_GPU_RESOURCE_NAME"
	EnvSimulated    = "SIM_GPU_SIMULATED"
	EnvUUIDs        = "SIM_GPU_UUIDS"
)

// errReRegister signals that the kubelet restarted or our socket vanished.
var errReRegister = errors.New("kubelet restart or socket loss detected")

// errOutage signals that a simulated plugin outage was requested.
var errOutage = errors.New("simulated plugin outage requested")

// Options configures a Plugin. Zero durations get safe defaults.
type Options struct {
	Config          *inventory.Config
	NodeName        string // node the plugin runs on; used for device UUIDs
	PluginDir       string // kubelet device-plugin directory
	SocketName      string // file name of our socket inside PluginDir
	KubeletSocket   string // defaults to PluginDir/kubelet.sock
	ReadyFile       string // optional; present while registered
	Logger          *slog.Logger
	WatchInterval   time.Duration
	RegisterTimeout time.Duration
	BackoffMin      time.Duration
	BackoffMax      time.Duration
}

// Plugin serves the DevicePlugin gRPC service for one resource name.
type Plugin struct {
	pluginapi.UnimplementedDevicePluginServer

	opts  Options
	log   *slog.Logger
	ids   []string          // kubelet device IDs in index order
	uuids map[string]string // device ID -> simulated UUID

	mu         sync.Mutex
	stopCh     chan struct{}   // closed when the current server instance stops
	health     map[string]bool // device ID -> healthy
	changed    chan struct{}   // closed and replaced on every health change
	outage     bool
	outageC    chan struct{} // closed and replaced on every outage change
	registered bool
	regC       chan struct{} // closed and replaced on every registration change
}

// New validates options and builds a Plugin.
func New(opts Options) (*Plugin, error) {
	if opts.Config == nil {
		return nil, errors.New("config is required")
	}
	if err := opts.Config.Validate(); err != nil {
		return nil, err
	}
	if opts.PluginDir == "" || !filepath.IsAbs(opts.PluginDir) {
		return nil, fmt.Errorf("plugin dir must be an absolute path, got %q", opts.PluginDir)
	}
	if opts.SocketName == "" || strings.ContainsRune(opts.SocketName, '/') ||
		!strings.HasSuffix(opts.SocketName, ".sock") || opts.SocketName == "kubelet.sock" {
		return nil, fmt.Errorf("socket name must be a plain *.sock file name other than kubelet.sock, got %q", opts.SocketName)
	}
	if opts.NodeName == "" {
		return nil, errors.New("node name is required")
	}
	if opts.KubeletSocket == "" {
		opts.KubeletSocket = filepath.Join(opts.PluginDir, "kubelet.sock")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	setDefault(&opts.WatchInterval, 2*time.Second)
	setDefault(&opts.RegisterTimeout, 10*time.Second)
	setDefault(&opts.BackoffMin, time.Second)
	setDefault(&opts.BackoffMax, 30*time.Second)

	p := &Plugin{
		opts:    opts,
		log:     opts.Logger.With("resource", opts.Config.ResourceName),
		uuids:   map[string]string{},
		health:  map[string]bool{},
		changed: make(chan struct{}),
		outageC: make(chan struct{}),
		regC:    make(chan struct{}),
	}
	for _, d := range opts.Config.DeviceList() {
		p.ids = append(p.ids, d.ID)
		p.uuids[d.ID] = inventory.DeviceUUID(opts.NodeName, opts.Config.Devices.IDPrefix, d.Index)
		p.health[d.ID] = true
	}
	return p, nil
}

// SetHealth updates device health. Unknown IDs are ignored. Open ListAndWatch
// streams receive a new device list if anything changed.
func (p *Plugin) SetHealth(h map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := false
	for id, healthy := range h {
		if old, ok := p.health[id]; ok && old != healthy {
			p.health[id] = healthy
			changed = true
		}
	}
	if changed {
		close(p.changed)
		p.changed = make(chan struct{})
		p.log.Info("device health changed", "unhealthy", p.unhealthyLocked())
	}
}

func (p *Plugin) unhealthyLocked() []string {
	var out []string
	for _, id := range p.ids {
		if !p.health[id] {
			out = append(out, id)
		}
	}
	return out
}

// SetOutage starts (true) or ends (false) a simulated plugin outage. During an
// outage the plugin stops serving, removes its socket and does not register.
func (p *Plugin) SetOutage(out bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.outage == out {
		return
	}
	p.outage = out
	close(p.outageC)
	p.outageC = make(chan struct{})
	p.log.Info("simulated plugin outage", "active", out)
}

// outageState returns the current outage flag and a channel closed on change.
func (p *Plugin) outageState() (bool, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outage, p.outageC
}

func setDefault(d *time.Duration, v time.Duration) {
	if *d <= 0 {
		*d = v
	}
}

// SocketPath is the absolute path of the plugin's own socket.
func (p *Plugin) SocketPath() string {
	return filepath.Join(p.opts.PluginDir, p.opts.SocketName)
}

// Run serves and registers until ctx is cancelled. It re-registers with
// capped exponential backoff after failures, kubelet restarts or socket loss.
func (p *Plugin) Run(ctx context.Context) error {
	backoff := p.opts.BackoffMin
	for {
		if out, changed := p.outageState(); out {
			select {
			case <-ctx.Done():
				p.log.Info("shutdown complete")
				return nil
			case <-changed:
				continue
			}
		}
		registered, err := p.serveOnce(ctx)
		if ctx.Err() != nil {
			p.log.Info("shutdown complete")
			return nil
		}
		if registered {
			backoff = p.opts.BackoffMin
		}
		if errors.Is(err, errOutage) {
			continue
		}
		if errors.Is(err, errReRegister) {
			p.log.Info("re-registering", "reason", err.Error())
		} else {
			p.log.Warn("plugin cycle failed, retrying", "error", err, "backoff", backoff.String())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if !registered {
			backoff = min(2*backoff, p.opts.BackoffMax)
		}
	}
}

// serveOnce starts one gRPC server instance, registers it and watches for
// conditions that require re-registration. It always cleans up.
func (p *Plugin) serveOnce(ctx context.Context) (registered bool, err error) {
	sock := p.SocketPath()
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove stale socket: %w", err)
	}
	lis, err := net.Listen("unix", sock)
	if err != nil {
		return false, fmt.Errorf("listen on %s: %w", sock, err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = lis.Close()
		return false, fmt.Errorf("chmod socket: %w", err)
	}
	sockInfo, err := os.Stat(sock)
	if err != nil {
		_ = lis.Close()
		return false, fmt.Errorf("stat socket: %w", err)
	}

	stopCh := make(chan struct{})
	p.mu.Lock()
	p.stopCh = stopCh
	p.mu.Unlock()

	srv := grpc.NewServer()
	pluginapi.RegisterDevicePluginServer(srv, p)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(lis) }()

	defer func() {
		p.setReady(false)
		close(stopCh) // end ListAndWatch streams so GracefulStop can finish
		stopped := make(chan struct{})
		go func() { srv.GracefulStop(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			srv.Stop()
		}
		// Remove the socket only if it is still ours.
		if fi, statErr := os.Stat(sock); statErr == nil && os.SameFile(fi, sockInfo) {
			_ = os.Remove(sock)
		}
	}()

	if err := p.register(ctx); err != nil {
		return false, err
	}
	kubeletInfo, err := os.Stat(p.opts.KubeletSocket)
	if err != nil {
		return true, fmt.Errorf("%w: stat kubelet socket: %w", errReRegister, err)
	}
	p.setReady(true)
	p.log.Info("registered with kubelet",
		"socket", sock, "kubeletSocket", p.opts.KubeletSocket, "devices", len(p.ids))

	out, outageChanged := p.outageState()
	if out {
		return true, errOutage
	}
	ticker := time.NewTicker(p.opts.WatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return true, nil
		case err := <-serveErr:
			return true, fmt.Errorf("grpc server stopped: %w", err)
		case <-outageChanged:
			if out, outageChanged = p.outageState(); out {
				return true, errOutage
			}
		case <-ticker.C:
			if fi, err := os.Stat(sock); err != nil || !os.SameFile(fi, sockInfo) {
				return true, fmt.Errorf("%w: plugin socket removed", errReRegister)
			}
			if fi, err := os.Stat(p.opts.KubeletSocket); err != nil || !os.SameFile(fi, kubeletInfo) {
				return true, fmt.Errorf("%w: kubelet socket changed", errReRegister)
			}
		}
	}
}

func (p *Plugin) register(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, p.opts.RegisterTimeout)
	defer cancel()
	conn, err := grpc.NewClient("unix://"+p.opts.KubeletSocket,
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("create kubelet client: %w", err)
	}
	defer func() { _ = conn.Close() }()
	_, err = pluginapi.NewRegistrationClient(conn).Register(ctx, &pluginapi.RegisterRequest{
		Version:      pluginapi.Version,
		Endpoint:     p.opts.SocketName,
		ResourceName: p.opts.Config.ResourceName,
		Options:      &pluginapi.DevicePluginOptions{},
	}, grpc.WaitForReady(true))
	if err != nil {
		return fmt.Errorf("register with kubelet at %s: %w", p.opts.KubeletSocket, err)
	}
	return nil
}

// Registered reports whether the plugin is currently registered with the
// kubelet, and a channel that is closed on the next change.
func (p *Plugin) Registered() (bool, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.registered, p.regC
}

func (p *Plugin) setReady(ready bool) {
	p.mu.Lock()
	if p.registered != ready {
		p.registered = ready
		close(p.regC)
		p.regC = make(chan struct{})
	}
	p.mu.Unlock()
	if p.opts.ReadyFile == "" {
		return
	}
	if !ready {
		if err := os.Remove(p.opts.ReadyFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			p.log.Warn("remove ready file", "error", err)
		}
		return
	}
	content := fmt.Sprintf("registered %s %s\n", p.opts.Config.ResourceName, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(p.opts.ReadyFile, []byte(content), 0o600); err != nil {
		p.log.Warn("write ready file", "error", err)
	}
}

// GetDevicePluginOptions reports that no optional RPCs are offered.
func (p *Plugin) GetDevicePluginOptions(context.Context, *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error) {
	return &pluginapi.DevicePluginOptions{}, nil
}

// ListAndWatch sends the device list and a new one after every health change
// until the kubelet disconnects or this server instance stops.
func (p *Plugin) ListAndWatch(_ *pluginapi.Empty, stream grpc.ServerStreamingServer[pluginapi.ListAndWatchResponse]) error {
	p.mu.Lock()
	stopCh := p.stopCh
	p.mu.Unlock()
	for {
		devs, changed := p.deviceSnapshot()
		if err := stream.Send(&pluginapi.ListAndWatchResponse{Devices: devs}); err != nil {
			return fmt.Errorf("send device list: %w", err)
		}
		p.log.Info("ListAndWatch: device list sent", "devices", len(devs))
		select {
		case <-stream.Context().Done():
			return nil
		case <-stopCh:
			return nil
		case <-changed:
		}
	}
}

// deviceSnapshot returns the current device list and a channel that is closed
// on the next health change.
func (p *Plugin) deviceSnapshot() ([]*pluginapi.Device, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*pluginapi.Device, len(p.ids))
	for i, id := range p.ids {
		h := pluginapi.Healthy
		if !p.health[id] {
			h = pluginapi.Unhealthy
		}
		out[i] = &pluginapi.Device{ID: id, Health: h}
	}
	return out, p.changed
}

// Allocate validates the requested IDs and returns simulation-only
// environment variables. No device nodes or mounts are returned.
func (p *Plugin) Allocate(_ context.Context, req *pluginapi.AllocateRequest) (*pluginapi.AllocateResponse, error) {
	if req == nil || len(req.ContainerRequests) == 0 {
		return nil, status.Error(codes.InvalidArgument, "no container requests")
	}
	resp := &pluginapi.AllocateResponse{}
	for _, cr := range req.ContainerRequests {
		ids, err := p.validateIDs(cr.DevicesIds)
		if err != nil {
			p.log.Warn("Allocate rejected", "error", err, "requested", cr.DevicesIds)
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		if bad := p.unhealthyOf(ids); len(bad) > 0 {
			p.log.Warn("Allocate rejected: unhealthy devices", "ids", bad)
			return nil, status.Errorf(codes.FailedPrecondition, "devices are unhealthy: %s", strings.Join(bad, ","))
		}
		uuids := make([]string, len(ids))
		for i, id := range ids {
			uuids[i] = p.uuids[id]
		}
		cfg := p.opts.Config
		resp.ContainerResponses = append(resp.ContainerResponses, &pluginapi.ContainerAllocateResponse{
			Envs: map[string]string{
				EnvIDs:          strings.Join(ids, ","),
				EnvCount:        strconv.Itoa(len(ids)),
				EnvModel:        cfg.Devices.Model,
				EnvMemoryMiB:    strconv.Itoa(cfg.Devices.MemoryMiB),
				EnvResourceName: cfg.ResourceName,
				EnvSimulated:    "true",
				EnvUUIDs:        strings.Join(uuids, ","),
			},
		})
		p.log.Info("Allocate", "ids", ids, "uuids", uuids)
	}
	return resp, nil
}

func (p *Plugin) unhealthyOf(ids []string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var bad []string
	for _, id := range ids {
		if !p.health[id] {
			bad = append(bad, id)
		}
	}
	return bad
}

func (p *Plugin) validateIDs(requested []string) ([]string, error) {
	if len(requested) == 0 {
		return nil, errors.New("container request has no device IDs")
	}
	seen := make(map[string]bool, len(requested))
	ids := make([]string, 0, len(requested))
	for _, id := range requested {
		if _, ok := p.uuids[id]; !ok {
			return nil, fmt.Errorf("unknown device ID %q", id)
		}
		if seen[id] {
			return nil, fmt.Errorf("duplicate device ID %q", id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}
