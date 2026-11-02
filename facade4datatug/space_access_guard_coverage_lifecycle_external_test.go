// Copyright 2026 Sneat.co
package facade4datatug_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

var errIntegGuardInjected = errors.New("integ-guard injected failure")

// integGuardPromoteToCloud turns the fixture's protected Business project into
// a managed cloud project shape so the whole-project lifecycle commands accept
// it. It keeps the native direct roles and any native Space grant already
// written by changeSpaceGrant intact.
func integGuardPromoteToCloud(t *testing.T, p *testsupport4datatug.ProtectedProject) {
	t.Helper()
	if err := p.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, p.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		project.Access = m.AccessProtected
		project.ConnectionCatalog = m.ConnectionCatalogOwn
		project.DedicatedSpace = true
		if project.LinkageRevision < 1 {
			project.LinkageRevision = 1
		}
		if project.ProjectLifecycleEpoch == "" {
			if err := project.InitializeProjectLifecycleEpoch(); err != nil {
				return err
			}
		}
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

// integGuardManagedCloudProject is a managed (protected, linked) cloud project
// whose owner and viewer are real direct project contacts.
func integGuardManagedCloudProject(t *testing.T) *testsupport4datatug.ProtectedProject {
	t.Helper()
	p := testsupport4datatug.NewProtectedProject(t)
	p.LinkMemberAsViewer(t)
	integGuardPromoteToCloud(t, p)
	return p
}

// integGuardManagedCloudGrantedProject additionally carries a real native
// Space grant: the granted team's member is a Space-derived Owner while the
// direct viewer role on the same contact stays an independent basis.
func integGuardManagedCloudGrantedProject(t *testing.T) (*testsupport4datatug.ProtectedProject, testsupport4datatug.NativeBusinessSpace) {
	t.Helper()
	testsupport4datatug.EnsureNativeContactusComposition()
	p := testsupport4datatug.NewProtectedProject(t)
	p.LinkMemberAsViewer(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, p.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	changeSpaceGrant(t, p, testsupport4datatug.OwnerUID, teams[0].ID, []string{"owner"}, m.SpaceAccessSetRoles, "integ_guard_owner_grant")
	integGuardPromoteToCloud(t, p)
	return p, teams[0]
}

func integGuardReadProject(t *testing.T, p *testsupport4datatug.ProtectedProject) *m.SharedLinkedProject {
	t.Helper()
	r, project := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, p.ProjectID)
	if err := p.DB.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return project
}

func integGuardProjectExists(t *testing.T, p *testsupport4datatug.ProtectedProject) bool {
	t.Helper()
	r, _ := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, p.ProjectID)
	err := p.DB.Get(context.Background(), r)
	if err != nil && !record.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

func integGuardArchive(p *testsupport4datatug.ProtectedProject, actor string, archived bool) error {
	return p.Service.SetCloudProjectArchived(context.Background(), actor, facade4datatug.CloudProjectArchiveCommand{
		SpaceID: testsupport4datatug.SpaceID, ProjectID: p.ProjectID, Archived: archived,
	})
}

func integGuardDelete(p *testsupport4datatug.ProtectedProject, actor, title string) (facade4datatug.CloudProjectDeleteResult, error) {
	return p.Service.DeleteCloudProject(facade.NewContextWithUserID(context.Background(), actor), facade4datatug.CloudProjectDeleteCommand{
		SpaceID: testsupport4datatug.SpaceID, ProjectID: p.ProjectID, ConfirmTitle: title,
	})
}

func integGuardUpdateProject(t *testing.T, p *testsupport4datatug.ProtectedProject, updates ...update.Update) {
	t.Helper()
	r, _ := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, p.ProjectID)
	if err := p.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, r.Key(), updates)
	}); err != nil {
		t.Fatal(err)
	}
}

func integGuardRawJSON(t *testing.T, db dal.DB, key *record.Key) string {
	t.Helper()
	value := map[string]any{}
	if err := db.Get(context.Background(), record.NewRecordWithData(key, &value)); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func integGuardTeamSpaceKey(teamID string) *record.Key {
	return record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", teamID), "ext", "linkage")
}

func integGuardContactLinkageKey(space, contactID string) *record.Key {
	ext := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", space), "ext", "contactus")
	return record.NewKeyWithParentAndID(ext, "contacts", contactID)
}

func integGuardLinkageFields(t *testing.T, db dal.DB, key *record.Key) map[string]any {
	t.Helper()
	fields := map[string]any{}
	if err := db.Get(context.Background(), record.NewRecordWithData(key, &fields)); err != nil {
		t.Fatal(err)
	}
	return fields
}

func integGuardStoreLinkageFields(t *testing.T, db dal.DB, key *record.Key, fields map[string]any) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(key, &fields))
	}); err != nil {
		t.Fatal(err)
	}
}

