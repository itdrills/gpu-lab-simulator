// Command gpu-sim inspects and controls SIMULATED GPUs (gpu-lab-simulator).
// It reads and writes GPUSimNode objects through the Kubernetes API using
// your kubeconfig; access is governed by Kubernetes RBAC and audit.
//
// Usage:
//
//	gpu-sim [global flags] list
//	gpu-sim [global flags] status NODE
//	gpu-sim [global flags] fault inject --node N --device ID --type unhealthy|overtemp|mempressure [--reason R]
//	gpu-sim [global flags] fault inject --node N --type plugin-outage
//	gpu-sim [global flags] fault clear --node N (--device ID [--type T] | --type plugin-outage | --all)
//	gpu-sim [global flags] load set --node N (--device ID | --all) --profile training|inference|leak
//	gpu-sim [global flags] load clear --node N (--device ID | --all)
//
// Global flags: --kubeconfig, --context, -n/--namespace, -o table|json.
// Exit codes: 0 ok, 1 API/runtime error, 2 usage/validation error.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

// banner is the first line of every table output.
const banner = "# SIMULATED GPUs (gpu-lab-simulator), no real hardware"

// Exit codes.
const (
	exitOK      = 0
	exitRuntime = 1
	exitUsage   = 2
)

// usageError marks errors that map to exit code 2.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return usageError{fmt.Sprintf(format, a...)} }

type globals struct {
	kubeconfig string
	context    string
	namespace  string
	output     string
	stdout     io.Writer
}

// newStore builds the GPUSimNode store from the kubeconfig (replaced in tests).
var newStore = func(g globals) (*state.Store, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if g.kubeconfig != "" {
		rules.ExplicitPath = g.kubeconfig
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules,
		&clientcmd.ConfigOverrides{CurrentContext: g.context}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	c, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create client: %w", err)
	}
	return state.NewStore(c, g.namespace), nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	g := globals{stdout: stdout}
	fs := flag.NewFlagSet("gpu-sim", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&g.kubeconfig, "kubeconfig", "", "path to the kubeconfig (default: $KUBECONFIG or ~/.kube/config)")
	fs.StringVar(&g.context, "context", "", "kubeconfig context")
	fs.StringVar(&g.namespace, "namespace", "gpu-lab-simulator", "namespace of the GPUSimNode objects")
	fs.StringVar(&g.namespace, "n", "gpu-lab-simulator", "shorthand for --namespace")
	fs.StringVar(&g.output, "o", "table", "output format: table or json")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if g.output != "table" && g.output != "json" {
		_, _ = fmt.Fprintf(stderr, "invalid -o %q (want table or json)\n", g.output)
		return exitUsage
	}
	rest := fs.Args()
	if len(rest) == 0 {
		_, _ = fmt.Fprintln(stderr, "missing command (want list, status, fault, load)")
		return exitUsage
	}

	var err error
	switch rest[0] {
	case "list":
		err = cmdList(g, rest[1:])
	case "status":
		err = cmdStatus(g, rest[1:])
	case "fault":
		err = cmdFault(g, rest[1:], stderr)
	case "load":
		err = cmdLoad(g, rest[1:], stderr)
	default:
		err = usagef("unknown command %q (want list, status, fault, load)", rest[0])
	}
	if err == nil {
		return exitOK
	}
	_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
	var ue usageError
	if errors.As(err, &ue) {
		return exitUsage
	}
	return exitRuntime
}
