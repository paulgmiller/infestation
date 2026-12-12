package ignition

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/nodebootstrap"
	"github.com/paulgmiller/infestation/internal/testutil"
)

func TestStandaloneKineJoinProfiles(t *testing.T) {
	for _, tc := range []struct {
		name          string
		optIn, worker bool
	}{
		{"standalone server", true, false},
		{"agent", true, true},
		{"stock server", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testutil.Config()
			c.DiscoverPeers = true
			c.Tailscale = &cluster.Tailscale{Version: "v1.104.2", Domain: "example.ts.net"}
			n := cluster.Node{Name: "joining", IP: "192.0.2.4", DatastoreHost: "2001:db8::1"}
			if tc.worker {
				n.Role, n.ServerURL, n.DatastoreHost = "worker", "https://api.example.ts.net:443", ""
			}
			c.Nodes = []cluster.Node{n}
			b := Bootstrap{HelperSourceCommit: strings.Repeat("a", 40), TailscaleAuthKey: "tskey-auth-TEST"}
			if tc.optIn {
				b.KineCommit = strings.Repeat("b", 40)
			}
			doc, err := Render(c, n, t.TempDir(), "", b)
			if err != nil {
				t.Fatal(err)
			}
			conf := profileScript(t, doc, "/etc/rancher/k3s/config.yaml")
			unit := unitText(doc, "infestation-kine.service")
			var cfg nodebootstrap.Config
			if err := json.Unmarshal([]byte(profileScript(t, doc, "/etc/infestation/bootstrap.json")), &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.KineMux != (tc.optIn && !tc.worker) || cfg.KineMux != strings.Contains(unit, "mux://") {
				t.Fatal("bootstrap mux setting and rendered Kine endpoint disagree")
			}
			if !tc.optIn || tc.worker {
				wantSQL := !tc.worker
				if unit != "" || strings.Contains(conf, kineSocket) || strings.Contains(conf, "postgres://") != wantSQL {
					t.Fatal("unexpected datastore configuration")
				}
				for _, f := range doc.Storage.Files {
					if f.Path == "/opt/infestation/build-kine" {
						t.Fatal("unexpected Kine build")
					}
				}
				return
			}
			if !strings.Contains(conf, kineSocket) || strings.Contains(conf, "client.kine") || strings.Contains(conf, "datastore-cafile") {
				t.Fatal("invalid K3s socket configuration")
			}
			for _, want := range []string{kineSocket, "--endpoint mux://postgres://kine@[2001:db8::1]:26257/kubernetes_{database}?sslmode=verify-full&serial_normalization=sql_sequence", "--cert-file /etc/cockroach/certs/client.kine.crt", "--metrics-bind-address 0", "RuntimeDirectoryMode=0700", "After=infestation-join.service", "Restart=always"} {
				if !strings.Contains(unit, want) {
					t.Fatalf("Kine service missing %q", want)
				}
			}
			if strings.Contains(unit, "infestation-bootstrap.service") || !strings.Contains(unitText(doc, "k3s.service"), "After=infestation-kine.service") {
				t.Fatal("incorrect Kine startup ordering")
			}
			build := profileScript(t, doc, "/opt/infestation/build-kine")
			for _, want := range []string{"https://github.com/paulgmiller/kine.git " + b.KineCommit, "sha256sum -c --status kine-build.sha256", "-o /out/kine .", DefaultHelperBuilderImage} {
				if !strings.Contains(build, want) {
					t.Fatalf("Kine build missing %q", want)
				}
			}
		})
	}
}
