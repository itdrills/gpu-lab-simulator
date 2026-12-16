package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"k8s.io/client-go/dynamic"
)

func TestExitCodes(t *testing.T) {
	t.Setenv("NODE_NAME", "")
	t.Setenv("POD_NAMESPACE", "")
	old := newClient
	t.Cleanup(func() { newClient = old })
	newClient = func() (dynamic.Interface, error) { return nil, errors.New("no cluster") }

	full := []string{"run", "-dir", t.TempDir(), "-node-name", "n", "-namespace", "ns"}
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"no command", nil, 2},
		{"unknown command", []string{"serve"}, 2},
		{"version", []string{"version"}, 0},
		{"missing node", []string{"run", "-dir", "/x", "-namespace", "ns"}, 2},
		{"extra argument", append(append([]string{}, full...), "x"), 2},
		{"missing inventory", append(append([]string{}, full...), "-config", "/does/not/exist"), 1},
		{"no API client", append(append([]string{}, full...), "-config", "../../config/examples/h100-8x.yaml"), 1},
	} {
		var out, errOut bytes.Buffer
		if got := run(context.Background(), tc.args, &out, &errOut); got != tc.want {
			t.Errorf("%s: exit %d, want %d (%s)", tc.name, got, tc.want, errOut.String())
		}
	}
}
