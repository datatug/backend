// Copyright 2026 Sneat.co
package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type cloudLifecycleRouteFake struct {
	archive facade4datatug.CloudProjectArchiveCommand
	actor   string
	remove  facade4datatug.CloudProjectDeleteCommand
	result  facade4datatug.CloudProjectDeleteResult
	err     error
}

func (f *cloudLifecycleRouteFake) SetCloudProjectArchived(_ context.Context, actor string, command facade4datatug.CloudProjectArchiveCommand) error {
	f.actor, f.archive = actor, command
	return f.err
}

func (f *cloudLifecycleRouteFake) DeleteCloudProject(ctx facade.ContextWithUser, command facade4datatug.CloudProjectDeleteCommand) (facade4datatug.CloudProjectDeleteResult, error) {
	f.actor, f.remove = ctx.User().GetUserID(), command
	return f.result, f.err
}

func TestCloudProjectLifecycleSpacePath(t *testing.T) {
	stubVerification(t, sneatcoretesting.NewMemoryDB())
	unbound := CloudProjectLifecycleRouteOptions{}
	for _, handler := range []http.HandlerFunc{httpPostDeleteProject(unbound), httpPostArchiveProject(unbound)} {
		if w := lifecycleCall(handler, "?store=firestore", `{"spaceID":"s1","project":"p1","archived":true}`); w.Code != http.StatusServiceUnavailable || errorCode(t, w) != "unavailable" {
			t.Fatalf("unbound = %d %s", w.Code, w.Body.String())
		}
	}
	fake := &cloudLifecycleRouteFake{result: facade4datatug.CloudProjectDeleteResult{SpaceDeleted: true, InvitesRevokePending: true}}
	options := CloudProjectLifecycleRouteOptions{Service: fake}
	archive, remove := httpPostArchiveProject(options), httpPostDeleteProject(options)
	if w := lifecycleCall(archive, "?store=firestore", `{"spaceID":"s1","project":"p1","archived":true}`); w.Code != http.StatusNoContent || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("archive = %d %s", w.Code, w.Body.String())
	}
	if fake.actor != "user1" || fake.archive != (facade4datatug.CloudProjectArchiveCommand{SpaceID: "s1", ProjectID: "p1", Archived: true}) {
		t.Fatalf("archive command = %s %+v", fake.actor, fake.archive)
	}
	if w := lifecycleCall(archive, "?store=firestore", `{"spaceID":"s1","project":"p1"}`); w.Code != http.StatusBadRequest || errorCode(t, w) != "archived_required" {
		t.Fatalf("archive without archived = %d %s", w.Code, w.Body.String())
	}
	w := lifecycleCall(remove, "?store=firestore", `{"spaceID":"s1","project":"p1","confirmTitle":"My first project"}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"spaceDeleted":true,"spaceKept":false,"purgePending":false,"invitesRevokePending":true,"membersRemovePending":false,"spaceDeletePending":false,"resumeQueued":false}` {
		t.Fatalf("delete = %d %s", w.Code, w.Body.String())
	}
	if fake.remove != (facade4datatug.CloudProjectDeleteCommand{SpaceID: "s1", ProjectID: "p1", ConfirmTitle: "My first project"}) {
		t.Fatalf("delete command = %+v", fake.remove)
	}
	if w := lifecycleCall(remove, "?store=firestore", `{"spaceID":"bad/id","project":"p1"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad space id = %d", w.Code)
	}
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		facade4datatug.ErrProjectNotFound:                  {http.StatusNotFound, "not_found"},
		facade4datatug.ErrCloudProjectNotOwner:             {http.StatusForbidden, "not_owner"},
		facade4datatug.ErrCloudProjectConfirmTitleMismatch: {http.StatusBadRequest, "confirm_title_mismatch"},
		facade4datatug.ErrProjectNotEmpty:                  {http.StatusConflict, "project_not_empty"},
		facade4datatug.ErrSharedProjectInvalid:             {http.StatusBadRequest, "invalid"},
		facade4datatug.ErrSharedProjectConflict:            {http.StatusConflict, "conflict"},
		facade4datatug.ErrSharedProjectUnavailable:         {http.StatusServiceUnavailable, "unavailable"},
		errors.New("internal"):                             {http.StatusInternalServerError, ""},
	} {
		fake.err = err
		for name, handler := range map[string]http.HandlerFunc{"archive": archive, "delete": remove} {
			w := lifecycleCall(handler, "?store=firestore", `{"spaceID":"s1","project":"p1","archived":false,"confirmTitle":"T"}`)
			if w.Code != want.status || want.code != "" && errorCode(t, w) != want.code {
				t.Errorf("%s %v = %d %s", name, err, w.Code, w.Body.String())
			}
		}
	}
}
