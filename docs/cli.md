# CLI reference: `gpu-sim` and `gpu-sim-smi`

Both tools only show and change **SIMULATED** GPUs. There is no driver, no CUDA
and no hardware. Both ship in the plugin image (`/gpu-sim`, `/gpu-sim-smi`) and
can be built locally with `make build` (`bin/`).

## `gpu-sim`

Uses your kubeconfig. Access is plain Kubernetes RBAC: the
`<release>-viewer` Role allows `list` and `status`, the `<release>-operator`
Role also allows `fault` and `load`. The chart creates both Roles without bindings; see
`examples/rbac/operator-binding.yaml`.

```
gpu-sim [global flags] list
gpu-sim [global flags] status NODE
gpu-sim [global flags] fault inject --node N --device ID --type unhealthy|overtemp|mempressure [--reason TEXT]
gpu-sim [global flags] fault inject --node N --type plugin-outage
gpu-sim [global flags] fault clear  --node N --device ID [--type T]
gpu-sim [global flags] fault clear  --node N --type plugin-outage
gpu-sim [global flags] fault clear  --node N --all
gpu-sim [global flags] load set   --node N (--device ID|--all) --profile training|inference|leak
gpu-sim [global flags] load clear --node N (--device ID|--all)
```

Global flags **precede the command**: `--kubeconfig PATH`, `--context NAME`,
`-n/--namespace NS` (default `gpu-lab-simulator`), `-o table|json`.

`fault` and `load` flags: `--wait` (default true) waits until the plugin has observed the
change (`status.observedGeneration >= generation`). `--timeout` (default 60s)
bounds that wait.

| Fault type | Device health | Shown values | Effect on scheduling |
|---|---|---|---|
| `unhealthy` | Unhealthy | – | the kubelet stops assigning the device |
| `overtemp` | Unhealthy | 95 °C | the kubelet stops assigning the device |
| `mempressure` | Healthy | 95 % memory used | none (shown only) |
| `plugin-outage` | – (whole node) | plugin state `Outage` | the plugin deregisters, allocatable becomes 0 |

Load needs `load.enabled=true` in the chart; `load set` refuses otherwise. A profile acts only
while a pod holds the device, and faults win over load:

| Profile | Shown values while a pod holds the GPU |
|---|---|
| `training` | about 97 % utilization, 80 % memory, a short dip every 2 minutes |
| `inference` | utilization as a wave between 15 and 75 %, 60 % memory |
| `leak` | memory grows from 20 to 99 % in 5 minutes |

Running pods are never evicted. Inject and clear are idempotent: repeating a
command changes nothing and still exits 0. A changed `--reason` is updated.

Exit codes: `0` success, `1` API or runtime error (unreachable, forbidden,
timeout), `2` usage or validation error (unknown device or node, bad type,
missing flag).

Table output always starts with
`# SIMULATED GPUs (gpu-lab-simulator), no real hardware`. `-o json` prints
the list rows or the full GPUSimNode object.

## `gpu-sim-smi`

A mock modelled on a small subset of `nvidia-smi`, for exercises that parse
its output. Run it inside a pod. It reads the GPUSimNode of `$NODE_NAME` from
`$GPU_SIM_NAMESPACE` (default `gpu-lab-simulator`) with the pod's
ServiceAccount (bind the viewer Role, see
`examples/workloads/gpu-sim-smi-pod.yaml`). If `SIM_GPU_IDS` is set (allocated
containers), it shows only those devices.

```
gpu-sim-smi                       table view (contains "SIMULATED GPU, no NVIDIA driver, no CUDA")
gpu-sim-smi -L | --list-gpus      GPU 0: NVIDIA H100 80GB HBM3 (UUID: GPU-…)
gpu-sim-smi --query-gpu=FIELDS [--format=csv[,noheader][,nounits]]
```

Supported `--query-gpu` fields: `index, uuid, name, memory.total,
memory.used, memory.free, temperature.gpu, power.draw, power.limit,
utilization.gpu, utilization.memory, clocks.sm, driver_version`. `driver_version` is always `SIMULATED`.
Units appear in the header (`memory.total [MiB]`) and the values (`81920 MiB`),
unless `nounits` is given. CSV is the only format. An unknown field exits 2
with `Field "<f>" is not a valid field to query.`

Example:
```
$ gpu-sim-smi --query-gpu=index,memory.used,temperature.gpu --format=csv,noheader,nounits
0, 0, 33
1, 77824, 95
```
Exit codes: `0`, `1` (missing `NODE_NAME`, API error), `2` (usage).
