package smoke

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/paulgmiller/infestation/internal/executil"
)

func waitForEndpoints(ctx context.Context, kubectl func(context.Context, ...string) executil.Result, nodes []Node, runID string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	services := make([]string, len(nodes))
	for i, node := range nodes {
		services[i] = webName(node.Name, runID)
	}
	missing := append([]string(nil), services...)
	var snapshot string
	for {
		result := kubectl(ctx, "-n", Namespace, "get", "endpointslices",
			"-l", "kubernetes.io/service-name in ("+strings.Join(services, ",")+")", "-o", "json")
		if ctx.Err() != nil {
			return snapshot, fmt.Errorf("waiting for ready web endpoints (%s): %w", strings.Join(missing, ", "), ctx.Err())
		}
		if err := result.Err("list smoke EndpointSlices"); err != nil {
			return snapshot, err
		}
		snapshot = result.Stdout
		ready, err := readyServices(snapshot)
		if err != nil {
			return snapshot, err
		}
		missing = missing[:0]
		for _, service := range services {
			if !ready[service] {
				missing = append(missing, service)
			}
		}
		if len(missing) == 0 {
			return snapshot, nil
		}
		select {
		case <-ctx.Done():
			return snapshot, fmt.Errorf("waiting for ready web endpoints (%s): %w", strings.Join(missing, ", "), ctx.Err())
		case <-ticker.C:
		}
	}
}

func readyServices(raw string) (map[string]bool, error) {
	var slices struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string
			}
			Endpoints []struct {
				Addresses  []string
				Conditions struct {
					Ready       bool
					Terminating bool
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &slices); err != nil {
		return nil, fmt.Errorf("decode smoke EndpointSlices: %w", err)
	}
	ready := make(map[string]bool)
	for _, slice := range slices.Items {
		for _, endpoint := range slice.Endpoints {
			if endpoint.Conditions.Ready && !endpoint.Conditions.Terminating && len(endpoint.Addresses) > 0 {
				ready[slice.Metadata.Labels["kubernetes.io/service-name"]] = true
				break
			}
		}
	}
	return ready, nil
}
