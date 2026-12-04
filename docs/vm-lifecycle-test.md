# VM lifecycle end-to-end test

`infestation-e2e run` exercises the public CLI with exactly three servers.
Only the first local QEMU server receives `--init`. All servers host CockroachDB.

| Options | Placement | Restart target |
| --- | --- | --- |
| Default | Three local QEMU VMs | Local instance 2 |
| `--ssh HOST` | Two local QEMU VMs and one SSH-backed QEMU VM | Remote instance 0 |
| `--azure` | Two local QEMU VMs and one Azure VM | Single-instance Azure scale set |
| `--ssh HOST --azure` | One local QEMU VM, one SSH-backed QEMU VM, and one Azure VM | Single-instance Azure scale set |

It waits for three voting replicas and no learners on every range, including
system and Kine ranges. It stops only the third VM, checks that the two survivors continue serving SQL
and Kubernetes/Kine operations for a minute, then starts the same VM and verifies
recovery. It checks persisted SQL and ConfigMap data, Cockroach node/store IDs and
the restarted node's stable Tailscale ID/DNS name. Three nodes permit a surviving
majority for three-voter ranges; the actual read/write probes are required evidence
that the cluster continues serving.

This test is opt-in. The lifecycle assertions passed on 2026-11-16 UTC using
two VMs on millerbee and one SSH-backed VM on millerbase. Final shutdown exposed
a temporary-storage quota failure; see the run record below. Unit tests use
mocked SSH and temporary state and remain separate evidence.

## Prerequisites

Use a dedicated test tailnet with no existing Infestation cluster: there is one
cluster per tailnet, and the test creates a new database. Existing VM resources
are never selected by name for testing. Complete the
[tailnet policy setup](tailnet-policy.md), including enrollment, pod-route and
API Service approvals and Tailscale SSH access as `core`.

