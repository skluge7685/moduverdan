package enroll

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeDecommissionStore struct {
	finished bool
	step     string
	reason   string
}

func (f *fakeDecommissionStore) FinishDecommission(_ context.Context, _, _, step, reason string) error {
	f.finished, f.step, f.reason = true, step, reason
	return nil
}

// recordingSteps returns steps that log their name, with the named step failing when fail is set.
func recordingSteps(order *[]string, fail string) DecommissionSteps {
	step := func(name string) func(context.Context) error {
		return func(context.Context) error {
			*order = append(*order, name)
			if name == fail {
				return errors.New(name + " failed")
			}
			return nil
		}
	}
	return DecommissionSteps{
		Guard: step("guard"), Cordon: step("cordon"), Drain: step("drain"),
		Uninstall: step("uninstall"), DeleteNode: step("delete-node"),
	}
}

func TestDecommissionRemovesNodeAfterDrain(t *testing.T) {
	var order []string
	store := &fakeDecommissionStore{}
	steps := recordingSteps(&order, "")
	steps.Uninstall = nil
	if err := (Decommission{Store: store, Steps: steps}).Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []string{"guard", "cordon", "drain", "delete-node"}
	if !reflect.DeepEqual(order, want) || !store.finished || store.step != "" {
		t.Fatalf("order = %v, recorded step %q finished %v; want %v and a successful outcome", order, store.step, store.finished, want)
	}
}

func TestDecommissionKeepsNodeWhenUninstallFails(t *testing.T) {
	var order []string
	store := &fakeDecommissionStore{}
	err := (Decommission{Store: store, Steps: recordingSteps(&order, "uninstall")}).Run(context.Background())
	if err == nil || store.step != "uninstall" {
		t.Fatalf("Run error = %v, recorded step %q; want uninstall failure", err, store.step)
	}
	if !reflect.DeepEqual(order, []string{"guard", "cordon", "drain", "uninstall"}) {
		t.Fatalf("order = %v; the Node must not be deleted after a failed uninstall", order)
	}
}

func TestDecommissionStopsWhenGuardRefuses(t *testing.T) {
	var order []string
	store := &fakeDecommissionStore{}
	steps := recordingSteps(&order, "")
	steps.Guard = func(context.Context) error {
		order = append(order, "guard")
		return errors.New("data-tier pod runs on modurivon-2")
	}
	err := (Decommission{Store: store, Steps: steps}).Run(context.Background())
	if err == nil || store.step != "guard" || !strings.Contains(store.reason, "data-tier") {
		t.Fatalf("Run error = %v, step %q, reason %q; want guard refusal", err, store.step, store.reason)
	}
	if !reflect.DeepEqual(order, []string{"guard"}) {
		t.Fatalf("order = %v; nothing after the guard may run", order)
	}
}

func TestDecommissionOverrideSkipsOnlyTheGuard(t *testing.T) {
	var order []string
	store := &fakeDecommissionStore{}
	steps := recordingSteps(&order, "")
	steps.Uninstall = nil
	steps.Guard = nil
	if err := (Decommission{Store: store, Steps: steps}).Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !reflect.DeepEqual(order, []string{"cordon", "drain", "delete-node"}) || store.step != "" {
		t.Fatalf("order = %v, step %q; want the run without the guard", order, store.step)
	}
}
