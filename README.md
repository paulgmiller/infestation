# Infestation

A kubernetes cluster that runs on any latency proximage (<30ms) compute using tailscale as the connective tissue.
Availability requires a surviving voting majority for every CockroachDB range;
two surviving machines alone do not guarantee it. Failure-domain placement and
safe database decommissioning remain outstanding work. [Locality](docs/locality.md)
records cloud placement and local host/site boundaries; labels alone do not
establish zonal failure survival.

Infestation provisions Flatcar VMs running host-level CockroachDB and K3s over
Tailscale. Nodes need outbound connectivity; cluster communication does not
require a shared underlay, public node addresses or an external ingress load
balancer. K3s uses its native Tailscale/Flannel integration, kube-proxy and CoreDNS.

QEMU and Azure are the current compute providers. The goal is to support any
compatible VM compute provider through Go libraries, with shared node
preparation and bootstrap. See [goals](docs/goals.md), [architecture](docs/architecture.md)
and the outstanding work in [TODO.md](TODO.md).
Related projects and architectural comparisons are in [prior art](docs/prior-art.md).

This is a prototype. The [mixed local/Azure test](docs/mixed-cluster.md) verified
three Ready nodes, three healthy database members and all six directed DNS/HTTP
checks after documented repairs. Unattended fresh bootstrap, replacement and
recovery still need verification. Test compute has been torn down; private local
state and reports remain preserved.

## Build and check

Requires Go 1.26.6 or newer. Install the CLI directly from GitHub:

```sh
go install github.com/paulgmiller/infestation/cmd/infestation@latest
```

Ensure your Go binary directory (`go env GOBIN`, or `$(go env GOPATH)/bin`
when unset) is on `PATH`. The optional connectivity checker installs separately:

```sh
go install github.com/paulgmiller/infestation/cmd/infestation-smoke@latest
```

To build and check a local checkout:

```sh
go build -o bin/infestation ./cmd/infestation
go build -o bin/infestation-smoke ./cmd/infestation-smoke
go build -o bin/infestation-e2e ./cmd/infestation-e2e
go test ./...
go vet ./...
./task.sh verify-go
bin/infestation --help
```

`./task.sh verify-go` runs the same formatting, vet, lint and unit-test checks as
the GitHub Actions PR workflow. Individual checks are `fmt-check`, `vet`, `lint`
and `test`. Lint installs a pinned golangci-lint release into ignored `bin/` on
first use and checks staticcheck, unused code and ineffective assignments.
The [workflow](.github/workflows/go.yml) provides separate `verify`, `vet`,
`format` and `lint` jobs, using the Go version in `go.mod`. It runs on
every PR, pushes to `master`/`main`, and merge queues. To enforce these checks
before merging, select all four job names as required status checks in the
repository's GitHub branch protection or ruleset after the workflow is pushed.

