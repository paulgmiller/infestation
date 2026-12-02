package smoke

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paulgmiller/infestation/internal/executil"
)

type smokeRunner struct {
	nodes             string
	calls             []string
	manifests         []map[string]any
	cancelOnEndpoints context.CancelFunc
	endpointOutput    string
	failJob           bool
}

func (r *smokeRunner) Run(_ context.Context, name string, args ...string) executil.Result {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if name != "kubectl" {
		return executil.Result{Code: 1}
	}
	if len(args) >= 2 && args[0] == "--kubeconfig" {
		args = args[2:]
	}
	if strings.Join(args, " ") == "get nodes -o json" {
		return executil.Result{Stdout: r.nodes}
	}
	if len(args) == 3 && args[0] == "apply" && args[1] == "-f" {
		raw, err := os.ReadFile(args[2])
		if err != nil {
			return executil.Result{Code: 1}
		}
		var manifest map[string]any
		if json.Unmarshal(raw, &manifest) != nil {
			return executil.Result{Code: 1}
		}
		r.manifests = append(r.manifests, manifest)
	}
	if len(args) > 3 && args[2] == "get" && args[3] == "endpointslices" {
		if r.cancelOnEndpoints != nil {
			r.cancelOnEndpoints()
			return executil.Result{Stdout: `{"items":[]}`}
		}
		if r.endpointOutput != "" {
			return executil.Result{Stdout: r.endpointOutput}
		}
		var slices []any
		for _, item := range r.manifests[0]["items"].([]any) {
			obj := item.(map[string]any)
			if obj["kind"] == "Service" {
				name := obj["metadata"].(map[string]any)["name"].(string)
				slices = append(slices, map[string]any{
					"metadata":  map[string]any{"labels": map[string]string{"kubernetes.io/service-name": name}},
					"endpoints": []any{map[string]any{"addresses": []string{"10.0.0.1"}, "conditions": map[string]bool{"ready": true}}},
				})
			}
		}
		raw, _ := json.Marshal(map[string]any{"items": slices})
		return executil.Result{Stdout: string(raw)}
	}
	if r.failJob && len(args) > 2 {
		if args[2] == "wait" {
			return executil.Result{Code: 1, Stderr: "job timed out"}
		}
		if args[2] == "logs" {
			return executil.Result{Stdout: "DNS failure"}
		}
	}
	return executil.Result{}
}
func nodeList(names ...string) string {
	var items []any
	for i, name := range names {
		items = append(items, map[string]any{"metadata": map[string]any{"name": name}, "status": map[string]any{"conditions": []any{map[string]string{"type": "Ready", "status": "True"}}, "addresses": []any{map[string]string{"type": "InternalIP", "address": fmt.Sprintf("100.64.0.%d", i+1)}}}})
	}
	raw, _ := json.Marshal(map[string]any{"items": items})
	return string(raw)
}
func TestRunUsesKubernetesMembershipWithoutProviderState(t *testing.T) {
	r := &smokeRunner{nodes: nodeList("miller", "sullivan", "locke")}
	root := t.TempDir()
	if err := Run(context.Background(), r, root, "private-kubeconfig"); err != nil {
		t.Fatal(err)
	}
	if len(r.manifests) != 2 {
		t.Fatal("missing workload manifest")
	}
	raw, _ := json.Marshal(r.manifests)
	text := string(raw)
	for _, name := range []string{"miller", "sullivan", "locke"} {
		if !strings.Contains(text, `"nodeName":"`+name+`"`) {
			t.Fatal("discovered node omitted", name)
		}
	}
	if strings.Count(text, `"kind":"Job"`) != 6 || strings.Contains(fmt.Sprint(r.manifests[0]), "kind:Job") {
		t.Fatal("not all discovered directed pairs tested")
	}
	for _, call := range r.calls {
		if !strings.HasPrefix(call, "kubectl --kubeconfig private-kubeconfig ") {
			t.Fatal("kubeconfig not used consistently", call)
		}
	}
	files, _ := os.ReadDir(root)
	found := false
	for _, file := range files {
		if strings.HasPrefix(file.Name(), "nodes-") {
			found = true
		}
	}
	if !found {
		t.Fatal("discovered membership was not recorded")
	}
}
func TestCanceledEndpointWaitDoesNotStartJobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &smokeRunner{nodes: nodeList("one", "two"), cancelOnEndpoints: cancel}
	if err := Run(ctx, r, t.TempDir(), ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if len(r.manifests) != 1 {
		t.Fatal("clients applied before endpoints became ready")
	}
}

