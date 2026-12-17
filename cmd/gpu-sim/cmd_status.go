package main

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/controller"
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
	if apimeta.IsStatusConditionTrue(n.Status.Conditions, controller.ConditionLoad) {
		_, _ = fmt.Fprintln(w, "ID\tHEALTH\tPOD\tLOAD\tUTIL(%)\tCLOCK(MHz)\tMEM-USED(MiB)\tPOWER(W)\tTEMP(C)\tFAULTS")
		for _, d := range n.Status.Devices {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%s\n", d.ID, d.Health, dash(d.Pod), dash(string(d.Load)),
				d.UtilizationPercent, d.ClockMHz, d.MemoryUsedMiB, d.PowerDrawW, d.TemperatureC, dash(faultList(d.Faults)))
		}
		return w.Flush()
	}
	_, _ = fmt.Fprintln(w, "INDEX\tID\tUUID\tHEALTH\tTEMP(C)\tMEM-USED(MiB)\tMEM-TOTAL(MiB)\tFAULTS")
	for _, d := range n.Status.Devices {
		_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n",
			d.Index, d.ID, d.UUID, d.Health, d.TemperatureC, d.MemoryUsedMiB, d.MemoryMiB, dash(faultList(d.Faults)))
	}
	return w.Flush()
}

func faultList(faults []v1.FaultType) string {
	parts := make([]string, len(faults))
	for i, f := range faults {
		parts[i] = string(f)
	}
	return strings.Join(parts, ",")
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
