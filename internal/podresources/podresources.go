// Package podresources asks the kubelet which pod holds which simulated GPU.
// It only reads: the kubelet's pod-resources API has no write operations.
package podresources

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	podresourcesv1 "k8s.io/kubelet/pkg/apis/podresources/v1"
)

// DefaultSocket is the kubelet's pod-resources socket.
const DefaultSocket = "/var/lib/kubelet/pod-resources/kubelet.sock"

const callTimeout = 5 * time.Second

// Client lists the devices of one extended resource.
type Client struct {
	conn     *grpc.ClientConn
	resource string
}

// New returns a client for the kubelet socket. It connects on first use.
func New(socket, resource string) (*Client, error) {
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("pod-resources client: %w", err)
	}
	return &Client{conn: conn, resource: resource}, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.conn.Close() }

// Assigned returns device ID -> "namespace/pod" for all devices in use.
func (c *Client) Assigned(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	resp, err := podresourcesv1.NewPodResourcesListerClient(c.conn).List(ctx, &podresourcesv1.ListPodResourcesRequest{})
	if err != nil {
		return nil, fmt.Errorf("list pod resources: %w", err)
	}
	out := map[string]string{}
	for _, p := range resp.GetPodResources() {
		for _, ct := range p.GetContainers() {
			for _, d := range ct.GetDevices() {
				if d.GetResourceName() != c.resource {
					continue
				}
				for _, id := range d.GetDeviceIds() {
					out[id] = p.GetNamespace() + "/" + p.GetName()
				}
			}
		}
	}
	return out, nil
}
