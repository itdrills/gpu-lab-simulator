package podresources

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	podresourcesv1 "k8s.io/kubelet/pkg/apis/podresources/v1"
)

type kubelet struct {
	podresourcesv1.UnimplementedPodResourcesListerServer
}

func (kubelet) List(context.Context, *podresourcesv1.ListPodResourcesRequest) (*podresourcesv1.ListPodResourcesResponse, error) {
	dev := func(res string, ids ...string) *podresourcesv1.ContainerDevices {
		return &podresourcesv1.ContainerDevices{ResourceName: res, DeviceIds: ids}
	}
	pod := func(name string, d ...*podresourcesv1.ContainerDevices) *podresourcesv1.PodResources {
		return &podresourcesv1.PodResources{Namespace: "ns", Name: name,
			Containers: []*podresourcesv1.ContainerResources{{Name: "c", Devices: d}}}
	}
	return &podresourcesv1.ListPodResourcesResponse{PodResources: []*podresourcesv1.PodResources{
		pod("a", dev("sim/gpu", "g0", "g1"), dev("other/nic", "n0")), pod("cpu-only"), pod("b", dev("sim/gpu", "g3")),
	}}, nil
}

func TestAssigned(t *testing.T) {
	dir, err := os.MkdirTemp("", "pr") // t.TempDir() is too long for a socket path on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "k.sock")
	c, err := New(sock, "sim/gpu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Assigned(context.Background()); err == nil {
		t.Error("no error without a kubelet")
	}

	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	podresourcesv1.RegisterPodResourcesListerServer(srv, kubelet{})
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	c2, err := New(sock, "sim/gpu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c2.Close() })
	got, err := c2.Assigned(context.Background())
	want := map[string]string{"g0": "ns/a", "g1": "ns/a", "g3": "ns/b"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v; want %v", got, err, want)
	}
}
