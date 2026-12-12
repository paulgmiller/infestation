package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/paulgmiller/infestation/internal/bootstrap"
	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/fsutil"
	"github.com/paulgmiller/infestation/internal/nodebootstrap"
)

// groupKubeconfig reads the regularly refreshed guest publication first.
// The private local serial channel is a fallback for an unreachable tailnet.
func groupKubeconfig(ctx context.Context, dir string, c cluster.Config) ([]byte, error) {
	return readGroupKubeconfig(ctx, dir, c, nodebootstrap.FetchKubeconfig)
}

func readGroupKubeconfig(ctx context.Context, dir string, c cluster.Config, fetch func(context.Context, string) ([]byte, error)) ([]byte, error) {
	format := func(n cluster.Node, data []byte) ([]byte, error) {
		endpoint := "https://" + c.NodeAddress(n) + ":6443"
		if c.APITailnetHostname != "" {
			endpoint = "https://" + c.APITailnetHostname + ":443"
		}
		conf, err := bootstrap.PublicKubeconfig(data, endpoint)
		if err != nil {
			return nil, err
		}
		if c.APITailnetHostname != "" {
			conf.Clusters[0].Cluster["tls-server-name"] = apiTLSName
		}
		return json.Marshal(conf)
	}
	if c.DiscoverPeers {
		// Limit the fresh lookup so local recovery remains useful from a
		// workstation without a working connection to the test or target tailnet.
		lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for _, n := range c.Nodes {
			if lookup.Err() != nil {
				break
			}
			member, done := context.WithTimeout(lookup, time.Second)
			data, err := fetch(member, c.NodeAddress(n))
			done()
			if err == nil {
				if result, err := format(n, data); err == nil {
					return result, nil
				}
			}
		}
	}
	for _, n := range c.Nodes {
		raw, err := latestObject(filepath.Join(dir, n.Name, "access.json"))
		if err != nil {
			continue
		}
		data, err := json.Marshal(raw)
		if err == nil {
			if result, err := format(n, data); err == nil {
				return result, nil
			}
		}
	}
	return nil, fmt.Errorf("no member kubeconfig is ready; check node enrollment and workstation tailnet access")
}

// Kubeconfig writes admin credentials privately and never prints their contents.
func Kubeconfig(ctx context.Context, o Options, destination string, force bool, out io.Writer) error {
	dir, c, err := loadCluster(o)
	if err != nil {
		return err
	}
	if destination == "" {
		destination = filepath.Join(dir, "kubeconfig")
	}
	if _, err := os.Lstat(destination); err == nil && !force {
		return fmt.Errorf("kubeconfig %q already exists. Use --force to replace it", destination)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	raw, err := groupKubeconfig(ctx, dir, c)
	if err != nil {
		return err
	}
	if force {
		err = fsutil.WriteFile(destination, raw, 0600)
	} else {
		if err = os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			return err
		}
		err = fsutil.CreatePrivateFile(destination, raw)
	}
	if err == nil {
		fmt.Fprintln(out, destination)
	}
	return err
}

func GroupNetcheck(ctx context.Context, o Options, out io.Writer) error {
	if handled, err := remoteAction(ctx, o, "netcheck", RemovalOptions{}, out); handled {
		return err
	}
	dir, c, err := loadCluster(o)
	if err != nil {
		return err
	}
	provider, err := groupProvider(dir)
	if err != nil {
		return err
	}
	if provider != "qemu" {
		return fmt.Errorf("guest channel diagnostics require local VMs")
	}
	if err := ClusterAction(ctx, o, "status", out); err != nil {
		return err
	}
	for _, n := range c.Nodes {
		fmt.Fprintln(out, n.Name, "network diagnostics:")
		if err := Netcheck(ctx, Options{Name: n.Name, StateDir: dir}, out); err != nil {
			return err
		}
	}
	return nil
}
