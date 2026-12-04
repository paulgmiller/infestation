package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCLIRequiresExplicitRunAndValidInputs(t *testing.T) {
	t.Setenv("TAILSCALE_AUTH_KEY", "tskey-auth-TEST")
	t.Setenv("AZURE_SUBSCRIPTION_ID", "")
	for _, args := range [][]string{nil, {"--help"}, {"run", "--help"}} {
		called := false
		cmd := newCommand(func(context.Context, Options, io.Writer) error { called = true; return nil })
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		if err := cmd.ExecuteContext(context.Background()); err != nil || called {
			t.Fatal("help invoked provisioning", err)
		}
	}
	for _, args := range [][]string{{"run"}, {"run", "--tailnet-domain", "bad"}, {"run", "--tailnet-domain", "example.ts.net", "--timeout=-1m"}, {"run", "--tailnet-domain", "example.ts.net", "--ssh-state-dir", "/remote"}, {"run", "--tailnet-domain", "example.ts.net", "--azure"}, {"run", "--tailnet-domain", "example.ts.net", "--azure-region", "westus2"}} {
		called := false
		cmd := newCommand(func(context.Context, Options, io.Writer) error { called = true; return nil })
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.ExecuteContext(context.Background()); err == nil || called {
			t.Fatal("invalid invocation reached provisioning", args, err)
		}
	}
	var got Options
	cmd := newCommand(func(_ context.Context, o Options, _ io.Writer) error { got = o; return nil })
	cmd.SetArgs([]string{"run", "--tailnet-domain", "example.ts.net", "--ssh", "compute", "--azure", "--azure-subscription", "test-subscription", "--azure-region", "westus2", "--azure-sku", "test-sku", "--timeout", "10m", "--preserve"})
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.SSH != "compute" || !got.Azure || got.AzureSubscription != "test-subscription" || got.AzureRegion != "westus2" || got.AzureSKU != "test-sku" || got.Timeout != 10*time.Minute || got.Accel != "kvm" || !got.Preserve {
		t.Fatal("flags not passed to runner")
	}
}

