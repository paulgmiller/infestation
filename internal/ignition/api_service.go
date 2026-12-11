package ignition

import _ "embed"

//go:embed api-service.sh
var apiServiceScript []byte

const apiServicePath = "/opt/infestation/api-service"

const apiServiceUnit = `[Unit]
Description=Reconcile the private Kubernetes API advertisement
Wants=tailscaled.service
After=tailscaled.service
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=/opt/infestation/api-service monitor
ExecStopPost=/opt/infestation/api-service withdraw
Restart=on-failure
RestartSec=5s
TimeoutStopSec=30s

[Install]
WantedBy=multi-user.target
`
