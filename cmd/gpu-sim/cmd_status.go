package main

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

func cmdStatus(g globals, args []string) error {
	if len(args) != 1 {
		return usagef("usage: gpu-sim status NODE")
	}
	s, err := newStore(g)
	if err != nil {
		return err
	}
	n, err := s.Get(context.Background(), args[0])
	if apierrors.IsNotFound(err) {
		return usagef("no simulated GPUs on node %q in namespace %q", args[0], g.namespace)
	}
	if err != nil {
		return fmt.Errorf("get %s %s: %w", v1.Kind, args[0], err)
	}
	if g.output == "json" {
		n.APIVersion, n.Kind = v1.GroupVersion, v1.Kind
		return writeJSON(g, n)
	}
	_, _ = fmt.Fprintln(g.stdout, banner)
	_, _ = fmt.Fprintf(g.stdout, "node: %s  plugin: %s  resource: %s  synced: %t  outage: %t\n",
		n.Name, n.Status.PluginState, n.Status.ResourceName,
		n.Status.ObservedGeneration >= n.Generation, n.Spec.PluginOutage)
	w := tabwriter.NewWriter(g.stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "INDEX\tID\tUUID\tHEALTH\tTEMP(C)\tMEM-USED(MiB)\tMEM-TOTAL(MiB)\tFAULTS")
	for _, d := range n.Status.Devices {
		faults := "-"
		if len(d.Faults) > 0 {
			parts := make([]string, len(d.Faults))
			for i, f := range d.Faults {
				parts[i] = string(f)
			}
			faults = strings.Join(parts, ",")
		}
		_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n",
			d.Index, d.ID, d.UUID, d.Health, d.TemperatureC, d.MemoryUsedMiB, d.MemoryMiB, faults)
	}
	return w.Flush()
}
