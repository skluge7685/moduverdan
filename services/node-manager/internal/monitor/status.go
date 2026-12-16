// Package monitor derives the health status shown for each node. It is a pure
// function of the Kubernetes node state, so the rules can be tested without a
// cluster.
package monitor

import (
	"fmt"
	"time"
)

type Status string

const (
	OK       Status = "ok"
	Degraded Status = "degraded"
	Down     Status = "down"
	Unknown  Status = "unknown"
)

// MaxHeartbeatAge is the oldest heartbeat that still counts as current.
// Older data is reported as unknown, never as healthy.
const MaxHeartbeatAge = 60 * time.Second

// Input is the Kubernetes state of one node at Now.
type Input struct {
	Now time.Time
	// ReadyStatus is the Ready condition status ("True", "False", "Unknown"),
	// or empty when the node reports no Ready condition.
	ReadyStatus string
	// Heartbeat is the node's latest sign of life: the kube-node-lease renewTime,
	// or the Ready condition heartbeat when no Lease exists.
	Heartbeat time.Time
	// Conditions maps other condition types to their status.
	Conditions    map[string]string
	Unschedulable bool
}

type Result struct {
	Status Status
	Reason string
}

// pressureConditions are the conditions that degrade a Ready node when True.
var pressureConditions = []string{"MemoryPressure", "DiskPressure", "PIDPressure", "NetworkUnavailable"}

// Evaluate applies the status rules in order: stale or missing data is unknown,
// a node that is not Ready is down, and a Ready node with pressure or a cordon
// is degraded.
func Evaluate(in Input) Result {
	if in.ReadyStatus == "" {
		return Result{Unknown, "no Ready condition reported"}
	}
	if in.Heartbeat.IsZero() || in.Now.Sub(in.Heartbeat) > MaxHeartbeatAge {
		return Result{Unknown, "last heartbeat is older than 60 seconds"}
	}
	switch in.ReadyStatus {
	case "False":
		return Result{Down, "kubelet reports NotReady"}
	case "True":
	default:
		return Result{Down, "node controller lost contact (Ready is Unknown)"}
	}
	for _, condition := range pressureConditions {
		if in.Conditions[condition] == "True" {
			return Result{Degraded, fmt.Sprintf("%s is True", condition)}
		}
	}
	if in.Unschedulable {
		return Result{Degraded, "node is cordoned"}
	}
	return Result{OK, "Ready"}
}
