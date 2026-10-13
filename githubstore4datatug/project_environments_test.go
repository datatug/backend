package githubstore4datatug

import (
	"context"
	"testing"
)

func TestPinnedSnapshotEnvironmentDiscovery(t *testing.T) {
	fake := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	environments, err := snapshot.Environments(context.Background())
	if err != nil || len(environments) == 0 || environments.GetByID("local") == nil {
		t.Fatalf("declared environments %+v %v", environments, err)
	}
	if fake.refReads != 1 {
		t.Fatal("environment discovery refreshed source branch")
	}
	fake.corrupt = true
	if _, err = snapshot.Environments(context.Background()); err == nil {
		t.Fatal("corrupt environment blob admitted")
	}
}
