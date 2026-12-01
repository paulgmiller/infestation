package vm

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paulgmiller/infestation/internal/cluster"
	"github.com/paulgmiller/infestation/internal/fsutil"
)

func TestDirectLANSettings(t *testing.T) {
	ip, first, last, err := directLANSettings("192.168.1.20", "")
	if err != nil || ip.String() != "192.168.1.20" || first != 42000 || last != 42031 {
		t.Fatalf("unexpected defaults: %s %d-%d, %v", ip, first, last, err)
	}
	for _, args := range [][2]string{
		{"", "42000-42031"}, {"0.0.0.0", ""}, {"127.0.0.1", ""}, {"100.64.0.1", ""},
		{"::1", ""}, {"192.168.1.20,hostfwd=", ""}, {"192.168.1.20", "42000-41999"},
		{"192.168.1.20", "0-65536"},
	} {
		if _, _, _, err := directLANSettings(args[0], args[1]); err == nil {
			t.Errorf("accepted invalid settings %q", args)
		}
	}
}

func TestDirectLANAllocationSkipsBoundAndSavedPorts(t *testing.T) {
	ip := netip.MustParseAddr("127.0.0.1")
	listener, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	busy := listener.LocalAddr().(*net.UDPAddr).AddrPort()
	// Reserve the next available port in metadata only, as with a stopped VM.
	var saved netip.AddrPort
	for port := int(busy.Port()) + 1; port < 65535; port++ {
		saved = netip.AddrPortFrom(ip, uint16(port))
		if checkDirectBind(saved) == nil {
			break
		}
	}
	if !saved.IsValid() || saved.Port() == 65534 {
		t.Fatal("no test port available")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "old", "old-0")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(dir, "disk.qcow2")
	if err := os.WriteFile(disk, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.WriteJSON(filepath.Join(dir, "machine.json"), machine{Name: "old-0", DirectEndpoint: &saved}); err != nil {
		t.Fatal(err)
	}
	nodes := []cluster.Node{{Name: "new-0"}}
	if _, err := allocateDirectEndpoints(root, ip, int(busy.Port()), int(busy.Port()), nodes); err == nil {
		t.Fatal("allocated a bound UDP port")
	}
	if _, err := allocateDirectEndpoints(root, ip, int(saved.Port()), int(saved.Port()), nodes); err == nil {
		t.Fatal("allocated a stopped VM's endpoint")
	}
	if err := os.Remove(disk); err != nil {
		t.Fatal(err)
	}
	got, err := allocateDirectEndpoints(root, ip, int(saved.Port()), int(saved.Port()), nodes)
	if err != nil || got["new-0"] != saved {
		t.Fatalf("deleted VM's port was not reusable: %v, %v", got, err)
	}
}

func TestDirectLANQEMUArguments(t *testing.T) {
	endpoint := netip.MustParseAddrPort("192.168.1.20:42000")
	args := arguments("/tmp/test-vm", machine{Network: "slirp", DirectEndpoint: &endpoint})
	for i, arg := range args {
		if arg == "-netdev" {
			want := "user,id=egress,hostfwd=udp:192.168.1.20:42000-10.0.2.15:41641"
			if args[i+1] != want || strings.Count(strings.Join(args, " "), "hostfwd=") != 1 {
				t.Fatalf("unexpected networking: %v", args)
			}
			return
		}
	}
	t.Fatal("missing network backend")
}

func TestSelectDirectLANIP(t *testing.T) {
	for _, tc := range []struct {
		name, routes, want string
	}{
		{"millerbase", `[{"dev":"enp4s0","prefsrc":"192.168.106.2","metric":100}]`, "192.168.106.2"},
		{"millerbee", `[{"dev":"wlo1","prefsrc":"192.168.106.194","metric":600},{"dev":"enp1s0","prefsrc":"192.168.106.193","metric":100}]`, "192.168.106.193"},
		{"ineligible", `[{"dev":"lo","prefsrc":"127.0.0.1"},{"dev":"tailscale0","prefsrc":"192.168.0.1"},{"dev":"eth0","prefsrc":"100.64.1.2"},{"dev":"eth1","prefsrc":"192.168.0.2","flags":["linkdown"]},{"dev":"eth2","prefsrc":"192.168.0.3","metric":100}]`, "192.168.0.3"},
		{"tie", `[{"dev":"eth0","prefsrc":"192.168.0.2"},{"dev":"eth1","prefsrc":"192.168.0.3"}]`, ""},
		{"multipath", `[{"nexthops":[{"dev":"eth0"},{"dev":"eth1"}]}]`, ""},
		{"no source", `[{"dev":"eth0"}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ip, err := selectDirectLANIP(tc.routes)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "supply --direct-lan-ip explicitly") {
					t.Fatalf("expected explicit IP guidance, got %s, %v", ip, err)
				}
			} else if err != nil || ip.String() != tc.want {
				t.Fatalf("got %s, %v, want %s", ip, err, tc.want)
			}
		})
	}
}
