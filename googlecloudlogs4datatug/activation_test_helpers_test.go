package googlecloudlogs4datatug

import (
	"context"
	"testing"
)

func openActivationForTest(t *testing.T, ctx context.Context, registry *Registry, uid string) uint64 {
	t.Helper()
	status, err := registry.activationStatus(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Initialized {
		status, err = registry.changeActivation(ctx, uid, 0, true)
		if err != nil {
			t.Fatal(err)
		}
	}
	if status.Paused {
		status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
		if err != nil {
			t.Fatal(err)
		}
	}
	return status.Epoch
}
