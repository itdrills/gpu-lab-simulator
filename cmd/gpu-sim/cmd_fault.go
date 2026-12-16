package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

const typeOutage = "plugin-outage"

// cliFaultTypes maps CLI names to API fault types.
var cliFaultTypes = map[string]v1.FaultType{
	"unhealthy":   v1.FaultUnhealthy,
	"overtemp":    v1.FaultOverTemperature,
	"mempressure": v1.FaultMemoryPressure,
}

// pollInterval is the --wait polling interval.
var pollInterval = time.Second

type faultFlags struct {
	node, device, typ, reason string
	all, wait                 bool
	timeout                   time.Duration
}

func cmdFault(g globals, args []string, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "inject" && args[0] != "clear") {
		return usagef("usage: gpu-sim fault inject|clear ...")
	}
	sub := args[0]
	var f faultFlags
	fs := flag.NewFlagSet("fault "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.node, "node", "", "simulation node name (required)")
	fs.StringVar(&f.device, "device", "", "device ID, e.g. sim-h100-3")
	fs.StringVar(&f.typ, "type", "", "unhealthy, overtemp, mempressure or plugin-outage")
	fs.BoolVar(&f.wait, "wait", true, "wait until the plugin observed the change")
	fs.DurationVar(&f.timeout, "timeout", 60*time.Second, "maximum time for --wait")
	if sub == "inject" {
		fs.StringVar(&f.reason, "reason", "", "free-text reason (max 256 chars)")
	} else {
		fs.BoolVar(&f.all, "all", false, "clear all faults and the plugin outage")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return usageError{err.Error()}
	}
	if fs.NArg() != 0 {
		return usagef("unexpected arguments: %v", fs.Args())
	}
	if f.node == "" {
		return usagef("--node is required")
	}
	if f.typ != "" && f.typ != typeOutage {
		if _, ok := cliFaultTypes[f.typ]; !ok {
			return usagef("invalid --type %q (want unhealthy, overtemp, mempressure or plugin-outage)", f.typ)
		}
	}
	if len(f.reason) > 256 {
		return usagef("--reason must be at most 256 characters")
	}

	s, err := newStore(g)
	if err != nil {
		return err
	}
	ctx := context.Background()
	cur, err := s.Get(ctx, f.node)
	if apierrors.IsNotFound(err) {
		return usagef("no simulated GPUs on node %q in namespace %q", f.node, g.namespace)
	}
	if err != nil {
		return fmt.Errorf("get %s %s: %w", v1.Kind, f.node, err)
	}

	var mutate func(*v1.GPUSimNodeSpec) (bool, error)
	if sub == "inject" {
		mutate, err = injectMutation(f, cur)
	} else {
		mutate, err = clearMutation(f)
	}
	if err != nil {
		return err
	}
	probe := cur.Spec
	probe.Faults = append([]v1.Fault(nil), cur.Spec.Faults...)
	if changed, err := mutate(&probe); err != nil {
		return err
	} else if !changed {
		_, _ = fmt.Fprintf(g.stdout, "nothing to %s on %s\n", sub, f.node)
		return nil
	}
	updated, err := s.MutateSpec(ctx, f.node, func(sp *v1.GPUSimNodeSpec) error {
		_, err := mutate(sp)
		return err
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(g.stdout, "%s: %s (generation %d)\n", sub, describe(f), updated.Generation)
	if !f.wait {
		return nil
	}
	return waitObserved(ctx, s, f.node, updated.Generation, f.timeout, g)
}

func injectMutation(f faultFlags, cur *v1.GPUSimNode) (func(*v1.GPUSimNodeSpec) (bool, error), error) {
	if f.typ == "" {
		return nil, usagef("--type is required")
	}
	if f.typ == typeOutage {
		if f.device != "" {
			return nil, usagef("--type plugin-outage applies to the whole node; omit --device")
		}
		return func(sp *v1.GPUSimNodeSpec) (bool, error) {
			changed := !sp.PluginOutage
			sp.PluginOutage = true
			return changed, nil
		}, nil
	}
	if f.device == "" {
		return nil, usagef("--device is required for --type %s", f.typ)
	}
	if len(cur.Status.Devices) == 0 {
		return nil, usagef("node %q has no observed devices yet (is the device plugin running?)", f.node)
	}
	known := false
	for _, d := range cur.Status.Devices {
		known = known || d.ID == f.device
	}
	if !known {
		return nil, usagef("device %q does not exist on node %q", f.device, f.node)
	}
	want := v1.Fault{Device: f.device, Type: cliFaultTypes[f.typ], Reason: f.reason}
	return func(sp *v1.GPUSimNodeSpec) (bool, error) {
		for i, x := range sp.Faults {
			if x.Device == want.Device && x.Type == want.Type {
				changed := x.Reason != want.Reason
				sp.Faults[i].Reason = want.Reason
				return changed, nil
			}
		}
		if len(sp.Faults) >= v1.MaxFaults {
			return false, usagef("node %q already has %d faults (maximum)", f.node, v1.MaxFaults)
		}
		sp.Faults = append(sp.Faults, want)
		return true, nil
	}, nil
}

func clearMutation(f faultFlags) (func(*v1.GPUSimNodeSpec) (bool, error), error) {
	switch {
	case f.all:
		if f.device != "" || f.typ != "" {
			return nil, usagef("--all cannot be combined with --device or --type")
		}
		return func(sp *v1.GPUSimNodeSpec) (bool, error) {
			changed := len(sp.Faults) > 0 || sp.PluginOutage
			sp.Faults, sp.PluginOutage = nil, false
			return changed, nil
		}, nil
	case f.typ == typeOutage:
		if f.device != "" {
			return nil, usagef("--type plugin-outage applies to the whole node; omit --device")
		}
		return func(sp *v1.GPUSimNodeSpec) (bool, error) {
			changed := sp.PluginOutage
			sp.PluginOutage = false
			return changed, nil
		}, nil
	case f.device != "":
		return func(sp *v1.GPUSimNodeSpec) (bool, error) {
			kept := sp.Faults[:0:0]
			for _, x := range sp.Faults {
				if x.Device == f.device && (f.typ == "" || x.Type == cliFaultTypes[f.typ]) {
					continue
				}
				kept = append(kept, x)
			}
			changed := len(kept) != len(sp.Faults)
			sp.Faults = kept
			return changed, nil
		}, nil
	default:
		return nil, usagef("select what to clear: --device ID [--type T], --type plugin-outage or --all")
	}
}

func describe(f faultFlags) string {
	switch {
	case f.all:
		return "all faults on " + f.node
	case f.device == "":
		return f.typ + " on " + f.node
	case f.typ == "":
		return "all faults of " + f.device + " on " + f.node
	default:
		return f.typ + " on " + f.device + " (" + f.node + ")"
	}
}

func waitObserved(ctx context.Context, s *state.Store, node string, gen int64, timeout time.Duration, g globals) error {
	deadline := time.Now().Add(timeout)
	for {
		n, err := s.Get(ctx, node)
		if err == nil && n.Status.ObservedGeneration >= gen {
			_, _ = fmt.Fprintf(g.stdout, "observed by plugin: generation %d, plugin %s\n", n.Status.ObservedGeneration, n.Status.PluginState)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("plugin did not observe generation %d within %s (is it running on %s?)", gen, timeout, node)
		}
		time.Sleep(pollInterval)
	}
}
