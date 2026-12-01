# Kine automatic compaction / CockroachDB commit failure

Upstream report: [k3s-io/kine#850](https://github.com/k3s-io/kine/issues/850).

Observed 2026-11-25 UTC with Kine v0.17.1, Kubernetes apiserver v0.37.0,
Go 1.26.8 and CockroachDB v26.2.7. This is a custom sustained-write test using
Kine's upstream compatibility-test adapter. It does not change production code.

Two independent runs with automatic compaction exited 1 on the same fatal
`Transaction commit failed` / `RETRY_SERIALIZABLE` / `SQLSTATE 40001` path as the
live cluster. The first completed four compaction batches before failing; the
second failed before its first successful batch. Automatic compaction disabled:
the 60-second baseline passed with 3,892 writes. Each test creates a fresh database.
No distributed CockroachDB cluster, Kubernetes API server or Tailscale is needed.


## Kine v0.17.6 verification

The same workload and adapter patch were run against Kine **v0.17.6**
(commit `996a20703d390919b7eba7317a814817b7c80629`), keeping apiserver v0.37.0,
CockroachDB v26.2.7 and database resource settings unchanged. Production Kine
code was unmodified. Separate fresh-database processes produced:

| Case | Result | Duration | Writes / error |
| --- | --- | ---: | --- |
| Compaction disabled | Passed | 64.27 s including setup | 5,172 writes over the 60-second workload |
| Automatic compaction, run 1 | Exit 1 | 14.02 s including setup | Fatal commit, SQLSTATE 40001 |
| Automatic compaction, run 2 | Exit 1 | 13.37 s including setup | Fatal commit, SQLSTATE 40001 |

Both failures occurred before a successful compaction batch was logged.
The v0.17.6 changes therefore did not prevent this reproduction.
Local logs: `/tmp/infestation-kine-v0176-results/`; summary: `summary.json`.
For this version, use the v0.17.6 tag in the clone command below; the same
adapter patch applies unchanged.

## Run in an isolated workspace

Requires Git, Go and Docker. The database below is insecure and contains only
synthetic test data. Ensure localhost ports 26257 and 8080 are unused. The
container uses host networking but binds both listeners to localhost.

```sh
git clone --branch v0.17.1 --depth 1 https://github.com/k3s-io/kine.git kine
git clone --branch v0.37.0 --depth 1 https://github.com/kubernetes/apiserver.git apiserver
```

Apply [testserver.patch](testserver.patch) to the Kine checkout. Copy
[automatic_compaction_experiment_test.go.txt](automatic_compaction_experiment_test.go.txt)
to `apiserver/pkg/storage/etcd3/automatic_compaction_experiment_test.go`.
In the apiserver checkout, replace imports of
`k8s.io/apiserver/pkg/storage/etcd3/testserver` with
`github.com/k3s-io/kine/pkg/testserver`, as upstream Kine's test runner does.
Point Go's module replacement at the **absolute** Kine checkout path:

```sh
go mod edit -replace github.com/k3s-io/kine=/absolute/path/to/kine
go mod tidy
GOMAXPROCS=2 GOMEMLIMIT=768MiB go test -p=2 -c -tags nats -o ./etcd3-repro.test ./pkg/storage/etcd3

docker run --detach --name kine-auto-repro-db --network host --memory 3g --cpus 2 \
  cockroachdb/cockroach:v26.2.7 start-single-node --insecure \
  --listen-addr=127.0.0.1:26257 --http-addr=127.0.0.1:8080 \
  --store=type=mem,size=1GiB --cache=256MiB --max-sql-memory=256MiB --max-go-memory=768MiB
```

Wait until `docker exec kine-auto-repro-db cockroach sql --insecure --host=127.0.0.1:26257 --execute='SELECT 1'`
succeeds. Run each case in its own process:

```sh
export KINE_ENDPOINT='postgres://root@127.0.0.1:26257/postgres?sslmode=disable&serial_normalization=sql_sequence'
export GOMAXPROCS=2 GOMEMLIMIT=768MiB
unset KINE_TEST_AUTOCOMPACT_INTERVAL
./etcd3-repro.test -test.v -test.run='^TestAutomaticCompactionCockroachSoak$' -test.count=1 -test.timeout=100s > baseline.log 2>&1
KINE_TEST_AUTOCOMPACT_INTERVAL=100ms ./etcd3-repro.test -test.v -test.run='^TestAutomaticCompactionCockroachSoak$' -test.count=1 -test.timeout=100s > automatic.log 2>&1
```

The test starts four concurrent writers, each updating 64 keys, for up to 60
seconds. The patch enables automatic compaction with zero jitter and 1,000
retained revisions. Both the accelerated interval and the custom workload are
experimental choices; they do not establish production failure frequency.

The unmodified adapter uses zero retained revisions. In this experiment,
enabling the timer alone completed one initial batch and then stalled at
`compactRev=2 targetCompactRev=2`, so that configuration did not exercise repeated
compaction. A short existing `TestGuaranteedUpdateWithConflict` also passed
three baseline and ten timer-enabled runs.

Expected failure excerpt:

```text
level=fatal msg="Transaction commit failed: ERROR: restart transaction:
TransactionRetryWithProtoRefreshError: TransactionRetryError: retry txn
(RETRY_SERIALIZABLE - failed preemptive refresh due to encountered recently written committed value ...)
... key=/Table/.../\"compact_rev_key\" iso=Serializable ... (SQLSTATE 40001)"
```

Check the exact `SQLSTATE 40001` text; searching only `40001` can match fractional
timestamps in trace logs. Cleanup the disposable test database:

```sh
docker rm --force kine-auto-repro-db
```

Source references: [upstream adapter](https://github.com/k3s-io/kine/blob/v0.17.1/pkg/testserver/test_server.go),
[compaction transaction](https://github.com/k3s-io/kine/blob/v0.17.1/pkg/logstructured/sqllog/sql.go),
[fatal commit helper](https://github.com/k3s-io/kine/blob/v0.17.1/pkg/drivers/generic/tx.go).
