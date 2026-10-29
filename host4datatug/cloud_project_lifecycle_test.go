// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-go-core/facade"
)

func TestCloudProjectLifecycleBindsCorePorts(t *testing.T) {
	options := CloudProjectLifecycle()
	if _, ok := options.Invites.(*facade4invitus.SpaceInvites); !ok || options.Spaces == nil || options.Members == nil {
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
	originalRemove := removeContactusSpaceMember
	t.Cleanup(func() { removeContactusSpaceMember = originalRemove })
	var removed dto4contactus.ContactRequest
	removeContactusSpaceMember = func(_ facade.ContextWithUser, request dto4contactus.ContactRequest) error {
		removed = request
		return refused
	}
	if err := options.Members.RemoveSpaceMember(facade.NewContextWithUserID(context.Background(), "u1"), "space1", "c1"); !errors.Is(err, refused) || removed.SpaceID != "space1" || removed.ContactID != "c1" {
		t.Fatalf("remove = %v, request = %+v", err, removed)
	}
}