func integGuardMapPath(value any, path ...string) (map[string]any, bool) {
	current, ok := value.(map[string]any)
	for _, field := range path {
		if !ok {
			return nil, false
		}
		current, ok = current[field].(map[string]any)
	}
	return current, ok
}

// integGuardSeedUnrelatedProjectEntry adds a role-bearing project association
// that belongs to another project, so deletion can prove it leaves every
// unrelated entry untouched.
func integGuardSeedUnrelatedProjectEntry(t *testing.T, db dal.DB, key *record.Key, projectKey string) {
	t.Helper()
	fields := integGuardLinkageFields(t, db, key)
	related, ok := fields["related"].(map[string]any)
	if !ok {
		related = map[string]any{}
		fields["related"] = related
	}
	datatug, ok := related["datatug"].(map[string]any)
	if !ok {
		datatug = map[string]any{}
		related["datatug"] = datatug
	}
	projects, ok := datatug["projects"].(map[string]any)
	if !ok {
		projects = map[string]any{}
		datatug["projects"] = projects
	}
	projects[projectKey] = map[string]any{
		"associated":  true,
		"rolesToItem": map[string]any{"viewer": map[string]any{}},
		"rolesOfItem": map[string]any{},
	}
	integGuardStoreLinkageFields(t, db, key, fields)
}

