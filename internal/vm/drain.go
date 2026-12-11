package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paulgmiller/infestation/internal/executil"
	"github.com/paulgmiller/infestation/internal/retirement"
)

const stopParallelism = 4

// v26.2.7's RPC CLI ignores --user=node and selects client.root filenames.
// These temporary aliases present the existing node leaf, which Drain accepts;
// they do not supply a root credential or alter the certificate's identity.
// https://github.com/cockroachdb/cockroach/blob/v26.2.7/pkg/cli/rpc_clients.go
// https://github.com/cockroachdb/cockroach/blob/v26.2.7/pkg/rpc/auth.go
const drainNodeScript = `set -eu
drain_certs=$(mktemp -d)
trap 'rm -rf -- "$drain_certs"' EXIT
ln -s /cockroach/certs/ca.crt "$drain_certs/ca.crt"
ln -s /cockroach/certs/node.crt "$drain_certs/client.root.crt"
ln -s /cockroach/certs/node.key "$drain_certs/client.root.key"
/cockroach/cockroach node drain --self --host=localhost:26257 --certs-dir="$drain_certs" --drain-wait=90s
`

type stopTarget struct {
	name, databaseHost string
	prepare            func(context.Context) (bool, error) // true when already off
	power              func(context.Context) error
	close              func()
}

func drainDatabase(ctx context.Context, runner executil.Runner, host string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result := runner.Run(ctx, "tailscale", "ssh", "core@"+host, "sudo", "-n",
		"/usr/bin/docker", "exec", "--user", "0", "cockroachdb", "/bin/sh", "-ec",
		"'"+strings.ReplaceAll(drainNodeScript, "'", "'\\''")+"'")
	if err := ctx.Err(); err != nil {
		return err
	}
	if result.Code != 0 {
		return fmt.Errorf("CockroachDB drain failed (SSH/command exit %d)", result.Code)
	}
	if !slices.Contains(strings.Split(strings.ReplaceAll(result.Stdout, "\r\n", "\n"), "\n"), "drain ok") {
		return fmt.Errorf("CockroachDB did not confirm drain completion")
	}
	return nil
}

func identifyStopDatabase(ctx context.Context, runner executil.Runner, target stopTarget) (retirement.Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var identity retirement.Identity
	if err := retirementCall(ctx, runner, target.databaseHost, "--identify", &identity); err != nil {
		return identity, err
	}
	if err := ctx.Err(); err != nil {
		return identity, err
	}
	if retirement.ValidateIdentity(identity) != nil || identity.Name != target.name ||
		identity.Address != net.JoinHostPort(target.databaseHost, "26257") {
		return identity, fmt.Errorf("database identity does not match the owned node")
	}
	return identity, nil
}

func verifyRestartSafety(ctx context.Context, runner executil.Runner, host, nodeID string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// The pinned endpoint requires no API session. Keep it on the guest's loopback
	// listener and validate the server with the installed CockroachDB CA.
	// https://github.com/cockroachdb/cockroach/blob/v26.2.7/pkg/server/api_v2.go#L400-L545
	result := runner.Run(ctx, "tailscale", "ssh", "core@"+host, "sudo", "-n", "/usr/bin/curl",
		"-q", "--silent", "--show-error", "--fail-with-body", "--max-time", "20", "--max-filesize", "4096", "--write-out", "'\\n%{http_code}'",
		"--noproxy", "127.0.0.1", "--cacert", "/etc/cockroach/certs/ca.crt",
		"https://127.0.0.1:8080/api/v2/health/restart_safety/")
	if err := ctx.Err(); err != nil {
		return err
	}
	var report struct {
		NodeID            int64 `json:"node_id"`
		Safe              bool  `json:"is_restart_safe"`
		UnavailableRanges int64 `json:"unavailable_range_count"`
		Underreplicated   int64 `json:"underreplicated_range_count"`
		Leaders           int64 `json:"raft_leadership_on_node_count"`
		UndrainedStores   int64 `json:"store_not_draining_count"`
	}
	lastLine := strings.LastIndexByte(result.Stdout, '\n')
	if lastLine < 0 || lastLine > 4096 || json.Unmarshal([]byte(result.Stdout[:lastLine]), &report) != nil ||
		report.NodeID <= 0 || strconv.FormatInt(report.NodeID, 10) != nodeID {
		return fmt.Errorf("CockroachDB restart safety could not be verified (SSH/command exit %d)", result.Code)
	}
	status := result.Stdout[lastLine+1:]
	if status == "503" && !report.Safe {
		return fmt.Errorf("CockroachDB refused restart safety (unavailable ranges %d, underreplicated ranges %d, local Raft leaders %d, undrained stores %d)",
			report.UnavailableRanges, report.Underreplicated, report.Leaders, report.UndrainedStores)
	}
	if result.Code != 0 || status != "200" || !report.Safe || report.UnavailableRanges != 0 ||
		report.Underreplicated != 0 || report.Leaders != 0 || report.UndrainedStores != 0 {
		return fmt.Errorf("CockroachDB restart safety could not be verified (SSH/command exit %d)", result.Code)
	}
	return nil
}

