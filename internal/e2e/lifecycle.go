// Package e2e runs explicit live provisioning and recovery checks.
package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"time"

	"github.com/paulgmiller/infestation/internal/cli"
	"github.com/paulgmiller/infestation/internal/ignition"
	"github.com/paulgmiller/infestation/internal/image"
	"github.com/paulgmiller/infestation/internal/vm"
)

type commandRunner func(context.Context, []string, io.Writer) error

// Run provisions exactly three servers and shuts down all attempted groups on
// success, failure or cancellation. Disks are deleted after a successful stop
// unless Preserve is set.
// Private ownership state and logs remain retained.
func Run(ctx context.Context, o Options, out io.Writer) (result error) {
	out = &lockedWriter{Writer: out}
	logger := progressLogger(out)
	finish := startStage(ctx, logger, "run")
	defer func() { finish(result) }()
	if err := o.validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	// Resolve shared inputs once before concurrent creates. All nodes use the same
	// helper commit, and local groups cannot race while publishing a base image.
	if err := timedStage(ctx, logger, "resolve_helper", func() error {
		commit, err := ignition.ResolveHelperSource(ctx, o.HelperSourceRef)
		if err == nil {
			o.HelperSourceRef = commit
		}
		return err
	}); err != nil {
		return err
	}
	if err := timedStage(ctx, logger, "prepare_local_image", func() error {
		if o.BaseImage != "" {
			return nil
		}
		var err error
		o.BaseImage, err = image.Prepare(ctx, filepath.Join(vm.DefaultStateDir(), "images"), vm.FlatcarVersion)
		return err
	}, slog.Bool("provided", o.BaseImage != "")); err != nil {
		return err
	}
	return runLifecycle(ctx, o, out, cli.Run)
}

