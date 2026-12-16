package state

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

// ManagedByLabel marks objects owned by this project.
const ManagedByLabel = "app.kubernetes.io/managed-by"

const managedBy = "gpu-lab-simulator"

// Watch reconnect backoff defaults. A watch counts as healthy (backoff reset)
// when it delivered an event or stayed open for watchHealthyAfter.
const (
	watchBackoffInitial = time.Second
	watchBackoffLimit   = 30 * time.Second
	watchHealthyAfter   = 30 * time.Second
)

func (s *Store) logger() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

// Store reads and writes GPUSimNode objects in one namespace.
type Store struct {
	c         dynamic.ResourceInterface
	namespace string
	// Log receives watch errors and reconnects (optional).
	Log *slog.Logger

	backoffInitial, backoffLimit time.Duration
}

// NewStore returns a Store for GPUSimNode objects in namespace.
func NewStore(c dynamic.Interface, namespace string) *Store {
	return &Store{
		c: c.Resource(v1.GVR).Namespace(namespace), namespace: namespace,
		backoffInitial: watchBackoffInitial, backoffLimit: watchBackoffLimit,
	}
}

// Namespace returns the namespace the store operates in.
func (s *Store) Namespace() string { return s.namespace }

// Get returns the named GPUSimNode.
func (s *Store) Get(ctx context.Context, name string) (*v1.GPUSimNode, error) {
	u, err := s.c.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return v1.FromUnstructured(u)
}

// List returns all GPUSimNode objects in the namespace.
func (s *Store) List(ctx context.Context) ([]v1.GPUSimNode, error) {
	ul, err := s.c.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]v1.GPUSimNode, 0, len(ul.Items))
	for i := range ul.Items {
		n, err := v1.FromUnstructured(&ul.Items[i])
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, nil
}

// Ensure returns the GPUSimNode for nodeName, creating it if missing. When
// owner is set, the object is owned by it (so it is garbage-collected with
// the DaemonSet on uninstall); an existing object with a different controller
// owner is re-adopted.
func (s *Store) Ensure(ctx context.Context, nodeName string, owner *metav1.OwnerReference) (*v1.GPUSimNode, error) {
	n, err := s.Get(ctx, nodeName)
	switch {
	case apierrors.IsNotFound(err):
		n = &v1.GPUSimNode{ObjectMeta: metav1.ObjectMeta{
			Name: nodeName, Namespace: s.namespace,
			Labels: map[string]string{ManagedByLabel: managedBy},
		}}
		if owner != nil {
			n.OwnerReferences = []metav1.OwnerReference{*owner}
		}
		u, err := n.ToUnstructured()
		if err != nil {
			return nil, err
		}
		created, err := s.c.Create(ctx, u, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			return s.Ensure(ctx, nodeName, owner)
		}
		if apierrors.IsNotFound(err) {
			// Create can only be NotFound when the resource type is missing.
			return nil, fmt.Errorf("create %s %s: CRD %s.%s is not installed (helm installs crds/ only on first install; "+
				"run 'kubectl apply --server-side -f charts/gpu-lab-simulator/crds/' before upgrading): %w",
				v1.Kind, nodeName, v1.Resource, v1.Group, err)
		}
		if err != nil {
			return nil, fmt.Errorf("create %s %s: %w", v1.Kind, nodeName, err)
		}
		return v1.FromUnstructured(created)
	case err != nil:
		return nil, fmt.Errorf("get %s %s: %w", v1.Kind, nodeName, err)
	}
	if owner == nil || hasOwner(n.OwnerReferences, owner.UID) {
		return n, nil
	}
	return s.update(ctx, nodeName, func(n *v1.GPUSimNode) error {
		refs := []metav1.OwnerReference{*owner}
		for _, r := range n.OwnerReferences {
			if r.Controller == nil || !*r.Controller {
				refs = append(refs, r)
			}
		}
		n.OwnerReferences = refs
		return nil
	})
}

func hasOwner(refs []metav1.OwnerReference, uid types.UID) bool {
	for _, r := range refs {
		if r.UID == uid {
			return true
		}
	}
	return false
}

// MutateSpec applies fn to the latest spec and writes it back, retrying on
// conflicts (optimistic concurrency), so concurrent writers never lose changes.
func (s *Store) MutateSpec(ctx context.Context, name string, fn func(*v1.GPUSimNodeSpec) error) (*v1.GPUSimNode, error) {
	return s.update(ctx, name, func(n *v1.GPUSimNode) error { return fn(&n.Spec) })
}

func (s *Store) update(ctx context.Context, name string, fn func(*v1.GPUSimNode) error) (*v1.GPUSimNode, error) {
	var out *v1.GPUSimNode
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		n, err := s.Get(ctx, name)
		if err != nil {
			return err
		}
		if err := fn(n); err != nil {
			return err
		}
		u, err := n.ToUnstructured()
		if err != nil {
			return err
		}
		updated, err := s.c.Update(ctx, u, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
		out, err = v1.FromUnstructured(updated)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update %s %s: %w", v1.Kind, name, err)
	}
	return out, nil
}

// UpdateStatus writes n.Status onto the latest object through the status
// subresource, retrying on conflicts. n.Spec is ignored.
func (s *Store) UpdateStatus(ctx context.Context, n *v1.GPUSimNode) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest, err := s.Get(ctx, n.Name)
		if err != nil {
			return err
		}
		latest.Status = n.Status
		u, err := latest.ToUnstructured()
		if err != nil {
			return err
		}
		_, err = s.c.UpdateStatus(ctx, u, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("update status %s %s: %w", v1.Kind, n.Name, err)
	}
	return nil
}

