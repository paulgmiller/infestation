package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	appsclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
)

const kubernetesDrainTimeout = 2 * time.Minute

type kubernetesDrainer struct {
	core coreclient.CoreV1Interface
	apps appsclient.AppsV1Interface
	poll time.Duration
}

func drainKubernetes(ctx context.Context, host, name string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, kubernetesDrainTimeout)
	defer cancel()
	raw, err := upgradeSSH(ctx, host, "cat /etc/rancher/k3s/k3s.yaml", nil)
	if err != nil {
		return fmt.Errorf("cannot read selected node's private Kubernetes credentials over Tailscale SSH")
	}
	config, err := drainRESTConfig(raw, host)
	if err != nil {
		return err
	}
	client, err := rest.HTTPClientFor(config)
	if err != nil {
		return fmt.Errorf("cannot initialize verified Kubernetes TLS client")
	}
	defer client.CloseIdleConnections()
	// Keep API requests and client authentication on the selected tailnet host.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	core, err := coreclient.NewForConfigAndClient(config, client)
	if err != nil {
		return fmt.Errorf("cannot initialize Kubernetes core API client")
	}
	apps, err := appsclient.NewForConfigAndClient(config, client)
	if err != nil {
		return fmt.Errorf("cannot initialize Kubernetes apps API client")
	}
	drainer := kubernetesDrainer{core: core, apps: apps, poll: time.Second}
	if err := drainer.drain(ctx, name); err != nil {
		return fmt.Errorf("drain of Kubernetes node %s failed; node may remain cordoned: %w", name, err)
	}
	fmt.Fprintf(out, "node/%s drained\n", name)
	return nil
}

func drainRESTConfig(raw []byte, host string) (*rest.Config, error) {
	config, err := clientcmd.Load(raw)
	if err != nil {
		return nil, fmt.Errorf("cannot parse selected node's private Kubernetes credentials")
	}
	active := config.Contexts[config.CurrentContext]
	if active == nil {
		return nil, fmt.Errorf("selected node Kubernetes credentials have no current context")
	}
	cluster, user := config.Clusters[active.Cluster], config.AuthInfos[active.AuthInfo]
	if cluster == nil || user == nil || len(cluster.CertificateAuthorityData) == 0 || len(user.ClientCertificateData) == 0 || len(user.ClientKeyData) == 0 {
		return nil, fmt.Errorf("selected node Kubernetes credentials lack an embedded CA or client certificate and key")
	}
	// The generated K3s profile includes this node's address in tls-san.
	// Read only the expected embedded trust and client certificate fields.
	return &rest.Config{
		Host: "https://" + net.JoinHostPort(host, "6443"),
		TLSClientConfig: rest.TLSClientConfig{
			CAData: cluster.CertificateAuthorityData, CertData: user.ClientCertificateData, KeyData: user.ClientKeyData,
		},
		Timeout: 10 * time.Second,
		Proxy:   func(*http.Request) (*url.URL, error) { return nil, nil },
	}, nil
}

func (d kubernetesDrainer) drain(ctx context.Context, name string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		nodes := d.core.Nodes()
		node, err := nodes.Get(ctx, name, metav1.GetOptions{})
		if err != nil || node.Spec.Unschedulable {
			return err
		}
		node.Spec.Unschedulable = true
		_, err = nodes.Update(ctx, node, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return drainAPIError("cordon node", err)
	}

	pending := make(map[types.UID]struct{})
	listOptions := metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("spec.nodeName", name).String(), Limit: 250}
	for {
		pods, err := d.nodePods(ctx, listOptions)
		if err != nil {
			return drainAPIError("list node pods", err)
		}
		work := make([]corev1.Pod, 0, len(pods))
		for _, pod := range pods {
			if pod.Spec.NodeName != name {
				continue
			}
			eligible, err := d.drainablePod(ctx, pod)
			if err != nil {
				return err
			}
			if eligible {
				work = append(work, pod)
			}
		}
		if len(work) == 0 {
			return nil
		}

		var blocked []string
		nextPending := make(map[types.UID]struct{})
		for _, pod := range work {
			key := pod.Namespace + "/" + pod.Name
			waiting := "waiting for termination"
			if pod.DeletionTimestamp == nil {
				if _, accepted := pending[pod.UID]; !accepted {
					err = d.core.Pods(pod.Namespace).EvictV1(ctx, &policyv1.Eviction{
						ObjectMeta:    metav1.ObjectMeta{Name: pod.Name, Namespace: pod.Namespace},
						DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}},
					})
					switch {
					case err == nil:
						nextPending[pod.UID] = struct{}{}
					case apierrors.IsNotFound(err), apierrors.IsConflict(err):
						waiting = "pod changed while submitting eviction"
					case apierrors.IsTooManyRequests(err):
						waiting = "eviction throttled or blocked by disruption budget"
					default:
						return drainAPIError("evict pod "+key, err)
					}
				} else {
					nextPending[pod.UID] = struct{}{}
				}
			}
			blocked = append(blocked, key+" ("+waiting+")")
		}
		pending = nextPending
		timer := time.NewTimer(d.poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w while draining pods: %s", ctx.Err(), strings.Join(blocked, ", "))
		case <-timer.C:
		}
	}
}

func (d kubernetesDrainer) nodePods(ctx context.Context, options metav1.ListOptions) ([]corev1.Pod, error) {
	var pods []corev1.Pod
	for {
		list, err := d.core.Pods(metav1.NamespaceAll).List(ctx, options)
		if err != nil {
			return nil, err
		}
		pods = append(pods, list.Items...)
		options.Continue = list.Continue
		if options.Continue == "" {
			return pods, nil
		}
	}
}

func (d kubernetesDrainer) drainablePod(ctx context.Context, pod corev1.Pod) (bool, error) {
	if _, mirror := pod.Annotations[corev1.MirrorPodAnnotationKey]; mirror {
		return false, nil
	}
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return true, nil
	}
	key := pod.Namespace + "/" + pod.Name
	owner := metav1.GetControllerOf(&pod)
	if owner != nil {
		if owner.Kind != "DaemonSet" {
			return true, nil
		}
		daemonSet, err := d.apps.DaemonSets(pod.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
		if err == nil && daemonSet.UID == owner.UID {
			return false, nil
		}
		if err != nil && !apierrors.IsNotFound(err) {
			return false, drainAPIError("inspect DaemonSet controller for pod "+key, err)
		}
	}
	return false, fmt.Errorf("pod %s has no managing controller; refusing eviction", key)
}

func drainAPIError(operation string, err error) error {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, cause) {
			return fmt.Errorf("%s: %w", operation, cause)
		}
	}
	if reason := apierrors.ReasonForError(err); reason != metav1.StatusReasonUnknown {
		return fmt.Errorf("%s: Kubernetes API returned %s", operation, reason)
	}
	return fmt.Errorf("%s: Kubernetes API request failed", operation)
}
