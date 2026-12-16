// Command gpu-sim-smi is a MOCK modelled on a small subset of nvidia-smi for
// lab exercises. It reads the SIMULATED device state of the current node
// from the GPUSimNode object; there is no NVIDIA driver, CUDA or hardware.
//
// Usage:
//
//	gpu-sim-smi                                       table view
//	gpu-sim-smi -L | --list-gpus                      one line per GPU
//	gpu-sim-smi --query-gpu=FIELDS [--format=csv[,noheader][,nounits]]
//
// Environment: NODE_NAME (required), GPU_SIM_NAMESPACE (default
// gpu-lab-simulator), SIM_GPU_IDS (container view: only these devices).
// Exit codes: 0 ok, 1 runtime/API error, 2 usage error.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/smi"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

// loadDevices reads the node's observed devices (replaced in tests).
var loadDevices = func(ctx context.Context) ([]v1.DeviceStatus, error) {
	node := os.Getenv("NODE_NAME")
	if node == "" {
		return nil, errors.New("NODE_NAME is not set (expose spec.nodeName via the downward API)")
	}
	ns := os.Getenv("GPU_SIM_NAMESPACE")
	if ns == "" {
		ns = "gpu-lab-simulator"
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster config: %w", err)
	}
	c, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	n, err := state.NewStore(c, ns).Get(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("read %s %s/%s: %w", v1.Kind, ns, node, err)
	}
	return n.Status.Devices, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gpu-sim-smi", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var list bool
	fs.BoolVar(&list, "L", false, "list GPUs")
	fs.BoolVar(&list, "list-gpus", false, "list GPUs")
	query := fs.String("query-gpu", "", "comma-separated fields")
	format := fs.String("format", "", "csv[,noheader][,nounits]")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}
	var opts smi.CSVOptions
	if *format != "" {
		if *query == "" {
			_, _ = fmt.Fprintln(stderr, "--format requires --query-gpu")
			return 2
		}
		parts := strings.Split(*format, ",")
		if strings.TrimSpace(parts[0]) != "csv" {
			_, _ = fmt.Fprintf(stderr, "unsupported --format %q (only csv[,noheader][,nounits])\n", *format)
			return 2
		}
		for _, p := range parts[1:] {
			switch strings.TrimSpace(p) {
			case "noheader":
				opts.NoHeader = true
			case "nounits":
				opts.NoUnits = true
			default:
				_, _ = fmt.Fprintf(stderr, "unsupported --format option %q\n", p)
				return 2
			}
		}
	}
	var fields []string
	if *query != "" {
		for _, f := range strings.Split(*query, ",") {
			fields = append(fields, strings.TrimSpace(f))
		}
		// Validate fields before any API call.
		if err := smi.RenderQuery(io.Discard, nil, fields, opts); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	devs, err := loadDevices(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gpu-sim-smi: %v\n", err)
		return 1
	}
	devs = smi.Filter(devs, os.Getenv("SIM_GPU_IDS"))

	switch {
	case list:
		err = smi.RenderList(stdout, devs)
	case *query != "":
		err = smi.RenderQuery(stdout, devs, fields, opts)
	default:
		err = smi.RenderDefault(stdout, devs, time.Now())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gpu-sim-smi: %v\n", err)
		return 1
	}
	return 0
}
