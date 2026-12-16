# Contributing

1. Read the README and the ADRs in `docs/adr/`.
2. Keep changes small; add tests with every change.
3. Run `make ci` (gofmt, vet, golangci-lint, race tests, build, Helm tests,
   shellcheck, govulncheck) before opening a pull request.
4. Never claim real GPU/CUDA behaviour; label simulated values as simulated.
5. Cluster E2E runs only against an explicitly approved test cluster through
   the guarded `make` targets.
