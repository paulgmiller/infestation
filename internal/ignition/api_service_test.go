package ignition

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateAPIServiceReadinessAndMaintenance(t *testing.T) {
	dir := t.TempDir()
	script := strings.NewReplacer(
		"/var/lib/infestation/api-service", dir+"/state",
		"/run/infestation-api-service", dir+"/run",
		"/usr/bin/tailscale", dir+"/tailscale",
		"/usr/local/bin/k3s", dir+"/k3s",
		"sleep 5", dir+"/next-poll",
	).Replace(string(apiServiceScript))
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("api-service", script)
	write("tailscale", `#!/bin/sh
printf '%s\n' "$*" >> "$TEST_API_DIR/commands"
case "$*" in
    "serve drain svc:k8s-api") test ! -f "$TEST_API_DIR/fail-drain" ;;
esac
`)
	write("k3s", `#!/bin/sh
printf 'probe %s\n' "$*" >> "$TEST_API_DIR/commands"
test "$(cat "$TEST_API_DIR/poll")" != 3
`)
	write("next-poll", `#!/bin/sh
poll=$(cat "$TEST_API_DIR/poll")
echo $((poll + 1)) > "$TEST_API_DIR/poll"
test "$poll" -lt 6
`)
	t.Setenv("TEST_API_DIR", dir)
	invoke := func(args string) ([]byte, error) {
		return exec.Command("/bin/sh", filepath.Join(dir, "api-service"), args).CombinedOutput()
	}
	readCommands := func() string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, "commands"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	write("poll", "0\n")
	if output, err := invoke("monitor"); err == nil || !strings.Contains(string(output), "API advertised") ||
		!strings.Contains(string(output), "API withdrawn") {
		t.Fatalf("expected readiness, withdrawal and recovery before test ticker exit; output=%q err=%v", output, err)
	}
	const check = "probe kubectl --kubeconfig=/etc/rancher/k3s/k3s.yaml --server=https://127.0.0.1:6443 --request-timeout=4s get --raw=/readyz\n"
	const drain = "serve drain svc:k8s-api\n"
	const publish = "serve --yes --service=svc:k8s-api --tcp=443 tcp://127.0.0.1:6443\nserve advertise svc:k8s-api\n"
	want := drain + strings.Repeat(check, 3) + publish + check + drain + strings.Repeat(check, 3) + publish
	if got := readCommands(); got != want {
		t.Fatalf("unexpected readiness and forwarding sequence:\n%s", got)
	}

	write("fail-drain", "")
	if _, err := invoke("hold"); err == nil {
		t.Fatal("hold did not report failed withdrawal")
	}
	mode, err := os.Stat(filepath.Join(dir, "state", "maintenance"))
	if err != nil || mode.Mode().Perm() != 0600 {
		t.Fatal("failed hold must leave private persistent intent", err)
	}
	if err := os.Remove(filepath.Join(dir, "fail-drain")); err != nil {
		t.Fatal(err)
	}
	write("poll", "0\n")
	write("commands", "")
	_, _ = invoke("monitor")
	if got := readCommands(); got != strings.Repeat(drain, 8) {
		t.Fatalf("maintenance must prevent probes and advertisement after service restart:\n%s", got)
	}
	if output, err := invoke("resume"); err != nil {
		t.Fatalf("resume: %s, %v", output, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state", "maintenance")); !os.IsNotExist(err) {
		t.Fatalf("maintenance intent remains after resume: %v", err)
	}
	write("poll", "4\n")
	write("commands", "")
	_, _ = invoke("monitor")
	if got := readCommands(); got != drain+strings.Repeat(check, 3)+publish {
		t.Fatalf("resume must require stable local readiness:\n%s", got)
	}
}
