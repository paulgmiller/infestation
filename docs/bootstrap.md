# Cluster bootstrap

Apply the one-time [tailnet policy setup](tailnet-policy.md) first.
Exactly one founding node is explicitly authorized with `--init`:

```sh
infestation vm create --name local --init --size 2 \
  --tailnet-domain YOUR-TAILNET.ts.net --tailscale-auth-key-file secrets/tsauth
infestation azure create --name cloud --size 1 \
  --tailnet-domain YOUR-TAILNET.ts.net --tailscale-auth-key-file secrets/tsauth
```

These calls can run on different workstations. Each creates nodes on exactly one
provider and records only its own machines. Use distinct group names in the
shared tailnet. The first call authorizes its first node; the second call creates
no CA, cluster token or SQL bootstrap credential. Ignition passes `--init` only
to the designated helper. The flag grants authority, rather than forcing a fresh
database. Hostname suffixes do not grant authority.

The initializer waits for three listening database participants, including itself
and two peers, before the first init RPC. An explicit single-node lab profile is
the exception. Existing database identity and recorded intent prevent fresh init
on subsequent starts. If another founding CA is discovered, enrollment stops.
Never designate two independent initializers: a partition can hide the conflict.

`create` always installs CockroachDB and K3s. By default K3s runs as a server;
`--agent` selects a worker without an API server. `--agent --init` is rejected
before state creation, downloads or provisioning. Agents still host a database,
participate in the three-database bootstrap threshold and share enrollment
material. They never initialize SQL or advertise the API Service.