The test workstation needs Linux x86-64, QEMU/KVM access, sufficient memory for
three 3072 MiB VMs, outbound connectivity, Tailscale and kubectl. SQL probes use
the E2E binary's Go PostgreSQL client with the workstation's existing admin leaf
certificates. Each optional remote placement reduces the workstation's memory
requirement by one VM. Azure mode requires credentials and a subscription.
See [Azure authentication](azure-vmss.md#authentication).
Supply a reusable preauthorized `tag:roach` enrollment key through a private file
or `TAILSCALE_AUTH_KEY`; do not put key contents in command arguments or commit them.

The runner resolves one shared helper commit and prepares the local Flatcar base
once before launching concurrent creates. Each local VM reuses that prepared
base; the remote group uses its own host's image cache. Cleanup waits for all
creates to return, including on failure, before stopping any attempted group.

The E2E is a separate CLI, so ordinary `go test ./...` never runs this lifecycle
scenario. Running `run` explicitly provisions and initializes a fresh cluster;
invoking the CLI without a subcommand prints help.

From the repository root:

```sh
go run ./cmd/infestation-e2e run \
  --tailnet-domain quoll-duck.ts.net \
  --tailscale-auth-key-file secrets/auth
```

Or build it first:

```sh
go build -o bin/infestation-e2e ./cmd/infestation-e2e
bin/infestation-e2e run --help
```

Add `--ssh millerbase` for a second QEMU host, `--azure` for an Azure VM,
or both for one server on each. The CLI prints progress and returns zero only
when the lifecycle assertions and final shutdown succeed. Interruption or a
failure still attempts shutdown using an independent cleanup deadline.

Options:

- `--tailnet-domain`: dedicated test tailnet; required.
- `--tailscale-auth-key-file`: private enrollment key file; otherwise use
  `TAILSCALE_AUTH_KEY`. Key contents are never command-line arguments.
- `--name`: unique group prefix; generated when omitted.
- `--state-dir`: new private test directory that must not exist; otherwise a
  fresh directory is created in `/tmp`.
- `--timeout`: lifecycle deadline, default 75 minutes; final cleanup has an
  additional eight-minute deadline.
- `--preserve`: retain test VMs, disks and downloaded images after shutdown,
  on success, failure or cancellation. By default test disks are deleted.
- `--accel`: `kvm` (default) or `tcg` (slow).
- `--base-image`: trusted local standalone Flatcar qcow2 base; otherwise download
  the pinned image.
- `--helper-source-ref`: published branch/tag/commit, default `master`.
- `--ssh`: SSH alias or `user@host` for one QEMU VM.
- `--ssh-state-dir`: absolute private remote state root.
- `--ssh-base-image`: trusted base-image path on that remote host; otherwise the
  remote host downloads the pinned image.
- `--azure`: create one Azure VM in a dedicated scale set.
- `--azure-subscription`: subscription for Azure mode, defaulting to
  `AZURE_SUBSCRIPTION_ID`.
- `--azure-region` and `--azure-sku`: override the Azure provider defaults.


The test logs its private workstation state directory and attempts graceful shutdown
of every test group on success, failure or cancellation, with a bounded cleanup
deadline. By default it removes owned test VMs and permanently deletes their
disk overlays after the group's graceful shutdown succeeds, including on the
SSH host. In Azure, cleanup stops the owned scale set and removes the owned test
resource group, including compute, disks and network resources, after stop
succeeds. Failed shutdowns, including incomplete Azure provisions whose power
state cannot be confirmed, retain resources and private state for diagnosis.
Removal explicitly abandons the test database. Run-local downloaded test
images are deleted only when all VM removals succeed. Shared host image caches,
supplied base images, logs, credentials and ownership records remain.
Use `--preserve` to retain VMs, disks and downloaded images after shutdown. Cleanup
failures fail the test and leave state for diagnosis. Inspect any cleanup failure
before assuming all test VMs are stopped or removed. This lifecycle only provisions through
the explicit CLI `run` subcommand.

## Remote QEMU creation

Install the same Infestation revision on both machines. The remote account must
find `infestation` on its noninteractive SSH PATH or at `~/go/bin/infestation`,
and have QEMU/KVM access. Use an
SSH config alias for custom ports, identity files or proxy configuration. SSH uses
batch mode and normal host-key verification; establish authentication beforehand.

```sh
infestation vm create --name friend --ssh alice@compute-host \
  --ssh-state-dir /home/alice/inf-vms \
  --tailnet-domain YOUR-TAILNET.ts.net \
  --tailscale-auth-key-file secrets/tsauth
infestation vm status --name friend
infestation vm stop --name friend --allow-outage
infestation vm start --name friend --wait 15m
```

`--state-dir` remains the workstation ownership/credential directory. The remote
state root defaults to the SSH user's Infestation data directory. `--base-image`
is interpreted on the compute host. The remote host's hashed machine identity
supplies the default locality host label. Remote creation can also use `--init`;
CA signing and long-lived administrator credentials remain on the workstation.
Only rendered node profiles and inventory are sent through SSH stdin. The
separate one-hour SQL bootstrap credential is included only for the selected
initializer, following the ordinary bootstrap exception.

Subsequent start, stop, status, netcheck and remove operations automatically use
the SSH host and a saved ownership token. Keep both workstation ownership state
and remote VM state. A failed create retains routing/state and cannot be retried
as a replacement create over the same directory. Wait and kubeconfig retrieval
use workstation tailnet access. Removal retains its existing database safety
checks and disk-retention defaults.

Ordinary `vm stop` drains CockroachDB before requesting graceful guest shutdown.
`--allow-outage` allows power-off after an unconfirmed drain, for example during
cleanup of an incomplete test cluster. QEMU verifies the monitor identity and
waits up to two minutes for exit. See [temporary stops](removal.md#temporary-stops).

The SQL identity probe opts its session into CockroachDB's internal tables;
these are version-specific diagnostic interfaces. See
[CockroachDB v26.2 internal tables](https://www.cockroachlabs.com/docs/v26.2/crdb-internal), [v26.2.7 internal-table test schemas](https://github.com/cockroachdb/cockroach/blob/v26.2.7/pkg/sql/logictest/testdata/logic_test/crdb_internal),
and the [Go SQL client API](https://pkg.go.dev/github.com/jackc/pgx/v5/pgconn).

## Shut down all local groups

```sh
infestation vm stop --all --allow-outage
# For groups created under a custom state root:
infestation vm stop --all --allow-outage --state-dir state/vms
```

This discovers all named local groups and standalone VMs immediately under the
selected state root. It skips SSH-backed groups, Azure groups and directory
symlinks. It does not search other users' state or arbitrary custom directories;
repeat with each state root when needed. It validates saved machine identities
before requesting shutdown, attempts every selected VM even if one fails, and
reports failures. Shutdown retains disks and private state and never forces off
an unresponsive guest. No shutdown command is run by ordinary unit tests.

## Live run: 2026-11-16 UTC

The run used KVM, cached Flatcar 4757.2.2 images, CockroachDB v26.2.7 and
`quoll-duck.ts.net`. Old Infestation VMs on millerbee and millerbase were stopped
before provisioning. No old VM disks or credentials were deleted.

`TestLiveVMLifecycle` passed its assertions in 262.92 seconds. The three servers
were `life-1794813204s-0` and `life-1794813204p-0` on millerbee, and
`life-1794813204j-0` on millerbase through SSH. The test verified three voting
replicas per range, surviving SQL and Kine writes during the remote node's
outage, its subsequent restart, persisted data and unchanged Cockroach node/store
and Tailscale identities. K3s writes used a ConfigMap: create before the outage,
patch through a surviving API server during it, and read the patched value
through the restarted server's API afterward.

This invocation was compiled before automatic shutdown cleanup was added, so
final shutdown ran separately. Millerbase shut down cleanly. On millerbee, growing
local disks exhausted the user's `/tmp` quota after the lifecycle assertions
passed. Both local guests logged disk-write errors and became unreachable over
SSH. Graceful shutdown timed out; verified QMP identity/process checks preceded
forced power-off of only those two test VMs. Their filesystems may need recovery.
Zero QEMU processes remained on either host after cleanup. This is a passing
lifecycle probe with a failed graceful final cleanup, not evidence of a clean
end-to-end shutdown on millerbee under storage exhaustion.

The retained workstation state was moved to ignored
`state/e2e-3014792880/`, freeing roughly 8 GB in `/tmp`. Each copied disk was
verified with `qemu-img compare` before its temporary source was removed. The
private test output is `state/e2e-3014792880/run.log`. Millerbase retains its
joining VM under `~/.local/share/infestation/vms/life-1794813204j/`. CA/admin
credentials remain on millerbee. The test continues to default to `/tmp`, per
the operator's preference; clear sufficient scratch space before provisioning.
The current CLI attempts bounded graceful shutdown on both pass and failure,
reports cleanup errors and retains disks and state for any group whose shutdown
fails. Use `--preserve` to retain disks for all groups.

The recorded live run used the environment-gated Go test and external SQL CLI.
Local tests of the standalone CLI cover all four placements, provider-specific
arguments, and cleanup after concurrent partial failures. PostgreSQL/TLS mock
tests cover client certificate authentication, verified server TLS,
multi-statement results and sanitization of SQL failures. A live run of the
standalone CLI with Azure remains outstanding.

## Speed considerations

With multiple compute placements, concurrent creates overlap group preparation
and guest boot. A single-host run uses one `--size 3` group. The E2E uses
per-instance QEMU start/stop or whole-group Azure start/stop against its
single-instance test scale set.

Use `--base-image` and `--ssh-base-image` to reuse trusted pinned Flatcar images.
Without a local override the runner prepares its shared local image once in the
normal persistent image cache, rather than downloading/extracting independently
for each group. A helper branch is resolved once to the same immutable commit
for all three nodes.

Further improvements to evaluate:

- Cache the pinned guest builder image and Go build/module inputs, while retaining
  a separate fresh-bootstrap scenario. Guest helper compilation currently occurs
  in every new VM with a fresh container build environment.
- Replace fixed 5–15 second readiness polls with prompt bounded retries; report
  enrollment/bootstrap failures early rather than waiting for readiness timeout.
- Reuse per-node SQL connections and a Kubernetes client instead of repeated TLS
  connections and kubectl subprocesses, with reconnect after the stopped node
  returns.
- Offer an explicitly shorter outage duration for quick iteration, retaining the
  current one-minute survivor check as the default reliability scenario.

## Stage timing

The runner uses `log/slog` text records on the normal progress output. Each stage
emits a `status=started` record followed by a completion record with `duration`
and `status=success`, `failed` or `canceled`. Per-group records include `group`,
`provider`, `size` and whether the create is remote; selected-instance operations identify
the group and instance. Logs omit raw error details and credential contents.

Stages cover helper revision resolution, shared local image preparation, overall
and per-group create, initial readiness, SQL probe setup, health and replication
checks, selected-instance stop, the survivor outage, restart, recovery verification
and overall/per-group final shutdown. The outer `run` duration includes cleanup;
a shutdown failure makes the final result fail. `wait_initial_cluster` includes
remaining guest helper builds, enrollment and bootstrap, rather than measuring
helper compilation alone. Cached/prebuilt guest helpers remain TODO work.

## Per-instance QEMU lifecycle

```sh
infestation vm stop --name lab --instance 2
infestation vm start --name lab --instance 2 --wait 15m
```

`--instance` is a zero-based index in the group's saved inventory. Omitting it
operates the whole group. It works for local and SSH-backed QEMU groups; the
workstation and remote compute host need matching CLI revisions. It cannot be
combined with host-wide `--all` or removal. Start's `--wait` still checks
readiness of the group's saved nodes. Azure exposes whole-group selection.