// integGuardHasProjectGrantRoles walks the stored linkage value looking for a
// reciprocal project edge that still carries grant roles. Deletion may leave a
// role-free historical association, but it must not leave a usable grant.
func integGuardHasProjectGrantRoles(t *testing.T, db dal.DB, key *record.Key, projectID string) bool {
	t.Helper()
	raw := map[string]any{}
	if err := db.Get(context.Background(), record.NewRecordWithData(key, &raw)); err != nil {
		if record.IsNotFound(err) {
			return false
		}
		t.Fatal(err)
	}
	var walk func(value any) bool
	walk = func(value any) bool {
		switch typed := value.(type) {
		case map[string]any:
			for field, child := range typed {
				base, _, _ := strings.Cut(field, "@")
				if base == projectID {
					if item, ok := child.(map[string]any); ok {
						for _, rolesField := range []string{"rolesToItem", "rolesOfItem", "RolesToItem", "RolesOfItem"} {
							if roles, ok := item[rolesField].(map[string]any); ok && len(roles) > 0 {
								return true
							}
						}
					}
				}
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range typed {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	return walk(raw)
}

func integGuardProjectItems(fields map[string]any) (map[string]any, bool) {
	return integGuardMapPath(fields, "related", "datatug", "projects")
}

// integGuardExactProjectEdge returns the role maps for exactly projectKey in a
// linkage graph. It never matches another project whose id merely shares a
// prefix, so an unrelated association cannot satisfy a cleanup assertion.
func integGuardExactProjectEdge(t *testing.T, db dal.DB, key *record.Key, projectKey string) (toItem, ofItem map[string]any, found bool) {
	t.Helper()
	fields := integGuardLinkageFields(t, db, key)
	projects, ok := integGuardProjectItems(fields)
	if !ok {
		return nil, nil, false
	}
	item, ok := projects[projectKey].(map[string]any)
	if !ok {
		return nil, nil, false
	}
	toItem, _ = item["rolesToItem"].(map[string]any)
	ofItem, _ = item["rolesOfItem"].(map[string]any)
	return toItem, ofItem, true
}

func integGuardContactRefFromGraphKey(projectSpace, key string) (space, contactID string) {
	contactID, suffix, explicit := strings.Cut(key, "@")
	space = projectSpace
	if explicit {
		space = suffix
	}
	return space, contactID
}

// TestNativeSpaceGuardCoverageLifecycleSpaceDerivedOwner proves a real native
// Space-derived Owner can drive the control plane: archive then restore rotate
// the opaque project incarnation, while the contact's independent direct viewer
// basis is preserved and never widened into a second direct owner.
func TestNativeSpaceGuardCoverageLifecycleSpaceDerivedOwner(t *testing.T) {
	p, team := integGuardManagedCloudGrantedProject(t)
	before := integGuardReadProject(t, p)
	if before.ProjectLifecycleEpoch == "" {
		t.Fatal("fixture project has no lifecycle epoch")
	}
	if err := integGuardArchive(p, testsupport4datatug.MemberUID, true); err != nil {
		t.Fatalf("Space-derived owner archive: %v", err)
	}
	archived := integGuardReadProject(t, p)
	if archived.Archived == nil || archived.ProjectLifecycleEpoch == before.ProjectLifecycleEpoch {
		t.Fatalf("archive did not stamp/rotate: %+v", archived)
	}
	if m.ValidateProjectLifecycleEpoch(archived.ProjectLifecycleEpoch) != nil {
		t.Fatalf("archive minted a malformed epoch: %q", archived.ProjectLifecycleEpoch)
	}
	// A repeated archive is a no-op for the incarnation.
	firstEpoch := archived.ProjectLifecycleEpoch
	if err := integGuardArchive(p, testsupport4datatug.MemberUID, true); err != nil {
		t.Fatalf("repeated archive: %v", err)
	}
	if got := integGuardReadProject(t, p).ProjectLifecycleEpoch; got != firstEpoch {
		t.Fatalf("repeated archive advanced the epoch: %q != %q", got, firstEpoch)
	}
	// The same Space-derived Owner can restore the project.
	if err := integGuardArchive(p, testsupport4datatug.MemberUID, false); err != nil {
		t.Fatalf("Space-derived owner restore: %v", err)
	}
	restored := integGuardReadProject(t, p)
	if restored.Archived != nil || restored.ProjectLifecycleEpoch == firstEpoch {
		t.Fatalf("restore did not clear/rotate: %+v", restored)
	}
	// The direct Owner keeps the independent direct basis.
	if err := integGuardArchive(p, testsupport4datatug.OwnerUID, true); err != nil {
		t.Fatalf("direct owner archive: %v", err)
	}
	// A non-member is still refused by the current native grant.
	if err := integGuardArchive(p, testsupport4datatug.TargetUID, false); !errors.Is(err, facade4datatug.ErrProjectNotFound) {
		t.Fatalf("unrelated user archive = %v", err)
	}
	// The team grant itself is untouched by archive/restore.
	endpoint := integGuardRawJSON(t, p.DB, integGuardTeamSpaceKey(team.ID))
	if !strings.Contains(endpoint, p.ProjectID) {
		t.Fatalf("archive/restore removed the reciprocal Space grant: %s", endpoint)
	}
}

// TestNativeSpaceGuardCoverageLifecycleRefusals covers the project-status,
// lifecycle-epoch, zero-role and non-owner branches of the managed lifecycle
// role reader without writing anything on a refusal.
func TestNativeSpaceGuardCoverageLifecycleRefusals(t *testing.T) {
	t.Run("non-owner direct role", func(t *testing.T) {
		p := integGuardManagedCloudProject(t)
		if err := integGuardArchive(p, testsupport4datatug.MemberUID, true); !errors.Is(err, facade4datatug.ErrCloudProjectNotOwner) {
			t.Fatalf("viewer archive = %v", err)
		}
		if integGuardReadProject(t, p).Archived != nil {
			t.Fatal("refusal archived the project")
		}
	})
	t.Run("deleted project", func(t *testing.T) {
		p := integGuardManagedCloudProject(t)
		integGuardUpdateProject(t, p, update.ByFieldName("status", "deleted"))
		if err := integGuardArchive(p, testsupport4datatug.OwnerUID, true); !errors.Is(err, facade4datatug.ErrProjectNotFound) {
			t.Fatalf("deleted project archive = %v", err)
		}
	})
	t.Run("archived status without stamp", func(t *testing.T) {
		p := integGuardManagedCloudProject(t)
		integGuardUpdateProject(t, p, update.ByFieldName("status", "archived"))
		if err := integGuardArchive(p, testsupport4datatug.OwnerUID, false); err != nil {
			t.Fatalf("archived-status restore = %v", err)
		}
	})
	t.Run("malformed lifecycle epoch", func(t *testing.T) {
		p := integGuardManagedCloudProject(t)
		stamp := &m.Created{At: time.Now().UTC()}
		integGuardUpdateProject(t, p,
			update.ByFieldName("archived", stamp),
			update.ByFieldName("projectLifecycleEpoch", "not-a-canonical-epoch"))
		if err := integGuardArchive(p, testsupport4datatug.OwnerUID, false); !errors.Is(err, facade4datatug.ErrProjectNotFound) {
			t.Fatalf("malformed epoch restore = %v", err)
		}
	})
	t.Run("zero effective roles", func(t *testing.T) {
		p := integGuardManagedCloudProject(t)
		entry := dal4contactus.NewContactEntry(coretypes.SpaceID(testsupport4datatug.SpaceID), testsupport4datatug.OwnerContactID)
		if err := p.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, entry.Record); err != nil {
				return err
			}
			entry.Data.Status = dbmodels.StatusArchived
			return tx.Set(ctx, entry.Record)
		}); err != nil {
			t.Fatal(err)
		}
		if err := integGuardArchive(p, testsupport4datatug.OwnerUID, true); !errors.Is(err, facade4datatug.ErrProjectNotFound) {
			t.Fatalf("ownerless project archive = %v", err)
		}
	})
	t.Run("duplicate contact user", func(t *testing.T) {
		p := integGuardManagedCloudProject(t)
		const alias = "integ_guard_alias"
		aliasRef := contract4linkage.RelationshipEntityRef{
			SpaceID: coretypes.SpaceID(testsupport4datatug.SpaceID),
			ItemRef: testsupport4datatug.ContactItemRef(alias),
		}
		if err := p.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			member := dal4contactus.NewContactEntry(coretypes.SpaceID(testsupport4datatug.SpaceID), testsupport4datatug.MemberContactID)
			if err := tx.Get(ctx, member.Record); err != nil {
				return err
			}
			contact := dal4contactus.NewContactEntry(coretypes.SpaceID(testsupport4datatug.SpaceID), alias)
			*contact.Data = *member.Data
			contact.Data.UserID = testsupport4datatug.MemberUID
			contact.Data.Status = dbmodels.StatusActive
			contactGraph := contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
			if _, err := contactGraph.ApplyDirectedRelationshipAndID(time.Now().UTC(), testsupport4datatug.OwnerUID, coretypes.SpaceID(testsupport4datatug.SpaceID),
				contract4linkage.RelationshipItemRolesCommand{ItemRef: p.ProjectItemRef(), Add: &contract4linkage.RolesCommand{RolesToItem: []string{"viewer"}}}); err != nil {
				return err
			}
			contact.Data.Related = contactGraph.Related
			contact.Data.RelatedIDs = contactGraph.RelatedIDs
			projectRecord, project := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, p.ProjectID)
			if err := tx.Get(ctx, projectRecord); err != nil {
				return err
			}
			if _, err := project.ApplyDirectedRelationshipAndID(time.Now().UTC(), testsupport4datatug.OwnerUID, coretypes.SpaceID(testsupport4datatug.SpaceID),
				contract4linkage.RelationshipItemRolesCommand{ItemRef: aliasRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"viewer"}}}); err != nil {
				return err
			}
			if err := tx.Set(ctx, contact.Record); err != nil {
				return err
			}
			return tx.Set(ctx, projectRecord)
		}); err != nil {
			t.Fatal(err)
		}
		if err := integGuardArchive(p, testsupport4datatug.OwnerUID, true); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("duplicate-user roster = %v", err)
		}
	})
	t.Run("invalid ids and empty actor", func(t *testing.T) {
		p := integGuardManagedCloudProject(t)
		if err := p.Service.SetCloudProjectArchived(context.Background(), testsupport4datatug.OwnerUID, facade4datatug.CloudProjectArchiveCommand{SpaceID: "bad/id", ProjectID: p.ProjectID}); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
			t.Fatalf("bad space id = %v", err)
		}
		if err := integGuardArchive(p, "", true); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("empty actor = %v", err)
		}
	})
}