func TestConcurrentCreatesFinishBeforeFailureCleanup(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"kubectl", "tailscale"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("unused"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", root)
	t.Setenv("TAILSCALE_AUTH_KEY", "tskey-auth-TEST")
	o := Options{Name: "check", StateDir: filepath.Join(root, "run"), Domain: "example.ts.net", Accel: "tcg", Timeout: time.Minute, SSH: "compute", Azure: true, AzureSubscription: "test-subscription"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	creates, stops, removes := 0, 0, 0
	var both sync.WaitGroup
	both.Add(3)
	allDone := make(chan struct{})
	go func() { both.Wait(); close(allDone) }()
	invoke := func(ctx context.Context, args []string, out io.Writer) error {
		if args[1] == "create" {
			mu.Lock()
			creates++
			mu.Unlock()
			var name, size string
			hasInit, hasSSH := false, false
			for i, arg := range args {
				if arg == "--init" {
					hasInit = true
				}
				if arg == "--ssh" {
					hasSSH = args[i+1] == "compute"
				}
				if arg == "--name" {
					name = args[i+1]
				}
				if arg == "--size" {
					size = args[i+1]
				}
			}
			if hasInit != (name == "checks") || hasSSH != (name == "checkj") {
				return fmt.Errorf("wrong initializer or remote target")
			}
			if size != "1" || (args[0] == "azure") != (name == "checka") {
				return fmt.Errorf("wrong group capacity or provider")
			}
			if args[0] == "azure" {
				joined := strings.Join(args, " ")
				if !strings.Contains(joined, "--subscription test-subscription") || strings.Contains(joined, "--accel") {
					return fmt.Errorf("wrong Azure provision flags")
				}
			}
			dir := filepath.Join(o.StateDir, name)
			if err := os.Mkdir(dir, 0700); err != nil {
				return err
			}
			record := "nodes.json"
			if args[0] == "azure" {
				record = "azure-scaleset.json"
			}
			if err := os.WriteFile(filepath.Join(dir, record), []byte("{}"), 0600); err != nil {
				return err
			}
			// All creates must overlap; concurrent output also exercises progress safety.
			fmt.Fprintln(out, "Creating", name)
			both.Done()
			select {
			case <-allDone:
			case <-time.After(3 * time.Second):
				return fmt.Errorf("creates did not overlap")
			}
			cancel()
			return context.Canceled
		}
		if args[1] == "remove" {
			removes++
			joined := strings.Join(args, " ")
			if ctx.Err() != nil || !strings.Contains(joined, "--abandon-cluster") ||
				(args[0] == "azure" && (args[3] != "checka" || strings.Contains(joined, "--delete-disks"))) ||
				(args[0] == "vm" && (args[3] != "checkj" || !strings.Contains(joined, "--delete-disks"))) {
				t.Fatal("invalid disk cleanup", args, ctx.Err())
			}
			return nil
		}
		if args[1] != "stop" {
			return fmt.Errorf("unexpected lifecycle action")
		}
		select {
		case <-allDone:
		default:
			return fmt.Errorf("cleanup raced unfinished creates")
		}
		mu.Lock()
		stops++
		mu.Unlock()
		if ctx.Err() != nil {
			return fmt.Errorf("cleanup inherited canceled context")
		}
		if args[len(args)-1] != "--allow-outage" || (args[0] == "azure") != (args[3] == "checka") {
			return fmt.Errorf("cleanup lost shutdown option")
		}
		if args[3] == "checks" {
			return io.ErrUnexpectedEOF
		}
		return nil
	}

	var out bytes.Buffer
	err := runLifecycle(ctx, o, &out, invoke)
	if err == nil || creates != 3 || stops != 3 || removes != 2 || !strings.Contains(err.Error(), "shutdown checks failed") || !errors.Is(err, context.Canceled) {
		t.Fatal("cleanup did not retain the failed group and remove the stopped group", err, creates, stops, removes)
	}
	if strings.Contains(out.String(), "PASS:") {
		t.Fatal("cleanup failure reported success")
	}
	if _, err := os.Stat(filepath.Join(o.StateDir, "checks", "nodes.json")); err != nil {
		t.Fatal("cleanup removed ownership state")
	}
}

func TestCleanupDiskPolicy(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		preserve, removeFails, stopFails bool
	}{
		{name: "delete by default"},
		{name: "preserve", preserve: true},
		{name: "failed shutdown keeps disks and backing images", stopFails: true},
		{name: "failed removal keeps backing images", removeFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, tool := range []string{"kubectl", "tailscale"} {
				if err := os.WriteFile(filepath.Join(root, tool), []byte("unused"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", root)
			t.Setenv("TAILSCALE_AUTH_KEY", "tskey-auth-TEST")
			o := Options{Name: "check", StateDir: filepath.Join(root, "run"), Domain: "example.ts.net", Accel: "tcg", Timeout: time.Minute, Preserve: tc.preserve}
			image := filepath.Join(o.StateDir, "images", "base.qcow2")
			disk := filepath.Join(o.StateDir, "checks", "disk.qcow2")
			stopped, removed := false, false
			invoke := func(_ context.Context, args []string, _ io.Writer) error {
				switch args[1] {
				case "create":
					for _, p := range []string{image, disk, filepath.Join(o.StateDir, "checks", "nodes.json")} {
						if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(p, []byte("test"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					return io.ErrUnexpectedEOF
				case "stop":
					stopped = true
					if tc.stopFails {
						return io.ErrUnexpectedEOF
					}
					return nil
				case "remove":
					if !stopped {
						t.Fatal("removal before shutdown")
					}
					removed = true
					if tc.removeFails {
						return io.ErrClosedPipe
					}
					return os.Remove(disk)
				default:
					t.Fatal("unexpected action", args)
					return nil
				}
			}
			err := runLifecycle(context.Background(), o, io.Discard, invoke)
			if err == nil || !stopped || removed != (!tc.preserve && !tc.stopFails) {
				t.Fatal("incorrect cleanup", err, stopped, removed)
			}
			if tc.stopFails && !strings.Contains(err.Error(), "shutdown checks failed") {
				t.Fatal("lost shutdown error", err)
			}
			if tc.removeFails && !strings.Contains(err.Error(), "remove checks failed") {
				t.Fatal("lost removal error", err)
			}
			for _, p := range []string{image, disk} {
				_, err := os.Stat(p)
				if tc.preserve || tc.removeFails || tc.stopFails {
					if err != nil {
						t.Fatal("lost retained artifact", p, err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatal("artifact not deleted", p, err)
				}
			}
			if _, err := os.Stat(filepath.Join(o.StateDir, "checks", "nodes.json")); err != nil {
				t.Fatal("lost ownership state", err)
			}
		})
	}
}
