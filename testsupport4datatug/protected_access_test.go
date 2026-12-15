package testsupport4datatug

import (
	"context"
	"encoding/json/v2"
	"slices"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

func TestAccessControlFixtureHasIndependentActiveMemberUserDocuments(t *testing.T) {
	p := NewProtectedProject(t)
	for _, member := range []struct{ uid, contact string }{{MemberUID, MemberContactID}, {TargetUID, TargetContactID}} {
		user := dbo4userus.NewUserEntry(member.uid)
		if err := p.DB.Get(context.Background(), user.Record); err != nil {
			t.Fatal(err)
		}
		brief := user.Data.GetUserSpaceInfoByID(coretypes.SpaceID(SpaceID))
		if user.Data.Status != dbmodels.StatusActive || user.Data.UserID != member.uid || user.Data.CreatedBy != member.uid || brief == nil || brief.UserContactID != member.contact ||
			!slices.Equal(brief.Roles, []string{const4contactus.SpaceMemberRoleMember}) || slices.Contains(user.Data.Roles, const4contactus.SpaceMemberRoleOwner) {
			t.Fatalf("member inherited owner or inactive user state: %+v", user.Data)
		}
	}
	p.LinkMemberAsViewer(t)
	if p.Service == nil {
		t.Fatal("fixture hid its actual project service")
	}
	fingerprint := dataaccess.Fingerprint{Engine: "sqlite", Database: "controlled", EngineIdentity: "fixture-only"}
	p.SetControlledConnection(t, "catalog", fingerprint)
	p.SetControlledConnection(t, "catalog2", fingerprint)
	r, project := models4datatug.NewSharedLinkedProjectRecord(SpaceID, p.ProjectID)
	if err := p.DB.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	var descriptor struct {
		ID          string                 `json:"id"`
		Fingerprint dataaccess.Fingerprint `json:"accessFingerprint"`
	}
	if err := json.Unmarshal([]byte(project.Connections["catalog"]), &descriptor); err != nil || descriptor.ID != "catalog" || descriptor.Fingerprint != fingerprint || project.ConnectionsRevision != 2 {
		t.Fatalf("controlled descriptor: %+v %v", descriptor, err)
	}
}

func TestAccessControlFixtureRejectsMissingDatabaseAndInvalidDescriptor(t *testing.T) {
	recorder := &failureRecorder{}
	if p := NewProtectedProjectWithDatabase(recorder, nil); p != nil || len(recorder.failure) == 0 {
		t.Fatal("missing database accepted")
	}
	p := NewProtectedProject(t)
	recorder.failure = nil
	p.SetControlledConnection(recorder, "../invalid", dataaccess.Fingerprint{})
	if len(recorder.failure) == 0 {
		t.Fatal("invalid descriptor accepted")
	}
}

// Fixture setup failures normally terminate *testing.T. This recorder panics
// at the same boundary so tests can observe failure without continuing setup.
type accessFixtureFatal struct{ testing.TB }

func (accessFixtureFatal) Helper()           {}
func (accessFixtureFatal) Fatal(args ...any) { panic(args) }

func TestAccessControlFixtureRefusesDuplicateAndMissingProject(t *testing.T) {
	p := NewProtectedProject(t)
	fp := dataaccess.Fingerprint{Engine: "sqlite", Database: "db", Address: "fixture"}
	p.SetControlledConnection(t, "catalog", fp)
	for _, id := range []string{p.ProjectID, "missing"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("fixture storage error was ignored")
				}
			}()
			copy := *p
			copy.ProjectID = id
			copy.SetControlledConnection(accessFixtureFatal{}, "catalog", fp)
		}()
	}
}
