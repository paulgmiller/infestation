package vm

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	config "github.com/coreos/ignition/v2/config/v3_3"
	"github.com/coreos/ignition/v2/config/v3_3/types"
	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/consoleprobe"
	"github.com/paulgmiller/infestation/internal/ignition"
)

var probeNodeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func addConsoleProbes(raw []byte, group PreparedGroup, source string) ([]byte, error) {
	if !consoleprobe.ValidRunID(group.ConsoleProbeID) || !cluster.ValidTailnetDomain(group.ConsoleProbeDomain) || !probeNodeName.MatchString(source) {
		return nil, fmt.Errorf("invalid E2E console probe identity")
	}
	doc, report, err := config.Parse(raw)
	if err != nil || report.IsFatal() {
		return nil, fmt.Errorf("invalid private profile for E2E console probes")
	}
	var peers []string
	for _, node := range group.Nodes {
		if !probeNodeName.MatchString(node.Name) {
			return nil, fmt.Errorf("invalid E2E console probe peer")
		}
		if node.Name != source {
			peers = append(peers, node.Name)
		}
	}
	const script = `#!/bin/sh
set -eu
for peer in %s; do
  host="$peer.%s"
  sql=fail
  api=fail
  if /usr/bin/timeout 8s /usr/bin/docker exec --user 0 cockroachdb /cockroach/cockroach sql --url "postgresql://kine@$host:26257/defaultdb?sslmode=verify-full&sslrootcert=/cockroach/certs/ca.crt&sslcert=/cockroach/certs/client.kine.crt&sslkey=/cockroach/certs/client.kine.key" --execute 'SELECT 1' >/dev/null 2>&1; then
    sql=ok
  fi
  if /usr/bin/timeout 8s /usr/local/bin/k3s kubectl --kubeconfig=/etc/rancher/k3s/k3s.yaml --server="https://$host:6443" --request-timeout=5s get --raw=/readyz >/dev/null 2>&1; then
    api=ok
  fi
  printf '\n%s %s %s %%s %%s %%s\n' "$peer" "$sql" "$api" >/dev/ttyS0
done
`
	doc.Storage.Files = append(doc.Storage.Files, ignition.File("/opt/infestation/e2e-peer-probe", []byte(fmt.Sprintf(script, strings.Join(peers, " "), group.ConsoleProbeDomain, consoleprobe.Prefix, group.ConsoleProbeID, source)), 0700))
	unit := `[Unit]
Description=Emit read-only peer probe outcomes for the isolated E2E run
After=tailscaled.service k3s.service

[Service]
Type=oneshot
ExecStart=/opt/infestation/e2e-peer-probe
TimeoutStartSec=45s
`
	timer := `[Unit]
Description=Refresh isolated E2E peer probe outcomes

[Timer]
OnBootSec=20s
OnUnitInactiveSec=15s

[Install]
WantedBy=timers.target
`
	yes := true
	doc.Systemd.Units = append(doc.Systemd.Units, types.Unit{Name: "infestation-e2e-peer-probe.service", Contents: &unit}, types.Unit{Name: "infestation-e2e-peer-probe.timer", Contents: &timer, Enabled: &yes})
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("cannot encode private E2E console probe profile")
	}
	if _, report, err := config.Parse(encoded); err != nil || report.IsFatal() {
		return nil, fmt.Errorf("cannot validate private E2E console probe profile")
	}
	return encoded, nil
}
