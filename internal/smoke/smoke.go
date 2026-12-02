// Package smoke tests directed node-to-node DNS and ClusterIP HTTP connectivity.
package smoke

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/paulgmiller/infestation/internal/executil"
	"github.com/paulgmiller/infestation/internal/fsutil"
)

const Namespace = "infestation-smoke"

func Manifest(nodes []Node) (map[string]any, []string) {
	return manifest(nodes, "")
}

func safeName(original string) string {
	value := strings.ReplaceAll(original, ".", "-")
	if len(value) <= 63 && value == original {
		return value
	}
	sum := sha256.Sum256([]byte(original))
	if len(value) > 50 {
		value = value[:50]
	}
	return value + "-" + fmt.Sprintf("%x", sum[:6])
}

func webName(node, runID string) string {
	name := "web-" + node
	if runID != "" {
		name += "-" + runID
	}
	return safeName(name)
}

func manifest(input []Node, runID string) (map[string]any, []string) {
	nodes := append([]Node{}, input...)
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	docs := []any{map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": Namespace}}}
	var jobs []string
	for _, n := range nodes {
		labels := map[string]string{"app": "infestation-smoke-web", "server": safeName(n.Name)}
		if runID != "" {
			labels["infestation.io/run"] = runID
		}
		meta := map[string]any{"name": webName(n.Name, runID), "namespace": Namespace, "labels": labels}
		container := map[string]any{"name": "web", "image": "busybox:1.37.0", "command": []string{"sh", "-ec", fmt.Sprintf("mkdir -p /www; echo %s > /www/index.html; exec httpd -f -p 8080 -h /www", n.Name)}, "readinessProbe": map[string]any{"httpGet": map[string]any{"path": "/", "port": 8080}}, "resources": map[string]any{"requests": map[string]string{"cpu": "10m", "memory": "16Mi"}, "limits": map[string]string{"memory": "64Mi"}}}
		docs = append(docs, map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": meta, "spec": map[string]any{"nodeName": n.Name, "containers": []any{container}}}, map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": meta, "spec": map[string]any{"selector": labels, "ports": []any{map[string]int{"port": 8080, "targetPort": 8080}}}})
	}
	for _, from := range nodes {
		for _, to := range nodes {
			if from.Name == to.Name {
				continue
			}
			name := "from-" + from.Name + "-to-" + to.Name
			if runID != "" {
				name += "-" + runID
			}
			name = safeName(name)
			jobs = append(jobs, name)
			command := fmt.Sprintf("nslookup kubernetes.default.svc.cluster.local; test \"$(wget -qO- -T 15 http://%s.%s.svc.cluster.local:8080)\" = %s; echo 'PASS: %s to %s, DNS and cross-node service HTTP'", webName(to.Name, runID), Namespace, to.Name, from.Name, to.Name)
			docs = append(docs, map[string]any{"apiVersion": "batch/v1", "kind": "Job", "metadata": map[string]any{"name": name, "namespace": Namespace}, "spec": map[string]any{"ttlSecondsAfterFinished": 3600, "backoffLimit": 3, "template": map[string]any{"spec": map[string]any{"nodeName": from.Name, "restartPolicy": "Never", "containers": []any{map[string]any{"name": "check", "image": "busybox:1.37.0", "command": []string{"sh", "-ec", command}, "resources": map[string]any{"requests": map[string]string{"cpu": "10m", "memory": "16Mi"}, "limits": map[string]string{"memory": "64Mi"}}}}}}}})
		}
	}
	return map[string]any{"apiVersion": "v1", "kind": "List", "items": docs}, jobs
}
func Run(ctx context.Context, runner executil.Runner, state, kubeconfig string, options ...Options) error {
	opt := Options{}
	if len(options) > 0 {
		opt = options[0]
	}
	nodes, err := discoverNodes(ctx, runner, kubeconfig, opt.TailnetLatency)
	if err != nil {
		return err
	}
	// Fresh Job identities ensure a rerun cannot reuse previously completed results.
	runID := uuid.NewString()
	doc, jobs := manifest(nodes, runID)
	if err := fsutil.WriteJSON(filepath.Join(state, "nodes-"+runID+".json"), nodes); err != nil {
		return err
	}
	// Write both phases before deploying anything so failures preserve the exact inputs.
	items := doc["items"].([]any)
	webPath := filepath.Join(state, "smoke-web-"+runID+".json")
	clientPath := filepath.Join(state, "smoke-clients-"+runID+".json")
	webEnd := 1 + 2*len(nodes)
	doc["items"] = items[:webEnd]
	if err := fsutil.WriteJSON(webPath, doc); err != nil {
		return err
	}
	doc["items"] = items[webEnd:]
	if err := fsutil.WriteJSON(clientPath, doc); err != nil {
		return err
	}
	kubectl := func(ctx context.Context, args ...string) executil.Result {
		return runner.Run(ctx, "kubectl", kubectlArgs(kubeconfig, args...)...)
	}
	run := func(args ...string) error {
		return kubectl(ctx, args...).Err("connectivity smoke test")
	}
	if err := run("apply", "-f", webPath); err != nil {
		return err
	}
	if snapshot, err := waitForEndpoints(ctx, kubectl, nodes, runID); err != nil {
		if snapshot != "" {
			path := filepath.Join(state, "smoke-endpoints-"+runID+".json")
			if saveErr := fsutil.WriteFile(path, []byte(snapshot), 0600); saveErr != nil {
				return errors.Join(err, fmt.Errorf("save endpoint snapshot %s: %w", path, saveErr))
			}
		}
		return err
	}
	if err := run("apply", "-f", clientPath); err != nil {
		return err
	}
	for _, job := range jobs {
		waitErr := run("-n", Namespace, "wait", "--for=condition=complete", "job/"+job, "--timeout=180s")
		logs := kubectl(ctx, "-n", Namespace, "logs", "-l", "job-name="+job, "--all-containers", "--prefix")
		if waitErr != nil || logs.Code != 0 {
			path := filepath.Join(state, job+".log")
			saveErr := fsutil.WriteFile(path, []byte(logs.Stdout+logs.Stderr), 0600)
			if saveErr != nil {
				saveErr = fmt.Errorf("save job log %s: %w", path, saveErr)
			}
			return fmt.Errorf("connectivity job %s: %w", job, errors.Join(waitErr, logs.Err("collect job logs"), saveErr))
		}
	}
	if opt.TailnetLatency {
		if err := recordLatency(ctx, runner, nodes, state, kubeconfig, runID, opt.Log); err != nil {
			return err
		}
	}
	return nil
}
