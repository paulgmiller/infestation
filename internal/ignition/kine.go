package ignition

import (
	"context"
	"fmt"
	"net/http"

	"github.com/coreos/ignition/v2/config/v3_3/types"
)

const kineRepo = "paulgmiller/kine"
const kineRef = "a2c72ac68324cbf7c8577f24928428076133f479"
const kineSocket = "unix:///run/infestation-kine/kine.sock"

func ResolveKineCommit(ctx context.Context) (string, error) {
	return resolveSourceCommit(ctx, kineRepo, kineRef, http.DefaultClient)
}

func kineBuildFile(commit, builder string) (types.File, error) {
	if !sourceCommitPattern.MatchString(commit) {
		return types.File{}, fmt.Errorf("Kine source must be a resolved 40-character commit")
	}
	script, err := guestBuildScript(commit, builder, "https://github.com/"+kineRepo+".git", "kine", "kine", ".")
	if err != nil {
		return types.File{}, err
	}
	return File("/opt/infestation/build-kine", []byte(script), 0755), nil
}

func standaloneKineProfile(doc *types.Config, endpoint, commit, builder string, enroll bool) error {
	build, err := kineBuildFile(commit, builder)
	if err != nil {
		return err
	}
	doc.Storage.Files = append(doc.Storage.Files, build)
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
