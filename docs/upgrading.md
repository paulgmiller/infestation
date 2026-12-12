# One-instance QEMU upgrade

`infestation vm upgrade` applies this CLI's pinned release to one existing,
owned QEMU database server. It requires an explicit instance index:

```sh
infestation vm upgrade --name beeback --instance 0
```

Add `--plan` to inspect the saved configuration for that instance and see the
version transition and reset it would use. The plan uses workstation state for
SSH-backed groups. Execution still performs live identity, storage, drain and
recovery checks.

Use the same name and state directory as create. SSH-backed groups automatically
run on their recorded compute host, which needs the same CLI binary. Run the
command separately for each instance. Finish the 1.36 rollout across all servers
before changing the compiled target to 1.37, as required by the
[K3s upgrade policy](https://docs.k3s.io/upgrades/manual).

The current target is K3s `v1.37.1+k3s1`, Flatcar `4757.2.4` and Tailscale
`v1.104.2`. CockroachDB stays at `v26.2.7`: database version transitions are not
implemented. The helper's configured `master` source reference is resolved once
to an immutable commit and recorded for the operation. Reruns use that same
commit. This is not a release planner, automatic cluster rollout or rollback.

The command stages extension images and builds the helper, then drains Kubernetes
and CockroachDB, stages a Flatcar retained-state reset, and shuts down the selected
VM. It checks the reset profile, retention marker, machine-ID setting and first
boot flag before shutdown. It takes and checks a standalone offline qcow2 copy,
replaces the selected node's saved profile, starts it and verifies its retained
identities, software versions and Kubernetes readiness before uncordoning it.
No administrator certificate or CA signing key is copied to the guest.

A successful CockroachDB drain is required. The command does not audit surviving
voting quorum; the operator must select a node whose temporary absence the cluster
can tolerate. It never decommissions the database node or lowers replication.
Kubernetes drain connects to the selected node's API on tailnet TCP 6443
using normal Kubernetes TLS and client authentication. The command reads the
guest's root-only kubeconfig over Tailscale SSH and uses its embedded
credentials in memory. It cordons only the selected node, ignores
DaemonSet-managed and mirror pods, refuses unmanaged active pods, and permits
eviction of pods using temporary `emptyDir` storage. It respects disruption
budgets and waits for pod termination for up to two minutes. Failures identify
the affected pods without disclosing credentials. Unknown persistent
hostPath/local-volume paths block reset.
The retained directories are listed in the
[memory-reset runbook](cockroach-memory-rollout.md); staged extension images,
Docker/containerd caches, logs and the verified helper build cache are retained
as well. Database, Tailscale, K3s, machine-ID and SSH identities are preserved.

During a partial group rollout, each saved per-node profile records its own pins.
The group inventory pins advance after every instance profile has converged.

Progress and recovery files live privately inside the selected VM directory at
`upgrade-v1.37.1-k3s1/` for embedded Kine or
`upgrade-v1.37.1-k3s1-kine-<commit>/` for standalone Kine. Standalone
upgrades target [`paulgmiller/kine` at `a2c72ac`](https://github.com/paulgmiller/kine/commit/a2c72ac68324cbf7c8577f24928428076133f479).
The guest builds the pinned commit after reset. A resumed upgrade uses its saved commit. Before
uncordoning, the command checks the build identity, file checksum and running
Kine executable. Rerun the same command after correcting a failure. The VM
may already have the target Flatcar update staged by update-engine; the command
reuses a matching pending payload instead of calling `flatcar-update` again.
A different pending version blocks the upgrade without discarding that payload.
An update in progress must finish before retrying.
The VM
lifecycle lock prevents concurrent start/stop/autostart while the command runs.
A failure can leave the node cordoned, CockroachDB drained, reset pending or the
VM stopped. The command resumes from its saved stage rather than operating on
other instances. Do not manually start a VM whose upgrade is paused in the
stopped/copy stage.

The offline recovery copy contains the pending reset markers and staged retained
join bundle; it is not an automatic rollback image. Never restore an old database
store into a running cluster without a separate reviewed recovery procedure.
Clear the pending reset in an offline recovery workflow if necessary. The tool
never restores snapshots automatically. Founding nodes, workers, Azure instances,
arbitrary disk layouts and database version transitions are outside this first
implementation.

## Validation

Local mock tests cover instance selection, lifecycle exclusion, live-disk copy
refusal, resuming after start succeeded but checkpoint persistence was interrupted,
state/SSH-key retention, staged extension delivery and supported K3s transitions.
They do not boot Flatcar. Live evidence is recorded below.

### Live canary, 2026-11-24

`bin/infestation vm upgrade --name beeback --instance 0` completed a retained-state
reset on beeback-0. K3s changed from `v1.35.8+k3s1` to `v1.36.5+k3s1`; Flatcar
remained `4757.2.4`, Tailscale remained `v1.104.2`, and CockroachDB remained
`v26.2.7`. The helper build was pinned to source commit
`d8e8343c25400b42f360bdd787c5a9526892869e`. The command confirmed the retained
machine, SSH host-key, database CA, Kubernetes node-password, Tailscale device and
database cluster/node identities. It verified the target versions and Ready
condition before uncordoning the node. Its standalone offline qcow2 copy passed
`qemu-img check`.

A repeated completed operation verified successfully without changing QEMU's
PID or rebooting the VM. The final CLI also reconciled the completed group's
saved software pins. Kubernetes reported beeback-0 Ready on 1.36.5 and both live
basementquiet nodes Ready on 1.35.8. Old stopped nodes remained NotReady entries;
no node removal was performed. The CLI was installed on millerbase and its
upgrade help was checked; its VMs were not upgraded in this canary.

The initial read-only attempt stopped before drain/reset because the identity
query lacked `allow_unsafe_internals`; the command now sets that SQL session
option using the existing limited Kine identity. No administrator credentials
were deployed. `go test ./...` and `go vet ./...` passed with the final code.

The command deliberately uses host shutdown/start rather than just an in-guest
reboot to provide an offline disk-copy interval. Both trigger the staged Flatcar
reset at the next boot.

### K3s 1.36 checkpoint, 2026-11-24

All three live servers reported Ready on `v1.36.5+k3s1` before preparing the
1.37 target. CockroachDB remained `v26.2.7`. Post-boot K3s journals showed a
fatal serialization commit failure (`SQLSTATE 40001`) on beeback-0 at
23:41:41 UTC. It had about 33.5 minutes of observation and two service restarts;
only one fatal commit was found. Basementquiet-0 and -1 had no fatal commits or
service restarts in approximately 14.9 and 9.5 minutes respectively, too short
to establish a compaction fix. Two successful compaction batches on beeback-0
deleted 956 and 963 rows in about 614 and 602 ms. Recent slow SQL logs still
contained SELECT/count operations taking roughly 1–3 seconds.

Ten persistent-connection samples per SQL gateway produced SELECT 1 medians
0.57–0.63 ms without errors. Kine maximum/compact revision reads had medians
about 8.3–8.7 ms through beeback-0/basementquiet-0, and 0.73–0.88 ms through
basementquiet-1. Earlier medians were about 0.8–2.0 ms; these samples do not
control workload, lease placement or network conditions and cannot establish
an upgrade-caused regression. A subsequent revision snapshot was 2,073,791
latest versus 767,031 compacted, a gap of 1,306,760 revisions, not a row count.
The compaction crash and slow operations remained present.

K3s 1.36.5 bundles Kine 0.16.5; the published 1.37.1 Flatcar extension bundles
Kine 0.17.1. That Kine version still has fatal commit handling. SQLSTATE 40001
requests a transaction retry; serializable transactions require retrying the
complete transaction when the server cannot transparently retry it. Raising
the Kubernetes version alone is not evidence that this error handling is fixed.
Sources: [K3s 1.36 component versions](https://docs.k3s.io/release-notes/v1.36.X),
[K3s 1.37 component versions](https://docs.k3s.io/release-notes/v1.37.X),
[Kine 0.17.1 commit handling](https://github.com/k3s-io/kine/blob/v0.17.1/pkg/drivers/generic/tx.go),
and [CockroachDB retry errors](https://docs.cockroachlabs.com/docs/v26.2/transaction-retry-error-reference).

[Kine issue #87](https://github.com/k3s-io/kine/issues/87) describes an older
unsupported compaction SQL syntax problem. Its October 2026 maintainer response
confirms CockroachDB is tested and documents `serial_normalization=sql_sequence`;
bootstrap already sets that default for the Kine role. Successful compaction
batches in this cluster establish that the old syntax failure is not the observed
commit failure. The remaining SQLSTATE 40001 failure needs complete-transaction
retry handling rather than the historical SQL syntax workaround.

### K3s 1.37 canary, 2026-11-24

The same one-instance command upgraded beeback-0 from `v1.36.5+k3s1` to
`v1.37.1+k3s1`, using helper commit
`b3643a48bf147b8b360d1c415739353cd6991319`. Its first attempt stopped before
database drain or reset because metrics-server used an `emptyDir` mounted at
`/tmp`. At the operator's request, Kubernetes drain now passes
`--delete-emptydir-data`. The retry reported the metrics-server and goldpinger
evictions, completed the database drain and offline-copy/reset workflow, and
verified retained identities, target versions and Ready status before uncordoning.
Immediate follow-up showed K3s active/running with zero restarts since boot.
This brief startup check does not establish compaction reliability; the previous
failure recurred over a longer observation window. CockroachDB stayed at 26.2.7.

### Post-rollout observation, 2026-11-25 UTC

At the operator's request, read-only journal snapshots were collected, separated
by a ten-minute wait. Snapshot collection/approval time made the comparison
window 01:23:38–01:36:35 UTC (approximately 13 minutes). All three servers were
on K3s 1.37.1. Every node had already logged two fatal SQLSTATE 40001 commit
failures since boot before this window; adjacent failures were about 20 minutes
apart.

| Node | New fatal commits | Successful compaction batches | Slow-query logs | Longest slow query |
| --- | ---: | ---: | ---: | ---: |
| beeback-0 | 1 | 2 | 7 | 5.86 s |
| basementquiet-0 | 0 | 0 | 2 | 1.07 s |
| basementquiet-1 | 1 | 1 | 16 | 4.51 s |

The new fatal commits occurred at 01:24:33 and 01:29:58 UTC on beeback-0 and
basementquiet-1 respectively, each followed by a K3s service restart. Successful
batches on those nodes preceded their fatal commit errors by less than a second.
All three K3s services were active at the second snapshot. These observations
confirm both successful partial compaction and the persistent fatal commit path;
the 1.37 upgrade did not resolve the crash. Slow-query numbers are log events,
not a latency distribution for every SQL query or a controlled benchmark.
Twenty-two of the 25 slow-query log events fell within one minute before or two
minutes after those new fatal commits. This establishes timing correlation with
the compaction/restart bursts, not whether compaction or restart-driven reads
caused the individual slow queries.


### Isolated automatic-compaction reproducer, 2026-11-25 UTC

The upstream Kine 0.17.1 adapter normally disables automatic compaction and sets
minimum retained revisions to zero. Enabling only its timer did not reproduce
the crash: the existing `TestGuaranteedUpdateWithConflict` passed three baseline
and ten automatic-compaction runs. A custom 60-second workload through the same
adapter also passed with zero retention (3,892 baseline writes; 3,781 automatic
writes), but automatic compaction completed only one batch and then remained at
`compactRev=2 targetCompactRev=2`. These runs did not exercise sustained compaction.

With 1,000 retained revisions and a 100 ms automatic interval, the same custom
workload reproduced the fatal commit failure on a disposable **single-node**
CockroachDB 26.2.7. Four concurrent writers updated 64 keys each. Four compaction
batches committed before `Transaction commit failed` with `RETRY_SERIALIZABLE`
and `SQLSTATE 40001`; the test process exited 1. An independent repeat failed on the same error before
its first successful batch. The baseline had compaction
disabled and passed. This is a custom workload using upstream's test adapter,
not a failure of the unmodified compatibility suite. See the
[reproduction instructions](reproducers/kine-autocompaction/README.md).

The same isolated reproducer was subsequently verified on Kine v0.17.6
(`996a20703d390919b7eba7317a814817b7c80629`). Its disabled-compaction baseline
passed with 5,172 writes; two automatic-compaction runs exited 1 on the same
fatal SQLSTATE 40001 commit error after 14.02 and 13.37 seconds including setup.
CockroachDB remained v26.2.7; production Kine code was unchanged.

### Live Kine isolation test, 2026-11-25 UTC

Setting the Kine session default to `READ COMMITTED` did not reduce the
observed rate of fatal compaction commits on our three-server K3s
`v1.37.1+k3s1` cluster (Kubernetes v1.37.1, Kine v0.17.1, CockroachDB
v26.2.7). This follow-up to [Kine #850](https://github.com/k3s-io/kine/issues/850)
measured the running cluster under its existing workload and compaction settings.

CockroachDB already had `sql.txn.read_committed_isolation.enabled = true`.
At 16:49:46 UTC we set `default_transaction_isolation = 'read committed'` for
the `kine` role and its `kubernetes` database. We verified both catalog entries
and opened a fresh connection as `kine` to `kubernetes`. Inside an explicit
`BEGIN`, `SHOW transaction_isolation` returned `read committed`. Session
start times on all three SQL gateways confirmed that every live Kine connection
had opened after the change.

We counted fatal `Transaction commit failed` messages with `SQLSTATE 40001`
across all three K3s journals. The baseline windows ended at 16:49:46 UTC.
Both follow-up windows started at 17:09:02 UTC and overlap.

| Window | Fatal commits before change | Fatal commits after reconnection |
| --- | ---: | ---: |
| 20 minutes | 4 | 4 |
| 30 minutes | 6 | 7 |

At 17:06:29 UTC, a K3s process that had reconnected at 16:51:22 logged
`RETRY_SERIALIZABLE`, `compact_rev_key`, `iso=Serializable`, and
`SQLSTATE 40001` in the same fatal commit. During the subsequent 30-minute
window all seven failures named that key in the transaction metadata, and systemd recorded seven K3s
restarts. The one-event difference is insufficient to conclude the rate increased.

Kine v0.17.1 explicitly starts its compaction transaction with
`sql.LevelSerializable`, overriding the verified session default. Its
`MustCommit` helper logs a fatal error when commit fails.
[Compaction transaction](https://github.com/k3s-io/kine/blob/v0.17.1/pkg/logstructured/sqllog/sql.go#L227-L235) ·
[Commit handler](https://github.com/k3s-io/kine/blob/v0.17.1/pkg/drivers/generic/tx.go#L36-L44)

As of November 25, the latest stable K3s release, `v1.37.2+k3s1`, still pins
Kine v0.17.1. Upgrading one patch would exercise the same Kine version. Our
earlier v0.17.6 result came from the separate test harness with a 100 ms
automatic-compaction interval. This live observation does not establish which
component triggered each compaction.
[K3s component versions](https://docs.k3s.io/release-notes/v1.37.X) ·
[K3s v1.37.2 dependency manifest](https://github.com/k3s-io/k3s/blob/v1.37.2%2Bk3s1/go.mod) ·
[v0.17.6 test setup and results](https://github.com/k3s-io/kine/issues/850#issuecomment-7154373582)

### Who contended with live compaction, 2026-11-25 UTC

From 16:00 to 18:10 UTC, the three K3s journals contained 42 compaction batch
starts. Matching each start to its next outcome on the same host and PID gave 16
commits and 26 fatal `40001` errors. One pair of logged batches overlapped
across servers. These intervals cover the work from the batch-start message
through commit or failure. Kine opens the transaction before logging that message.
[Kine batch code](https://github.com/k3s-io/kine/blob/v0.17.1/pkg/logstructured/sqllog/sql.go#L227-L285)

At 17:37:10–11, basementquiet-1 and basementquiet-0 both tried to advance the
marker from 962031 to 963031. Both failed. CockroachDB's
`crdb_internal.transaction_contention_events` matched their logged transaction
IDs and recorded a 252 ms wait by basementquiet-0 on basementquiet-1 at the
marker. This establishes direct contention between compactors. A lock wait
alone cannot identify what ultimately forced either transaction to retry.

Four other failures explicitly identified a recently committed key that
prevented CockroachDB from validating the transaction's earlier reads. In
each case the key was on `kine_id_deleted_index` at exactly one revision above
the `currentRev` logged for that batch. Looking up those revisions in `kine`
identified four `kube-system` Lease updates.

| Fatal commit (UTC) | Batch's current revision | Conflicting Lease revision |
| --- | ---: | ---: |
| 17:16:33 | 2289891 | 2289892 |
| 17:26:52 | 2291863 | 2291864 |
| 17:52:31 | 2296761 | 2296762 |
| 18:07:50 | 2299690 | 2299691 |

The second and fourth rows updated the `kube-controller-manager` Lease.
All 26 failures also named `compact_rev_key` in their transaction metadata.
The four detailed errors show why that field alone cannot identify the competing
operation. The other 22 errors gave no specific conflicting revision.

Between the first and last batch-start snapshots (16:04:57–18:07:50 UTC,
about 123 minutes), the latest visible revision advanced from 2276276 to
2299690, or about 191 revisions per minute. The compaction marker advanced
from 949031 to 965031, about 130 revisions per minute. The gap grew by 7414
revisions despite 16 successful batches. This measures revision distance under
the deployed fatal-on-commit behavior. Throughput with in-process retries or
under a heavier write workload remains unmeasured.

### Standalone Kine rollout, 2026-11-26 UTC

The three running K3s `v1.37.1+k3s1` servers switched one at a time to
standalone Kine built from [PR #851](https://github.com/k3s-io/kine/pull/851)
at commit `40a293fd71bfd968536eabb3b472ce779c5ce3b3`. All three received
the same Linux amd64 binary (SHA-256
`4bf5a9e33d5cb19e445306e9362d6daa291983bccc9894713e231fa367278dd3`).
This was a live configuration change on existing nodes. Fresh node profiles
continue to select the embedded Kine through their PostgreSQL endpoint.

Each node runs `infestation-kine-pr851.service` from
`/opt/infestation/kine-pr851-40a293f/kine`. Its root-only `datastore.env`
points to the node's existing CockroachDB `kubernetes` database. Standalone
Kine uses the existing Kine SQL client certificate with hostname verification.
K3s connects to `https://127.0.0.1:12379` using mutual TLS through
`/etc/rancher/k3s/config.yaml.d/99-kine-pr851.yaml`. Startup ordering is in
`/etc/systemd/system/k3s.service.d/90-kine-pr851.conf`. The standalone
metrics listener is disabled. API servers request compaction through Kine.

The standalone service started on beeback-0 at 20:31:08, basementquiet-0 at
20:33:55, and basementquiet-1 at 20:36:33. On each node the standalone
endpoint returned the existing kube-system namespace before cutover. After
restarting K3s, its direct API passed `/readyz`, returned the same namespace
UID, and had established connections to the local Kine listener.

At 20:41:16–18 the beeback-0 standalone process ran three batches with the
same sampled head (2606582). Two batches committed, deleting 956 rows each
and advancing the marker from 1150031 to 1152031. The third exited with
`Transaction commit failed`, `RETRY_SERIALIZABLE`, and `SQLSTATE 40001`.
Its error named the compaction marker in the transaction metadata. The error
did not identify a conflicting write. The patched compactor still calls
[`MustCommit`](https://github.com/paulgmiller/kine/blob/40a293fd71bfd968536eabb3b472ce779c5ce3b3/pkg/logstructured/sqllog/sql.go#L292-L300).
Systemd restarted Kine at 20:41:21. K3s kept its original process, passed
direct API readiness and read a node Lease renewed at 20:44:20. All three
K3s services had zero automatic restarts at the follow-up. This confirms
recovery after this Kine exit. Requests during the restart were not measured.

By 21:10:44 UTC beeback-0 had logged six fatal compaction commits with
`SQLSTATE 40001`, 5.0–5.2 minutes apart, and 18 successful batches. In the
following 20 minutes there were four more fatal commits and four matching
standalone Kine restarts across the cluster. Beeback-0 failed at 21:11:43
and 21:21:45, and basementquiet-1 at 21:16:43 and 21:26:46. Basementquiet-0
had no failures. All three K3s services had zero automatic restarts and
passed direct API readiness at the checkpoint. Only one batch committed in
this window. The compaction marker advanced by 1,000 revisions while the head
advanced by 3,713, so the gap grew by 2,713 revisions.

From 20:37 to 22:13 UTC, after all three servers switched, every logged batch
start matched a commit or fatal error on the same host and PID. Of 43 batches,
24 committed and 19 failed with `RETRY_SERIALIZABLE`. None of the logged
batch intervals overlapped across servers. The closest pair on different
servers was 296.9 seconds apart. Beeback-0 had 23 commits and 11 failures,
basementquiet-1 had one commit and eight failures, and basementquiet-0 had no
logged batches. The interval starts at the batch log message, after the marker
check inside the transaction.

Two failed transaction IDs matched retained CockroachDB lock-wait events.
In both, the compactor held a lock and the waiting statement was Kine's
ordinary single-key lookup (fingerprint `891ad40a479af774`), which also reads
the compaction marker. At 21:46:48 the reader waited 18 ms on the marker's
unique index. At 21:01:40 the reader waited 42 ms on a different key in the
name index. None of the 19 commit errors named a specific conflicting write.
The waits establish reader/compactor contention but do not identify why the
database could not commit at the pushed timestamp. The earlier Lease-write
attributions were collected from the embedded version.

Two later failed commits on basementquiet-1 had retained CockroachDB history.
For each, read-only `AS OF SYSTEM TIME` queries used the minimum, read, and
pushed write timestamps from the fatal log. At all three instants, the marker
value and its MVCC version matched. Checksums over primary row IDs and MVCC
versions also matched for the batch's source rows and existing deletion targets.

| Fatal commit (Nov 27 UTC) | Marker | Source rows | Deletion targets | Visible head at minimum / read / write timestamp |
| --- | ---: | ---: | ---: | --- |
| 02:23:41 | 1296031 | 1000 | 956 | 2702760 / 2702765 / 2702765 |
| 02:28:46 | 1301031 | 1000 | 941 | 2703700 / 2703704 / 2703705 |

The new revisions were Lease-related records with predecessors near the head.
The patched batch samples the head outside its transaction. These snapshots
show no committed version change to the logical inputs examined. They cannot
reconstruct provisional writes or the exact KV spans and automatic refresh
attempts at commit. The cause of these two retries remains unresolved.

At 03:04:03 UTC on Nov 27, gateway KV tracing on beeback-0 captured a
later failure. Four batches committed before the batch advancing the marker
from 1314031 to 1315031 failed. Kine's fatal error and CockroachDB's trace
both identified transaction `dd9650d1`. The gateway logged six refresh
passes at successively later timestamps, listing 2,890 KV spans each time.
Its final decision was `not checking error for refresh; refresh attempts exhausted`.
The retry propagated to Kine as SQLSTATE 40001. A changed marker or deletion
target is unnecessary to explain this failure. CockroachDB limits refresh
attempts per KV batch. [CockroachDB v26.2.7 refresh implementation](https://github.com/cockroachdb/cockroach/blob/v26.2.7/pkg/kv/kvclient/kvcoord/txn_interceptor_span_refresher.go#L223-L325)

The other two Kine journals showed no overlapping batch. CockroachDB recorded
one ordinary single-key lookup waiting 18 ms on this compactor's marker-index
lock. Which operations caused the individual timestamp pushes remains unknown.
For this capture, the SQL gateways used `txn_interceptor_span_refresher=2`
temporarily. The gateway's on-disk log retained the decisive retry line after
its system journal stopped recording the burst. Verbose per-span logging can
affect timing. All three gateways returned to their previous logging levels,
and the three direct Kubernetes APIs passed readiness afterward.

To return a node to embedded Kine, first verify the other two APIs are ready.
Move the endpoint override and the startup-order drop-in above outside their
configuration directories. Run `systemctl daemon-reload` and restart K3s on
that node. Check its direct API readiness and namespace identity before
disabling and stopping `infestation-kine-pr851.service`. Repeat one node at
a time. Both paths use the same database.

### Local reproduction with concurrent point reads

On Nov 27, 2026 the deployed PR #851 binary (`40a293f`) reproduced the
live failure on three local CockroachDB v26.2.7 nodes. Each trial started
with a fresh database containing 23,000 synthetic revisions across 128 keys,
a head of 23,002 and a compact revision of zero. One Kine process handled
explicit etcd compaction requests. A second process on another SQL gateway
handled a synchronous writer on a 40 ms ticker and, in the reader trials,
12 concurrent latest-revision point readers. Each request targeted 1,000
revisions beyond the last durable marker. The harness restarted the
compacting Kine process after a fatal error and checked the marker in SQL.

| Independent readers | Committed batches / attempts | Fatal commit-time 40001s | Successful point reads | Median successful batch |
| --- | ---: | ---: | ---: | ---: |
| 0 | 39 / 40 | 1 | 0 | 377 ms |
| 12 | 36 / 40 | 4 | 7,279 | 706 ms |

The untraced run order was 0, 12, 12, 0 readers. Both reader trials
advanced the marker to 18,000. The controls reached 20,000 and 19,000.
The same writer schedule yielded 380 successful writes across the controls
and 150 across the reader trials. The reader trials also recorded 58
unsuccessful GETs and two unsuccessful PUTs with a one-second client
deadline. The observed rates are from a single workstation and two short
trials per condition.

A separate traced reader trial reproduced two more fatal commits in 20
attempts. For each Kine transaction (`a621f5e3`, `86951144`), the
CockroachDB gateway logged six read-refresh passes followed by
`refresh attempts exhausted`, matching the live trace. The controls show
that independent readers are unnecessary for the client-visible failure.
The trace does not identify which request pushed each timestamp.

### Compaction batch size of 250

A second local experiment used the same Kine binary, 23,000 seeded
revisions, and three-node CockroachDB setup. Each trial sent 20 compaction
requests, each targeting 1,000 revisions beyond the last durable marker.
With `--compact-batch-size=250`, Kine could commit up to four transactions
per request. The harness checked the marker after every request, including
requests interrupted by a fatal commit. KV tracing was off in all six trials.

| Revisions per transaction | Independent readers | Fatal 40001s / transactions started | Final markers in the two trials | Median successful batch | Revisions advanced per second |
| ---: | ---: | ---: | --- | ---: | ---: |
| 1,000 | 12 | 7 / 40 | 17,000 and 16,000 | 801 ms | 466 |
| 250 | 12 | 17 / 127 | 14,750 and 12,750 | 399 ms | 268 |
| 250 | 0 | 0 / 160 | 20,000 and 20,000 | 110 ms | 853 |

With 12 readers, 17 of 40 requests at size 250 lost the compacting Kine
process, compared with 7 of 40 at size 1,000. Each request could lose the
process at most once. A failed request could still advance the marker through
earlier successful batches. Throughput uses total durable marker advancement
divided by elapsed workload time, including restarts. The writer and reader
schedules were identical across the reader trials. Completed traffic varied
with latency and run duration. The smaller batch shortened successful
transactions but reduced compaction throughput in this test.

### Compaction query and marker update order

On Nov 27, 2026, each variant ran two fresh 20-request trials with the
same 12-reader workload, 1,000-revision batches, retention floor, and
explicitly serializable compactor. The CockroachDB tests used three local
nodes on v26.2.7. The PostgreSQL reference used one local 17.12 server.
Throughput measures durable marker progress over elapsed workload time,
including Kine restarts.

| Engine and change | Committed / requested | Fatal commit-time 40001s | Revisions/s | Median successful batch |
| --- | ---: | ---: | ---: | ---: |
| CockroachDB, original PR #851 build | 35 / 40 | 5 | 504 | 817 ms |
| CockroachDB, read the source batch once | 38 / 40 | 2 | 609 | 756 ms |
| CockroachDB, update the marker after the DELETE | 40 / 40 | 0 | 781 | 619 ms |
| CockroachDB, original SQL with covering index | 34 / 40 | 6 | 496 | 899 ms |
| CockroachDB, read the batch once and update the marker last | 40 / 40 | 0 | 799 | 596 ms |
| PostgreSQL, original PR #851 build | 40 / 40 | 0 | 4,520 | 4 ms |

The original DELETE scanned the primary index twice to find predecessor
and tombstone IDs, then looked up the victims. On the same 1,000-revision
interval, a materialized CTE read the source batch once and fed both
branches. Rows decoded from KV fell from 2,999 to 2,000, bytes from 1.6 MiB
to 1.1 MiB, and KV RPCs from three to two. Both statements deleted the
expected four IDs in a separate fixture covering predecessor and tombstone
boundaries and the reserved marker. Adding `STORING (name, prev_revision)`
to the existing `(id, deleted)` index reduced bytes but still decoded 2,999
rows.

Updating the marker last holds its provisional write only between that
update and commit. The initial marker check, DELETE and marker update all
stay in one serializable transaction. Two concurrent compactors requested
the same next batch in a separate test. One committed and the other logged
a serialization error during DELETE. The durable marker and checksum over
all remaining rows matched the original transaction run once. The short
trials establish a candidate for a longer soak. They do not establish
that all timestamp pushes came from marker readers.

The PostgreSQL run completed 10,569 point reads. An ordinary lookup can
read the previous committed marker while compaction holds an uncommitted
update. PostgreSQL uses snapshot visibility and tracks dangerous combinations
of dependencies between serializable transactions. CockroachDB can instead
require a read refresh at a pushed timestamp, the operation that exhausted
its attempts in the live trace. The single PostgreSQL server and replicated
CockroachDB setup also had different transaction latencies.
[PostgreSQL transaction isolation](https://www.postgresql.org/docs/17/transaction-iso.html#XACT-SERIALIZABLE)
and [CockroachDB read refreshing](https://www.cockroachlabs.com/docs/stable/architecture/transaction-layer#read-refreshing).

### Live rollout of the combined compaction change

On Nov 27, 2026, the three existing servers rolled to standalone Kine
commit `ac398a750949b3d4d55aaa8f4163c7bfee2b2046` on local Kine branch
`fix/compact-marker-last`. This commit adds the materialized batch scan
and writes the compaction marker after deleting the batch in the same
serializable transaction. The Kine repository passed `go test ./...`.
The static Linux amd64 executable has SHA-256
`9898f47f9ad51d8d2c7e5973e5310573851d7fde08c2850fc1f38a97e63b34d4`.

The executable is installed at `/opt/infestation/kine-ac398a7/kine`.
A systemd override at
`/etc/systemd/system/infestation-kine-pr851.service.d/50-compaction-build.conf`
selects it with the existing listener, TLS, and database configuration.
Switches completed on basementquiet-0 at 17:38:33 UTC, basementquiet-1
at 17:38:44 UTC, and beeback-0 at 17:38:55 UTC. Each node passed direct
API readiness and returned the original kube-system namespace identity
through standalone Kine over mutual TLS. The running executable on each
node matched the build checksum. Each K3s process retained its PID.

By 17:43:26 UTC the new build had logged 104 successful 1,000-revision
batches. SQL samples at 17:39:14 and 17:41:56 showed the durable marker
advance from 1,857,031 to 1,961,031. Two standalone Kine processes exited
at commit. Basementquiet-0 logged `RETRY_SERIALIZABLE` / SQLSTATE 40001 at
17:39:16, and basementquiet-1 logged a context deadline at 17:40:50.
Systemd recovered both. All three APIs passed readiness and all three
running Kine checksums matched the build at the 17:43:26 checkpoint.

Upstream deliberately moved the marker update ahead of the DELETE after
observing batches that finished deleting rows and then timed out updating
the marker. The marker-last experiment reopens that failure mode. If the
deadline expires during the final marker update, rollback discards the
completed deletion work. Both orders still require time to commit. The
timeout logged at 17:40:50 surfaced at commit; the marker update had already
returned successfully. [Original ordering change](https://github.com/k3s-io/kine/commit/881a006615ddbc1e1b3b6d0bb3cd944626bad6a0)

To restore the previous standalone binary, move the override out of the
systemd drop-in directory, run `systemctl daemon-reload`, and restart
`infestation-kine-pr851.service` on one server at a time. The base unit
uses `/opt/infestation/kine-pr851-40a293f/kine`. Verify the local API
and namespace identity before proceeding to the next server.

### Live rollout of PR #851 with high compaction priority

On Nov 27, 2026 at 20:23 UTC, basementquiet-0, basementquiet-1, and
beeback-0 switched to PR #851 at `40a293fd71bfd968536eabb3b472ce779c5ce3b3`
plus `SET TRANSACTION PRIORITY HIGH` before the compactor reads its marker.
This build uses the PR's marker-first order and its original DELETE query.
The static Linux amd64 binary at `/opt/infestation/kine-pr851-40a293f-high/kine`
has SHA-256 `d1266a38559504543bfb7713a49cea3c605eaa6722b4562bf0506a8f9bb36322`.
All three running checksums matched, the local APIs passed readiness, and
direct Kine reads over mutual TLS returned the existing kube-system namespace
UID. Each K3s process retained its PID.

At 20:24:29 UTC, basementquiet-0 committed a 930-revision batch in 538 ms.
SQL samples on either side of the commit showed the marker advancing from
2,900,851 to 2,901,781. Through 20:24:40 UTC the three Kine journals showed
zero SQLSTATE 40001 errors, PUT errors, or process exits after cutover.

To roll back to `ac398a7`, move only `60-compaction-priority.conf` out of
`/etc/systemd/system/infestation-kine-pr851.service.d/`, run
`systemctl daemon-reload`, and restart `infestation-kine-pr851.service`.
The existing `50-compaction-build.conf` selects `ac398a7`. Roll back one
node at a time and verify its running checksum, direct API readiness, and
namespace identity before continuing.

### Local normal-priority compaction experiment

On Nov 27, 2026, four mixed-load trials compared PR #851 at `40a293f`
with a build that requested `READ COMMITTED` for compaction and conditioned
the marker update on its expected value. A compactor that lost the update
reread the marker and skipped the delete. Both builds used normal priority,
the original marker-first DELETE, and batches of 1,000 revisions. Each trial
used a fresh database on three local CockroachDB v26.2.7 nodes, 12 GET
workers, one PUT worker, and 30 compaction requests. The controls ran first
and last. The harness checked the durable marker after every request.

| Across two trials per build | Serializable control | Read committed with guarded marker |
| --- | ---: | ---: |
| Committed batches | 53/60 | 60/60 |
| Fatal commit-time 40001s | 7 | 0 |
| Committed revisions per second of workload | 501 | 1,081 |
| Successful GET p99 during compaction RPCs | 759 ms | 958 ms |
| GET deadlines during compaction RPCs | 127/5,322 | 52/1,965 |
| PUT deadlines over the whole workload | 7/220 | 2/154 |

In a separate test, two candidate Kine processes both read marker 0, targeting
900 and 400. The first committed to 900. The other skipped its batch, and the
remaining key history matched the larger target.

A delayed SQL writer also demonstrated a limit of using a revision watermark
for cleanup. While a deletion at revision 4 was pending, 2,300 newer rows
committed and a newly started Kine process compacted through 44. The writer
then committed. A second compaction through 94 left both revision 3 and its
tombstone at 4 in the table. Both builds exhibited this with an uncommitted
insert and with a reserved sequence value inserted after the first compaction.
This fixture checked physical row retention. It did not exercise watch delivery.

The same four mixed-load trials on one temporary PostgreSQL 17.12 server
committed all 60 batches per build. Both builds had zero GET or PUT errors
and 1.5 ms successful GET p99 during compaction RPCs. Median successful
batch duration was 2.66 ms for the serializable control and 2.11 ms for the
read-committed candidate. The guarded marker also passed the two-compactor
test on PostgreSQL. With an old sequence value reserved before Kine started,
both builds retained the late tombstone and its predecessor after the next
batch, whether the delayed insert was pending during compaction or issued
afterward. These tests measured the shared compaction change at normal priority.

### Skipping the compaction marker on latest single-key GETs

A local three-node CockroachDB v26.2.7 test compared Kine PR #851
(`40a293f`) with a build that skips the `compact_rev_key` lookup for
revision-0 single-key GETs, including keys-only requests. Both builds used
normal-priority serializable compaction, the same DELETE, and `MustCommit`.
Each trial ran one compactor against 12 latest GET workers and one PUT worker
on a second Kine process. Each had a fresh database and attempted 30 batches
of 1,000 revisions. The trial order was control, patched, patched, control.

| Across two trials per build | Control | Patched GET |
| --- | ---: | ---: |
| Committed compaction batches | 56/60 | 58/60 |
| Fatal commit-time 40001s per trial | 4, 0 | 1, 1 |
| GET deadlines during compaction RPCs | 49/3,531 (1.4%) | 175/5,735 (3.1%) |
| Successful GET p99 during compaction RPCs | 846 ms | 868 ms |

SQL traces showed that both patched latest GET variants skipped the marker.
All five traced historical requests for the test key still read it. Both builds
passed 11 API checks covering response revisions, keys-only reads, missing and
deleted keys, reads at and below the compaction marker, and future revisions.
Both patched trials still hit a fatal serialization failure. The spread between
control trials limits what these counts establish about the failure rate.

### Guarded READ COMMITTED rollout validation

The rollout candidate builds on PR #851. Each normal-priority compaction
batch requests `READ COMMITTED` and updates the marker only if it still
equals the revision the compactor read. A compactor that loses that update
skips its DELETE. The marker and DELETE commit together. The release binary
uses the original GET queries, marker-first ordering, and `MustCommit`.

The following checks ran on an isolated three-node CockroachDB v26.2.7
cluster. Separate test binaries paused real Kine transactions at statement
boundaries. The release binary contains no pause hooks.

- A pending writer committed an update, a deletion, and a deletion followed
  by re-creation between the marker update and the DELETE. Both the guarded
  candidate and the serializable control committed through revision 100.
  Each passed 28 point and prefix read checks and replayed the expected
  three retained watch events in order. Reads at 99 returned `ErrCompacted`.
  Reads at 100 returned the expected state, including a value last written
  at 40.
- Six two-compactor races started from the same marker. Both guarded builds
  raced each other, and a guarded build raced the deployed high-priority
  serializable build with each build winning first. In each pairing, both
  the smaller target (400) and the larger target (900) won in separate runs.
  Every case ended at 900 with exactly the expected key history.
- A timeout after the marker update and a process kill after the DELETE
  each left the old marker and all old rows visible. In a third case a SQL
  proxy withheld the database's successful COMMIT response and closed the
  connection. A fresh connection saw both the new marker and the pruned
  history. In all three cases restarted Kine advanced through 900.

In the eight hours ending Nov 28 at 16:48 UTC, the live high-priority
build logged 96 successful batches and 20 compaction errors with SQLSTATE
40001. The three service journals recorded zero fatal commits or restarts.

Four 75-second local trials compared the deployed high-priority build with
the guarded release binary, in high/guarded/guarded/high order. Each trial
started two automatic compactors against 40,000 seeded revisions and sent
GET, prefix LIST, PUT, revision-checked DELETE, and WATCH traffic through
both processes. The watches received both PUT and DELETE events in each trial.
Requests had one-second deadlines. These were deliberately saturated local
tests. Percentages use the operations attempted by each build.

| Across two trials per build | High-priority serializable | Guarded read committed |
| --- | ---: | ---: |
| Committed batches | 76 | 101 |
| Compaction errors logged during the workload | 10 | 0 |
| Process restarts / fatal commit-time 40001s | 0 / 0 | 0 / 0 |
| Final head minus marker in each trial | 1,000 and 5,088 | 1,000 and 1,000 |
| GET deadlines | 786/4,343 (18.1%) | 452/6,334 (7.1%) |
| LIST deadlines | 248/329 (75.4%) | 222/473 (46.9%) |
| PUT deadlines | 95/203 (46.8%) | 81/263 (30.8%) |
| DELETE deadlines | 93/201 (46.3%) | 55/261 (21.1%) |
| Successful GET p99 in each trial | 797 and 933 ms | 918 and 914 ms |

The live rollout occurred on the morning of Nov 28, Pacific time. Beeback-0
switched at 16:52:08 UTC, basementquiet-0 at 17:02:18 UTC, and basementquiet-1
at 17:02:28 UTC. All three verified the running SHA-256
`48da96513f9883eeb232926b7a5d1850a0e9f3a44fda74fcc026cb8b5c5f8788`,
direct API readiness, and the original kube-system namespace identity through
both Kubernetes and Kine. K3s retained its PID on every server. The binary
source matches local Kine commit `87e9b68` on
`fix/guarded-read-committed-compaction`.

To restore the previous high-priority build, move only
`/etc/systemd/system/infestation-kine-pr851.service.d/70-compaction-guarded-rc.conf`
out of the drop-in directory, run `systemctl daemon-reload`, then restart
`infestation-kine-pr851.service`. Work one node at a time. Verify the previous
checksum, direct API readiness, and namespace identity before continuing.

At 17:22 UTC all three servers were ready on the guarded build. Four live
batches had committed, and the durable marker had advanced from 3,133,205
at full cutover to 3,136,947. The journals recorded zero compaction 40001s,
compaction timeouts, or service restarts. Three 40001 entries came from the
etcd Txn handler. A separate SQL count at 17:25 UTC found exactly one
`compact_rev_key` row. With a single marker, startup returns before entering
the serializable duplicate-repair transaction.

An additional local comparison tested the original write-pressure mechanism.
It used the pre-PR #851 scheduler and in-transaction `MAX(id)` from
`aa70bbd`, with the same guarded marker UPDATE in both builds. After the
compactor read the head and marker, another session appended 128 revisions
and read the marker. Serializable compaction failed at commit with 40001 in
all three runs and left the marker at zero. Read committed advanced it to
400 in all three, preserving the expected history. In four further 45-second
mixed-load trials, guarded read committed logged zero compaction errors with
either head-query strategy. One process using the pre-PR head read restarted
after a nil-pointer panic in the ordinary PUT handler. The stack trace pointed
to `pkg/server/put.go:32`. These tests isolate the original serialization
failure and do not establish a general throughput advantage for either
head-query strategy.

### Startup marker repair

On three temporary CockroachDB v26.2.7 nodes, Kine commit `03e0bf2`
created the marker in an empty database and skipped serializable repair
on a restart with one marker. In a seeded duplicate case with visible
previous revisions of 400 and 900, startup kept the row for 900. With two
seeded create-event marker rows holding the same respective watermarks,
startup reported ready and the table contained zero marker rows. Create
events omit `PrevKV`, so the repair selected no surviving row before
deleting the duplicates. The marker query also runs before the repair
transaction begins. Changing the isolation level of the deletes would
address neither issue. The duplicate rows were introduced by the fixture.

### Kine PR #856 read/write load test

On Nov 28, 2026, the published head of [Kine PR #856](https://github.com/k3s-io/kine/pull/856)
was `2a58be55e8e4e18f23f68b5b99b95698739e36f7`. This build uses guarded
read-committed compaction and reads the current revision inside each batch.
The source archive for that commit passed `go test -count=1 ./...` and
`go vet ./...`. The static Linux/amd64 binary used for testing had SHA-256
`2d1f378d209dd7396a27195b06b282f92f8fa386a3522059f60be1784fc659a1`.

Three 75-second local trials ran the PR, the previously deployed guarded
build including #851, and the PR again. Each trial used a fresh database on
three CockroachDB v26.2.7 nodes, 40,000 seeded revisions, two Kine processes
running automatic compaction, ten point GET workers, two prefix LIST workers,
two alternating PUT/conditional DELETE workers, and two watches. The client
deadline was one second.

| During the full workload | PR #856 (two trials) | Previous build (one trial) |
| --- | ---: | ---: |
| Committed batches per trial | 63, 61 | 61 |
| Compaction errors / process restarts | 0 / 0 | 0 / 0 |
| Final head minus marker per trial | 1,000, 1,000 | 1,000 |
| GET deadlines | 81/13,649 (0.59%) | 135/7,029 (1.92%) |
| LIST deadlines | 93/1,016 (9.15%) | 72/457 (15.75%) |
| PUT deadlines | 10/656 (1.52%) | 19/263 (7.22%) |
| DELETE deadlines | 10/653 (1.53%) | 8/261 (3.07%) |
| Successful GET p99 per trial | 855 ms, 761 ms | 624 ms |

The PR watches received 1,298 PUT and 1,286 DELETE events in aggregate with
zero ordering errors. Eleven independent API checks covered latest, historical,
keys-only, missing, deleted, compacted, and future reads, including the exact
compaction boundary. These short trials provide a functional comparison under
load. The successful GET p99 and deadline rates measure different outcomes.

Beeback-0, basementquiet-0 and basementquiet-1 switched to the tested binary
at 20:31:01, 20:31:09 and 20:31:19 UTC respectively. Each server verified the
running executable checksum, direct API readiness, and the existing kube-system
namespace identity over both Kubernetes and Kine. K3s retained its PID on each
server. At 20:31:52 UTC there was one marker row. Its watermark had advanced
from 3,171,590 at cutover to 3,172,516, and basementquiet-1 logged the commit.
Across the three services the initial verification window had zero logged
SQLSTATE 40001s, compaction timeouts or unplanned restarts.

The service override is
`/etc/systemd/system/infestation-kine-pr851.service.d/80-kine-pr856.conf`.
To roll back, move that file out of the drop-in directory, run
`systemctl daemon-reload`, then restart `infestation-kine-pr851.service`
one node at a time. The existing 70-series override selects the previous
guarded build. Verify the running checksum, local API and namespace identity
after each switch.

### Standalone Kine rollout, 2026-12-02 UTC

Beeline-0, basementline-0 and basementline-1 switched from `997e8b40` to
[`f67e18bb`](https://github.com/paulgmiller/kine/commit/f67e18bb6028381cd135fe082a79609e21bd8b2d)
between 18:02 and 18:04 UTC. The Linux/amd64 binary was built once with the
profile's pinned Go 1.26.10 image and build flags. Tailscale SSH delivered it
to each server. Each switch updated `/opt/infestation/kine`, `build-kine`,
`kine-build.identity` and `kine-build.sha256`, then restarted
`infestation-kine.service`. All three running binaries had SHA-256
`180b26fe9e2ba00f6ee4c458f1b3c0cc7bfa9ea7ada1708b10dbe328b8024f7e`.
Each direct API returned ready and served the original kube-system namespace
UID. Each K3s process kept its PID through its server's switch.

The four previous files are in
`/opt/infestation/.kine-rollout-f67e18bb/previous/` on each server. To roll
back, stage copies of those files in the same filesystem, rename them into
`/opt/infestation/`, and restart the Kine unit. Verify its running checksum
and direct API readiness before moving to the next server.

This service-level rollout persisted across normal reboots. At 18:06 UTC the
database had one compaction marker and its watermark had advanced from
219,011 to 219,954. Basementline-0 logged the committed batch. The service
rollout left the original VM Ignition profiles in place.

### Immutable standalone Kine canary, 2026-12-02 UTC

On the owning QEMU host, `infestation vm upgrade --name basementline --instance 1`
applied the same Kine revision through a retained-state reset. Before the
drain, CockroachDB reported all three members live and available and all 60
ranges had all three voters. The command drained the node, stopped QEMU,
checked the 7.4 GiB offline disk copy and booted the replacement profile.

The guest rebuilt Kine from the pinned source. Its running binary matched
SHA-256 `180b26fe9e2ba00f6ee4c458f1b3c0cc7bfa9ea7ada1708b10dbe328b8024f7e`.
The saved boot and export profiles matched and contained the new pin. The
upgrade verified the retained identities and uncordoned basementline-1.
Its direct API returned ready and served the original kube-system namespace
UID. All three nodes were Ready.

The same command with `--instance 0` subsequently drained, reset, verified
and uncordoned basementline-0. Both joining servers recorded a completed
checkpoint for `f67e18bb` and matching boot and export profiles. The three
running Kine executables had the checksum above, every direct API returned
ready, and CockroachDB reported all three members live and available.
Beeline-0 retained its earlier service-level rollout and founding profile.
