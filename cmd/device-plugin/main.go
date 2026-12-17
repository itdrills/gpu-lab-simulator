// Command gpu-sim-device-plugin advertises SIMULATED GPUs to the kubelet via
// the Kubernetes Device Plugin API. It provides no CUDA, driver or hardware
// functionality.
//
// Usage:
//
//	gpu-sim-device-plugin [run] [flags]   serve and register (default)
//	gpu-sim-device-plugin validate -config FILE
//	gpu-sim-device-plugin probe -ready-file FILE
//	gpu-sim-device-plugin version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/itdrills/gpu-lab-simulator/internal/controller"
	"github.com/itdrills/gpu-lab-simulator/internal/deviceplugin"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/podresources"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

// version is set at build time via -ldflags.
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	cmd := "run"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "run":
		return runPlugin(args, stderr)
	case "validate":
		return runValidate(args, stdout, stderr)
	case "probe":
		return runProbe(args, stderr)
	case "version":
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q (want run, validate, probe or version)\n", cmd)
		return 2
	}
}

func runPlugin(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "/etc/gpu-lab-simulator/inventory.yaml", "inventory file")
	pluginDir := fs.String("plugin-dir", pluginapi.DevicePluginPath, "kubelet device-plugin directory")
	socketName := fs.String("socket-name", "gpu-lab-simulator.sock", "plugin socket file name inside -plugin-dir")
	kubeletSocket := fs.String("kubelet-socket", "", "kubelet registration socket (default <plugin-dir>/kubelet.sock)")
	readyFile := fs.String("ready-file", "", "file that exists while registered (for the readiness probe)")
	logLevel := fs.String("log-level", "info", "debug, info, warn or error")
	stateMode := fs.String("state", "crd", "crd (shared GPUSimNode state, faults) or none (static, no API access)")
	nodeName := fs.String("node-name", os.Getenv("NODE_NAME"), "node this plugin runs on (default $NODE_NAME)")
	namespace := fs.String("namespace", os.Getenv("POD_NAMESPACE"), "namespace of the GPUSimNode objects (default $POD_NAMESPACE)")
	podName := fs.String("pod-name", os.Getenv("POD_NAME"), "own pod name, used to own the GPUSimNode (default $POD_NAME)")
	loadInterval := fs.Duration("load-interval", 0, "refresh interval of the load simulation (0 = off, needs -state=crd)")
	podResources := fs.String("pod-resources-socket", podresources.DefaultSocket, "kubelet pod-resources socket, used by the load simulation")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *loadInterval != 0 && (*loadInterval < time.Second || *stateMode != "crd") {
		_, _ = fmt.Fprintln(stderr, "-load-interval must be at least 1s and needs -state=crd")
		return 2
	}
	if *stateMode != "crd" && *stateMode != "none" {
		_, _ = fmt.Fprintf(stderr, "invalid -state %q (want crd or none)\n", *stateMode)
		return 2
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		_, _ = fmt.Fprintf(stderr, "invalid -log-level: %v\n", err)
		return 2
	}
	logger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := inventory.Load(*configPath)
	if err != nil {
		logger.Error("rejecting configuration", "error", err.Error(), "config", *configPath)
		return 1
	}
	if *nodeName == "" && *stateMode == "none" {
		*nodeName, _ = os.Hostname()
	}
	if *stateMode == "crd" && *namespace == "" && *nodeName != "" {
		logger.Error("invalid options", "error", "namespace is required in -state=crd (set -namespace or $POD_NAMESPACE)")
		return 1
	}
	p, err := deviceplugin.New(deviceplugin.Options{
		Config:        cfg,
		NodeName:      *nodeName,
		PluginDir:     *pluginDir,
		SocketName:    *socketName,
		KubeletSocket: *kubeletSocket,
		ReadyFile:     *readyFile,
		Logger:        logger,
	})
	if err != nil {
		logger.Error("invalid options", "error", err.Error())
		return 1
	}

	logger.Info("starting simulated GPU device plugin (no real GPU, no CUDA)",
		"version", version, "resource", cfg.ResourceName, "model", cfg.Devices.Model,
		"count", cfg.Devices.Count, "memoryMiB", cfg.Devices.MemoryMiB, "socket", p.SocketPath())

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	runFn := p.Run
	if *stateMode == "crd" {
		ctl, err := newController(cfg, p, *nodeName, *namespace, *podName, logger)
		if err != nil {
			logger.Error("cannot set up shared state", "error", err.Error())
			return 1
		}
		if *loadInterval > 0 {
			pr, err := podresources.New(*podResources, cfg.ResourceName)
			if err != nil {
				logger.Error("cannot set up load simulation", "error", err.Error())
				return 1
			}
			defer func() { _ = pr.Close() }()
			ctl.EnableLoad(pr.Assigned, *loadInterval)
		}
		runFn = ctl.Run
	}
	if err := runFn(ctx); err != nil {
		logger.Error("plugin stopped with error", "error", err.Error())
		return 1
	}
	return 0
}

func runValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "inventory file to validate")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *configPath == "" {
		_, _ = fmt.Fprintln(stderr, "validate: -config is required")
		return 2
	}
	cfg, err := inventory.Load(*configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "INVALID: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "OK: %d x %s (%d MiB, simulated) as %s\n",
		cfg.Devices.Count, cfg.Devices.Model, cfg.Devices.MemoryMiB, cfg.ResourceName)
	return 0
}

func runProbe(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	readyFile := fs.String("ready-file", "", "ready file written by the running plugin")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *readyFile == "" {
		_, _ = fmt.Fprintln(stderr, "probe: -ready-file is required")
		return 2
	}
	if _, err := os.Stat(*readyFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			_, _ = fmt.Fprintln(stderr, "not registered with kubelet")
		} else {
			_, _ = fmt.Fprintf(stderr, "probe: %v\n", err)
		}
		return 1
	}
	return 0
}

// newController wires the GPUSimNode controller using the in-cluster config.
func newController(cfg *inventory.Config, p *deviceplugin.Plugin, nodeName, namespace, podName string, logger *slog.Logger) (*controller.Controller, error) {
	rc, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster config: %w", err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("dynamic client: %w", err)
	}
	kc, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("kubernetes client: %w", err)
	}
	store := state.NewStore(dyn, namespace)
	store.Log = logger.With("component", "store")
	ctl := controller.New(store, p, *cfg, nodeName, logger, p.Run)
	if podName != "" {
		ctl.Owner = func(ctx context.Context) (*metav1.OwnerReference, error) {
			return state.OwnerFromPod(ctx, kc, namespace, podName)
		}
	} else {
		logger.Warn("no pod name; GPUSimNode is not garbage-collected on uninstall")
	}
	return ctl, nil
}
