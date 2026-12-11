package ignition

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coreos/ignition/v2/config/v3_3/types"
	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/testutil"
)

func TestAccessPublisherRefreshesPrivateCredentialsAtomically(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "managed.yaml")
	target := filepath.Join(dir, "published", "kubeconfig")
	k3s := filepath.Join(dir, "k3s")
	if err := os.WriteFile(k3s, []byte(`#!/bin/sh
set -eu
test "$1 $2 $4 $5 $6" = "kubectl --kubeconfig config set-cluster default"
test "$7" = "--server=https://k8s-api.example.ts.net:443"
test "$8" = "--tls-server-name=kubernetes.default.svc.cluster.local"
if grep -q 'broken' "$3"; then
    echo 'SECRET: invalid managed kubeconfig' >&2
    exit 1
fi
printf '%s\n' "$7" "$8" >>"$3"
`), 0700); err != nil {
		t.Fatal(err)
	}
	var doc types.Config
	accessProfile(&doc, cluster.Config{Tailscale: &cluster.Tailscale{Domain: "example.ts.net"}, APITailnetHostname: "k8s-api.example.ts.net"}, cluster.Node{Name: "seed"})
	_, encoded, _ := strings.Cut(*doc.Storage.Files[0].Contents.Source, ",")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/etc/rancher/k3s/k3s.yaml", source, "/etc/infestation", filepath.Dir(target), "/usr/local/bin/k3s", k3s).Replace(string(raw))
	publish := func(contents string) ([]byte, error) {
		t.Helper()
		if err := os.WriteFile(source, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh")
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		after, readErr := os.ReadFile(source)
		if readErr != nil || string(after) != contents {
			t.Fatal("publisher changed the K3s-managed kubeconfig", readErr)
		}
		return out, err
	}
	for _, credential := range []string{"initial-test-key\n", "renewed-test-key\n"} {
		if output, err := publish(credential); err != nil || len(output) != 0 {
			t.Fatal("publishing private kubeconfig failed", err)
		}
		data, err := os.ReadFile(target)
		info, statErr := os.Stat(target)
		if err != nil || statErr != nil || !strings.HasPrefix(string(data), credential) || info.Mode().Perm() != 0600 {
			t.Fatal("publisher failed to replace the private credentials", err, statErr)
		}
	}
	if output, err := publish("broken"); err == nil || strings.Contains(string(output), "SECRET") {
		t.Fatal("publisher leaked a raw error or accepted an invalid update", err)
	}
	data, err := os.ReadFile(target)
	if err != nil || !strings.HasPrefix(string(data), "renewed-test-key\n") {
		t.Fatal("failed publication did not preserve the last complete credentials", err)
	}
}

func TestPortableAccessPreservesManagedConfigAndTLS(t *testing.T) {
	c := testutil.Config()
	c.Tailscale = &cluster.Tailscale{Domain: "example.ts.net"}
	c.APITailnetHostname = "k8s-api.example.ts.net"
	var doc types.Config
	accessProfile(&doc, c, c.Nodes[0])
	if len(doc.Storage.Files) != 1 {
		t.Fatal("missing publisher")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*doc.Storage.Files[0].Contents.Source, "data:;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, required := range []string{"/usr/local/bin/k3s kubectl", "cp \"$source\" \"$tmp\"", "--server=https://k8s-api.example.ts.net:443", "--tls-server-name=kubernetes.default.svc.cluster.local", "chmod 0600", "mv -fT \"$tmp\" /etc/infestation/kubeconfig"} {
		if !strings.Contains(text, required) {
			t.Fatal("missing publication guard", required)
		}
	}
	if strings.Contains(text, "insecure-skip") || strings.Contains(text, "blob.core") {
		t.Fatal("unexpected TLS bypass or cloud dependency")
	}
	doc = types.Config{}
	accessProfile(&doc, c, cluster.Node{Role: "worker"})
	if len(doc.Storage.Files) != 0 {
		t.Fatal("worker publishes admin config")
	}
}
