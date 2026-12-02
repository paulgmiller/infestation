package vm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

type drainTestTransport func(*http.Request) (*http.Response, error)

func (f drainTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func drainTestResponse(t *testing.T, code int, object any) (*http.Response, error) {
	t.Helper()
	body, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{
		StatusCode: code, Body: io.NopCloser(strings.NewReader(string(body))),
		Header: http.Header{"Content-Type": {"application/json"}},
	}, nil
}

func TestTypedKubernetesDrain(t *testing.T) {
	for _, scenario := range []string{"success", "refusal", "throttled", "cancel", "unmanaged"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			node := corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "owned", ResourceVersion: "1"}}
			controller := true
			work := corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "work", Name: "api", UID: "work-uid",
					OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "rs", Controller: &controller}}},
				Spec: corev1.PodSpec{NodeName: node.Name, Volumes: []corev1.Volume{{Name: "tmp",
					VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}},
			}
			if scenario == "unmanaged" {
				work.OwnerReferences = nil
			}
			other := work.DeepCopy()
			other.Name, other.UID, other.Spec.NodeName = "other", "other-uid", "other-node"
			mirror := work.DeepCopy()
			mirror.Name, mirror.UID = "mirror", "mirror-uid"
			mirror.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "static"}
			daemon := work.DeepCopy()
			daemon.Name, daemon.UID = "daemon", "daemon-uid"
			daemon.OwnerReferences = []metav1.OwnerReference{{Kind: "DaemonSet", Name: "ds", UID: "ds-uid", Controller: &controller}}
			updates, evictions, lists := 0, 0, 0
			client := &http.Client{Transport: drainTestTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v1/nodes/owned":
					if r.Method == http.MethodPut {
						var updated corev1.Node
						if err := json.NewDecoder(r.Body).Decode(&updated); err != nil || !updated.Spec.Unschedulable || updated.Name != node.Name {
							t.Fatalf("invalid cordon %v, %v", updated.Spec, err)
						}
						node = updated
						updates++
					}
					return drainTestResponse(t, 200, &node)
				case "/api/v1/pods":
					if !node.Spec.Unschedulable || r.URL.Query().Get("fieldSelector") != "spec.nodeName=owned" {
						t.Fatal("pods listed without selected node cordon and field selector")
					}
					if r.URL.Query().Get("continue") == "" {
						return drainTestResponse(t, 200, &corev1.PodList{
							ListMeta: metav1.ListMeta{Continue: "next"},
							Items:    []corev1.Pod{*other, *mirror, *daemon},
						})
					}
					lists++
					pods := []corev1.Pod{work}
					if scenario == "success" && evictions == 2 && lists >= 4 {
						pods = nil
					}
					return drainTestResponse(t, 200, &corev1.PodList{Items: pods})
				case "/apis/apps/v1/namespaces/work/daemonsets/ds":
					return drainTestResponse(t, 200, &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "ds", UID: "ds-uid"}})
				case "/api/v1/namespaces/work/pods/api/eviction":
					evictions++
					var eviction policyv1.Eviction
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&eviction) != nil ||
						eviction.DeleteOptions == nil || eviction.DeleteOptions.GracePeriodSeconds != nil ||
						eviction.DeleteOptions.Preconditions == nil || eviction.DeleteOptions.Preconditions.UID == nil ||
						*eviction.DeleteOptions.Preconditions.UID != work.UID {
						t.Fatal("eviction must preserve UID and termination grace")
					}
					switch scenario {
					case "refusal":
						return drainTestResponse(t, 403, &metav1.Status{Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: 403, Message: "sensitive raw response"})
					case "cancel":
						cancel()
						return nil, ctx.Err()
					case "throttled":
						if evictions == 3 {
							cancel()
						}
					case "success":
						if evictions == 2 {
							return drainTestResponse(t, 201, &metav1.Status{Status: "Success"})
						}
					}
					return drainTestResponse(t, 429, &metav1.Status{Status: "Failure", Reason: metav1.StatusReasonTooManyRequests, Code: 429})
				default:
					t.Fatalf("unexpected Kubernetes request %s %s", r.Method, r.URL)
					return nil, nil
				}
			})}
			cfg := &rest.Config{Host: "https://ignored", QPS: -1, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
			core, err := coreclient.NewForConfigAndClient(cfg, client)
			if err != nil {
				t.Fatal(err)
			}
			apps, err := appsclient.NewForConfigAndClient(cfg, client)
			if err != nil {
				t.Fatal(err)
			}
			d := kubernetesDrainer{core: core, apps: apps, poll: time.Millisecond}
			err = d.drain(ctx, node.Name)
			if updates != 1 || !node.Spec.Unschedulable {
				t.Fatal("selected node must remain cordoned")
			}
			switch scenario {
			case "success":
				if err != nil || evictions != 2 || lists < 4 {
					t.Fatalf("expected retry and wait without duplicate eviction, got %d evictions, %d lists, %v", evictions, lists, err)
				}
				if err := d.drain(ctx, node.Name); err != nil || updates != 1 || evictions != 2 {
					t.Fatalf("draining again must be idempotent: %v", err)
				}
			case "refusal":
				if evictions != 1 || err == nil || !strings.Contains(err.Error(), "work/api") ||
					!strings.Contains(err.Error(), "Forbidden") || strings.Contains(err.Error(), "sensitive") {
					t.Fatalf("expected actionable, scrubbed refusal: %v", err)
				}
			case "cancel", "throttled":
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "work/api") {
					t.Fatalf("expected actionable cancellation: %v", err)
				}
			case "unmanaged":
				if evictions != 0 || err == nil || !strings.Contains(err.Error(), "no managing controller") {
					t.Fatalf("expected unmanaged refusal before eviction: %v", err)
				}
			}
		})
	}
}

func TestDrainRESTConfigUsesOnlySelectedHostAndEmbeddedCredentials(t *testing.T) {
	raw := []byte(`apiVersion: v1
kind: Config
current-context: active
contexts:
- name: active
  context: {cluster: cluster, user: user}
clusters:
- name: cluster
  cluster:
    server: https://ignored.example.net
    tls-server-name: ignored.example.net
    proxy-url: https://ignored.example.net
    certificate-authority-data: Y2E=
users:
- name: user
  user:
    client-certificate-data: Y2VydA==
    client-key-data: a2V5
    exec: {command: bad-plugin}
`)
	cfg, err := drainRESTConfig(raw, "owned.example.ts.net")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://owned.example.ts.net:6443" || cfg.ServerName != "" || cfg.Insecure ||
		cfg.ExecProvider != nil || string(cfg.CAData) != "ca" || string(cfg.CertData) != "cert" || string(cfg.KeyData) != "key" {
		t.Fatal("did not isolate API access to the selected node and embedded TLS credentials")
	}
	if proxy, err := cfg.Proxy(nil); proxy != nil || err != nil {
		t.Fatal("drain must bypass proxies")
	}
}
