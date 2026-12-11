package vm

import (
	"encoding/base64"
	"os/exec"
	"strings"
	"testing"

	config "github.com/coreos/ignition/v2/config/v3_3"
)

func TestConsoleProbeProfileScopesAndSanitizesGuestCommands(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	group := PreparedGroup{
		Nodes:          []PreparedNode{{Name: "check-0"}, {Name: "check-1"}, {Name: "check-2"}},
		ConsoleProbeID: id, ConsoleProbeDomain: "example.ts.net",
	}
	profile, err := addConsoleProbes([]byte(`{"ignition":{"version":"3.3.0"}}`), group, "check-1")
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := config.Parse(profile)
	if err != nil || len(doc.Storage.Files) != 1 || len(doc.Systemd.Units) != 2 {
		t.Fatal("missing guest probe script or timer", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(*doc.Storage.Files[0].Contents.Source, "data:;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	for _, expected := range []string{
		"for peer in check-0 check-2", "host=\"$peer.example.ts.net\"", "sslmode=verify-full", "get --raw=/readyz",
		"INFESTATION-PEER-PROBE/1 " + id + " check-1", ">/dev/ttyS0",
	} {
		if !strings.Contains(script, expected) {
			t.Errorf("missing guest command element %q", expected)
		}
	}
	if strings.Count(script, ">/dev/null 2>&1") != 2 || strings.Contains(script, "insecure") {
		t.Fatal("probe outputs must be discarded and transport must verify TLS")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(script)
	if err := cmd.Run(); err != nil {
		t.Fatal("invalid generated shell", err)
	}
}
