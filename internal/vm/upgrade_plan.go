package vm

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/paulgmiller/infestation/internal/fsutil"
	"github.com/paulgmiller/infestation/internal/ignition"
)

// PlanUpgrade checks the saved input to the existing retained-path upgrade.
// The executor repeats its own checks against the live guest and storage.
func PlanUpgrade(o Options, out io.Writer) error {
	if o.Instance == "" {
		return fmt.Errorf("upgrade planning requires --instance")
	}
	dir, inventory, err := loadCluster(o)
	if err != nil {
		return err
	}
	provider, err := groupProvider(dir)
	if err != nil {
		return err
	}
	if provider != "qemu" {
		return fmt.Errorf("upgrade currently supports QEMU only")
	}
	nodes, err := selectedQEMUNodes(inventory, o.Instance)
	if err != nil {
		return err
	}
	node := nodes[0]
	path := upgradeProfilePath(dir, node.Name)
	var link sshCompute
	err = fsutil.ReadJSON(filepath.Join(dir, "ssh.json"), &link)
	switch {
	case err == nil:
		if link.Owner == "" || link.Target == "" || !filepath.IsAbs(link.StateDir) {
			return fmt.Errorf("invalid saved SSH compute ownership")
		}
		path = filepath.Join(dir, "output", node.Name+".ign")
	case !os.IsNotExist(err):
		return fmt.Errorf("cannot read saved SSH compute ownership")
	default:
		if _, _, err := load(Options{Name: node.Name, StateDir: dir}); err != nil {
			return fmt.Errorf("cannot verify saved ownership for %s: %w", node.Name, err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read the saved profile for %s: %w", node.Name, err)
	}
	source, err := profileNode(raw)
	if err != nil {
		return err
	}
	if source.Node != node.Name || source.Cluster.Tailscale == nil || source.Cluster.Tailscale.Domain != inventory.Tailscale.Domain {
		return fmt.Errorf("saved profile identity differs from the owned node")
	}
	if err := upgradeTransition(source.Cluster.K3sExtensionVersion); err != nil {
		return err
	}
	if source.Cluster.CockroachImage != CockroachImage {
		return fmt.Errorf("saved database image differs from this binary's pin; database version transitions are not supported yet")
	}
	// The memory renderer checks the same retained-path layout and guest role as
	// the release renderer, without resolving a new source ref or producing
	// usable release artifacts.
	if _, err := ignition.ReprovisionMemory(raw, "768MiB", "256MiB"); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out,
		"Saved upgrade plan for %s\nK3s %s → %s\nTarget Flatcar %s, Tailscale %s, %s\n"+
			"Retained-path reset of the existing OS overlay, with a verified offline recovery copy\n"+
			"Execution still requires checking the live guest, storage, disruption budgets, database drain and recovery\n",
		node.Name, source.Cluster.K3sExtensionVersion, K3sVersion, FlatcarVersion, TailscaleVersion, CockroachImage,
	)
	return err
}
