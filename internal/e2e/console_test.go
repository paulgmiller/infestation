package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/paulgmiller/infestation/internal/consoleprobe"
	"github.com/paulgmiller/infestation/internal/fsutil"
)

func TestConsoleProbeRunUsesAllDirectedGuestResults(t *testing.T) {
	t.Setenv("TAILSCALE_AUTH_KEY", "tskey-auth-TEST")
	t.Setenv("PATH", t.TempDir()) // The console path needs neither kubectl nor tailscale here.
	o := Options{Name: "check", StateDir: filepath.Join(t.TempDir(), "state"), Domain: "example.ts.net", Accel: "tcg", Timeout: time.Minute, ConsoleProbes: true}
	nodes := []string{"checks-0", "checks-1", "checks-2"}
	var actions []string
	invoke := func(_ context.Context, args []string, _ io.Writer) error {
		actions = append(actions, args[1])
		if args[1] != "create" {
			return nil
		}
		i := slices.Index(args, "--e2e-console-probe-id")
		if i < 0 || !consoleprobe.ValidRunID(args[i+1]) || !slices.Contains(args, "--autostart=false") {
			return fmt.Errorf("create did not receive a scoped probe configuration")
		}
		group := filepath.Join(o.StateDir, "checks")
		if err := fsutil.WriteFile(filepath.Join(group, "nodes.json"), []byte("{}"), 0600); err != nil {
			return err
		}
		for _, source := range nodes {
			var log strings.Builder
			fmt.Fprintln(&log, "unrelated console text containing tskey-auth-DO-NOT-REPORT")
			for _, target := range nodes {
				if source != target {
					fmt.Fprintln(&log, consoleprobe.Prefix, args[i+1], source, target, "ok ok")
				}
			}
			if err := fsutil.WriteFile(filepath.Join(group, source, "console.log"), []byte(log.String()), 0600); err != nil {
				return err
			}
		}
		return nil
	}
	var out bytes.Buffer
	if err := runLifecycle(context.Background(), o, &out, invoke); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(actions, []string{"create", "stop", "remove"}) {
		t.Fatalf("unexpected lifecycle actions %v", actions)
	}
	var report consoleReport
	if err := fsutil.ReadJSON(filepath.Join(o.StateDir, "console-probes.json"), &report); err != nil || report.Version != 1 || len(report.Peers) != 6 {
		t.Fatalf("invalid saved probe results %+v: %v", report, err)
	}
	if strings.Contains(out.String(), "tskey-auth") || !strings.Contains(out.String(), "PASS: console peer probes") {
		t.Fatal("run printed unsanitized console content or omitted the result")
	}
}

func TestConsoleProbeCollectorRejectsStaleMalformedAndPartialRecords(t *testing.T) {
	const (
		source = "checks-0"
		target = "checks-1"
		run    = "00000000000000000000000000000000"
	)
	record := func(id, from, to, outcome string) string {
		return fmt.Sprintln(consoleprobe.Prefix, id, from, to, outcome)
	}
	log := strings.Repeat("x", consoleReadLimit+1) + "\n" +
		record(run, source, target, "ok ok") +
		record(run, source, target, "fail ok") +
		record("stale", source, target, "ok ok") +
		record(run, source, target, "ok ok extra") +
		record(run, source, source, "ok ok") +
		record(run, source, "secret-value", "ok ok") +
		record(run, target, "checks-2", "ok ok") +
		strings.TrimSuffix(record(run, source, "checks-2", "ok ok"), "\n")
	dir := t.TempDir()
	if err := fsutil.WriteFile(filepath.Join(dir, "checks", source, "console.log"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	report, ready, err := collectConsoleProbes(root, "checks", run)
	want := []peerReport{{Source: source, Target: target, SQL: false, Kubernetes: true}}
	if err != nil || ready || !slices.Equal(report.Peers, want) {
		t.Fatalf("unexpected result %+v, ready=%t: %v", report, ready, err)
	}
}

func TestReadConsolePreservesAWholeRecordAtTheReadBoundary(t *testing.T) {
	dir := t.TempDir()
	const line = "first full line\n"
	content := "skip this line\n" + line + strings.Repeat("x", consoleReadLimit-len(line))
	if err := os.WriteFile(filepath.Join(dir, "console.log"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got, err := readConsole(root, "console.log")
	if err != nil || !strings.HasPrefix(got, line) || len(got) != consoleReadLimit {
		t.Fatal("collector dropped a complete boundary line", err)
	}
	if err := os.Symlink("console.log", filepath.Join(dir, "linked.log")); err != nil {
		t.Fatal(err)
	}
	if _, err := readConsole(root, "linked.log"); err == nil {
		t.Fatal("collector followed a symlink")
	}
	if err := os.Chmod(filepath.Join(dir, "console.log"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConsole(root, "console.log"); err == nil {
		t.Fatal("collector accepted a non-private console")
	}
}