Builds and unit tests do not provision resources. The separate
`infestation-e2e run` CLI explicitly provisions a three-VM lifecycle scenario; see
[the E2E instructions](docs/vm-lifecycle-test.md). Running VM commands needs the
appropriate [QEMU/KVM packages and host access](docs/local-vm-prerequisites.md)
or Azure SDK credentials. Azure create requires `--subscription ID` or
`AZURE_SUBSCRIPTION_ID`; see [Azure authentication](docs/azure-vmss.md#authentication). Connectivity checks need
kubectl and a reachable cluster.

## Create nodes

Use `infestation vm create` for local QEMU and `infestation azure create` for
Azure. Both create CockroachDB and K3s servers by default. Add `--agent` to omit
the Kubernetes API server while keeping CockroachDB; agents cannot use `--init`.
First apply the one-time [tailnet policy setup](docs/tailnet-policy.md), then see
[independent enrollment](docs/friend-vm.md).

When `--tailnet-domain` is omitted, both providers discover it from the
workstation's running Tailscale client and print the selected domain before
preparing profiles. Supply the flag explicitly when Tailscale is unavailable or
when targeting a different tailnet. The enrollment key must belong to the target
tailnet; its contents are not used to infer the domain.

Pass `--standalone-kine` on each fresh API-server create or Proxmox export to
build Kine on the server. The generated profiles pin
[`paulgmiller/kine` at `a2c72ac`](https://github.com/paulgmiller/kine/commit/a2c72ac68324cbf7c8577f24928428076133f479).
K3s connects through a root-only Unix socket. Standalone Kine uses the mux
driver with the database name template `kubernetes_{database}`. The initializer
grants the Kine SQL role `CREATEDB` so it can create resource databases on first
use with its existing client certificate. The first build needs network access. Reboots reuse the
verified binary. The default uses K3s's embedded Kine. Workers skip the build.

[Three local VMs](docs/isolated-vm-cluster.md) and the
[mixed local/Azure runbook](docs/mixed-cluster.md) cover cluster creation. The CLI
records only that provider call’s nodes under `state/vms/<name>/nodes.json`.
Each call keeps its own private state; joining machines fetch credentials over
the tailnet rather than sharing a workstation directory. Keep generated state private.
[Local state](docs/local-state.md) lists its contents, secrets and lifecycle uses.

Helper source defaults to the published `master` branch. The creator resolves it
once to an immutable commit shared by every node in that call. Override with
`--helper-source-ref TAG-OR-COMMIT` when needed. Each Flatcar node builds the helper
in a pinned multiarchitecture Go container:

```sh
bin/infestation vm create --name lab --init --size 3 --state-dir state/vms \
  --tailnet-domain YOUR-TAILNET.ts.net \
  --tailscale-auth-key-file secrets/tsauth
```

Each command creates compute on one provider. For two local nodes and one
independently enrolled Azure node, use separate calls (which can run on different
workstations with different state directories):

```sh
bin/infestation vm create --name local --init --size 2 \
  --tailnet-domain YOUR-TAILNET.ts.net --tailscale-auth-key-file secrets/tsauth
bin/infestation azure create --name cloud --size 1 \
  --tailnet-domain YOUR-TAILNET.ts.net --tailscale-auth-key-file secrets/tsauth
```

For a manually managed Proxmox host, use `infestation proxmox export` to create
a VHD and private enrollment profile. See the [manual Proxmox setup](docs/friend-vm.md#proxmox);
this does not manage Proxmox lifecycle or generate helper scripts.

The public CLI has the same lifecycle verbs for both providers: `create`,
`start`, `stop`, `remove`, `status`, `wait` and `kubeconfig`. `vm status --netcheck`
includes guest network diagnostics. The separate `infestation-smoke` CLI runs
workload connectivity checks using Kubernetes credentials alone.
Use `infestation list` to show `NAME` and `STATE` for all nodes tracked by this
client, across local QEMU, SSH QEMU and Azure groups. Add `--state-dir DIR` for
a custom state root. States are `running`, `stopped` or `unknown`; failed lookups
return a nonzero exit after listing the remaining nodes.
Use `vm create --ssh user@host` to run QEMU on another Linux machine while
keeping CA/admin credentials on the workstation. Later lifecycle commands use
the saved SSH host automatically. See the [lifecycle test and SSH setup](docs/vm-lifecycle-test.md).
QEMU create enables [boot autostart](docs/autostart.md) under the compute-host
account by default; use `--autostart=false` to opt out. It warns when lingering
is disabled. Intentional stops remain stopped.

Every command has `--help`. Local VM control runs on its QEMU host; Azure control
requires saved provider state and Azure SDK credentials. See [where commands run](docs/local-state.md#where-lifecycle-commands-run).
For a joining QEMU server, `infestation reprovision-profile` prepares private
Ignition for a memory-only configuration reset; it does not apply or reboot it.
See the [immutable reset procedure and canary evidence](docs/cockroach-memory-rollout.md).
Use `infestation vm upgrade --name GROUP --instance INDEX` to apply the compiled
release to one joining QEMU server through a retained-state reset. See the
[one-instance upgrade procedure](docs/upgrading.md) for pins, recovery and limits.

Only one founding node gets initialization authority. It waits for two database
peers. Other groups only join. Azure defaults to `westus2` and `Standard_B2s`;
override `--region` and `--sku` directly. Azure creates one Uniform VM Scale Set
per call; `--size` sets its instance count (1–32), with manual upgrades. See
[Azure VMSS behavior](docs/azure-vmss.md). Creation returns after provisioning by default; `--wait` also needs
tailnet access from the workstation. The [three-VM lifecycle run](docs/vm-lifecycle-test.md) verified fresh independent
enrollment and one-node restart, with quota-related failures during final local
shutdown. See [bootstrap](docs/bootstrap.md).

The renderer resolves a tag before provisioning. Credentials stay outside the
source/build container. Native arm64 execution remains unverified.

## Access and verification

```sh
bin/infestation vm kubeconfig --name lab --state-dir state/vms
export KUBECONFIG="$PWD/state/vms/lab/kubeconfig"
kubectl get nodes
bin/infestation-smoke --kubeconfig "$KUBECONFIG" \
  --out-dir smoke-results --tailnet-latency
```

The checker discovers all nodes through Kubernetes and tests every directed pair.
No provider inventory, local VM state or Azure login is needed. Optional host
Tailscale measurements use privileged Jobs; the caller needs the corresponding
Kubernetes permissions. It changes the test cluster and retains pods/services for
inspection. See [smoke checks](docs/smoke.md). See the
runbooks for route approvals, API Service setup and Tailscale SSH policy.

The tailnet is the administrator trust boundary. Routine SSH uses `core` with
sudo. Each API node publishes a root-only kubeconfig with Kubernetes CA/client
credentials and the shared API endpoint; normal TLS validation remains enabled.
See [bootstrap](docs/bootstrap.md) and [networking](docs/networking-plan.md).

## Repository layout

```text
cmd/                       CLI and node-helper entry points
internal/cluster/          inventory and validation
internal/pki/              certificates and token preparation
internal/ignition/         first-boot files and systemd configuration
internal/nodebootstrap/    node-local SQL setup and readiness
internal/tailnet/          host enrollment and runtime address configuration
internal/vm/               QEMU lifecycle and typed Azure SDK provider
internal/smoke/            workload connectivity and host latency checks
```

Never overwrite an existing CA/token or replace disks as a generic retry.
Infrastructure changes must preserve resource ownership and saved provider identity.
