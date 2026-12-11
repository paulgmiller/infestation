package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paulgmiller/infestation/internal/executil"
)

type drainTestRunner func(context.Context, string, ...string) executil.Result

func (r drainTestRunner) Run(ctx context.Context, name string, args ...string) executil.Result {
	return r(ctx, name, args...)
}

func TestOutageStopKeepsParallelDrainsAndPowersOffAfterDrainFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var entered, completed atomic.Int32
	bothEntered := make(chan struct{})
	runner := drainTestRunner(func(ctx context.Context, name string, args ...string) executil.Result {
		want := []string{"ssh", args[1], "sudo", "-n", "/usr/bin/docker", "exec", "--user", "0",
			"cockroachdb", "/bin/sh", "-ec", "'" + strings.ReplaceAll(drainNodeScript, "'", "'\\''") + "'"}
		if name != "tailscale" || !reflect.DeepEqual(args, want) {
			t.Errorf("unexpected drain command: %s %v", name, args)
		}
		if entered.Add(1) == 2 {
			close(bothEntered)
		}
		select {
		case <-bothEntered:
		case <-ctx.Done():
			t.Error("drains did not overlap")
			return executil.Result{Code: 1}
		}
		completed.Add(1)
		if args[1] == "core@bad.example.ts.net" {
			return executil.Result{Code: 1, Stderr: "private output"}
		}
		return executil.Result{Stdout: "drain ok\n"}
	})
	powered := make([]bool, 3)
	var targets []stopTarget
	for i, name := range []string{"good", "bad", "off"} {
		targets = append(targets, stopTarget{
			name: name, databaseHost: name + ".example.ts.net",
			prepare: func(context.Context) (bool, error) { return name == "off", nil },
			power: func(context.Context) error {
				if completed.Load() != 2 {
					t.Error("power-off started before both drains completed")
				}
				powered[i] = true
				return nil
			},
		})
	}
	var out bytes.Buffer
	err := runStopBatch(ctx, targets, true, &out, runner)
	if !reflect.DeepEqual(powered, []bool{true, true, false}) || err != nil {
		t.Fatalf("powered = %v, err = %v", powered, err)
	}
	if !strings.Contains(out.String(), "off already stopped") || !strings.Contains(out.String(), "good stopped") {
		t.Fatalf("missing results: %s", &out)
	}
	if !strings.Contains(out.String(), "database drain unconfirmed") {
		t.Fatalf("missing overridden drain result: %s", &out)
	}
	if strings.Contains(fmt.Sprint(err, &out), "private output") {
		t.Fatal("exposed raw drain output")
	}
}

func TestRoutineStopRefusesMultipleDatabaseNodesBeforeDrain(t *testing.T) {
	target := stopTarget{
		name: "node", databaseHost: "node.example.ts.net",
		prepare: func(context.Context) (bool, error) { return false, nil },
		power: func(context.Context) error {
			t.Error("unsafe batch reached provider power-off")
			return nil
		},
	}
	runner := drainTestRunner(func(context.Context, string, ...string) executil.Result {
		t.Error("unsafe batch reached guest commands")
		return executil.Result{}
	})
	if err := runStopBatch(t.Context(), []stopTarget{target, target}, false, io.Discard, runner); err == nil ||
		!strings.Contains(err.Error(), "--allow-outage") {
		t.Fatalf("expected explicit refusal: %v", err)
	}
}

