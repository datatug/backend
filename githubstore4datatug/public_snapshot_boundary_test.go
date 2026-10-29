package githubstore4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/datatug/datatug-core/pkg/dto"
)

func TestOpenPublicProjectSnapshotRejectsInvalidRepositoryBeforeNetwork(t *testing.T) {
	scope := dto.EnvironmentScope{StoreID: "github.com", ProjectID: "project"}
	snapshot, resolved, err := OpenPublicProjectSnapshot(context.Background(), scope, "../private", "repo", "")
	if !errors.Is(err, ErrInvalidProjectSnapshot) || snapshot != nil || resolved.ProjectID != scope.ProjectID {
		t.Fatal("invalid public source opened", snapshot, resolved, err)
	}
}
