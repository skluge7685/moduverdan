package enroll

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const (
	canaryImage   = "busybox:1.36"
	canaryTimeout = 5 * time.Minute
	canaryPort    = 8080
)

type canaryPod struct {
	Status struct {
		Phase string `json:"phase"`
		PodIP string `json:"podIP"`
	} `json:"status"`
}

// RunCanary starts two pods pinned to node in a throwaway namespace. The
// server container runs two processes (a shell and httpd); the client checks
// DNS and pod-to-pod HTTP on the same node. The namespace is always deleted.
func (c *Cluster) RunCanary(ctx context.Context, node string) error {
	suffix, err := randomString(6)
	if err != nil {
		return err
	}
	ns := "canary-" + suffix
	ctx, cancel := context.WithTimeout(ctx, canaryTimeout)
	defer cancel()
	namespace := map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns}}
	if err := c.do(ctx, http.MethodPost, "/api/v1/namespaces", "application/json", namespace, nil); err != nil {
		return fmt.Errorf("create canary namespace: %w", err)
	}
	defer c.deleteNamespace(ctx, ns)

	server := pod(node, "server", "mkdir -p /tmp/www && echo ok > /tmp/www/ok && httpd -f -p 8080 -h /tmp/www & sleep 3600", nil)
	if err := c.do(ctx, http.MethodPost, "/api/v1/namespaces/"+ns+"/pods", "application/json", server, nil); err != nil {
		return fmt.Errorf("create canary server pod: %w", err)
	}
	podIP := ""
	if err := c.awaitPod(ctx, ns, "server", func(p canaryPod) (bool, error) {
		if p.Status.Phase == "Failed" {
			return false, errors.New("server pod failed")
		}
		podIP = p.Status.PodIP
		return p.Status.Phase == "Running" && podIP != "", nil
	}); err != nil {
		return err
	}

	check := "nslookup kubernetes.default.svc.cluster.local >/dev/null && wget -q -T 5 -O - http://$TARGET_IP:8080/ok | grep -q ok"
	client := pod(node, "client", check, []map[string]string{{"name": "TARGET_IP", "value": podIP}})
	if err := c.do(ctx, http.MethodPost, "/api/v1/namespaces/"+ns+"/pods", "application/json", client, nil); err != nil {
		return fmt.Errorf("create canary client pod: %w", err)
	}
	return c.awaitPod(ctx, ns, "client", func(p canaryPod) (bool, error) {
		switch p.Status.Phase {
		case "Succeeded":
			return true, nil
		case "Failed":
			return false, errors.New("client check failed: DNS or pod-to-pod connectivity")
		}
		return false, nil
	})
}

func pod(node, role, command string, env []map[string]string) map[string]any {
	container := map[string]any{"name": role, "image": canaryImage, "command": []string{"sh", "-c", command}}
	if env != nil {
		container["env"] = env
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": role, "labels": map[string]string{"app": "moduverdan-canary"}},
		"spec": map[string]any{
			"nodeName":      node,
			"restartPolicy": "Never",
			"containers":    []any{container},
		},
	}
}

func (c *Cluster) awaitPod(ctx context.Context, ns, name string, done func(canaryPod) (bool, error)) error {
	ticker := time.NewTicker(readyPollInterval)
	defer ticker.Stop()
	for {
		var p canaryPod
		if err := c.do(ctx, http.MethodGet, "/api/v1/namespaces/"+ns+"/pods/"+name, "", nil, &p); err == nil {
			finished, err := done(p)
			if err != nil {
				return err
			}
			if finished {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("canary pod %s timed out: %w", name, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (c *Cluster) deleteNamespace(ctx context.Context, ns string) {
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	_ = c.do(cleanup, http.MethodDelete, "/api/v1/namespaces/"+ns, "", nil, nil)
}