func TestRoutineStopRequiresVerifiedNativeRestartSafety(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		code       int
		wantPower  bool
		cancel     bool
	}{
		{name: "safe", body: `{"node_id":1,"is_restart_safe":true}` + "\n200", wantPower: true},
		{name: "unsafe", body: `{"node_id":1,"underreplicated_range_count":2}` + "\n503", code: 22},
		{name: "wrong node", body: `{"node_id":2,"is_restart_safe":true}` + "\n200"},
		{name: "non-OK", body: `{"node_id":1,"is_restart_safe":true}` + "\n302"},
		{name: "malformed", body: "private payload\n200"},
		{name: "command disconnected", body: `{"node_id":1,"is_restart_safe":true}` + "\n200", code: 255},
		{name: "canceled safety check", body: `{"node_id":1,"is_restart_safe":true}` + "\n200", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls []string
			runner := drainTestRunner(func(_ context.Context, _ string, args ...string) executil.Result {
				switch args[4] {
				case "/opt/infestation/infestation-node":
					calls = append(calls, "identify")
					raw, _ := json.Marshal(retirementTestIdentity(0))
					return executil.Result{Stdout: string(raw)}
				case "/usr/bin/docker":
					calls = append(calls, "drain")
					return executil.Result{Stdout: "drain ok\n"}
				case "/usr/bin/curl":
					calls = append(calls, "safety")
					if !strings.HasSuffix(args[len(args)-1], "/api/v2/health/restart_safety/") {
						t.Fatalf("unexpected safety URL %q", args[len(args)-1])
					}
					if tc.cancel {
						cancel()
					}
					return executil.Result{Code: tc.code, Stdout: tc.body, Stderr: "private diagnostic"}
				}
				t.Fatalf("unexpected remote command: %v", args)
				return executil.Result{}
			})
			target := stopTarget{
				name: "pool-0", databaseHost: "pool-0.example.ts.net",
				prepare: func(context.Context) (bool, error) { return false, nil },
				power: func(context.Context) error {
					calls = append(calls, "power")
					return nil
				},
			}
			err := runStopBatch(ctx, []stopTarget{target}, false, io.Discard, runner)
			want := []string{"identify", "drain", "safety"}
			if tc.wantPower {
				want = append(want, "power")
			}
			if !reflect.DeepEqual(calls, want) || (err == nil) != tc.wantPower || strings.Contains(fmt.Sprint(err), "private") {
				t.Fatalf("calls = %v, error = %v", calls, err)
			}
		})
	}
}

func TestStopBatchPowerOffOverlapsAndReportsFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var started atomic.Int32
	bothStarted := make(chan struct{})
	var targets []stopTarget
	for _, name := range []string{"first", "second"} {
		targets = append(targets, stopTarget{
			name: name, prepare: func(context.Context) (bool, error) { return false, nil },
			power: func(ctx context.Context) error {
				if started.Add(1) == 2 {
					close(bothStarted)
				}
				select {
				case <-bothStarted:
				case <-ctx.Done():
					t.Error("power-offs did not overlap")
					return ctx.Err()
				}
				if name == "first" {
					return fmt.Errorf("provider rejected request")
				}
				return nil
			},
		})
	}
	var out bytes.Buffer
	err := runStopBatch(ctx, targets, false, &out, nil)
	if err == nil || !strings.Contains(err.Error(), "first: power-off unconfirmed") ||
		!strings.Contains(out.String(), "second stopped") {
		t.Fatalf("output = %q, err = %v", &out, err)
	}
}

type azureStopFake struct {
	azureFake
	instances []azureInstance
	powered   chan string
}

func (f *azureStopFake) Instances(context.Context, azureScaleSet) ([]azureInstance, error) {
	return f.instances, nil
}

func (f *azureStopFake) DeallocateInstance(_ context.Context, _ azureScaleSet, id string) error {
	f.powered <- id
	return nil
}

func TestAzureStopUsesOwnedInstancesAndSkipsDeallocated(t *testing.T) {
	o, _ := removalState(t, "azure")
	_, set, err := loadAzureSet(o)
	if err != nil {
		t.Fatal(err)
	}
	client := &azureStopFake{
		instances: []azureInstance{
			{InstanceID: "1", Statuses: []azureStatus{{Code: "PowerState/running"}}},
			{InstanceID: "0", Statuses: []azureStatus{{Code: "PowerState/deallocated"}}},
		},
		powered: make(chan string, 2),
	}
	var drains atomic.Int32
	runner := drainTestRunner(func(_ context.Context, _ string, args ...string) executil.Result {
		if !strings.HasPrefix(args[1], "core@pool-1.") {
			t.Errorf("wrong drain target: %v", args)
		}
		switch args[4] {
		case "/opt/infestation/infestation-node":
			raw, _ := json.Marshal(retirementTestIdentity(1))
			return executil.Result{Stdout: string(raw)}
		case "/usr/bin/curl":
			return executil.Result{Stdout: `{"node_id":2,"is_restart_safe":true}` + "\n200"}
		}
		drains.Add(1)
		return executil.Result{Stdout: "drain ok\n"}
	})
	if err := stopAzureGroup(context.Background(), o, set, io.Discard, client, runner); err != nil {
		t.Fatal(err)
	}
	if drains.Load() != 1 || len(client.powered) != 1 || <-client.powered != "1" {
		t.Fatal("stop operated on an unexpected instance")
	}
	client.instances[1].InstanceID = "7"
	o.AllowOutage = true
	if err := stopAzureGroup(context.Background(), o, set, io.Discard, client, runner); err == nil ||
		drains.Load() != 1 || len(client.powered) != 0 {
		t.Fatal("mismatched inventory allowed guest or provider actions", err)
	}
}