func runLifecycle(ctx context.Context, o Options, out io.Writer, invoke commandRunner) (result error) {
	if err := o.validate(); err != nil {
		return err
	}
	out = &lockedWriter{Writer: out}
	logger := progressLogger(out)
	var probeID string
	if o.ConsoleProbes {
		var nonce [16]byte
		rand.Read(nonce[:])
		probeID = hex.EncodeToString(nonce[:])
	} else {
		for _, tool := range []string{"kubectl", "tailscale"} {
			if _, err := exec.LookPath(tool); err != nil {
				return fmt.Errorf("%s is required", tool)
			}
		}
	}
	state := o.StateDir
	var err error
	if state == "" {
		state, err = os.MkdirTemp("", "inf-life-")
	} else {
		err = os.Mkdir(state, 0700)
	}
	if err != nil {
		return fmt.Errorf("reserve private E2E state: %w", err)
	}
	fmt.Fprintln(out, "Private ownership state retained at", state)
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	name := o.Name
	if name == "" {
		name = fmt.Sprintf("life-%d", time.Now().Unix())
	}
	plans := lifecycleGroups(name, o.SSH != "", o.Azure)
	seed := plans[0].name
	restart := plans[len(plans)-1]
	restartInstance := strconv.Itoa(restart.size - 1)
	domain := o.Domain
	command := func(args ...string) error { return invoke(ctx, args, out) }
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 8*time.Minute)
		defer done()
		err := timedStage(cleanup, logger, "final_shutdown", func() error {
			var failures []error
			removed := true
			fmt.Fprintln(out, "Shutting down all test VMs")
			for _, plan := range plans {
				group := plan.name
				// These records are written before provider resources can be created.
				record := "nodes.json"
				if plan.provider == "azure" {
					record = "azure-scaleset.json"
				}
				if _, err := os.Stat(filepath.Join(state, group, record)); os.IsNotExist(err) {
					continue
				}
				err := timedStage(cleanup, logger, "shutdown_group", func() error {
					return invoke(cleanup, append(plan.args("stop", state), "--allow-outage"), out)
				}, slog.String("group", group))
				if err != nil {
					removed = false
					failures = append(failures, fmt.Errorf("shutdown %s failed; test VMs, disks and state retained: %w", group, err))
					continue
				}
				if !o.Preserve {
					err := timedStage(cleanup, logger, "remove_group", func() error {
						args := append(plan.args("remove", state), "--abandon-cluster")
						if plan.provider == "vm" {
							args = append(args, "--delete-disks")
						}
						return invoke(cleanup, args, out)
					}, slog.String("group", group))
					if err != nil {
						removed = false
						failures = append(failures, fmt.Errorf("remove %s failed; disks and state retained for inspection: %w", group, err))
					}
				}
			}
			// Only run-local downloads are disposable. Shared image caches and
			// images backing overlays retained after a removal failure stay intact.
			if !o.Preserve && removed {
				if err := os.RemoveAll(filepath.Join(state, "images")); err != nil {
					failures = append(failures, fmt.Errorf("remove test images: %w", err))
				}
			}
			if o.Preserve {
				fmt.Fprintln(out, "Test disks and images preserved at", state)
			}
			return errors.Join(failures...)
		})
		result = errors.Join(result, err)
		if result == nil && o.ConsoleProbes {
			fmt.Fprintln(out, "PASS: console peer probes and final shutdown")
		} else if result == nil {
			fmt.Fprintln(out, "PASS: VM lifecycle and final shutdown")
		} else {
			fmt.Fprintln(out, "FAIL: VM lifecycle or final shutdown; private state retained at", state)
		}
	}()
	create := func(plan createPlan) (err error) {
		finish := startStage(ctx, logger, "create_group", slog.String("group", plan.name),
			slog.String("provider", plan.provider), slog.Int("size", plan.size), slog.Bool("remote", plan.ssh || plan.provider == "azure"))
		defer func() { finish(err) }()
		args := plan.createArgs(o, state)
		if o.ConsoleProbes {
			args = append(args, "--e2e-console-probe-id", probeID, "--autostart=false")
		}
		if err := command(args...); err != nil {
			return fmt.Errorf("create %s: %w; state retained", plan.name, err)
		}
		return nil
	}
	fmt.Fprintln(out, "Creating three servers across the selected compute hosts")
	if err := timedStage(ctx, logger, "create_groups", func() error {
		var creates sync.WaitGroup
		failures := make([]error, len(plans))
		for i, plan := range plans {
			creates.Go(func() { failures[i] = create(plan) })
		}
		creates.Wait()
		return errors.Join(failures...)
	}); err != nil {
		return err
	}
	if o.ConsoleProbes {
		return timedStage(ctx, logger, "console_peer_probes", func() error {
			return waitConsoleProbes(ctx, state, seed, probeID, out)
		})
	}
	if err := timedStage(ctx, logger, "wait_initial_cluster", func() error {
		return command("vm", "wait", "--name", seed, "--state-dir", state, "--wait", "25m")
	}); err != nil {
		return err
	}
	kube := filepath.Join(state, seed, "kubeconfig")
	certs := filepath.Join(state, seed, "pki", "admin")
	probe := restart.name + "-" + restartInstance
	var survivors []string
	for _, plan := range plans {
		for i := range plan.size {
			node := fmt.Sprintf("%s-%d", plan.name, i)
			if node != probe {
				survivors = append(survivors, node)
			}
		}
	}
	all := append(append([]string{}, survivors...), probe)
	run := func(tool string, args ...string) (string, error) {
		child, done := context.WithTimeout(ctx, 20*time.Second)
		defer done()
		output, err := exec.CommandContext(child, tool, args...).Output()
		// Do not log raw command output, kubeconfigs, or authentication failures.
		if err != nil {
			return "", fmt.Errorf("%s probe failed", tool)
		}
		return string(output), nil
	}
	kubectl := func(args ...string) (string, error) {
		return run("kubectl", append([]string{"--kubeconfig", kube, "--request-timeout=12s"}, args...)...)
	}
	sql := func(host, query string) ([][]string, error) {
		return lifecycleSQL(ctx, certs, host+"."+domain+":26257", query)
	}
	wait := func(check func() error) error {
		deadline := time.NewTimer(8 * time.Minute)
		defer deadline.Stop()
		for {
			if err := check(); err == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("lifecycle context expired: %w", ctx.Err())
			case <-deadline.C:
				return fmt.Errorf("lifecycle health did not converge; inspect retained state")
			case <-time.After(5 * time.Second):
			}
		}
	}
	// Write unique test data through the node that will be stopped; access it
	// through survivors while it is off and through the same node after restart.
	if err := timedStage(ctx, logger, "prepare_sql_data", func() error {
		return wait(func() error {
			_, err := sql(probe, "CREATE DATABASE IF NOT EXISTS lifecycle; CREATE TABLE IF NOT EXISTS lifecycle.public.probe (id INT PRIMARY KEY, value STRING); UPSERT INTO lifecycle.public.probe VALUES (1, 'before-stop')")
			return err
		})
	}); err != nil {
		return err
	}
	// The host-level database and the Kubernetes API/Kine must each serve writes.
	health := func(nodes []string) error {
		for _, node := range nodes {
			if _, err := kubectl("--server=https://"+node+"."+domain+":6443", "get", "--raw=/readyz"); err != nil {
				return err
			}
			result, err := sql(node, "SELECT value FROM lifecycle.public.probe WHERE id=1")
			if err != nil || !reflect.DeepEqual(result, [][]string{{"before-stop"}}) {
				return fmt.Errorf("SQL persisted-data probe failed on %s", node)
			}
			if _, err := sql(node, "UPSERT INTO lifecycle.public.probe VALUES (2, 'serving')"); err != nil {
				return err
			}
		}
		raw, err := kubectl("--server=https://"+nodes[0]+"."+domain+":6443", "get", "nodes", "-o", "json")
		if err != nil {
			return err
		}
		return lifecycleNodesReady([]byte(raw), nodes)
	}
	if err := timedStage(ctx, logger, "wait_initial_health", func() error { return wait(func() error { return health(all) }) }); err != nil {
		return err
	}
	// Capture the actual Tailscale identity and Cockroach node/store identities.
	identity := func() ([][]string, error) {
		return sql(probe, "SELECT node_id, store_id FROM crdb_internal.kv_store_status ORDER BY node_id, store_id")
	}
	before, err := identity()
	if err != nil || len(before) != 3 {
		return fmt.Errorf("expected three Cockroach node/store identities")
	}
	var tailBefore map[string]json.RawMessage
	raw, err := run("tailscale", "ssh", "core@"+probe+"."+domain, "tailscale", "status", "--json", "--peers=false")
	if err != nil || json.Unmarshal([]byte(raw), &tailBefore) != nil {
		return fmt.Errorf("cannot capture Tailscale identity")
	}
	selfBefore := tailBefore["Self"]
	// A ConfigMap update exercises K3s's persisted Kine datastore during outage.
	if _, err := kubectl("create", "configmap", "lifecycle-probe", "--from-literal=value=before-stop"); err != nil {
		return err
	}
	// Wait for actual three-voter placement on every range, including system
	// and Kine ranges, before taking one store offline. Ready nodes alone do
	// not establish that replication has converged.
	replicated := func() error {
		rows, err := sql(survivors[0], "SELECT count(*) AS total, count(*) FILTER (WHERE COALESCE(array_length(voting_replicas, 1), 0) = 3 AND COALESCE(array_length(learner_replicas, 1), 0) = 0) AS ready FROM crdb_internal.ranges_no_leases")
		if err != nil {
			return err
		}
		if len(rows) != 1 || len(rows[0]) != 2 {
			return fmt.Errorf("invalid range replication response")
		}
		total, err := strconv.Atoi(rows[0][0])
		if err != nil || total == 0 || rows[0][0] != rows[0][1] {
			return fmt.Errorf("three-voter replication has not converged")
		}
		return nil
	}
	if err := timedStage(ctx, logger, "wait_initial_replication", func() error { return wait(replicated) }); err != nil {
		return err
	}
	fmt.Fprintln(out, "Stopping only the selected instance; retaining the other two servers")
	if err := timedStage(ctx, logger, "stop_restart_target", func() error {
		return command(restart.restartArgs("stop", state, restartInstance)...)
	}, slog.String("group", restart.name), slog.String("instance", restartInstance)); err != nil {
		return err
	}
	if err := timedStage(ctx, logger, "survivor_outage", func() error {
		// Require repeated success throughout a minute, rather than one lucky probe.
		until := time.Now().Add(time.Minute)
		for time.Now().Before(until) {
			if err := health(survivors); err != nil {
				return fmt.Errorf("surviving cluster failed during outage: %w", err)
			}
			if _, err := sql(survivors[0], "UPSERT INTO lifecycle.public.probe VALUES (3, 'during-stop')"); err != nil {
				return err
			}
			if _, err := kubectl("--server=https://"+survivors[0]+"."+domain+":6443", "patch", "configmap", "lifecycle-probe", "--type=merge", "-p", `{"data":{"value":"during-stop"}}`); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
			}
		}
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Starting the same saved VM and checking recovery")
	if err := timedStage(ctx, logger, "restart_target", func() error {
		return command(restart.restartArgs("start", state, restartInstance)...)
	}, slog.String("group", restart.name), slog.String("instance", restartInstance)); err != nil {
		return err
	}
	if err := timedStage(ctx, logger, "wait_recovered_health", func() error { return wait(func() error { return health(all) }) }); err != nil {
		return err
	}
	if err := timedStage(ctx, logger, "wait_recovered_replication", func() error { return wait(replicated) }); err != nil {
		return err
	}
	if err := timedStage(ctx, logger, "verify_recovery", func() error {
		after, err := identity()
		if err != nil || !reflect.DeepEqual(before, after) {
			return fmt.Errorf("Cockroach node/store identities changed across restart")
		}
		persisted, err := sql(probe, "SELECT value FROM lifecycle.public.probe WHERE id=3")
		if err != nil || !reflect.DeepEqual(persisted, [][]string{{"during-stop"}}) {
			return fmt.Errorf("SQL writes during outage not visible after restart")
		}
		raw, err = kubectl("--server=https://"+probe+"."+domain+":6443", "get", "configmap", "lifecycle-probe", "-o", "jsonpath={.data.value}")
		if err != nil || raw != "during-stop" {
			return fmt.Errorf("restarted API did not show the Kine write made during the outage")
		}
		raw, err = run("tailscale", "ssh", "core@"+probe+"."+domain, "tailscale", "status", "--json", "--peers=false")
		var tailAfter map[string]json.RawMessage
		if err != nil || json.Unmarshal([]byte(raw), &tailAfter) != nil {
			return fmt.Errorf("cannot capture restarted Tailscale identity")
		}
		// Self includes online/traffic fields; compare the stable ID separately.
		var oldSelf, newSelf struct {
			ID      string
			DNSName string
		}
		if json.Unmarshal(selfBefore, &oldSelf) != nil || json.Unmarshal(tailAfter["Self"], &newSelf) != nil || oldSelf.ID == "" || oldSelf != newSelf {
			return fmt.Errorf("Tailscale identity changed across restart")
		}
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Lifecycle assertions passed; shutting down test VMs")
	return nil
}

func lifecycleNodesReady(raw []byte, expected []string) error {
	var result struct {
		Items []struct {
			Metadata struct{ Name string }
			Status   struct {
				Conditions []struct{ Type, Status string }
			}
		}
	}
	if json.Unmarshal(raw, &result) != nil {
		return fmt.Errorf("invalid Kubernetes node response")
	}
	for _, name := range expected {
		ready := false
		for _, node := range result.Items {
			if node.Metadata.Name == name {
				for _, condition := range node.Status.Conditions {
					if condition.Type == "Ready" && condition.Status == "True" {
						ready = true
					}
				}
			}
		}
		if !ready {
			return fmt.Errorf("node %s is not Ready", name)
		}
	}
	return nil
}

// Parallel provider commands share progress output, including callers that use
// an in-memory buffer. Serialize writes without buffering away live progress.
type lockedWriter struct {
	sync.Mutex
	io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.Lock()
	defer w.Unlock()
	return w.Writer.Write(p)
}

type createPlan struct {
	name, provider string
	size           int
	founding, ssh  bool
}

func lifecycleGroups(name string, ssh, azure bool) []createPlan {
	plans := []createPlan{{name: name + "s", provider: "vm", size: 3, founding: true}}
	if ssh {
		plans[0].size--
		plans = append(plans, createPlan{name: name + "j", provider: "vm", size: 1, ssh: true})
	}
	if azure {
		plans[0].size--
		plans = append(plans, createPlan{name: name + "a", provider: "azure", size: 1})
	}
	return plans
}

func (p createPlan) args(action, state string) []string {
	return []string{p.provider, action, "--name", p.name, "--state-dir", state}
}

func (p createPlan) restartArgs(action, state, instance string) []string {
	args := p.args(action, state)
	if p.provider == "vm" {
		args = append(args, "--instance", instance)
		if action == "start" {
			args = append(args, "--wait", "15m")
		}
	}
	return args
}

func (p createPlan) createArgs(o Options, state string) []string {
	args := append(p.args("create", state), "--tailnet-domain", o.Domain, "--wait", "0", "--size", strconv.Itoa(p.size))
	if p.founding {
		args = append(args, "--init")
	}
	if o.AuthKeyFile != "" {
		args = append(args, "--tailscale-auth-key-file", o.AuthKeyFile)
	}
	if o.HelperSourceRef != "" {
		args = append(args, "--helper-source-ref", o.HelperSourceRef)
	}
	if p.provider == "azure" {
		for _, option := range []struct{ flag, value string }{
			{"--subscription", o.AzureSubscription}, {"--region", o.AzureRegion}, {"--sku", o.AzureSKU},
		} {
			if option.value != "" {
				args = append(args, option.flag, option.value)
			}
		}
		return args
	}
	args = append(args, "--accel", o.Accel)
	image := o.BaseImage
	if p.ssh {
		args = append(args, "--ssh", o.SSH)
		if o.SSHStateDir != "" {
			args = append(args, "--ssh-state-dir", o.SSHStateDir)
		}
		image = o.SSHBaseImage
	}
	if image != "" {
		args = append(args, "--base-image", image)
	}
	return args
}
