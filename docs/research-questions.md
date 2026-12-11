# Open design questions

Use [TODO.md](../TODO.md) for priorities. These questions elaborate unresolved
choices within [the project goals](goals.md).

## VM compute provider boundary

What is the smallest common Go provider contract for VM, disk, Ignition delivery and
egress? How should topology, roles and locality stay provider-independent? How do
we preserve state and ownership across partial creation, retries and deletion?
Which host prerequisites and capabilities must a provider report explicitly?

## Helper distribution

What are the cold-build time, disk and memory costs on amd64 and arm64? How do
source, image and module outages affect first boot? What diagnostics are available
before enrollment? How should cached builds, provenance, update and rollback work?
Measure these before choosing a different distribution mechanism.

## Egress and public application access

Which explicit Azure egress mechanism best fits minimal infrastructure, stable
operation, cost and direct Tailscale paths? How does the contract map onto other
VM providers? What is the failure scope of each egress option?

How can outbound application tunnels provide multiple active proxies, health-aware
routing and redundancy? Where should TLS terminate, and how do long-lived streams
behave during proxy replacement? Private Kubernetes API access already has a
separate tailnet Service and must retain its own authentication/TLS semantics.

## Pod policy and observability

Which controller should enforce NetworkPolicy with native K3s Tailscale/Flannel?
How do policy, source preservation, same-node traffic and route approvals interact?
Which host and workload signals distinguish DNS failure, missing route, policy
rejection, relay use and an unhealthy application?

## Disk, application storage and scheduling

Can reconstructible container images/data use temporary storage without risking
database durability? Keep ephemeral and durable data visibly separate and fail
closed when required storage is unavailable. What survives reboot, reimage,
replacement and zone/site loss for each provider?

How should host Cockroach resource use be represented to Kubernetes without
counting it twice? Are readiness/endpoint stand-ins useful? How do scheduler
requests, host limits and OS reservations interact with optional application
requests, memory pressure and evictions?

## Initialization, replacement and recovery

What durable evidence fences initialization across a replaced initializer or
lost marker? How do we distinguish an uninitialized store from an unavailable
existing database? How can partial SQL setup and expired bootstrap credentials
be resumed without reinitialization or regenerated CA/token?

What backup/recovery material is needed beyond the SQL data, and where is it
stored so recovery survives loss of the original workstation? What dataset size,
backup lag and restore throughput support the targets in [operations](operations-plan.md)?

## Coordinated maintenance

Which components should stage updates, drain Kubernetes, drain database traffic,
restart hosts and verify rejoin? How do we preserve quorum and capacity across
these operations? What does rollback mean for a changed database store or OS?
Which compatibility checks must precede each K3s/Flatcar/Cockroach transition?

## Decisions for the next design round

### Agreed direction

- **Routine stop.** Gracefully drain one database node and use CockroachDB's
  native restart-safety check immediately before power-off. Keep the separate
  explicit outage path. Routine batch stops, a custom range scanner, and a
  shared reservation are outside this design. The result is point-in-time.
- **Recovery custody.** Every API server retains a root-only, unencrypted
  bundle on its persistent state disk, separate from its runtime credentials.
  The initializing operator may keep a copy. Authenticated `tag:roach` nodes
  can request the bundle over the tailnet after ordinary enrollment, including
  workers. Tailnet administrators control tag assignment. Publish complete
  versioned bundles atomically, keep the last complete copy during a failed
  update, and report rollout status before retiring the previous version.
  Access to a bundle confers cluster administration. This design supersedes
  workstation-only custody when implemented. Ordinary node profiles continue
  to carry only material needed for enrollment.
- **Backup responsibility.** Infestation can store cluster records in
  CockroachDB. Operators own backup destinations, schedules, restores, and
  copies of state outside the database. Document the recovery inputs rather
  than adding backup orchestration.
- **QEMU reprovisioning.** Start with new groups using separate OS and state
  disks. Persist the owned disk's serial, filesystem UUID, and node identity.
  Only explicit fresh create may initialize a blank owned disk. Reprovisioning
  must verify existing state before resetting the OS and stop before services
  start when verification fails. Retain state disks on ordinary removal even
  when OS disks are deleted. Require an explicit state-disk deletion request.
  Existing single-disk groups do not need migration.
- **State and cache.** Retain CockroachDB, Tailscale, K3s node credentials and
  registration state, machine and SSH identity, and supported node-local
  volumes. Reuse container image caches when compatible and give them a
  bounded, independently disposable filesystem or volume. Keep CockroachDB
  space protected. Let kubelet manage its own unused images.
- **CockroachDB companion pod.** Run one per CockroachDB host. Reflect its
  local database readiness in the pod, expose only the database service's
  journal through pod logs, and account for host database capacity through
  Kubernetes requests. Require explicit per-node CPU and memory budgets for
  both pod requests and the actual limits that systemd enforces on CockroachDB.
  Account for capacity once. Leave Kubernetes Node readiness alone. Operators
  inspect each pod directly.
- **Replica placement and dead nodes.** Start with three voters. Verify that
  each range, including system and Kine ranges, can survive loss of any one
  of three distinct contributor failure domains before claiming that property.
  Let CockroachDB detect dead stores and repair placement. Permanent removal
  remains an explicit checked decommission.
- **Licensing.** Replace the shared prototype default with an operator-supplied
  license or explicit unlicensed test operation. Preserve an installed license
  and report license and throttling status without exposing the key.
