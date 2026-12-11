package vm

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paulgmiller/infestation/internal/fsutil"
)

func TestPlanUpgradeUsesSavedSelectedNodeWithoutPreparingUpgrade(t *testing.T) {
	o, dir, _ := upgradeFixture(t)
	o.Instance = "1"
	var out bytes.Buffer
	if err := PlanUpgrade(o, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"pool-1", "v1.36.5+k3s1 → " + K3sVersion, "Retained-path reset", "Execution still requires"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing plan detail %q", want)
		}
	}
	if strings.Contains(got, "tskey-auth-") || strings.Contains(got, "pool-0") {
		t.Fatal("plan disclosed credentials or selected the wrong node")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "pool-1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "upgrade-") {
			t.Fatal("planning wrote upgrade state")
		}
	}
}

func TestPlanUpgradeForSSHReadsWorkstationProfileWithoutContactingHost(t *testing.T) {
	o, dir, raw := upgradeFixture(t)
	if err := fsutil.WriteJSON(filepath.Join(dir, "ssh.json"), sshCompute{Target: "invalid-remote", StateDir: "/vm/state", Owner: "private-owner"}); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.WriteFile(filepath.Join(dir, "output", "pool-0.ign"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if err := PlanUpgrade(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	o.Instance = "1"
	if err := PlanUpgrade(o, io.Discard); err == nil {
		t.Fatal("planning fell back to another profile with SSH compute ownership present")
	}
}

func TestPlanUpgradeRefusesForeignProfile(t *testing.T) {
	o, dir, raw := upgradeFixture(t)
	o.Instance = "1"
	if err := fsutil.WriteFile(upgradeProfilePath(dir, "pool-1"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := PlanUpgrade(o, io.Discard); err == nil || !strings.Contains(err.Error(), "identity differs") {
		t.Fatalf("unexpected error %v", err)
	}
}