func runStopBatch(ctx context.Context, targets []stopTarget, allowOutage bool, out io.Writer, runner executil.Runner) error {
	type outcome struct {
		off                                       bool
		nodeID                                    string
		inspectErr, drainErr, safetyErr, powerErr error
	}
	results := make([]outcome, len(targets))
	defer func() {
		for _, target := range targets {
			if target.close != nil {
				target.close()
			}
		}
	}()
	if allowOutage {
		fmt.Fprintln(out, "Outage permitted: restart-safety checks are skipped and power-off may proceed after an unconfirmed database drain.")
	}
	parallelStopPhase(len(targets), func(i int) {
		target, result := targets[i], &results[i]
		if err := ctx.Err(); err != nil {
			result.inspectErr = err
			return
		}
		result.off, result.inspectErr = target.prepare(ctx)
	})
	if !allowOutage {
		var databaseTargets []int
		for i, target := range targets {
			if target.databaseHost != "" && !results[i].off {
				databaseTargets = append(databaseTargets, i)
			}
		}
		if len(databaseTargets) > 1 {
			return fmt.Errorf("routine stop requires a single running database node; select one instance or explicitly permit an outage with --allow-outage")
		}
		if len(databaseTargets) == 1 {
			i := databaseTargets[0]
			if results[i].inspectErr == nil {
				identity, err := identifyStopDatabase(ctx, runner, targets[i])
				if err != nil {
					return fmt.Errorf("%s: power-off skipped before database drain: %w", targets[i].name, err)
				}
				results[i].nodeID = identity.NodeID
			}
		}
	}
	parallelStopPhase(len(targets), func(i int) {
		target, result := targets[i], &results[i]
		if result.inspectErr == nil && !result.off && target.databaseHost != "" {
			result.drainErr = drainDatabase(ctx, runner, target.databaseHost)
		}
	})
	parallelStopPhase(len(targets), func(i int) {
		target, result := targets[i], &results[i]
		if result.off || result.inspectErr != nil || (result.drainErr != nil && !allowOutage) {
			return
		}
		if !allowOutage && target.databaseHost != "" {
			result.safetyErr = verifyRestartSafety(ctx, runner, target.databaseHost, result.nodeID)
			if result.safetyErr != nil {
				return
			}
		}
		result.powerErr = ctx.Err()
		if result.powerErr == nil {
			result.powerErr = target.power(ctx)
		}
	})

	var failures []error
	for i, target := range targets {
		result := results[i]
		switch {
		case result.inspectErr != nil:
			failures = append(failures, fmt.Errorf("%s: power-off skipped: %w", target.name, result.inspectErr))
		case result.off:
			fmt.Fprintf(out, "%s already stopped; disk retained\n", target.name)
		case result.drainErr != nil && !allowOutage:
			failures = append(failures, fmt.Errorf("%s: power-off skipped; database may be partially drained: %w", target.name, result.drainErr))
		case result.safetyErr != nil:
			failures = append(failures, fmt.Errorf("%s: power-off skipped; database was drained: %w", target.name, result.safetyErr))
		default:
			drainState := "database drain confirmed"
			if target.databaseHost == "" {
				drainState = "no managed database"
			} else if result.drainErr != nil {
				drainState = fmt.Sprintf("database drain unconfirmed (%v)", result.drainErr)
			}
			if result.powerErr != nil {
				failures = append(failures, fmt.Errorf("%s: power-off unconfirmed; %s: %w", target.name, drainState, result.powerErr))
			} else {
				fmt.Fprintf(out, "%s stopped; disk retained; %s\n", target.name, drainState)
			}
		}
	}
	return errors.Join(failures...)
}

func parallelStopPhase(count int, action func(int)) {
	var workers sync.WaitGroup
	limit := make(chan struct{}, stopParallelism)
	for i := range count {
		limit <- struct{}{}
		workers.Go(func() {
			defer func() { <-limit }()
			action(i)
		})
	}
	workers.Wait()
}

func qemuStopTarget(o Options, host string) stopTarget {
	var dir string
	var lock *os.File
	return stopTarget{
		name: o.Name, databaseHost: host,
		prepare: func(ctx context.Context) (bool, error) {
			var err error
			dir, _, err = load(o)
			if err != nil {
				return false, err
			}
			lock, err = lockMachine(dir)
			if err != nil {
				return false, err
			}
			present, err := inspectQEMUStop(ctx, dir, o.Name)
			if err != nil {
				return false, err
			}
			if !present {
				return true, setResume(dir, false)
			}
			return false, nil
		},
		power: func(ctx context.Context) error { return stopQEMULocked(ctx, dir, o.Name, io.Discard) },
		close: func() {
			if lock != nil {
				lock.Close()
			}
		},
	}
}

func stopQEMUGroup(ctx context.Context, o Options, out io.Writer) error {
	dir, config, err := loadCluster(o)
	if err != nil {
		return err
	}
	provider, err := groupProvider(dir)
	if err != nil {
		return err
	}
	if provider != "qemu" {
		return fmt.Errorf("use azure stop for Azure-owned nodes")
	}
	nodes, err := selectedQEMUNodes(config, o.Instance)
	if err != nil {
		return err
	}
	targets := make([]stopTarget, 0, len(nodes))
	for _, node := range nodes {
		var host string
		if node.Database() {
			host = config.NodeAddress(node)
		}
		targets = append(targets, qemuStopTarget(Options{Name: node.Name, StateDir: dir}, host))
	}
	return runStopBatch(ctx, targets, o.AllowOutage, out, executil.OSRunner{})
}