func TestInvalidEndpointResponseRetainsSnapshot(t *testing.T) {
	r := &smokeRunner{nodes: nodeList("one", "two"), endpointOutput: "invalid-response"}
	dir := t.TempDir()
	if err := Run(context.Background(), r, dir, ""); err == nil || len(r.manifests) != 1 {
		t.Fatalf("invalid EndpointSlice response launched clients or reported success: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "smoke-endpoints-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one endpoint snapshot, got %v (%v)", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || string(raw) != r.endpointOutput {
		t.Fatalf("unexpected endpoint snapshot %s (%v)", raw, err)
	}
}

func TestFailedJobRetainsLogs(t *testing.T) {
	r := &smokeRunner{nodes: nodeList("one", "two"), failJob: true}
	dir := t.TempDir()
	if err := Run(context.Background(), r, dir, ""); err == nil || !strings.Contains(err.Error(), "job timed out") {
		t.Fatalf("expected failed Job, got %v", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one log file, got %v (%v)", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || string(raw) != "DNS failure" {
		t.Fatalf("expected failed Job output, got %s (%v)", raw, err)
	}
}

func TestReadyServicesRejectsUnreadyAndTerminatingEndpoints(t *testing.T) {
	slice := func(name, endpoint string) string {
		return `{"metadata":{"labels":{"kubernetes.io/service-name":"` + name + `"}},"endpoints":[` + endpoint + `]}`
	}
	slices := []string{
		slice("ready", `{"addresses":["10.0.0.1"],"conditions":{"ready":true}}`),
		slice("terminating", `{"addresses":["10.0.0.2"],"conditions":{"ready":true,"terminating":true}}`),
		slice("unready", `{"addresses":["10.0.0.3"],"conditions":{"ready":false}}`),
		slice("empty", `{"conditions":{"ready":true}}`),
	}
	ready, err := readyServices(`{"items":[` + strings.Join(slices, ",") + `]}`)
	if err != nil || len(ready) != 1 || !ready["ready"] {
		t.Fatalf("unexpected ready Services %v (%v)", ready, err)
	}
}

func TestInvalidMembershipCannotReportSuccessOrDeploy(t *testing.T) {
	for _, nodes := range []string{nodeList(), nodeList("alone"), nodeList("duplicate", "duplicate"), nodeList("bad;command", "good"), strings.Replace(nodeList("ready", "unready"), `"status":"True"`, `"status":"False"`, 1), `invalid-json`} {
		r := &smokeRunner{nodes: nodes}
		root := t.TempDir()
		if err := Run(context.Background(), r, root, ""); err == nil {
			t.Fatal("incomplete/invalid node coverage accepted", nodes)
		}
		if len(r.calls) != 1 || len(r.manifests) != 0 {
			t.Fatal("invalid membership deployed resources")
		}
		files, _ := os.ReadDir(root)
		if len(files) != 0 {
			t.Fatal("invalid membership created success artifacts")
		}
	}
}
func TestDefaultKubectlConfigurationAndTailnetLatencyDiscovery(t *testing.T) {
	r := &smokeRunner{nodes: nodeList("miller", "locke")}
	nodes, err := discoverNodes(context.Background(), r, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.calls[0], "--kubeconfig") {
		t.Fatal("default kubectl configuration overridden")
	}
	_, pairs := latencyManifest(nodes, "sample")
	if len(pairs) != 2 || pairs[0].Target != "100.64.0.1" {
		t.Fatal("latency targets are not discovered InternalIPs", pairs)
	}
	r.nodes = strings.ReplaceAll(r.nodes, "100.64.0.", "192.0.2.")
	if _, err := discoverNodes(context.Background(), r, "", true); err == nil {
		t.Fatal("Tailscale latency accepted non-tailnet targets")
	}
	if _, err := discoverNodes(context.Background(), r, "", false); err != nil {
		t.Fatal("ordinary Kubernetes checks should not require Tailscale", err)
	}
}
func TestStandaloneHelpAndRemovedInventoryFlags(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	if err := CLI(context.Background(), []string{"--help"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "KUBECONFIG") || !strings.Contains(out.String(), "privileged") {
		t.Fatal("help omitted credential selection or latency requirements")
	}
	for _, args := range [][]string{{"--config", "nodes.json"}, {"--state-dir", "unused"}, {"unexpected"}, {"--out-dir", ""}} {
		if err := CLI(context.Background(), args, &out); err == nil {
			t.Fatal("obsolete/invalid CLI input accepted", args)
		}
	}
}
func TestDottedNodeNamesProduceValidDistinctServiceNames(t *testing.T) {
	nodes := []Node{{Name: "miller.example"}, {Name: "miller-example"}, {Name: strings.Repeat("a", 63) + ".example"}}
	doc, _ := manifest(nodes, "test")
	seen := map[string]bool{}
	for _, item := range doc["items"].([]any) {
		obj := item.(map[string]any)
		if obj["kind"] != "Service" {
			continue
		}
		name := obj["metadata"].(map[string]any)["name"].(string)
		if strings.Contains(name, ".") || len(name) > 63 || seen[name] {
			t.Fatal("invalid/colliding service name", name)
		}
		seen[name] = true
	}
	if len(seen) != 3 {
		t.Fatal("service omitted")
	}
}
