// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-go-core/facade"
)

func TestCloudProjectLifecycleBindsCorePorts(t *testing.T) {
	options := CloudProjectLifecycle()
	if _, ok := options.Invites.(*facade4invitus.SpaceInvites); !ok || options.Spaces == nil {
		t.Fatalf("options = %+v", options)
	}
	original := deleteCoreSpace
	t.Cleanup(func() { deleteCoreSpace = original })
	var got dto4spaceus.SpaceRequest
	refused := errors.New("refused")
	deleteCoreSpace = func(_ facade.ContextWithUser, request dto4spaceus.SpaceRequest) error {
		got = request
		return refused
	}
	if err := options.Spaces.DeleteCloudProjectSpace(facade.NewContextWithUserID(context.Background(), "u1"), "space1"); !errors.Is(err, refused) || got.SpaceID != "space1" {
		t.Fatalf("delete = %v, request = %+v", err, got)
	}
}
