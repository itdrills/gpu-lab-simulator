package state

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	v1 "github.com/itdrills/gpu-lab-simulator/api/v1alpha1"
)

const ns = "gpu-lab-simulator"

func newFake() *dynfake.FakeDynamicClient {
	return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{v1.GVR: v1.ListKind})
}

func countVerb(c *dynfake.FakeDynamicClient, verb string) int {
	n := 0
	for _, a := range c.Actions() {
		if a.GetVerb() == verb && a.GetResource() == v1.GVR {
			n++
		}
	}
	return n
}

var owner = &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "gpu-sim-device-plugin", UID: "ds-uid-1", Controller: ptr(true)}

func ptr[T any](v T) *T { return &v }

func TestEnsureCreatesOnce(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx := context.Background()
	n, err := s.Ensure(ctx, node, owner)
	if err != nil {
		t.Fatal(err)
	}
	if n.Name != node || n.Namespace != ns || n.Labels["app.kubernetes.io/managed-by"] != "gpu-lab-simulator" {
		t.Fatalf("created %+v", n.ObjectMeta)
	}
	if _, err := s.Ensure(ctx, node, owner); err != nil {
		t.Fatal(err)
	}
	if got := countVerb(c, "create"); got != 1 {
		t.Fatalf("creates = %d, want 1", got)
	}
}

func TestEnsureSetsOwnerReference(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx := context.Background()
	n, err := s.Ensure(ctx, node, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.OwnerReferences) != 1 || n.OwnerReferences[0].UID != "ds-uid-1" {
		t.Fatalf("owner refs = %+v", n.OwnerReferences)
	}
	// An orphaned object (e.g. created before reinstall) is re-adopted by the new owner.
	other := &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "gpu-sim-device-plugin", UID: "ds-uid-2", Controller: ptr(true)}
	n, err = s.Ensure(ctx, node, other)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, node)
	if len(got.OwnerReferences) != 1 || got.OwnerReferences[0].UID != "ds-uid-2" {
		t.Fatalf("owner after re-adoption = %+v (returned %+v)", got.OwnerReferences, n.OwnerReferences)
	}
}

