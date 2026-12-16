// Command gpu-sim-dcgm-bridge translates the SIMULATED device state of this
// node (GPUSimNode status) into the files read by NVIDIA's nvml-mock library,
// so that an unmodified dcgm-exporter reports it (ADR 0009). There is no
// driver, CUDA or hardware.
//
// Usage:
//
//	gpu-sim-dcgm-bridge init [flags]   wait for the state, write both files, exit
//	gpu-sim-dcgm-bridge run [flags]    follow the state
//	gpu-sim-dcgm-bridge version
//
// Exit codes: 0 ok, 1 runtime error, 2 usage error.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/itdrills/gpu-lab-simulator/internal/dcgmbridge"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

// version is set at build time via -ldflags.
var version = "dev"

// newClient returns the API client (replaced in tests).
var newClient = func() (dynamic.Interface, error) {
	rc, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster config: %w", err)
	}
	return dynamic.NewForConfig(rc)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "missing command (want init, run or version)")
		return 2
	}
	cmd := args[0]
	switch cmd {
	case "init", "run":
	case "version":
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q (want init, run or version)\n", cmd)
		return 2
	}

	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "/etc/gpu-lab-simulator/inventory.yaml", "inventory file of the device plugin")
	dir := fs.String("dir", "", "directory shared with the exporter (required)")
	nodeName := fs.String("node-name", os.Getenv("NODE_NAME"), "node to follow (default $NODE_NAME)")
	namespace := fs.String("namespace", os.Getenv("POD_NAMESPACE"), "namespace of the GPUSimNode objects (default $POD_NAMESPACE)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *dir == "" || *nodeName == "" || *namespace == "" {
		_, _ = fmt.Fprintln(stderr, "-dir, -node-name and -namespace are required; no further arguments")
		return 2
	}

	log := slog.New(slog.NewJSONHandler(stderr, nil))
	cfg, err := inventory.Load(*configPath)
	if err != nil {
		log.Error("rejecting configuration", "error", err.Error(), "config", *configPath)
		return 1
	}
	c, err := newClient()
	if err != nil {
		log.Error("cannot create API client", "error", err.Error())
		return 1
	}
	store := state.NewStore(c, *namespace)
	store.Log = log.With("component", "store")
	b := dcgmbridge.New(store, *cfg, *nodeName, *dir, log)
	step := b.Run
	if cmd == "init" {
		step = b.Init
	}
	if err := step(ctx); err != nil {
		log.Error("stopped with error", "command", cmd, "error", err.Error())
		return 1
	}
	return 0
}
