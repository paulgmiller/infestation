package cli

import (
	"github.com/paulgmiller/infestation/internal/azureconfig"
	"github.com/paulgmiller/infestation/internal/ignition"
	"github.com/paulgmiller/infestation/internal/vm"
	"github.com/spf13/cobra"
)

func (p provider) create() *cobra.Command {
	cmd, o := p.nodeCommand("create", "Create nodes running CockroachDB and K3s", vm.CreateCluster)
	f := cmd.Flags()
	f.IntVar(&o.Size, "size", 1, "number of nodes created on this provider")
	f.BoolVar(&o.Agent, "agent", false, "run a K3s agent and CockroachDB, without an API server")
	f.BoolVar(&o.Init, "init", false, "authorize the first server in this group to initialize the database")
	f.StringVar(&o.Domain, "tailnet-domain", "", "tailnet MagicDNS domain (default: discover from local running Tailscale)")
	f.StringVar(&o.AuthKey, "tailscale-auth-key", "", "tag:roach auth key (default: TAILSCALE_AUTH_KEY)")
	f.StringVar(&o.AuthKeyFile, "tailscale-auth-key-file", "", "private auth key file")
	f.BoolVar(&o.StandaloneKine, "standalone-kine", false, "run the pinned standalone Kine build on API servers")
	f.StringVar(&o.HelperSourceRef, "helper-source-ref", ignition.DefaultHelperSourceRef, "helper source branch, tag or commit; resolved once before provisioning")
	f.StringVar(&o.HelperBuilderImage, "helper-builder-image", ignition.DefaultHelperBuilderImage, "pinned multiarchitecture Go builder")
	f.DurationVar(&o.Wait, "wait", 0, "readiness deadline; 0 returns after provisioning; requires workstation tailnet access")
	if p.name == "azure" {
		f.StringVar(&o.AzureSubscription, "subscription", "", "Azure subscription ID (default: AZURE_SUBSCRIPTION_ID)")
		f.StringVar(&o.AzureLocation, "region", azureconfig.DefaultRegion, "Azure region")
		f.StringVar(&o.AzureVMSize, "sku", azureconfig.DefaultSKU, "Azure VM SKU")
	} else {
		f.StringVar(&o.DirectLANIP, "direct-lan-ip", "", "local QEMU host LAN IPv4 address or auto (default IPv4 route) for Tailscale UDP forwarding")
		f.StringVar(&o.DirectUDPPorts, "direct-udp-ports", "", "inclusive host UDP port range for --direct-lan-ip (default 42000-42031)")
		f.BoolVar(&o.Autostart, "autostart", true, "enable boot autostart with a user service; warns when lingering is disabled")
		f.StringVar(&o.ConsoleProbeID, "e2e-console-probe-id", "", "enable scoped local E2E guest console probes")
		_ = f.MarkHidden("e2e-console-probe-id")
		f.StringVar(&o.SSHTarget, "ssh", "", "SSH destination for the QEMU host (requires matching infestation on its PATH or in ~/go/bin)")
		f.StringVar(&o.SSHStateDir, "ssh-state-dir", "", "absolute private state directory on the SSH host (default: remote user data directory)")
		f.StringVar(&o.Host, "host", "", "stable physical QEMU host label (default: hashed machine-id)")
		f.StringVar(&o.Site, "site", "", "shared home/site failure-domain label; use the same label on hosts at one site")
		f.StringVar(&o.BaseImage, "base-image", "", "existing trusted Flatcar image on the QEMU host; otherwise download the pinned image")
		f.StringVar(&o.Accel, "accel", "kvm", "QEMU accelerator: kvm or tcg")
		f.IntVar(&o.MemoryMiB, "memory-mib", 3072, "memory MiB per VM")
	}
	return cmd
}