func TestUpdateStatusKeepsSpec(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx := context.Background()
	if _, err := s.Ensure(ctx, node, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MutateSpec(ctx, node, func(sp *v1.GPUSimNodeSpec) error {
		sp.Faults = []v1.Fault{{Device: "sim-h100-1", Type: v1.FaultUnhealthy}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	n, _ := s.Get(ctx, node)
	n.Spec = v1.GPUSimNodeSpec{} // a stale spec in the caller's copy must not be written back
	n.Status.PluginState = v1.PluginServing
	if err := s.UpdateStatus(ctx, n); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, node)
	if got.Status.PluginState != v1.PluginServing || len(got.Spec.Faults) != 1 {
		t.Fatalf("got spec=%+v status=%+v", got.Spec, got.Status)
	}
}

func TestMutateSpecRetriesOnConflict(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx := context.Background()
	if _, err := s.Ensure(ctx, node, nil); err != nil {
		t.Fatal(err)
	}
	conflicts := 1
	c.PrependReactor("update", v1.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts > 0 {
			conflicts--
			return true, nil, apierrors.NewConflict(v1.GVR.GroupResource(), node, nil)
		}
		return false, nil, nil
	})
	calls := 0
	got, err := s.MutateSpec(ctx, node, func(sp *v1.GPUSimNodeSpec) error {
		calls++
		sp.PluginOutage = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !got.Spec.PluginOutage {
		t.Fatalf("calls=%d spec=%+v", calls, got.Spec)
	}
}

func TestWatchEmitsInitialAndChanges(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := s.Ensure(ctx, node, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ensure(ctx, "other-node", nil); err != nil {
		t.Fatal(err)
	}
	ch, err := s.Watch(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	first := recv(t, ch)
	if first.Name != node {
		t.Fatalf("initial = %s", first.Name)
	}
	if _, err := s.MutateSpec(ctx, "other-node", func(sp *v1.GPUSimNodeSpec) error { sp.PluginOutage = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MutateSpec(ctx, node, func(sp *v1.GPUSimNodeSpec) error {
		sp.Faults = []v1.Fault{{Device: "sim-h100-0", Type: v1.FaultOverTemperature}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	next := recv(t, ch)
	if next.Name != node || len(next.Spec.Faults) != 1 {
		t.Fatalf("change = %s %+v (other node's events must be filtered)", next.Name, next.Spec)
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			// drain at most one buffered event, then it must close
			if _, ok := <-ch; ok {
				t.Fatal("channel not closed after cancel")
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("channel not closed after cancel")
	}
}

func TestOwnerFromPod(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: ns, OwnerReferences: []metav1.OwnerReference{
		{APIVersion: "v1", Kind: "Node", Name: "x", UID: "n"},
		*owner,
	}}}
	got, err := OwnerFromPod(context.Background(), kfake.NewClientset(pod), ns, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if got.UID != "ds-uid-1" || got.Kind != "DaemonSet" {
		t.Fatalf("owner = %+v", got)
	}
	orphan := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p2", Namespace: ns}}
	if _, err := OwnerFromPod(context.Background(), kfake.NewClientset(orphan), ns, "p2"); err == nil {
		t.Fatal("pod without controller owner must be an error")
	}
}

func recv(t *testing.T, ch <-chan *v1.GPUSimNode) *v1.GPUSimNode {
	t.Helper()
	select {
	case n, ok := <-ch:
		if !ok {
			t.Fatal("watch channel closed")
		}
		return n
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return nil
}

func TestWatchSkipsStatusOnlyUpdates(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := s.Ensure(ctx, node, nil)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := s.Watch(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	recv(t, ch)
	n.Status.PluginState = v1.PluginServing
	if err := s.UpdateStatus(ctx, n); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		t.Fatalf("status-only update must not be emitted, got %+v", got.Status)
	case <-time.After(300 * time.Millisecond):
	}
}

// The DCGM bridge translates status, so it needs the updates Watch skips.
func TestWatchStatusEmitsStatusOnlyUpdates(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := s.Ensure(ctx, node, nil)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := s.WatchStatus(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	recv(t, ch)
	n.Status.PluginState = v1.PluginServing
	if err := s.UpdateStatus(ctx, n); err != nil {
		t.Fatal(err)
	}
	if got := recv(t, ch); got.Status.PluginState != v1.PluginServing {
		t.Fatalf("status = %+v", got.Status)
	}
}

// The API server rejects a watch from the object's own resourceVersion with
// "too old resource version" once the object has been idle for a while. The
// watch must start from the collection's resourceVersion instead.
func TestWatchStartsAtCollectionResourceVersion(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := s.Ensure(ctx, node, nil)
	if err != nil {
		t.Fatal(err)
	}
	n.ResourceVersion = "5" // idle object
	item, err := n.ToUnstructured()
	if err != nil {
		t.Fatal(err)
	}
	c.PrependReactor("list", v1.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		l := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*item}}
		l.SetAPIVersion(v1.GroupVersion)
		l.SetKind(v1.ListKind)
		l.SetResourceVersion("900")
		return true, l, nil
	})
	got := make(chan string, 1)
	c.PrependWatchReactor(v1.Resource, func(a k8stesting.Action) (bool, watch.Interface, error) {
		select {
		case got <- a.(k8stesting.WatchActionImpl).WatchRestrictions.ResourceVersion:
		default:
		}
		return true, watch.NewFake(), nil
	})
	ch, err := s.Watch(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	recv(t, ch)
	select {
	case rv := <-got:
		if rv != "900" {
			t.Fatalf("watch started at resourceVersion %q, want the collection's 900", rv)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no watch started")
	}
}

// Review I-1: helm does not install CRDs on upgrade; the error must say so.
func TestEnsureReportsMissingCRD(t *testing.T) {
	c := newFake()
	notFound := func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(v1.GVR.GroupResource(), "")
	}
	c.PrependReactor("get", v1.Resource, notFound)
	c.PrependReactor("create", v1.Resource, notFound)
	_, err := NewStore(c, ns).Ensure(context.Background(), node, nil)
	if err == nil || !strings.Contains(err.Error(), "CRD gpusimnodes.simulator.itdrills.com is not installed") {
		t.Fatalf("err = %v", err)
	}
}

// Review M-5: blockOwnerDeletion needs extra RBAC under
// OwnerReferencesPermissionEnforcement and is not needed for GC.
func TestOwnerFromPodClearsBlockOwnerDeletion(t *testing.T) {
	ref := *owner
	ref.BlockOwnerDeletion = ptr(true)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: ns, OwnerReferences: []metav1.OwnerReference{ref}}}
	got, err := OwnerFromPod(context.Background(), kfake.NewClientset(pod), ns, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if got.BlockOwnerDeletion != nil {
		t.Fatalf("BlockOwnerDeletion = %v, want unset", *got.BlockOwnerDeletion)
	}
}

// Review I-3: a failing watch must back off (not reset to the initial delay)
// and be logged.
func TestWatchBackoffGrowsWhenWatchFails(t *testing.T) {
	c := newFake()
	s := NewStore(c, ns)
	s.backoffInitial, s.backoffLimit = 10*time.Millisecond, time.Second
	var logs bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&logs, nil))
	if _, err := s.Ensure(context.Background(), node, nil); err != nil {
		t.Fatal(err)
	}
	c.PrependWatchReactor(v1.Resource, func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, nil, apierrors.NewForbidden(v1.GVR.GroupResource(), "", errors.New("no watch verb"))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	ch, err := s.Watch(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	for range ch { //nolint:revive // drain until ctx ends
	}
	// 10+20+40+80+160 ms: at most ~6 attempts; a reset backoff gives ~40.
	if gets := countVerb(c, "get") - 1; gets > 8 {
		t.Fatalf("watch attempts in 400ms = %d, backoff does not grow", gets)
	}
	if !strings.Contains(logs.String(), "no watch verb") {
		t.Fatalf("watch failure not logged: %q", logs.String())
	}
}