SQL bootstrap explicitly targets three replicas, all voting, for application
data and every named system range, including the system database. This overrides
[CockroachDB's five-replica system defaults](https://docs.cockroachlabs.com/docs/v26.2/configure-replication-zones#num_replicas).
Adaptive increases remain outstanding in [TODO.md](../TODO.md). Bootstrap runs
once; changing its SQL does not update already initialized clusters.

New profiles currently pin K3s to `v1.37.1+k3s1`, using the
[published Flatcar extension](https://github.com/flatcar/sysext-bakery/releases/tag/k3s-v1.37.1%2Bk3s1).
Complete the 1.36 upgrade across existing servers before moving to 1.37,
following the [K3s upgrade requirements](https://docs.k3s.io/upgrades/manual).
The [one-instance QEMU upgrade command](upgrading.md) applies this target through
a retained-state reset. Cluster-wide coordination and other providers remain
outstanding.

Azure uses one shared VMSS profile per create call. Before Tailscale enrollment,
the helper checks IMDS against the configured group/set/region, derives
`NAME-<instance-id>`, and updates the hostname, K3s and tailnet identities.
Instance 0 retains `--init` only when the group was created with it. All other
instances clear the init command and remove their temporary SQL root copies.
Database advertise addresses and locality are supplied after runtime discovery.
See [Azure VMSS](azure-vmss.md).

There is no automatic election or initializer failover. A future one-time election
must agree on a durable target; seeing three peers or ranking IPs is insufficient.

## First boot

Ignition installs node configuration, credentials and systemd services. A pinned
Go container builds the helper from an immutable source commit before enrollment.
Host Tailscale then enrolls the node and supplies its runtime address. CockroachDB
and K3s start after host preparation; the container uses Quad100 for tailnet DNS.

After enrollment, the helper discovers online `tag:roach` peers in the supplied
tailnet using `tailscale status --json`. It probes a helper-owned HTTP endpoint
on port **7444**, bound to a Tailscale IPv4 address. This is separate from K3s
(6443) and CockroachDB (26257). Policy must allow cluster peers to reach 7444;
no public listener, Tailscale API key or node-to-node SSH permission is needed.

`GET /v1/join` provides cluster settings, the K3s token, public database CA, shared
wildcard database node leaf/key and Kine client leaf/key. It never provides CA
signing keys, SQL root/admin client keys or enrollment auth keys. All tailnet
members are administrators by design. HTTP travels inside Tailscale/WireGuard;
the server rejects non-tailnet source addresses and responses disable caching.
Discovery uses the DNS name, tags and stable ID supplied by Tailscale, not an IP
ranking. See [Tailscale status fields](https://github.com/tailscale/tailscale/blob/main/ipn/ipnstate/ipnstate.go).

The joiner validates the bundle, pins it in root-only
`/var/lib/infestation/join.json`, installs the leaves, and supplies runtime
Cockroach join seeds and the K3s token before those services start. Existing
credentials and pins cannot be silently replaced. Every enrolled node serves
the bundle, so later joins can use another member when the initializer is down.
`GET /v1/node` reports membership identity for runtime discovery. Shared leaf keys
match the chosen administrator boundary; rotation/revocation needs further work.

The initializer queries peers for an existing database identity, records intent
before init and saves the resulting UUID. Ambiguous init results never authorize
another init request. The marker remains on its persistent disk; losing it is an
unresolved recovery case, not permission to initialize another database.

## Startup recovery and helper compatibility

Joiners may boot before the initializer. Failed enrollment retries every fifteen
seconds without creating founding credentials. Generated discovery profiles use
systemd `Upholds` from successful preparation services to their persistent
dependents, so enrollment recovery also revives canceled CockroachDB, K3s and
membership start jobs. Readiness and access publication are driven by timers;
completing oneshots are not continuously restarted. This requires systemd 249 or
later; see [systemd's dependency documentation](https://github.com/systemd/systemd/blob/main/man/systemd.unit.xml).
Stopping an upheld service alone is temporary while its preparation service
remains active. For node shutdown, use the provider's VM stop command.

K3s has a five-minute startup timeout, a sixty-second shutdown timeout and a
fifteen-second restart delay. A process that never signals readiness or finishes
shutdown is retried rather than left indefinitely activating. These limits do
not time out CockroachDB formation or authorize fresh initialization. See
[systemd service timeouts](https://github.com/systemd/systemd/blob/main/man/systemd.service.xml).

The renderer and helper share an explicit interface version, reported by
`infestation-node --contract-version` without loading credentials or configuration.
Enrollment checks it before accepting helper output. Compatible fixes may use
different source commits; incompatible interface changes require a contract bump.
Older helpers without this interface are rejected with a compatibility error.
Publish a compatible helper revision before using newly generated profiles;
the default published `master` must include these changes. Existing Ignition and
guest binaries are not updated by rebuilding the workstation CLI.

Database startup also validates required runtime variables before running Docker.
A seeds-only environment file is rejected with the missing variable's name.
Enrollment regenerates `/run/infestation/cluster.env` from persisted node settings
on reboot; manual edits there are temporary.

Local VM status includes dependency results, queued jobs, enrollment and membership
logs, the helper build identity, and peer discovery endpoint results. Database/API
TCP probes include successfully discovered members as well as saved nodes.
An open TCP listener does not establish SQL readiness or database membership.
See [the November bootstrap troubleshooting record](bootstrap-troubleshooting.md)
for the manually recovered cluster and remaining live verification.

## Temporary SQL credential

New clusters get a DB Console account named `dashboard` with the shared
password `roachking`. The account has `VIEWCLUSTERMETADATA` for cluster metadata
in the console and `NOSQLLOGIN` to block direct SQL login. Open `https://roach-console.<tailnet-domain>/`.
Tailnet database hosts advertise the Service while their local CockroachDB readiness
check succeeds. Tailscale terminates browser HTTPS and proxies to the console on
guest loopback port 8080. The readiness check verifies the backend certificate
with the cluster CA. The loopback proxy uses encrypted HTTPS with backend
certificate verification disabled. [Tailnet setup](tailnet-policy.md)

Initial SQL setup installs the shared prototype test license embedded in
`internal/bootstrap/bootstrap.sql` before creating Kine access. This default is
for the disposable test cluster; user-supplied licensing and renewal remain in
[TODO](../TODO.md). Completed SQL setup is not replayed on restart, so this source
change does not install a license on an already bootstrapped cluster. Apply it
once using existing workstation SQL administrator credentials. CockroachDB's
[v26.2 licensing guidance](https://docs.cockroachlabs.com/docs/v26.2/licensing-faqs)
describes installation, telemetry and throttling; Kubernetes Ready alone does
not establish that the database is licensed or free of throttling.

A separate root client certificate/key has a one-hour lifetime and is delivered
only to the initializer's private profile. The CA signing key and long-lived
administrator key remain on the workstation. The node validates the temporary
credential and stages it in root-only `/run/infestation`, mounted read-only into
the host database container for SQL setup.

After Kine SQL setup succeeds, the node persists `sqlReady` and removes both
source and runtime copies of the temporary credential. Failed attempts can retry
within its lifetime. Subsequent starts use Kine credentials. Expiry requires
deliberate credential recovery; retries must not silently issue a new CA/token.
Deleting guest files does not remove copies from generated Ignition/provider
state and does not revoke the certificate.

### CockroachDB license operations

The current first-time SQL bootstrap installs the shared prototype license.
Later starts reuse the cluster settings, so an operator can replace that
license once without updating each node or regenerating profiles.

Obtain a license for your deployment from Cockroach Labs. Organization admins
can obtain eligible Free and Trial keys in the CockroachDB Cloud Console under
**Organization → Enterprise Licenses**. Contact Cockroach Labs for paid
Enterprise licensing or questions about eligibility, including clusters spread
across multiple contributors' infrastructure.
[CockroachDB v26.2 licensing](https://docs.cockroachlabs.com/docs/v26.2/licensing-faqs)

After initial SQL setup has finished, use an authorized, TLS-verified SQL
connection from the administrator workstation to set the cluster setting
`enterprise.license`. Supply the SQL statement through private input with
client history and statement recording disabled. Keep the key out of command-line
arguments, shell history, node profiles and shared logs. Use the same operation
to apply a renewed key before the current one expires.

Use the DB Console or the Prometheus
`seconds_until_enterprise_license_expiry` metric to monitor renewal. Check the
database's license and telemetry notices for throttling warnings. Free and Trial
licenses require telemetry. Verify the reporting path after setting the key and
after changes to outbound connectivity. The seven-day unlicensed grace period is
for ephemeral testing. Operation beyond that period still needs live
verification for Infestation.
[CockroachDB v26.2 licensing](https://docs.cockroachlabs.com/docs/v26.2/licensing-faqs)

## Access and publication

K3s generates its own serving/client credentials. Each server publishes a separate
root-only `/etc/infestation/kubeconfig`, replacing the server URL with the shared
API Service and retaining normal CA, hostname and client authentication checks.
The publisher retries and refreshes after source credential changes. Retrieval
uses Tailscale SSH with `core` + sudo, or the helper’s tailnet-only
`GET /v1/kubeconfig` endpoint. That endpoint exposes the same admin credentials to
tailnet administrators; Kubernetes API traffic retains normal TLS. Agent helpers
forward kubeconfig requests to a discovered server. Use `<provider> kubeconfig
--name NAME --out FILE`; the CLI writes mode 0600 and prints only the path.
Local QEMU diagnostic/access channels are also available for boot inspection.

## Verification boundary

Tests cover independent enrollment, offline restart, conflicting enrollment CAs,
credential exclusion, endpoint source checks, initializer selection, initialization intent, identity mismatch,
credential scope/lifetime, SQL retries and cleanup. A pinned database integration
test can be run explicitly:

```sh
INFESTATION_DOCKER_TEST=1 go test ./internal/nodebootstrap \
  -run '^TestPinnedSQLBootstrap$' -count=1 -v
```

The [mixed test](mixed-cluster.md) exercised the distributed topology after
repairs. The independent two-call flow has not been VM-tested. Fresh unattended
provisioning, initializer replacement, lost-marker and
quorum-loss recovery remain outstanding in [TODO.md](../TODO.md).

## VM clock synchronization

QEMU and Proxmox profiles install the checksum-pinned Flatcar Bakery chrony
4.8 extension and enable its `chronyd.service`. Azure profiles use the daemon
in the Azure OEM image. All three profiles mask `systemd-timesyncd` and supply
the same four Google Public NTP servers in `/etc/chrony/chrony.conf`. These
sources share a 24-hour leap smear. Corrections slew the guest clock, including
when chrony restarts while SQL is running. See the [Bakery extension](https://flatcar.github.io/sysext-bakery/chrony/),
[Google Public NTP](https://developers.google.com/time) and
[Cockroach Labs clock guidance](https://www.cockroachlabs.com/blog/clock-management-cockroachdb/).

Run `sudo /opt/infestation/clock-status --database` on a database VM to see the
active daemon, effective sources, selected peer, NTP offset, and CockroachDB's
median peer offset against its maximum offset. Omit `--database` on other VMs.
The median summarizes the node's peer observations and can hide an outlier.

On December 2, 2026 UTC, all three Flatcar 4757.2.4 QEMU servers synchronized
with chrony and passed API readiness. After a confirmed database drain and
power cycle, `basementline-1` synchronized again and all three nodes were Ready.
The final median CockroachDB peer offsets were +0.016 ms on `beeline-0`,
−0.064 ms on `basementline-0`, and +0.071 ms on `basementline-1`, against a
500 ms limit. The canary exercised x86-64 QEMU. Azure and arm64 have profile
coverage only.

## Standalone Kine socket verification

On December 1, 2026, stock K3s `v1.37.1+k3s1` and the pinned Kine
`2a58be55e8e4e18f23f68b5b99b95698739e36f7` passed an isolated container
test. The amd64 source build used the profile’s pinned builder, with a
temporary install directory and a builder UID matching its owner. The binary
reported the expected Git revision, and a second invocation reused the cached
build. K3s reached `/readyz` over its API and created a ConfigMap using
`unix:///run/infestation-kine/kine.sock` as its datastore. The socket had
mode `0600`. After restarting only Kine, K3s read the original value and
updated the ConfigMap. This transport test used a disposable SQLite file
behind Kine. The generated VM profiles use CockroachDB with verified TLS.
Fresh VM bootstrap, cross-server reads and offline reboot with this option
still need live verification.
