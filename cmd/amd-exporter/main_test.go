package main

import (
	"bytes"
	"context"
	"testing"
)

func TestExitCodes(t *testing.T) {
	t.Setenv("NODE_NAME", "")
	t.Setenv("POD_NAMESPACE", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"missing node", []string{"-namespace", "ns"}, 2},
		{"extra argument", []string{"-namespace", "ns", "-node-name", "n", "x"}, 2},
		{"unknown flag", []string{"-x"}, 2},
		{"not in a cluster", []string{"-namespace", "ns", "-node-name", "n"}, 1},
	} {
		var e bytes.Buffer
		if got := run(context.Background(), tc.args, &e); got != tc.want {
			t.Errorf("%s: exit %d, want %d (%s)", tc.name, got, tc.want, e.String())
		}
	}
}
