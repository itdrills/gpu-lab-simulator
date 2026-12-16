package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"text/tabwriter"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

type listRow struct {
	Node      string `json:"node"`
	Model     string `json:"model"`
	Devices   int    `json:"devices"`
	Healthy   int    `json:"healthy"`
	Unhealthy int    `json:"unhealthy"`
	Plugin    string `json:"plugin"`
	Synced    bool   `json:"synced"`
}

func cmdList(g globals, args []string) error {
	if len(args) != 0 {
		return usagef("list takes no arguments")
	}
	s, err := newStore(g)
	if err != nil {
		return err
	}
	nodes, err := s.List(context.Background())
	if err != nil {
		return fmt.Errorf("list %s: %w", v1.Resource, err)
	}
	rows := make([]listRow, 0, len(nodes))
	for _, n := range nodes {
		r := listRow{Node: n.Name, Model: "-", Devices: len(n.Status.Devices), Plugin: n.Status.PluginState,
			Synced: n.Status.ObservedGeneration >= n.Generation && n.Status.PluginState != ""}
		if r.Plugin == "" {
			r.Plugin = "-"
		}
		for _, d := range n.Status.Devices {
			r.Model = d.Model
			if d.Health == v1.HealthHealthy {
				r.Healthy++
			} else {
				r.Unhealthy++
			}
		}
		rows = append(rows, r)
	}
	if g.output == "json" {
		return writeJSON(g, rows)
	}
	w := tabwriter.NewWriter(g.stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(g.stdout, banner)
	_, _ = fmt.Fprintln(w, "NODE\tMODEL\tDEVICES\tHEALTHY\tUNHEALTHY\tPLUGIN\tSYNCED")
	for _, r := range rows {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%s\t%s\n", r.Node, r.Model, r.Devices, r.Healthy, r.Unhealthy, r.Plugin, strconv.FormatBool(r.Synced))
	}
	return w.Flush()
}

func writeJSON(g globals, v any) error {
	enc := json.NewEncoder(g.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
