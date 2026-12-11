package e2e

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/ignition"
	"github.com/spf13/cobra"
)

type Options struct {
	Name, StateDir, Domain, AuthKeyFile      string
	SSH, SSHStateDir, SSHBaseImage           string
	Accel, BaseImage, HelperSourceRef        string
	AzureSubscription, AzureRegion, AzureSKU string
	Timeout                                  time.Duration
	Preserve, Azure, ConsoleProbes           bool
}

func (o Options) validate() error {
	if !cluster.ValidTailnetDomain(o.Domain) {
		return fmt.Errorf("--tailnet-domain must identify the dedicated test tailnet")
	}
	if o.Timeout <= 0 {
		return fmt.Errorf("--timeout must be positive")
	}
	if o.Accel != "kvm" && o.Accel != "tcg" {
		return fmt.Errorf("--accel must be kvm or tcg")
	}
	if o.Name != "" && !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,59}$`).MatchString(o.Name) {
		return fmt.Errorf("--name must be a lowercase DNS label of at most 60 characters")
	}
	if o.SSHStateDir != "" && !filepath.IsAbs(o.SSHStateDir) {
		return fmt.Errorf("--ssh-state-dir must be absolute")
	}
	if o.SSH == "" && (o.SSHStateDir != "" || o.SSHBaseImage != "") {
		return fmt.Errorf("--ssh-state-dir and --ssh-base-image require --ssh")
	}
	if !o.Azure && (o.AzureSubscription != "" || o.AzureRegion != "" || o.AzureSKU != "") {
		return fmt.Errorf("--azure-subscription, --azure-region and --azure-sku require --azure")
	}
	if o.Azure && strings.TrimSpace(o.AzureSubscription) == "" && strings.TrimSpace(os.Getenv("AZURE_SUBSCRIPTION_ID")) == "" {
		return fmt.Errorf("--azure requires --azure-subscription or AZURE_SUBSCRIPTION_ID")
	}
	if o.ConsoleProbes && (o.Azure || o.SSH != "") {
		return fmt.Errorf("--console-probes currently requires all three nodes on local QEMU")
	}
	key := os.Getenv("TAILSCALE_AUTH_KEY")
	if o.AuthKeyFile != "" {
		raw, err := os.ReadFile(o.AuthKeyFile)
		if err != nil {
			return fmt.Errorf("cannot read --tailscale-auth-key-file")
		}
		key = string(raw)
	}
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "tskey-auth-") || strings.ContainsAny(key, " \t\r\n") {
		return fmt.Errorf("provide --tailscale-auth-key-file or TAILSCALE_AUTH_KEY")
	}
	return nil
}

func CLI(ctx context.Context, args []string, out io.Writer) error {
	root := newCommand(Run)
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(out)
	return root.ExecuteContext(ctx)
}

func newCommand(run func(context.Context, Options, io.Writer) error) *cobra.Command {
	root := &cobra.Command{Use: "infestation-e2e", Short: "Run live Infestation lifecycle checks", Args: noArgs, SilenceErrors: true, SilenceUsage: true, CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true}}
	root.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	var o Options
	cmd := &cobra.Command{Use: "run", Short: "Create three VMs, test one-node restart, then delete test disks", Long: "Create a fresh three-server cluster on a dedicated test tailnet. This provisions VMs and initializes CockroachDB. All three VMs run in one local QEMU group by default. Use --ssh to place one VM on another QEMU host, --azure to place one VM in Azure, or both. On success, failure or cancellation, attempt graceful shutdown and remove owned test VMs and their disks only from groups that stopped successfully. Use --preserve to retain VMs and disks after shutdown. Private ownership state and logs remain available.", Args: noArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := o.validate(); err != nil {
			return err
		}
		return run(cmd.Context(), o, cmd.OutOrStdout())
	}}
	f := cmd.Flags()
	f.StringVar(&o.Domain, "tailnet-domain", "", "dedicated test tailnet MagicDNS domain (required)")
	f.StringVar(&o.AuthKeyFile, "tailscale-auth-key-file", "", "private enrollment key file (default: TAILSCALE_AUTH_KEY)")
	f.StringVar(&o.Name, "name", "", "unique test group prefix (default: generated)")
	f.StringVar(&o.StateDir, "state-dir", "", "new private test directory; must not exist (default: generated in /tmp)")
	f.StringVar(&o.SSH, "ssh", "", "SSH destination for one QEMU VM")
	f.StringVar(&o.SSHStateDir, "ssh-state-dir", "", "absolute private state root on the SSH host")
	f.StringVar(&o.SSHBaseImage, "ssh-base-image", "", "trusted Flatcar base image path on the SSH host")
	f.BoolVar(&o.Azure, "azure", false, "place one VM in an Azure scale set")
	f.StringVar(&o.AzureSubscription, "azure-subscription", "", "Azure subscription ID (default: AZURE_SUBSCRIPTION_ID)")
	f.StringVar(&o.AzureRegion, "azure-region", "", "override the Azure provider's default region")
	f.StringVar(&o.AzureSKU, "azure-sku", "", "override the Azure provider's default VM SKU")
	f.StringVar(&o.BaseImage, "base-image", "", "trusted local Flatcar qcow2 base image; otherwise download the pinned image")
	f.StringVar(&o.Accel, "accel", "kvm", "QEMU accelerator: kvm or tcg")
	f.StringVar(&o.HelperSourceRef, "helper-source-ref", ignition.DefaultHelperSourceRef, "published guest helper source branch, tag or commit")
	f.DurationVar(&o.Timeout, "timeout", 75*time.Minute, "lifecycle deadline; cleanup has an additional eight-minute deadline")
	f.BoolVar(&o.Preserve, "preserve", false, "retain test VMs, disks and run-local images after shutdown, including on failure")
	f.BoolVar(&o.ConsoleProbes, "console-probes", false, "run guest-only peer SQL and Kubernetes checks through local QEMU consoles instead of the restart scenario")
	_ = cmd.MarkFlagRequired("tailnet-domain")
	root.AddCommand(cmd)
	return root
}

func noArgs(_ *cobra.Command, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("unexpected positional arguments; use --help")
	}
	return nil
}
