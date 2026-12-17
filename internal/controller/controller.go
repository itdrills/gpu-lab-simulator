// Package controller reconciles the GPUSimNode object of this node into
// device health (via the device plugin) and writes the observed status.
package controller

import (
	"context"
	"log/slog"
	"reflect"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
	"github.com/itdrills/gpu-lab-simulator/internal/inventory"
	"github.com/itdrills/gpu-lab-simulator/internal/load"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

// HealthSink receives computed device health and reports the kubelet
// registration state (implemented by the device plugin).
type HealthSink interface {
	SetHealth(map[string]bool)
	SetOutage(bool)
	// Registered reports the registration state and a channel closed on change.
	Registered() (bool, <-chan struct{})
}

// Controller applies the desired faults of one node.
type Controller struct {
	store *state.Store
	sink  HealthSink
	cfg   inventory.Config
	node  string
	log   *slog.Logger
	start func(context.Context) error

	// Load simulation, see EnableLoad. sim is nil while it is off.
	sim          *load.Simulator
	assigned     func(context.Context) (map[string]string, error)
	owners       map[string]string
	loadInterval time.Duration

	// Owner resolves the owner reference for the GPUSimNode (optional).
	Owner func(context.Context) (*metav1.OwnerReference, error)
	// RetryInterval is the wait between failed API reads (default 2s).
	RetryInterval time.Duration
	// Resync re-reads (and re-creates if deleted) the object periodically (default 30s).
	Resync time.Duration
}

// New returns a controller. start runs the device plugin; it is called only
// after the first successful read of the desired state has been applied, so a
// faulted device is never advertised as healthy (fail-closed start).
func New(store *state.Store, sink HealthSink, cfg inventory.Config, nodeName string, log *slog.Logger, start func(context.Context) error) *Controller {
	return &Controller{
		store: store, sink: sink, cfg: cfg, node: nodeName, start: start,
		log:           log.With("component", "controller", "node", nodeName),
		RetryInterval: 2 * time.Second,
		Resync:        30 * time.Second,
	}
}

// Run blocks until ctx ends or the plugin returns an error.
func (c *Controller) Run(ctx context.Context) error {
	owner := c.resolveOwner(ctx)
	n := c.ensure(ctx, owner)
	if n == nil {
		return nil // ctx ended before the first successful read
	}
	var tick <-chan time.Time
	if c.sim != nil {
		c.refreshAssigned(ctx)
		t := time.NewTicker(c.loadInterval)
		defer t.Stop()
		tick = t.C
	}
	c.apply(ctx, n)
	last := n
	_, regChanged := c.sink.Registered()

	pluginErr := make(chan error, 1)
	go func() { pluginErr <- c.start(ctx) }()

	events, err := c.store.Watch(ctx, c.node)
	if err != nil {
		return err
	}
	resync := time.NewTicker(c.Resync)
	defer resync.Stop()
	for {
		select {
		case <-ctx.Done():
			return <-pluginErr
		case err := <-pluginErr:
			return err
		case n, ok := <-events:
			if !ok {
				events = nil // closed only when ctx ends; stop selecting it
				continue
			}
			last = n
			c.apply(ctx, n)
		case <-regChanged:
			_, regChanged = c.sink.Registered()
			c.apply(ctx, last)
		case <-tick:
			c.refreshAssigned(ctx)
			c.apply(ctx, last)
		case <-resync.C:
			if n, err := c.store.Ensure(ctx, c.node, owner); err != nil {
				c.log.Warn("resync failed", "error", err.Error())
			} else {
				last = n
				c.apply(ctx, n)
			}
		}
	}
}

func (c *Controller) resolveOwner(ctx context.Context) *metav1.OwnerReference {
	if c.Owner == nil {
		return nil
	}
	for {
		o, err := c.Owner(ctx)
		if err == nil {
			return o
		}
		c.log.Warn("cannot resolve owner, retrying", "error", err.Error())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(c.RetryInterval):
		}
	}
}

// ensure reads (or creates) the object, retrying until it succeeds.
func (c *Controller) ensure(ctx context.Context, owner *metav1.OwnerReference) *v1.GPUSimNode {
	for {
		n, err := c.store.Ensure(ctx, c.node, owner)
		if err == nil {
			return n
		}
		c.log.Warn("cannot read desired state; plugin stays unregistered", "error", err.Error())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(c.RetryInterval):
		}
	}
}

// apply pushes health to the plugin and writes status if it changed.
func (c *Controller) apply(ctx context.Context, n *v1.GPUSimNode) {
	r := state.Compute(c.cfg, c.node, n.Spec)
	if c.sim != nil {
		r.Conditions = append(r.Conditions, c.applyLoad(r.Devices, n.Spec, time.Now()))
	}
	c.sink.SetOutage(r.Outage)
	c.sink.SetHealth(r.Healthy)

	registered, _ := c.sink.Registered()
	st := v1.GPUSimNodeStatus{
		ObservedGeneration: n.Generation,
		PluginState:        v1.PluginStarting, // until the kubelet registration succeeded
		ResourceName:       c.cfg.ResourceName,
		Devices:            r.Devices,
		Conditions:         append([]metav1.Condition(nil), n.Status.Conditions...),
	}
	if c.sim == nil { // left over from a run with the load simulation
		apimeta.RemoveStatusCondition(&st.Conditions, ConditionLoad)
	}
	switch {
	case r.Outage:
		st.PluginState = v1.PluginOutage
	case registered:
		st.PluginState = v1.PluginServing
	}
	for _, cond := range r.Conditions {
		cond.ObservedGeneration = n.Generation
		apimeta.SetStatusCondition(&st.Conditions, cond)
	}
	prev := n.Status
	prev.LastUpdateTime = metav1.Time{}
	if reflect.DeepEqual(prev, st) {
		return
	}
	st.LastUpdateTime = metav1.NewTime(time.Now().UTC().Truncate(time.Second))
	upd := *n
	upd.Status = st
	if err := c.store.UpdateStatus(ctx, &upd); err != nil {
		// n keeps the old status, so the next apply retries the write.
		c.log.Warn("status update failed; retried on next event or resync", "error", err.Error())
		return
	}
	n.Status = st
	c.log.Info("status updated", "generation", n.Generation, "pluginState", st.PluginState)
}
