// Command gpu-sim-amd-exporter serves the SIMULATED device state of this node
// under the metric names of AMD's Device Metrics Exporter (ADR 0011). There is
// no driver, ROCm or hardware.
//
// Exit codes: 0 ok, 1 runtime error, 2 usage error.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/itdrills/gpu-lab-simulator/internal/amdexporter"
	"github.com/itdrills/gpu-lab-simulator/internal/state"
)

// version is set at build time via -ldflags.
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("gpu-sim-amd-exporter", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", fmt.Sprintf(":%d", amdexporter.DefaultPort), "listen address")
	node := fs.String("node-name", os.Getenv("NODE_NAME"), "node to follow (default $NODE_NAME)")
	namespace := fs.String("namespace", os.Getenv("POD_NAMESPACE"), "namespace of the GPUSimNode objects (default $POD_NAMESPACE)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *node == "" || *namespace == "" {
		_, _ = fmt.Fprintln(stderr, "-node-name and -namespace are required; no further arguments")
		return 2
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil)).With("component", "amd-exporter", "node", *node)
	if err := serve(ctx, *listen, *node, *namespace, log); err != nil {
		log.Error("stopped with error", "error", err.Error())
		return 1
	}
	return 0
}

func serve(ctx context.Context, listen, node, namespace string, log *slog.Logger) error {
	rc, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("in-cluster config: %w", err)
	}
	c, err := dynamic.NewForConfig(rc)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}
	store := state.NewStore(c, namespace)
	store.Log = log
	events, err := store.WatchStatus(ctx, node)
	if err != nil {
		return err
	}
	e := amdexporter.New(node)
	go e.Follow(ctx, events)

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", e)
	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("serving SIMULATED AMD metrics", "version", version, "listen", listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
