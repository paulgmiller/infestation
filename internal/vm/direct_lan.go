package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/executil"
)

var tailnetIPv4 = netip.MustParsePrefix("100.64.0.0/10")

func validDirectIP(ip netip.Addr) bool {
	return ip.Is4() && ip.IsGlobalUnicast() && !tailnetIPv4.Contains(ip)
}

func directLANSettings(address, ports string) (netip.Addr, int, int, error) {
	if address == "" {
		if ports != "" {
			return netip.Addr{}, 0, 0, fmt.Errorf("--direct-udp-ports requires --direct-lan-ip")
		}
		return netip.Addr{}, 0, 0, nil
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || !validDirectIP(ip) {
		return netip.Addr{}, 0, 0, fmt.Errorf("--direct-lan-ip must be a unicast LAN IPv4 address")
	}
	if ports == "" {
		return ip, 42000, 42031, nil
	}
	first, last, ok := strings.Cut(ports, "-")
	low, lowErr := strconv.ParseUint(first, 10, 16)
	high, highErr := strconv.ParseUint(last, 10, 16)
	if !ok || lowErr != nil || highErr != nil || low < 1024 || high < low {
		return netip.Addr{}, 0, 0, fmt.Errorf("--direct-udp-ports must be FIRST-LAST within 1024-65535")
	}
	return ip, int(low), int(high), nil
}

func discoverDirectLANIP(ctx context.Context) (netip.Addr, error) {
	result := (executil.OSRunner{}).Run(ctx, "ip", "-json", "-4", "route", "show", "table", "main", "default")
	if err := result.Err("read default IPv4 routes"); err != nil {
		return netip.Addr{}, fmt.Errorf("%w; supply --direct-lan-ip explicitly", err)
	}
	return selectDirectLANIP(result.Stdout)
}

func selectDirectLANIP(raw string) (netip.Addr, error) {
	var routes []struct {
		Device   string            `json:"dev"`
		Source   netip.Addr        `json:"prefsrc"`
		Metric   uint32            `json:"metric"`
		Flags    []string          `json:"flags"`
		NextHops []json.RawMessage `json:"nexthops"`
	}
	if err := json.Unmarshal([]byte(raw), &routes); err != nil {
		return netip.Addr{}, fmt.Errorf("decode default IPv4 routes: %w; supply --direct-lan-ip explicitly", err)
	}
	var lowest uint32
	found := false
	var chosen netip.Addr
	var device string
	ambiguous := false
	for _, route := range routes {
		if slices.Contains(route.Flags, "linkdown") || (found && route.Metric > lowest) {
			continue
		}
		if len(route.NextHops) == 0 && (route.Device == "" || route.Device == "lo" || route.Device == "tailscale0" || !validDirectIP(route.Source)) {
			continue
		}
		if !found || route.Metric < lowest {
			lowest, chosen, device = route.Metric, route.Source, route.Device
			found = true
			ambiguous = len(route.NextHops) != 0
		} else if len(route.NextHops) != 0 || route.Source != chosen || route.Device != device {
			ambiguous = true
		}
	}
	if ambiguous {
		return netip.Addr{}, fmt.Errorf("multiple eligible IPv4 default paths share the lowest metric; supply --direct-lan-ip explicitly")
	}
	if !chosen.IsValid() {
		return netip.Addr{}, fmt.Errorf("no eligible default IPv4 route with a LAN source address; supply --direct-lan-ip explicitly")
	}
	return chosen, nil
}

func checkDirectBind(endpoint netip.AddrPort) error {
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(endpoint))
	if err != nil {
		return err
	}
	return conn.Close()
}

// The caller holds the state-root allocation lock through creation. A stopped
// machine with a retained disk can still start, so its endpoint stays reserved.
func allocateDirectEndpoints(root string, ip netip.Addr, first, last int, nodes []cluster.Node) (map[string]netip.AddrPort, error) {
	groups, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	reserved := make(map[netip.AddrPort]bool)
	for _, group := range groups {
		if !group.IsDir() {
			continue
		}
		groupDir := filepath.Join(root, group.Name())
		entries, err := os.ReadDir(groupDir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			nodeDir := filepath.Join(groupDir, entry.Name())
			if _, err := os.Lstat(filepath.Join(nodeDir, "disk.qcow2")); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return nil, err
			}
			_, m, err := load(Options{Name: entry.Name(), StateDir: groupDir})
			if os.IsNotExist(err) {
				continue // Interrupted create before writing machine metadata.
			}
			if err != nil {
				return nil, err
			}
			if m.DirectEndpoint != nil {
				reserved[*m.DirectEndpoint] = true
			}
		}
	}
	endpoints := make(map[string]netip.AddrPort, len(nodes))
	for port := first; port <= last && len(endpoints) < len(nodes); port++ {
		endpoint := netip.AddrPortFrom(ip, uint16(port))
		if reserved[endpoint] {
			continue
		}
		err := checkDirectBind(endpoint)
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("cannot bind Tailscale LAN endpoint %s on this QEMU host: %w", endpoint, err)
		}
		endpoints[nodes[len(endpoints)].Name] = endpoint
	}
	if len(endpoints) != len(nodes) {
		return nil, fmt.Errorf("need %d available UDP ports on %s within %d-%d; found %d", len(nodes), ip, first, last, len(endpoints))
	}
	return endpoints, nil
}
