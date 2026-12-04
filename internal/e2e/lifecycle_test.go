package e2e

import (
	"slices"
	"testing"
)

func TestLifecycleReadinessRequiresEachSurvivor(t *testing.T) {
	raw := []byte(`{"items":[{"metadata":{"name":"a"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"b"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"c"},"status":{"conditions":[{"type":"Ready","status":"False"}]}}]}`)
	if err := lifecycleNodesReady(raw, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	for _, expected := range [][]string{{"a", "c"}, {"missing"}} {
		if err := lifecycleNodesReady(raw, expected); err == nil {
			t.Fatal("unready/missing node accepted")
		}
	}
	if err := lifecycleNodesReady([]byte("invalid"), []string{"a"}); err == nil {
		t.Fatal("malformed node data accepted")
	}
}

func TestLifecycleUsesOneGroupPerComputeHost(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ssh, azure  bool
		wantGroups  []createPlan
		wantRestart []string
	}{
		{"local", false, false, []createPlan{{"checks", "vm", 3, true, false}}, []string{"--instance", "2", "--wait", "15m"}},
		{"ssh", true, false, []createPlan{{"checks", "vm", 2, true, false}, {"checkj", "vm", 1, false, true}}, []string{"--instance", "0", "--wait", "15m"}},
		{"azure", false, true, []createPlan{{"checks", "vm", 2, true, false}, {"checka", "azure", 1, false, false}}, nil},
		{"both", true, true, []createPlan{{"checks", "vm", 1, true, false}, {"checkj", "vm", 1, false, true}, {"checka", "azure", 1, false, false}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plans := lifecycleGroups("check", tc.ssh, tc.azure)
			if !slices.Equal(plans, tc.wantGroups) {
				t.Fatalf("got groups %v, want %v", plans, tc.wantGroups)
			}
			target := plans[len(plans)-1]
			instance := "0"
			if len(plans) == 1 {
				instance = "2"
			}
			args := target.restartArgs("start", "state", instance)
			if !slices.Equal(args[6:], tc.wantRestart) {
				t.Fatalf("unexpected restart command: %v", args)
			}
		})
	}
}