- **Kine and QMP.** Use published K3s builds and verify that a release contains
  the compaction retry fix before changing the pin. Keep the current QMP
  transport until go-qemu can preserve bounded handshakes, command deadlines,
  and cancellation.
- **Azure egress.** Prefer NAT Gateway unless Standard Load Balancer costs
  less in the target region for the same deployment and traffic. Require both
  options to pass the same connectivity checks. Exclude per-VM public IPs.
- **Private API failover.** Advertise the Tailnet API Service only from locally
  ready API servers. Withdraw during unhealthiness and planned maintenance,
  restore after stable readiness, and preserve the existing TLS passthrough.
- **Live test topology.** Default to local QEMU with independent Azure and
  SSH-backed QEMU options. On isolated test tailnets, the VMs probe one another
  and publish bounded, sanitized results over provider console access. Keep
  workstation credentials and the normal tailnet connection on the workstation.
  Preview policy changes and scope cleanup to owned resources. If compute
  shutdown cannot be confirmed, keep the tailnet and enrolled devices reachable
  for retry while revoking unneeded enrollment keys.
- **Bootstrap and helper distribution.** Keep explicit `--init` and the pinned
  source build for the guest helper. Measure cold boots on amd64 and arm64.
  Automatic self-formation and NetworkPolicy are deferred.

- **Rolling upgrades.** A parallel batch may include several nodes in the same
  locality. Cap each batch at one-third of all nodes and one-third of all
  localities. Before any member goes offline, verify that every CockroachDB range
  retains a voting majority after the whole batch goes offline. If only
  single-node restart safety can be verified, proceed one node at a time.
  Round the node cap down. Clusters below three nodes do not start upgrades.
  Apply the locality cap to parallel batches. A cluster with at least three
  nodes may proceed serially when the native restart-safety check passes,
  including when the locality cap rounds to zero. Warn when falling back to
  serial execution. On partial failure, finish recovery for nodes already
  offline, then pause and report any node that failed to recover.
- **Upgrade coordination and targets.** A Kubernetes operator holds the rollout
  lease and coordinates upgrades. The existing node service reports local
  health and recovery progress. An executor with access to the provider
  performs owned VM mutations. Start with an executor on each QEMU compute host
  that acts only on VMs it already owns. The operator selects `master`, stable releases
  within a chosen major series, or no upgrades. In `master` mode, resolve HEAD
  separately when each node starts, then pin that operation for retry. Do not
  wait for a cluster-wide version-compatibility check. Disabling upgrades
  prevents new shutdowns while nodes already taken offline finish recovery.
  Persist the batch and per-node phases before shutdown. After lease loss,
  finish recovery already underway and authorize no additional shutdowns
  until the new holder reconciles the in-flight work.
- **Public ingress.** Defer public application ingress. Cloudflare Tunnel is
  a candidate for separate work, such as Roach Motel.

### Open questions

- Choose exact per-node resource budgets and a sizing workload before tuning
  CPU and memory defaults.
- Define exact recovery evidence before advancing to the next rollout batch.
- Choose the precise recovery bundle contents, recovery procedure, and
  initial publication workflow. Test recovery independently of the original
  workstation.

### Implementation handoff

| Work | First deliverable and verification |
| --- | --- |
| Native restart guard | Add the post-drain check to the QEMU and Azure stop boundary in `internal/vm/drain.go` and `internal/vm/azure.go`. Resolve owned node identity, verify the pinned endpoint's local TLS and response contract, and refuse multi-node routine stops before any drain. Fake the endpoint and provider to test false, unknown, timeout, identity mismatch, and success sequencing. |
| API Service readiness | Replace the one-shot server advertisement in `internal/ignition/generate.go` with a guest reconciler. Use bounded local readiness checks and a persistent maintenance marker that overrides health. Test flapping, stale advertisements after restart, worker exclusion, and failed withdrawal. Then wire withdrawal into stop, removal, and reprovision before compute mutations. |
| QEMU state disks | Land saved ownership, stable attachment identity, fresh-create-only initialization, verified mounting, and retention together before exposing the new layout. Prove early machine-ID and SSH identity restoration. Build the checkpointed OS swap afterward. Test interruption, wrong or detached disks, refusal to format on replacement, and separate deletion authorization. |
| CockroachDB companion | Start with an unprivileged companion manifest and a narrow guest interface for health and sanitized service logs. Verify the actual Docker container's cgroup limits, since constraining the service wrapper alone can miss the container. Test Pod Ready, log scope, and single-count scheduler requests with explicit test budgets. |
| Licensing | Remove the shared SQL default. Add private initializer input and a mutually exclusive explicit test mode. Retain an existing SQL license and test retry after commit. Settle private delivery for shared Azure profiles before permitting a key in Azure creation. |
| Isolated E2E | Start with a versioned serial record, node-to-node probes, and local QEMU collection. Test run IDs, exact directed coverage, malformed output, and redaction. Add ownership-checked SSH collection and Azure boot diagnostics afterward, then connect tailnet creation, preview, and retryable cleanup. |
| Recovery bundles | Define a versioned manifest and a root-only atomic install on API state disks. Then design initial publication, tag-authenticated transfer, and rotation with explicit tests for interrupted writes, unauthorized peers, and offline recovery. Update the old custody rule together with the implementation. |
| Contributor placement and Azure egress | Audit actual voter placement before enforcing three distinct contributor failure domains. For egress, compare NAT Gateway and Standard Load Balancer for the same region, uptime, and traffic. Require the same bootstrap and Tailscale tests for both. |