// Watch emits the named object initially and after every change. It
// reconnects with backoff after errors and re-emits the current object after
// each reconnect. The channel closes when ctx ends. Deletions are not emitted;
// callers re-Ensure periodically. Status-only updates are skipped, see
// WatchStatus.
func (s *Store) Watch(ctx context.Context, name string) (<-chan *v1.GPUSimNode, error) {
	return s.watch(ctx, name, sameSpec)
}

// WatchStatus is Watch for readers of the observed state: it emits only when
// the status changed.
func (s *Store) WatchStatus(ctx context.Context, name string) (<-chan *v1.GPUSimNode, error) {
	return s.watch(ctx, name, sameStatus)
}

// sameFunc reports whether an update from last to n is irrelevant to the watcher.
type sameFunc func(last, n *v1.GPUSimNode) bool

func sameSpec(last, n *v1.GPUSimNode) bool {
	return last.Generation == n.Generation && reflect.DeepEqual(last.Spec, n.Spec)
}

func sameStatus(last, n *v1.GPUSimNode) bool { return reflect.DeepEqual(last.Status, n.Status) }

func (s *Store) watch(ctx context.Context, name string, same sameFunc) (<-chan *v1.GPUSimNode, error) {
	if name == "" {
		return nil, errors.New("watch: name is required")
	}
	ch := make(chan *v1.GPUSimNode)
	go func() {
		defer close(ch)
		backoff := s.backoffInitial
		for ctx.Err() == nil {
			if s.watchOnce(ctx, name, ch, same) {
				backoff = s.backoffInitial
			} else if ctx.Err() == nil {
				s.logger().Debug("watch reconnect", "name", name, "backoff", backoff.String())
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, s.backoffLimit)
		}
	}()
	return ch, nil
}

// watchOnce emits the current object, then streams changes until the watch
// ends. Updates for which same returns true are skipped. It reports whether the
// watch was healthy (see watchHealthyAfter); failures are logged.
func (s *Store) watchOnce(ctx context.Context, name string, ch chan<- *v1.GPUSimNode, same sameFunc) bool {
	log := s.logger()
	selector := fields.OneTermEqualSelector("metadata.name", name).String()
	// List instead of Get: only the collection's resourceVersion is a valid
	// start for a watch. That of an idle object gets "too old" after a while.
	ul, err := s.c.List(ctx, metav1.ListOptions{FieldSelector: selector})
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("list for watch failed", "name", name, "error", err.Error())
		}
		return false
	}
	var last *v1.GPUSimNode
	for i := range ul.Items {
		if ul.Items[i].GetName() != name { // the fake client ignores field selectors
			continue
		}
		var ok bool
		if last, ok = s.emit(ctx, ch, &ul.Items[i], nil, same); !ok {
			return true
		}
	}
	start := time.Now()
	w, err := s.c.Watch(ctx, metav1.ListOptions{FieldSelector: selector, ResourceVersion: ul.GetResourceVersion()})
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("watch failed", "name", name, "error", err.Error())
		}
		return false
	}
	defer w.Stop()
	events := 0
	for {
		select {
		case <-ctx.Done():
			return true
		case ev, ok := <-w.ResultChan():
			if !ok {
				return events > 0 || time.Since(start) >= watchHealthyAfter
			}
			if ev.Type == watch.Error {
				log.Warn("watch error event", "name", name, "error", apierrors.FromObject(ev.Object).Error())
				return false
			}
			events++
			obj, isU := ev.Object.(*unstructured.Unstructured)
			if !isU || obj.GetName() != name { // the fake client ignores field selectors
				continue
			}
			if ev.Type == watch.Added || ev.Type == watch.Modified {
				if last, ok = s.emit(ctx, ch, obj, last, same); !ok {
					return true
				}
			}
		}
	}
}

// emit sends the decoded object unless same(last, object) holds.
// It returns the object now considered last and false if ctx ended.
func (s *Store) emit(ctx context.Context, ch chan<- *v1.GPUSimNode, u *unstructured.Unstructured, last *v1.GPUSimNode, same sameFunc) (*v1.GPUSimNode, bool) {
	n, err := v1.FromUnstructured(u)
	if err != nil {
		return last, true // skip undecodable objects; schema validation should prevent them
	}
	if last != nil && same(last, n) {
		return last, true
	}
	select {
	case ch <- n:
		return n, true
	case <-ctx.Done():
		return last, false
	}
}

// OwnerFromPod returns the controller owner reference of the given pod (the
// DaemonSet for the device plugin).
func OwnerFromPod(ctx context.Context, c kubernetes.Interface, namespace, podName string) (*metav1.OwnerReference, error) {
	pod, err := c.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get own pod %s/%s: %w", namespace, podName, err)
	}
	if ref := metav1.GetControllerOf(pod); ref != nil {
		out := *ref
		// GC does not need it, and setting it requires update on
		// daemonsets/finalizers under OwnerReferencesPermissionEnforcement.
		out.BlockOwnerDeletion = nil
		return &out, nil
	}
	return nil, fmt.Errorf("pod %s/%s has no controller owner", namespace, podName)
}
