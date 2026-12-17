package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/controller"
)

// cliLoadProfiles maps CLI names to API load profiles.
var cliLoadProfiles = map[string]v1.LoadProfile{
	"training":  v1.LoadTraining,
	"inference": v1.LoadInference,
	"leak":      v1.LoadLeak,
}

func cmdLoad(g globals, args []string, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "set" && args[0] != "clear") {
		return usagef("usage: gpu-sim load set|clear ...")
	}
	sub := args[0]
	var node, device, profile string
	var all, wait bool
	var timeout time.Duration
	fs := flag.NewFlagSet("load "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&node, "node", "", "simulation node name (required)")
	fs.StringVar(&device, "device", "", "device ID, e.g. sim-h100-3")
	fs.BoolVar(&all, "all", false, "all devices of the node")
	fs.BoolVar(&wait, "wait", true, "wait until the plugin observed the change")
	fs.DurationVar(&timeout, "timeout", 60*time.Second, "maximum time for --wait")
	if sub == "set" {
		fs.StringVar(&profile, "profile", "", "training, inference or leak")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return usageError{err.Error()}
	}
	if fs.NArg() != 0 {
		return usagef("unexpected arguments: %v", fs.Args())
	}
	if node == "" {
		return usagef("--node is required")
	}
	if all == (device != "") {
		return usagef("select either --device ID or --all")
	}
	if _, ok := cliLoadProfiles[profile]; sub == "set" && !ok {
		return usagef("invalid --profile %q (want training, inference or leak)", profile)
	}

	s, err := newStore(g)
	if err != nil {
		return err
	}
	ctx := context.Background()
	cur, err := s.Get(ctx, node)
	if apierrors.IsNotFound(err) {
		return usagef("no simulated GPUs on node %q in namespace %q", node, g.namespace)
	}
	if err != nil {
		return fmt.Errorf("get %s %s: %w", v1.Kind, node, err)
	}
	if sub == "set" && !apimeta.IsStatusConditionTrue(cur.Status.Conditions, controller.ConditionLoad) {
		return usagef("the load simulation is off on node %q (chart value load.enabled)", node)
	}
	var ids []string
	for _, d := range cur.Status.Devices {
		if all || d.ID == device {
			ids = append(ids, d.ID)
		}
	}
	if sub == "set" && len(ids) == 0 {
		return usagef("device %q does not exist on node %q", device, node)
	}

	mutate := func(sp *v1.GPUSimNodeSpec) error {
		sp.Loads = slices.DeleteFunc(slices.Clone(sp.Loads), func(l v1.Load) bool {
			return all || l.Device == device
		})
		if sub == "set" {
			for _, id := range ids {
				sp.Loads = append(sp.Loads, v1.Load{Device: id, Profile: cliLoadProfiles[profile]})
			}
		}
		slices.SortFunc(sp.Loads, func(a, b v1.Load) int {
			if a.Device < b.Device {
				return -1
			}
			return 1
		})
		return nil
	}
	probe := cur.Spec
	_ = mutate(&probe)
	if slices.Equal(probe.Loads, cur.Spec.Loads) {
		_, _ = fmt.Fprintf(g.stdout, "nothing to %s on %s\n", sub, node)
		return nil
	}
	updated, err := s.MutateSpec(ctx, node, mutate)
	if err != nil {
		return err
	}
	what := device
	if all {
		what = "all devices"
	}
	if sub == "set" {
		what = profile + " on " + what
	}
	_, _ = fmt.Fprintf(g.stdout, "load %s: %s (%s) (generation %d)\n", sub, what, node, updated.Generation)
	if !wait {
		return nil
	}
	return waitObserved(ctx, s, node, updated.Generation, timeout, g)
}
