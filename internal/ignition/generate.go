// Package ignition renders and validates Flatcar profiles using official Ignition types.
package ignition

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	config "github.com/coreos/ignition/v2/config/v3_3"
	"github.com/coreos/ignition/v2/config/v3_3/types"
	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/fsutil"
)

func ptr[T any](v T) *T { return &v }
func File(path string, data []byte, mode int) types.File {
	return types.File{Node: types.Node{Path: path, Overwrite: ptr(true)}, FileEmbedded1: types.FileEmbedded1{Mode: ptr(mode), Contents: types.Resource{Source: ptr("data:;base64," + base64.StdEncoding.EncodeToString(data))}}}
}
func quoted(s string) string { b, _ := json.Marshal(s); return string(b) }

func Token(c cluster.Config, state string) (string, error) {
	if c.DiscoverPeers {
		if _, err := c.Initializer(); err != nil {
			return "", nil
		}
	}
	path := filepath.Join(state, "pki", "k3s-token")
	if data, err := os.ReadFile(path); err == nil {
		token := strings.TrimSpace(string(data))
		if len(token) < 16 || strings.ContainsAny(token, "\r\n") {
			return "", fmt.Errorf("invalid existing K3s token")
		}
		return token, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if len(c.Servers()) == 0 {
		return "", fmt.Errorf("workers-only configurations require the existing pki/k3s-token")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(token + "\n")
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	return token, closeErr
}

func Generate(c cluster.Config, state string, options ...Bootstrap) error {
	if err := c.Validate(); err != nil {
		return err
	}
	// Read all node credentials before writing any profiles.
	token, err := Token(c, state)
	if err != nil {
		return err
	}
	docs := map[string][]byte{}
	for _, n := range c.Nodes {
		doc, err := Render(c, n, state, token, options...)
		if err != nil {
			return fmt.Errorf("%s: %w", n.Name, err)
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		if _, rpt, err := config.Parse(raw); err != nil {
			return fmt.Errorf("invalid Ignition for %s: %v: %s", n.Name, err, rpt.String())
		}
		docs[n.Name] = append(raw, '\n')
	}
	out := filepath.Join(state, "output")
	if err := fsutil.PrivateDir(out); err != nil {
		return err
	}
	for name, raw := range docs {
		if err := fsutil.WriteFile(filepath.Join(out, name+".ign"), raw, 0600); err != nil {
			return err
		}
	}
	return nil
}

func Render(c cluster.Config, n cluster.Node, state, token string, options ...Bootstrap) (types.Config, error) {
	doc := types.Config{Ignition: types.Ignition{Version: "3.3.0"}}
	// Mask both service and socket activation, including Flatcar's image defaults.
	for _, name := range []string{"sshd.service", "sshd.socket", "ssh.service", "ssh.socket", "sshd@.service"} {
		doc.Systemd.Units = append(doc.Systemd.Units, types.Unit{Name: name, Mask: ptr(true)})
	}
	add := func(path, text string, mode int) {
		doc.Storage.Files = append(doc.Storage.Files, File(path, []byte(text), mode))
	}
	chronyProfile(&doc, c.Architecture, len(options) > 0 && options[0].ScaleSet != nil)
	add("/etc/hostname", n.Name+"\n", 0644)
	add("/etc/flatcar/update.conf", "REBOOT_STRATEGY=off\n", 0644)
	doc.Storage.Files = append(doc.Storage.Files, types.File{Node: types.Node{Path: "/etc/extensions/k3s.raw", Overwrite: ptr(true)}, FileEmbedded1: types.FileEmbedded1{Mode: ptr(0644), Contents: types.Resource{Source: ptr(fmt.Sprintf("https://extensions.flatcar.org/extensions/k3s-%s-%s.raw", c.K3sExtensionVersion, c.Architecture))}}})
	if n.Database() && c.CockroachStorage == "azure-temporary" {
		add("/opt/infestation/check-cockroach-storage", fmt.Sprintf("#!/bin/sh\nset -eu\ntest \"$(findmnt -rn -M /mnt/resource -o FSTYPE)\" = ext4\ntest \"$(findmnt -brn -M /mnt/resource -o SIZE)\" -ge %d\n", int64(c.MinDiskGiB())*1024*1024*1024), 0755)
	}
	if n.ClusterMAC != "" {
		add("/etc/systemd/network/10-lab-cluster.network", fmt.Sprintf("[Match]\nMACAddress=%s\n\n[Network]\nAddress=%s/24\nLinkLocalAddressing=no\nIPv6AcceptRA=no\n", n.ClusterMAC, n.IP), 0644)
	}
	certs := []struct {
		name string
		mode int
		uid  int
	}{{"ca.crt", 0644, 0}}
	if n.Database() {
		certs = append(certs, struct {
			name string
			mode int
			uid  int
		}{"node.crt", 0644, 0}, struct {
			name string
			mode int
			uid  int
		}{"node.key", 0400, 1000})
	}
	if !n.Worker() {
		certs = append(certs, struct {
			name string
			mode int
			uid  int
		}{"client.kine.crt", 0600, 0}, struct {
			name string
			mode int
			uid  int
		}{"client.kine.key", 0600, 0})
	}
	if (n.Database() || !n.Worker()) && (!c.DiscoverPeers || n.Init) {
		for _, entry := range certs {
			data, err := os.ReadFile(filepath.Join(state, "pki", n.Name, entry.name))
			if err != nil {
				return doc, err
			}
			file := File("/etc/cockroach/certs/"+entry.name, data, entry.mode)
			if entry.uid != 0 {
				file.User.ID = ptr(entry.uid)
			}
			doc.Storage.Files = append(doc.Storage.Files, file)
		}
	}
	standalone := !n.Worker() && len(options) > 0 && options[0].StandaloneKine
	conf := fmt.Sprintf("token: %s\nnode-name: %s\nnode-ip: %s\n", quoted(token), quoted(n.Name), quoted(n.IP))
	if n.Worker() {
		server := n.ServerURL
		if server == "" {
			servers := c.Servers()
			if len(servers) == 0 {
				return doc, fmt.Errorf("worker requires server URL")
			}
			server = "https://" + net.JoinHostPort(c.NodeAddress(servers[0]), "6443")
		}
		conf += "server: " + quoted(server) + "\n"
	} else {
		// This is a server-only flag. Agents receive the setting from the server.
		if c.Tailscale == nil {
			conf += "disable-kube-proxy: true\n"
		}
		conf += "advertise-address: " + quoted(n.IP) + "\ntls-san:\n"
		seen := map[string]bool{}
		sans := append([]string{n.IP}, c.TLSSANs...)
		if c.Tailscale != nil {
			sans = append(sans, c.NodeAddress(n))
		}
		if c.APITailnetHostname != "" {
			sans = append(sans, c.APITailnetHostname)
		}
		for _, san := range sans {
			if !seen[san] {
				conf += "  - " + quoted(san) + "\n"
				seen[san] = true
			}
		}
		host := n.DatastoreHost
		if host == "" {
			host = "127.0.0.1"
		}
		sqlEndpoint := "postgres://kine@" + net.JoinHostPort(host, "26257") + "/kubernetes?sslmode=verify-full"
		if standalone {
			if err := standaloneKineProfile(&doc, sqlEndpoint, options[0].HelperBuilderImage, c.DiscoverPeers); err != nil {
				return doc, err
			}
			conf += "datastore-endpoint: " + quoted(kineSocket) + "\n"
		} else {
			conf += "datastore-endpoint: " + quoted(sqlEndpoint) + "\n"
			conf += "datastore-cafile: /etc/cockroach/certs/ca.crt\ndatastore-certfile: /etc/cockroach/certs/client.kine.crt\ndatastore-keyfile: /etc/cockroach/certs/client.kine.key\n"
		}
		conf += "flannel-backend: none\ndisable-network-policy: true\ndisable:\n  - traefik\n  - servicelb\n"
	}
	if c.Tailscale != nil {
		conf = strings.ReplaceAll(conf, "flannel-backend: none", "flannel-backend: tailscale")
		conf += "vpn-auth-file: /etc/rancher/k3s/vpn-auth\nflannel-iface: tailscale0\n"
	}
	add("/etc/rancher/k3s/config.yaml", conf, 0600)
	if c.Tailscale != nil {
		if err := tailnetProfile(&doc, c, n, options); err != nil {
			return doc, err
		}
	}
	service := "k3s.service"
	if n.Worker() {
		service = "k3s-agent.service"
	}
	doc.Storage.Links = append(doc.Storage.Links, types.Link{Node: types.Node{Path: "/etc/systemd/system/multi-user.target.wants/" + service, Overwrite: ptr(true)}, LinkEmbedded1: types.LinkEmbedded1{Target: ptr("/usr/local/lib/systemd/system/" + service)}})
	restart := "[Unit]\nStartLimitIntervalSec=0\n[Service]\nRestart=always\nRestartSec=15s\nTimeoutStartSec=5min\nTimeoutStopSec=60s\nSendSIGKILL=yes\n"
	dropin := "10-restart.conf"
	if n.Database() {
		unit := CockroachUnit(c, n)
		doc.Systemd.Units = append(doc.Systemd.Units, types.Unit{Name: "cockroachdb.service", Enabled: ptr(true), Contents: &unit})
		restart = "[Unit]\nAfter=cockroachdb.service\nWants=cockroachdb.service\n" + restart
		dropin = "10-cockroach-dependency.conf"
	}
	if c.Tailscale != nil {
		restart = "[Unit]\nRequires=infestation-tailnet.service\nAfter=infestation-tailnet.service\n" + restart
	}
	k3sUnit := types.Unit{Name: service, Dropins: []types.Dropin{{Name: dropin, Contents: &restart}}}
	if standalone {
		dependency := "[Unit]\nWants=infestation-kine.service\nAfter=infestation-kine.service\n"
		k3sUnit.Dropins = append(k3sUnit.Dropins, types.Dropin{Name: "25-kine.conf", Contents: &dependency})
	}
	if c.Tailscale != nil {
		pre := "[Service]\nExecStartPre=/opt/infestation/infestation-node tailnet\n"
		k3sUnit.Dropins = append(k3sUnit.Dropins, types.Dropin{Name: "20-tailnet-check.conf", Contents: &pre})
	}
	doc.Systemd.Units = append(doc.Systemd.Units, k3sUnit)
	if !n.Worker() && c.APITailnetHostname != "" {
		unit := `[Unit]
Description=Advertise this K3s server through the private API TailVIP
Wants=tailscaled.service k3s.service
After=tailscaled.service k3s.service
StartLimitIntervalSec=0

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/bin/tailscale serve --service=svc:k8s-api --tcp=443 tcp://127.0.0.1:6443
Restart=on-failure
RestartSec=15s

[Install]
WantedBy=multi-user.target
`
		doc.Systemd.Units = append(doc.Systemd.Units, types.Unit{Name: "tailscale-api.service", Enabled: ptr(true), Contents: &unit})
	}
	if len(options) > 0 {
		if err := bootstrapProfile(&doc, c, n, options[0]); err != nil {
			return doc, err
		}
		if err := helperBuildProfile(&doc, options[0]); err != nil {
			return doc, err
		}
	}
	if c.DiscoverPeers {
		membershipProfile(&doc, c, n, options[0])
	}
	accessProfile(&doc, c, n)
	if c.DiscoverPeers {
		recoveryProfile(&doc, n)
	}
	return doc, nil
}

func CockroachUnit(c cluster.Config, n cluster.Node) string {
	command := "start"
	if c.SingleNodeLab {
		command = "start-single-node"
	}
	var seeds []string
	for _, node := range c.Databases() {
		seeds = append(seeds, net.JoinHostPort(c.NodeAddress(node), "26257"))
	}
	join := ""
	if !c.SingleNodeLab {
		join = " --join=" + strings.Join(seeds, ",")
	}
	locality := ""
	if n.Locality != "" {
		locality = " --locality=" + n.Locality
	}
	store, dependency, check := "/var/lib/cockroach", "", ""
	if c.CockroachStorage == "azure-temporary" {
		store = "/mnt/resource/cockroach"
		dependency = " waagent.service"
		check = "ExecStartPre=/opt/infestation/check-cockroach-storage\n"
	}
	containerDNS := ""
	if c.Tailscale != nil {
		containerDNS = " --dns=100.100.100.100"
	}
	tailnetDependency := ""
	if c.Tailscale != nil {
		tailnetDependency = "Requires=infestation-tailnet.service\nAfter=infestation-tailnet.service\n"
	}
	unit := fmt.Sprintf(`[Unit]
Description=CockroachDB host datastore
%sWants=network-online.target
After=network-online.target docker.service%s
Requires=docker.service%s
StartLimitIntervalSec=0

[Service]
Type=simple
TimeoutStartSec=0
TimeoutStopSec=120
%sExecStartPre=/usr/bin/install -d -o 1000 -g 1000 -m 0700 %s
ExecStartPre=/usr/bin/install -d -o 0 -g 0 -m 0700 /run/infestation
ExecStartPre=-/usr/bin/docker rm -f cockroachdb
ExecStart=/usr/bin/docker run --rm --name cockroachdb --network host%s --user 1000:1000 --pull=missing --log-driver=journald --mount type=bind,src=%s,dst=/cockroach/cockroach-data --mount type=bind,src=/etc/cockroach/certs,dst=/cockroach/certs,readonly --mount type=bind,src=/run/infestation,dst=/run/infestation,readonly --entrypoint=/cockroach/cockroach %s %s --certs-dir=/cockroach/certs --store=/cockroach/cockroach-data --listen-addr=0.0.0.0:26257 --advertise-addr=%s --http-addr=127.0.0.1:8080%s%s --cache=%s --max-sql-memory=%s --max-go-memory=%s --logtostderr=INFO
ExecStop=/usr/bin/docker stop --time 90 cockroachdb
Restart=always
RestartSec=10

[Install]
WantedBy=multi-user.target
`, tailnetDependency, dependency, dependency, check, store, containerDNS, store, c.CockroachImage, command, net.JoinHostPort(c.NodeAddress(n), "26257"), join, locality, c.Cache(), c.SQLMemory(), c.GoMemory())
	if c.DiscoverPeers {
		unit = strings.Replace(unit, "[Service]\n", "[Service]\nEnvironmentFile=/run/infestation/cluster.env\nExecStartPre=/opt/infestation/check-database-environment\n", 1)
		unit = strings.Replace(unit, join, " --join=${INFESTATION_SEEDS}", 1)
		unit = strings.Replace(unit, "--advertise-addr="+net.JoinHostPort(c.NodeAddress(n), "26257"), "--advertise-addr=${INFESTATION_DATABASE_ADDRESS}", 1)
		if locality != "" {
			unit = strings.Replace(unit, locality, " --locality=${INFESTATION_LOCALITY}", 1)
		}
		unit = strings.Replace(unit, "[Unit]\n", "[Unit]\nRequires=infestation-join.service\nAfter=infestation-join.service\n", 1)
	}
	return unit
}