// TestNativeSpaceGuardCoverageLifecycleDelete proves the core removal of a
// managed cloud project: the project, both sides of its contact and Space
// grant edges, and its owner admission go, while unrelated project associations
// and their role maps stay untouched.
func TestNativeSpaceGuardCoverageLifecycleDelete(t *testing.T) {
	p, team := integGuardManagedCloudGrantedProject(t)
	ctx := context.Background()
	project := integGuardReadProject(t, p)
	admissionRecord, admission := m.NewProjectAdmissionRecord(testsupport4datatug.SpaceID, p.ProjectID)
	if err := p.DB.Get(ctx, admissionRecord); err != nil {
		t.Fatalf("fixture has no immutable admission before delete: %v", err)
	}
	if err := admission.Validate(); err != nil {
		t.Fatalf("fixture admission is invalid: %v", err)
	}

	const unrelatedProject = "unrelated_guard_project"
	unrelatedTeamKey := unrelatedProject + "@" + testsupport4datatug.SpaceID
	teamKey := integGuardTeamSpaceKey(team.ID)
	integGuardSeedUnrelatedProjectEntry(t, p.DB, teamKey, unrelatedTeamKey)
	contactKeys := make([]*record.Key, 0, len(project.Related["contactus"]["contacts"]))
	for graphKey := range project.Related["contactus"]["contacts"] {
		space, contactID := integGuardContactRefFromGraphKey(testsupport4datatug.SpaceID, graphKey)
		contactKey := integGuardContactLinkageKey(space, contactID)
		unrelatedKey := unrelatedProject
		if space != testsupport4datatug.SpaceID {
			unrelatedKey = unrelatedProject + "@" + testsupport4datatug.SpaceID
		}
		integGuardSeedUnrelatedProjectEntry(t, p.DB, contactKey, unrelatedKey)
		contactKeys = append(contactKeys, contactKey)
	}
	if len(contactKeys) == 0 {
		t.Fatal("fixture project has no direct contact edges")
	}
	if !integGuardHasProjectGrantRoles(t, p.DB, teamKey, p.ProjectID) {
		t.Fatal("fixture Space edge carries no grant roles to remove")
	}
	directRoles := false
	for _, key := range contactKeys {
		if integGuardHasProjectGrantRoles(t, p.DB, key, p.ProjectID) {
			directRoles = true
		}
	}
	if !directRoles {
		t.Fatal("fixture direct contact edges carry no grant roles to remove")
	}

	quotaKey, _ := m.NewProtectedProjectQuotaRecord("live", facade4datatug.BusinessProjectProductID, testsupport4datatug.SpaceID)
	ownerQuotaKey, _ := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+testsupport4datatug.OwnerUID)
	result, err := integGuardDelete(p, testsupport4datatug.OwnerUID, "Protected project")
	if err != nil {
		t.Fatalf("delete = %v", err)
	}
	if integGuardProjectExists(t, p) {
		t.Fatal("project record survived the delete")
	}
	if !result.Pending() && !result.SpaceDeleted && !result.SpaceKept {
		t.Fatalf("delete result = %+v", result)
	}

	// The foreign grantee Space edge must lose both role maps, not just the
	// project record that carried it.
	spaceProjectKey := p.ProjectID + "@" + testsupport4datatug.SpaceID
	if toItem, ofItem, found := integGuardExactProjectEdge(t, p.DB, teamKey, spaceProjectKey); found && (len(toItem) != 0 || len(ofItem) != 0) {
		t.Fatalf("reciprocal Space edge keeps roles: to=%v of=%v", toItem, ofItem)
	}
	if integGuardHasProjectGrantRoles(t, p.DB, teamKey, p.ProjectID) {
		t.Fatal("reciprocal Space edge still carries grant roles")
	}
	for _, key := range contactKeys {
		if toItem, ofItem, found := integGuardExactProjectEdge(t, p.DB, key, p.ProjectID); found && (len(toItem) != 0 || len(ofItem) != 0) {
			t.Fatalf("direct contact counterpart keeps roles: to=%v of=%v", toItem, ofItem)
		}
		if integGuardHasProjectGrantRoles(t, p.DB, key, p.ProjectID) {
			t.Fatal("direct contact counterpart still carries grant roles")
		}
	}

	// The immutable admission existed before and must be gone after.
	if err := p.DB.Get(ctx, admissionRecord); !record.IsNotFound(err) {
		t.Fatalf("project admission after delete = %v", err)
	}

	// Unrelated project associations keep their exact role maps.
	if toItem, ofItem, found := integGuardExactProjectEdge(t, p.DB, teamKey, unrelatedTeamKey); !found || len(toItem) != 1 || toItem["viewer"] == nil || len(ofItem) != 0 {
		t.Fatalf("unrelated Space association changed: found=%v to=%v of=%v", found, toItem, ofItem)
	}
	for _, key := range contactKeys {
		fields := integGuardLinkageFields(t, p.DB, key)
		projects, _ := integGuardProjectItems(fields)
		unrelatedKey := unrelatedProject
		for _, candidate := range []string{unrelatedProject, unrelatedProject + "@" + testsupport4datatug.SpaceID} {
			if _, ok := projects[candidate]; ok {
				unrelatedKey = candidate
			}
		}
		if toItem, ofItem, found := integGuardExactProjectEdge(t, p.DB, key, unrelatedKey); !found || len(toItem) != 1 || toItem["viewer"] == nil || len(ofItem) != 0 {
			t.Fatalf("unrelated contact association changed: found=%v to=%v of=%v", found, toItem, ofItem)
		}
	}

	receiptRecord, receipt := m.NewSharedProjectCreateReceiptRecord(testsupport4datatug.SpaceID, "protected-project-command")
	if err := p.DB.Get(ctx, receiptRecord); err != nil {
		t.Fatal(err)
	}
	if receipt.Deleted == nil || receipt.Deleted.ActorID != testsupport4datatug.OwnerUID {
		t.Fatalf("receipt deletion mark = %+v", receipt.Deleted)
	}
	for name, key := range map[string]*record.Key{"business quota": quotaKey.Key(), "owner personal quota": ownerQuotaKey.Key()} {
		value := map[string]any{}
		if err := p.DB.Get(ctx, record.NewRecordWithData(key, &value)); !record.IsNotFound(err) {
			t.Fatalf("%s unexpectedly written/nil-error: %v %+v", name, err, value)
		}
	}
}

