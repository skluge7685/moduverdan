package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	nodeauth "github.com/moduverdan/moduverdan/contracts/node-auth/v1"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/enroll"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/monitor"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/registry"
)

// ClusterNodes reads the Kubernetes state of every node.
type ClusterNodes interface {
	ListNodes(context.Context) ([]enroll.NodeObservation, error)
}

type monitoredNode struct {
	ID                string               `json:"id,omitempty"`
	Name              string               `json:"name"`
	Role              string               `json:"role,omitempty"`
	InternalAddress   string               `json:"internalAddress,omitempty"`
	ExternalAddress   string               `json:"externalAddress,omitempty"`
	EnrollmentState   string               `json:"enrollmentState"`
	Status            monitor.Status       `json:"status"`
	Reason            string               `json:"reason"`
	LastCheck         *time.Time           `json:"lastCheck,omitempty"`
	KubernetesVersion string               `json:"kubernetesVersion,omitempty"`
	CPUCapacity       string               `json:"cpuCapacity,omitempty"`
	CPUAllocatable    string               `json:"cpuAllocatable,omitempty"`
	MemoryCapacity    string               `json:"memoryCapacity,omitempty"`
	MemoryAllocatable string               `json:"memoryAllocatable,omitempty"`
	PodCount          int                  `json:"podCount"`
	Pods              []monitoredPod       `json:"pods,omitempty"`
	Conditions        []monitoredCondition `json:"conditions,omitempty"`
	Cordoned          bool                 `json:"cordoned"`
}

type monitoredCondition struct {
	Type               string     `json:"type"`
	Status             string     `json:"status"`
	Reason             string     `json:"reason,omitempty"`
	Message            string     `json:"message,omitempty"`
	LastTransitionTime *time.Time `json:"lastTransitionTime,omitempty"`
}

func monitoredConditions(conditions []enroll.NodeCondition) []monitoredCondition {
	result := make([]monitoredCondition, 0, len(conditions))
	for _, condition := range conditions {
		item := monitoredCondition{Type: condition.Type, Status: condition.Status, Reason: condition.Reason, Message: condition.Message}
		if !condition.LastTransitionTime.IsZero() {
			transition := condition.LastTransitionTime
			item.LastTransitionTime = &transition
		}
		result = append(result, item)
	}
	return result
}

type monitoredPod struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	Phase     string    `json:"phase"`
	Reason    string    `json:"reason,omitempty"`
	Ready     string    `json:"ready"`
	Restarts  int       `json:"restarts"`
	CreatedAt time.Time `json:"createdAt"`
}

// monitoringTimeout bounds one Kubernetes read so a slow API cannot stall the view.
const monitoringTimeout = 10 * time.Second

func (s *Server) monitorNodes(w http.ResponseWriter, r *http.Request) {
	const action = "node.monitor"
	actor, body, ok := s.authorize(w, r, action, nodeauth.Read)
	if !ok {
		return
	}
	if len(body) != 0 || len(r.URL.Query()) != 0 {
		s.reject(w, r, actor.Subject, action, "rejected", http.StatusBadRequest, "request must have no body or parameters")
		return
	}
	registered, err := s.allRegisteredNodes(r.Context())
	if err != nil {
		s.logger.Error("list nodes for monitoring", "error", err)
		s.reject(w, r, actor.Subject, action, "failed", http.StatusServiceUnavailable, "node registry unavailable")
		return
	}
	checkedAt := time.Now()
	observed := map[string]enroll.NodeObservation{}
	clusterError := ""
	servers := 0
	if s.clusterNodes == nil {
		clusterError = "cluster API is not configured"
	} else {
		readCtx, cancel := context.WithTimeout(r.Context(), monitoringTimeout)
		nodes, err := s.clusterNodes.ListNodes(readCtx)
		cancel()
		if err != nil {
			s.logger.Error("read cluster nodes", "error", err)
			clusterError = "cluster API unavailable"
		}
		for _, node := range nodes {
			observed[node.Name] = node
			if node.ControlPlane {
				servers++
			}
		}
	}
	result := make([]monitoredNode, 0, len(registered)+len(observed))
	seen := map[string]bool{}
	for _, node := range registered {
		seen[node.Name] = true
		entry := monitoredNode{ID: node.ID, Name: node.Name, Role: node.Role,
			InternalAddress: node.InternalAddress, ExternalAddress: node.ExternalAddress, EnrollmentState: node.State}
		observation, present := observed[node.Name]
		switch {
		case clusterError != "":
			entry.Status, entry.Reason = monitor.Unknown, clusterError
		case !present:
			entry.Status, entry.Reason = monitor.Unknown, "not present in the cluster"
		default:
			applyObservation(&entry, observation, checkedAt)
		}
		result = append(result, entry)
	}
	for name, observation := range observed {
		if seen[name] {
			continue
		}
		entry := monitoredNode{Name: name, EnrollmentState: "unregistered"}
		if observation.ControlPlane {
			entry.Role = "server"
		}
		applyObservation(&entry, observation, checkedAt)
		result = append(result, entry)
	}
	if err := s.audit(r.Context(), actor.Subject, action, "success"); err != nil {
		s.logger.Error("write node audit event", "action", action, "error", err)
		http.Error(w, "node audit unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"checkedAt":        checkedAt,
		"clusterAvailable": clusterError == "",
		"clusterError":     clusterError,
		"servers":          servers,
		"nodes":            result,
	}, s.logger)
}

func applyObservation(entry *monitoredNode, observation enroll.NodeObservation, checkedAt time.Time) {
	heartbeat := observation.LeaseRenewed
	if heartbeat.IsZero() {
		heartbeat = observation.ReadyHeartbeat
	}
	result := monitor.Evaluate(monitor.Input{
		Now:           checkedAt,
		ReadyStatus:   observation.ReadyStatus,
		Heartbeat:     heartbeat,
		Conditions:    observation.Conditions,
		Unschedulable: observation.Unschedulable,
	})
	entry.Status, entry.Reason = result.Status, result.Reason
	if !heartbeat.IsZero() {
		entry.LastCheck = &heartbeat
	}
	entry.Cordoned = observation.Unschedulable
	entry.Conditions = monitoredConditions(observation.ConditionDetails)
	entry.KubernetesVersion = observation.KubeletVersion
	entry.CPUCapacity = observation.Capacity["cpu"]
	entry.CPUAllocatable = observation.Allocatable["cpu"]
	entry.MemoryCapacity = observation.Capacity["memory"]
	entry.MemoryAllocatable = observation.Allocatable["memory"]
	entry.PodCount = observation.PodCount
	for _, pod := range observation.Pods {
		entry.Pods = append(entry.Pods, monitoredPod{
			Namespace: pod.Namespace, Name: pod.Name, Phase: pod.Phase, Reason: pod.Reason,
			Ready: fmt.Sprintf("%d/%d", pod.Ready, pod.Containers), Restarts: pod.Restarts, CreatedAt: pod.CreatedAt,
		})
	}
}

// allRegisteredNodes pages through the registry in its maximum batch size.
func (s *Server) allRegisteredNodes(ctx context.Context) ([]registry.Node, error) {
	var all []registry.Node
	after := ""
	for {
		batch, err := s.store.List(ctx, after, 200)
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 200 {
			return all, nil
		}
		after = batch[len(batch)-1].ID
	}
}
