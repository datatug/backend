package testsupport4datatug

import (
	"context"
	"encoding/json/v2"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/sneat-co/sneat-core-modules/linkage/dbo4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/dto4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/facade4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// LinkMemberAsViewer uses the existing reciprocal linkage command and native
// current-owner policy. This is fixture setup, not a decision-auth adapter or
// production entitlement proof; Business remains synthetic test evidence.
func (p *ProtectedProject) LinkMemberAsViewer(t testing.TB) {
	t.Helper()
	policies, err := host4datatug.ProjectRelationshipMutationPolicies(p.DB, p.Business)
	must(t, err)
	ctx := facade.NewContextWithUserID(policies.Bind(facade.WithSneatDB(context.Background(), p.DB)), OwnerUID)
	_, err = facade4linkage.UpdateItemRelationships(ctx, dto4linkage.UpdateItemRequest{
		SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(SpaceID)}, ItemRef: p.ProjectItemRef(),
		UpdateRelatedFieldRequest: dto4linkage.UpdateRelatedFieldRequest{Related: []dbo4linkage.RelationshipItemRolesCommand{{ItemRef: ContactItemRef(MemberContactID), Add: &dbo4linkage.RolesCommand{RolesOfItem: []string{"viewer"}}}}},
	})
	must(t, err)
}

// SetControlledConnection stores a test catalog descriptor. Its fingerprint
// is fixture metadata, never actual-source identity proof. A host opener must
// independently bind the real source; catalog editors have no such authority.
func (p *ProtectedProject) SetControlledConnection(t testing.TB, catalogID string, fingerprint dataaccess.Fingerprint) {
	t.Helper()
	if models4datatug.ValidateSharedProjectIdentifier(catalogID) != nil || fingerprint.Engine == "" || fingerprint.Database == "" || fingerprint.EngineIdentity == "" && fingerprint.Address == "" {
		t.Fatal("invalid controlled connection")
		return
	}
	entry, err := json.Marshal(struct {
		ID                string                 `json:"id"`
		Title             string                 `json:"title"`
		AccessFingerprint dataaccess.Fingerprint `json:"accessFingerprint"`
	}{catalogID, "Controlled access test data", fingerprint})
	must(t, err)
	err = p.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := models4datatug.NewSharedLinkedProjectRecord(SpaceID, p.ProjectID)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		if project.Connections == nil {
			project.Connections = make(map[string]string)
		}
		if _, exists := project.Connections[catalogID]; exists {
			return errors.New("controlled connection already exists")
		}
		project.ConnectionCatalog = "own"
		project.Connections[catalogID] = string(entry)
		project.ConnectionsRevision++
		return tx.Set(ctx, r)
	})
	must(t, err)
}
