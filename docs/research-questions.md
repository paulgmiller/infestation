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

1. **Quorum during maintenance.** Should temporary stop use a fail-closed,
   cluster-coordinated preflight that checks the entire reserved stop set against
   every range immediately before each power operation? I recommend this for
   routine stops once pinned CockroachDB replica descriptors and store liveness
   can be checked for complete coverage. Require both voter majorities during a
   joint configuration, or refuse that stop until the transition finishes. A
   reservation serializes Infestation operations. CockroachDB's allocator and
   independent failures can still change the result after the check. If that
   residual risk is unacceptable, require confirmed evacuation or a stronger
   database-side guarantee before powering off.
2. **Credential and recovery custody.** Should we choose one off-cluster
   authoritative store for signing and administration, with an independently
   encrypted recovery copy and audited operator access? I recommend making the
   store recoverable from a replacement workstation while enrolled nodes request
   scoped material. Decide who controls recovery keys, how the operator regains
   access during a tailnet or cluster outage, and where to keep matching
   database backups and provider ownership records. These choices precede
   rotation, license changes, automated initialization and disaster recovery.
3. **Reprovision and persistent disks.** Should we build a persisted
   maintenance workflow above the provider interface, starting with QEMU?
   I recommend verifying the durable-state disk and node identities before
   touching the OS disk, recording maintenance intent before the first side
   effect, and resuming through verified drain, API withdrawal, reset, rejoin
   and uncordon. Decide the disk ownership and retention model before adding
   Azure reimage or provider scale-in.
4. **Kine distribution.** Should the compaction retry be fixed upstream and
   deployed through a published K3s release? I recommend that route. Decide if
   the incident warrants maintaining a patched, provenance-checked K3s artifact
   while the upstream release is pending.
5. **Azure egress.** Should we evaluate NAT Gateway as the first explicit
   private-subnet option? I recommend comparing recurring cost, failure scope,
   and direct versus relayed Tailscale paths against per-VM public IPs with
   explicit inbound denial. Include outbound-only load balancing only if its
   resource dependency is acceptable.
6. **QMP integration.** Should we seek an upstream go-qemu API that accepts a
   caller-owned connection, with a pinned fork as a fallback? I recommend
   retaining the existing transport until the replacement supports caller-owned
   dialing, timeouts and cancellation throughout handshake and commands.
   See the [go-qemu socket monitor](https://github.com/digitalocean/go-qemu/blob/master/qmp/socket.go).
7. **Live test authorization.** Which environment can be provisioned, rebooted,
   or disrupted for validation? I recommend an explicitly disposable mixed
   QEMU/Azure cluster with separate test credentials. Start with unattended
   bootstrap and lifecycle, then verify endpoint failover, contributor loss,
   native arm64, licensing duration, and backup/recovery in separate scenarios.
8. **Database admission and health.** Should the first release report local
   store health and placement eligibility without changing kubelet readiness?
   I recommend starting with a diagnostic condition and measuring transient
   suspect periods before using scheduling taints or tying store health to
   kubelet readiness. Agree on the minimum workload headroom, storage latency
   thresholds and contributor failure domains before enforcing admission
   or changing replica placement.
9. **Tailnet automation.** Should an explicit workstation command own test
   tailnet setup and reviewable policy merges? I recommend keeping admin
   credentials on the workstation, preserving its normal daemon and routes,
   and fencing cleanup by immutable device and Service ownership. Decide
   how an isolated runner gets DNS, SSH and SQL access before creating
   temporary tailnets automatically.