type integGuardFaultDB struct {
	dal.DB
	armed         bool
	failSetKey    string
	failUpdateKey string
	failDeleteKey string
	triggered     bool
	writes        []string
}

type integGuardFaultTx struct {
	dal.ReadwriteTransaction
	db *integGuardFaultDB
}

func (db *integGuardFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &integGuardFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

func (tx *integGuardFaultTx) record(method string, key *record.Key) {
	if tx.db.armed && key != nil {
		tx.db.writes = append(tx.db.writes, method+" "+key.String())
	}
}

func (tx *integGuardFaultTx) fail(key *record.Key, target string) bool {
	if tx.db.armed && key != nil && target != "" && key.String() == target {
		tx.db.triggered = true
		return true
	}
	return false
}

func (tx *integGuardFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	tx.record("update", key)
	if tx.fail(key, tx.db.failUpdateKey) {
		return errIntegGuardInjected
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func (tx *integGuardFaultTx) Set(ctx context.Context, rec record.Record) error {
	tx.record("set", rec.Key())
	if tx.fail(rec.Key(), tx.db.failSetKey) {
		return errIntegGuardInjected
	}
	return tx.ReadwriteTransaction.Set(ctx, rec)
}

func (tx *integGuardFaultTx) Delete(ctx context.Context, key *record.Key) error {
	tx.record("delete", key)
	if tx.fail(key, tx.db.failDeleteKey) {
		return errIntegGuardInjected
	}
	return tx.ReadwriteTransaction.Delete(ctx, key)
}

func integGuardRollbackFixture(t *testing.T) (*testsupport4datatug.ProtectedProject, testsupport4datatug.NativeBusinessSpace) {
	t.Helper()
	fault := &integGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
	testsupport4datatug.EnsureNativeContactusComposition()
	p := testsupport4datatug.NewProtectedProjectWithDatabase(t, fault)
	p.LinkMemberAsViewer(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fault.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	changeSpaceGrant(t, p, testsupport4datatug.OwnerUID, teams[0].ID, []string{"owner"}, m.SpaceAccessSetRoles, "integ_guard_rollback_grant")
	integGuardPromoteToCloud(t, p)
	return p, teams[0]
}

func integGuardRollbackSnapshot(t *testing.T, p *testsupport4datatug.ProtectedProject, teamID string) (team, ownerContact string, admission string) {
	t.Helper()
	project := integGuardReadProject(t, p)
	team = integGuardRawJSON(t, p.DB, integGuardTeamSpaceKey(teamID))
	ownerKey := integGuardContactLinkageKey(testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID)
	ownerContact = integGuardRawJSON(t, p.DB, ownerKey)
	admissionRecord, _ := m.NewProjectAdmissionRecord(testsupport4datatug.SpaceID, p.ProjectID)
	admission = integGuardRawJSON(t, p.DB, admissionRecord.Key())
	_ = project
	return team, ownerContact, admission
}

func integGuardAssertRollbackUnchanged(t *testing.T, p *testsupport4datatug.ProtectedProject, teamID, team, ownerContact, admission string) {
	t.Helper()
	if !integGuardProjectExists(t, p) {
		t.Fatal("failed delete removed the project")
	}
	if after := integGuardRawJSON(t, p.DB, integGuardTeamSpaceKey(teamID)); after != team {
		t.Fatalf("failed delete wrote the grantee Space:\n%s\n%s", team, after)
	}
	ownerKey := integGuardContactLinkageKey(testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID)
	if after := integGuardRawJSON(t, p.DB, ownerKey); after != ownerContact {
		t.Fatalf("failed delete wrote the owner contact linkage:\n%s\n%s", ownerContact, after)
	}
	admissionRecord, _ := m.NewProjectAdmissionRecord(testsupport4datatug.SpaceID, p.ProjectID)
	if after := integGuardRawJSON(t, p.DB, admissionRecord.Key()); after != admission {
		t.Fatalf("failed delete wrote the admission:\n%s\n%s", admission, after)
	}
	receiptRecord, receipt := m.NewSharedProjectCreateReceiptRecord(testsupport4datatug.SpaceID, "protected-project-command")
	if err := p.DB.Get(context.Background(), receiptRecord); err != nil {
		t.Fatal(err)
	}
	if receipt.Deleted != nil {
		t.Fatalf("failed delete marked the receipt deleted: %+v", receipt.Deleted)
	}
}

// TestNativeSpaceGuardCoverageLifecycleRollback faults the exact grantee
// Linkage write and then a known later delete, proving the whole core delete
// rolls back atomically after the Space rewrite.
func TestNativeSpaceGuardCoverageLifecycleRollback(t *testing.T) {
	t.Run("exact grantee linkage write", func(t *testing.T) {
		p, team := integGuardRollbackFixture(t)
		fault := p.DB.(*integGuardFaultDB)
		teamKey := integGuardTeamSpaceKey(team.ID)
		teamBefore, contactBefore, admissionBefore := integGuardRollbackSnapshot(t, p, team.ID)
		fault.armed, fault.failSetKey, fault.triggered, fault.writes = true, teamKey.String(), false, nil
		_, err := integGuardDelete(p, testsupport4datatug.OwnerUID, "Protected project")
		fault.armed = false
		if !errors.Is(err, errIntegGuardInjected) || !fault.triggered {
			t.Fatalf("injected exact grantee write fault = %v, triggered=%v, writes=%v", err, fault.triggered, fault.writes)
		}
		integGuardAssertRollbackUnchanged(t, p, team.ID, teamBefore, contactBefore, admissionBefore)
	})
	t.Run("fault after successful grantee write", func(t *testing.T) {
		p, team := integGuardRollbackFixture(t)
		fault := p.DB.(*integGuardFaultDB)
		teamKey := integGuardTeamSpaceKey(team.ID)
		teamBefore, contactBefore, admissionBefore := integGuardRollbackSnapshot(t, p, team.ID)
		projectRecord, _ := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, p.ProjectID)
		fault.armed, fault.failDeleteKey, fault.triggered, fault.writes = true, projectRecord.Key().String(), false, nil
		_, err := integGuardDelete(p, testsupport4datatug.OwnerUID, "Protected project")
		fault.armed = false
		if !errors.Is(err, errIntegGuardInjected) || !fault.triggered {
			t.Fatalf("injected later fault = %v, triggered=%v, writes=%v", err, fault.triggered, fault.writes)
		}
		wroteSpace := false
		for _, write := range fault.writes {
			if write == "set "+teamKey.String() {
				wroteSpace = true
			}
		}
		if !wroteSpace {
			t.Fatalf("grantee Space write did not succeed before the later fault: %v", fault.writes)
		}
		integGuardAssertRollbackUnchanged(t, p, team.ID, teamBefore, contactBefore, admissionBefore)
	})
}
