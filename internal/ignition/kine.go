package ignition

import (
	"fmt"

	"github.com/coreos/ignition/v2/config/v3_3/types"
)

const kineCommit = "997e8b40fadefd844989238a2fc2f05287e82f84"
const kineSocket = "unix:///run/infestation-kine/kine.sock"

func standaloneKineProfile(doc *types.Config, endpoint, builder string, enroll bool) error {
	script, err := guestBuildScript(kineCommit, builder, "https://github.com/paulgmiller/kine.git", "kine", "kine", ".")
	if err != nil {
		return err
	}
	doc.Storage.Files = append(doc.Storage.Files, File("/opt/infestation/build-kine", []byte(script), 0755))
	enrollment := ""
	if enroll {
		enrollment = "Requires=infestation-join.service\nAfter=infestation-join.service\n"
	}
	// Bootstrap prepares SQL and then waits for the API. Kine must retry
	// independently while the initializer is still running.
	unit := fmt.Sprintf(`[Unit]
Description=Kine datastore for the local K3s API server
Wants=network-online.target docker.service
After=network-online.target docker.service
%sStartLimitIntervalSec=0

[Service]
RuntimeDirectory=infestation-kine
RuntimeDirectoryMode=0700
UMask=0077
ExecStartPre=/opt/infestation/build-kine
TimeoutStartSec=30min
ExecStart=/opt/infestation/kine --listen-address %s --endpoint %s --ca-file /etc/cockroach/certs/ca.crt --cert-file /etc/cockroach/certs/client.kine.crt --key-file /etc/cockroach/certs/client.kine.key --metrics-bind-address 0
Restart=always
RestartSec=5s

[Install]
WantedBy=multi-user.target
`, enrollment, kineSocket, endpoint)
	doc.Systemd.Units = append(doc.Systemd.Units, types.Unit{Name: "infestation-kine.service", Enabled: ptr(true), Contents: &unit})
	return nil
}
