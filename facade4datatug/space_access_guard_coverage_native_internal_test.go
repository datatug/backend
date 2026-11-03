package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func nativeGuardRef(space string) contract4linkage.RelationshipEntityRef {
	return contract4linkage.RelationshipEntityRef{
		SpaceID: coretypes.SpaceID(space),
		ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "project"},
	}
}

func nativeGuardReadonly(t *testing.T, db dal.DB, f func(ctx context.Context, tx dal.ReadTransaction) error) {
	t.Helper()
	if err := db.RunReadonlyTransaction(context.Background(), f); err != nil {
		t.Fatal(err)
	}
}

func TestNativeSpaceGuardCoverageNativeError(t *testing.T) {
	err := spaceAccessError("conflict")
	if err.Error() != "conflict" {
		t.Fatalf("SpaceAccessError.Error() = %q", err.Error())
	}
	var access *SpaceAccessError
	if !errors.As(err, &access) || access.Code != "conflict" {
		t.Fatalf("SpaceAccessError identity lost: %#v", err)
	}
}

func TestNativeSpaceGuardCoverageNativeAdapter(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	adapter := nativeProjectSpaceAdapter{spaceFields: map[string]map[string]any{}}

	t.Run("unsupported ref is explicit", func(t *testing.T) {
		nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "other", Collection: "projects", ItemID: "project"}})
			if err == nil {
				t.Fatal("unsupported ref loaded")
			}
			var access *SpaceAccessError
			if !errors.As(err, &access) || access.Code != "unsupported_ref" {
				t.Fatalf("unsupported ref error %T %v", err, err)
			}
			return nil
		})
	})

	t.Run("datatug project endpoint", func(t *testing.T) {
		r, project := m.NewSharedLinkedProjectRecord("space", "project")
		project.LinkageRevision = 3
		project.RelatedIDs = []string{contract4linkage.NoRelatedID}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, r)
		}); err != nil {
			t.Fatal(err)
		}
		ref := nativeGuardRef("space")
		nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
			endpoint, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, ref)
			if err != nil || endpoint.Version != 3 || endpoint.RecordPath == "" || endpoint.Ref != ref {
				t.Fatalf("loaded endpoint %+v %v", endpoint, err)
			}
			return nil
		})
	})

	t.Run("spaceus linkage endpoint", func(t *testing.T) {
		key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "space"), "ext", "linkage")
		fields := map[string]any{
			"related":             map[string]any{"datatug": map[string]any{}},
			"relatedIDs":          []string{"-"},
			"projectSpaceVersion": int64(7),
		}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, record.NewRecordWithData(key, &fields))
		}); err != nil {
			t.Fatal(err)
		}
		ref := contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "spaceus", Collection: "spaces", ItemID: "space"}}
		nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
			endpoint, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, ref)
			if err != nil || endpoint.Version != 7 || endpoint.RecordPath == "" {
				t.Fatalf("loaded space endpoint %+v %v", endpoint, err)
			}
			return nil
		})
		if _, ok := adapter.spaceFields["space"]; !ok {
			t.Fatal("adapter did not remember the raw space fields")
		}
	})

	t.Run("missing spaceus linkage is an empty graph", func(t *testing.T) {
		ref := contract4linkage.RelationshipEntityRef{SpaceID: "missing", ItemRef: coretypes.ItemRef{ExtID: "spaceus", Collection: "spaces", ItemID: "missing"}}
		nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
			endpoint, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, ref)
			if err != nil {
				return err
			}
			if len(endpoint.Linkage.RelatedIDs) != 1 || endpoint.Linkage.RelatedIDs[0] != contract4linkage.NoRelatedID {
				t.Fatalf("empty linkage not canonical: %+v", endpoint.Linkage)
			}
			return nil
		})
	})

	t.Run("update version conflict", func(t *testing.T) {
		before := contract4linkage.ProjectSpaceEndpoint{Ref: nativeGuardRef("space"), Version: 1}
		nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error { return nil })
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return adapter.UpdateProjectSpaceEndpoint(ctx, tx, before, 2, contract4linkage.WithRelatedAndIDs{})
		}); err == nil {
			t.Fatal("version conflict update succeeded")
		}
	})

	t.Run("update datatug project keeps product fields", func(t *testing.T) {
		const productTitle = "Distinct product title that must survive"
		seeded, seededProject := m.NewSharedLinkedProjectRecord("space", "project")
		seededProject.Title = productTitle
		seededProject.LinkageRevision = 3
		seededProject.RelatedIDs = []string{contract4linkage.NoRelatedID}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, seeded)
		}); err != nil {
			t.Fatal(err)
		}
		before := contract4linkage.ProjectSpaceEndpoint{Ref: nativeGuardRef("space"), Version: 3}
		graph := contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{"-"}}}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return adapter.UpdateProjectSpaceEndpoint(ctx, tx, before, 3, graph)
		}); err != nil {
			t.Fatal(err)
		}
		nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
			r, project := m.NewSharedLinkedProjectRecord("space", "project")
			if err := tx.Get(ctx, r); err != nil {
				return err
			}
			if project.Title != productTitle {
				t.Fatalf("product title was not retained exactly: %q", project.Title)
			}
			if project.LinkageRevision != 4 || len(project.RelatedIDs) != 1 || project.RelatedIDs[0] != "-" {
				t.Fatalf("graph fields not updated: %+v", project.WithRelatedAndIDs)
			}
			return nil
		})
	})

	t.Run("update unknown space linkage is a conflict", func(t *testing.T) {
		before := contract4linkage.ProjectSpaceEndpoint{
			Ref:     contract4linkage.RelationshipEntityRef{SpaceID: "unknown", ItemRef: coretypes.ItemRef{ExtID: "spaceus", Collection: "spaces", ItemID: "unknown"}},
			Version: 1,
		}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return adapter.UpdateProjectSpaceEndpoint(ctx, tx, before, 1, contract4linkage.WithRelatedAndIDs{})
		}); err == nil {
			t.Fatal("unknown space linkage update succeeded")
		}
	})
}

func TestNativeSpaceGuardCoverageNativeGraphHelpers(t *testing.T) {
	project := &m.SharedLinkedProject{}
	if roles, associated, err := nativeSpaceRoles(project, "space"); err != nil || associated || len(roles) != 0 {
		t.Fatalf("nil edge %+v %v %v", roles, associated, err)
	}
	project.Related = contract4linkage.RelatedModules{
		"spaceus": {"spaces": {
			"space@space": &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
			"bad@bad":     &contract4linkage.RelatedItem{Associated: true, SubPaths: map[string]*contract4linkage.RelatedItem{"sub": {}}},
		}},
	}
	roles, associated, err := nativeSpaceRoles(project, "space")
	if err != nil || !associated || len(roles) != 1 || roles[0] != "viewer" {
		t.Fatalf("valid native roles %+v %v %v", roles, associated, err)
	}
	if _, _, err = nativeSpaceRoles(project, "bad"); err == nil {
		t.Fatal("sub-pathed native edge accepted")
	}
	project.Related["spaceus"]["spaces"]["space@space"] = &contract4linkage.RelatedItem{}
	if _, associated, err = nativeSpaceRoles(project, "space"); err == nil || associated {
		t.Fatalf("unassociated edge %v %v", associated, err)
	}

	project.Related["spaceus"]["spaces"] = contract4linkage.RelatedItems{}
	if ids, err := projectSpaceIDs(project); err != nil || len(ids) != 0 {
		t.Fatalf("empty project space ids %+v %v", ids, err)
	}
	project.Related["spaceus"]["spaces"] = contract4linkage.RelatedItems{
		"alpha@alpha": {},
		"beta@beta":   {},
	}
	if ids, err := projectSpaceIDs(project); err != nil || len(ids) != 2 || ids[0] != "alpha" || ids[1] != "beta" {
		t.Fatalf("sorted project space ids %+v %v", ids, err)
	}
	project.Related["spaceus"]["spaces"] = contract4linkage.RelatedItems{"not-qualified": {}}
	if _, err := projectSpaceIDs(project); err == nil {
		t.Fatal("unqualified project space id accepted")
	}
	project.Related["spaceus"]["spaces"] = contract4linkage.RelatedItems{"one@two": {}}
	if _, err := projectSpaceIDs(project); err == nil {
		t.Fatal("mismatched project space id accepted")
	}
	oversized := contract4linkage.RelatedItems{}
	for i := 0; i <= m.SpaceAccessMaxGrants; i++ {
		id := "space" + strings.Repeat("x", i%2) + string(rune('a'+i%26))
		oversized[id+"@"+id] = &contract4linkage.RelatedItem{}
	}
	project.Related["spaceus"]["spaces"] = oversized
	if _, err := projectSpaceIDs(project); err == nil {
		t.Fatal("oversized project space map accepted")
	} else {
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "grant_map_limit" {
			t.Fatalf("oversized map error %v", err)
		}
	}
}

func TestNativeSpaceGuardCoverageNativeStateAndEnvelope(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	ref := nativeGuardRef("space")

	nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, state, err := readSpaceAccessState(ctx, tx, ref)
		if err != nil || state == nil || len(state.Slots) != 0 {
			t.Fatalf("missing state %+v %v", state, err)
		}
		return nil
	})

	writeState := func(mutate func(state *spaceGrantState)) {
		t.Helper()
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, state := spaceAccessStateRecord(ref)
			state.Policy = m.SpaceAccessPolicyVersion
			state.Revision = 1
			mutate(state)
			return tx.Set(ctx, r)
		}); err != nil {
			t.Fatal(err)
		}
	}

	writeState(func(state *spaceGrantState) { state.Policy = "other" })
	nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, _, err := readSpaceAccessState(ctx, tx, ref); err == nil {
			t.Fatal("foreign policy accepted")
		}
		return nil
	})
	writeState(func(state *spaceGrantState) { state.Slots = nil })
	nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, _, err := readSpaceAccessState(ctx, tx, ref); err == nil {
			t.Fatal("nil slots accepted")
		}
		return nil
	})
	writeState(func(state *spaceGrantState) { state.Revision = 0 })
	nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, _, err := readSpaceAccessState(ctx, tx, ref); err == nil {
			t.Fatal("zero revision accepted")
		}
		return nil
	})
	writeState(func(state *spaceGrantState) {})
	nativeGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, state, err := readSpaceAccessState(ctx, tx, ref)
		if err != nil || state.Revision != 1 {
			t.Fatalf("valid state %+v %v", state, err)
		}
		return nil
	})

	valid := &m.SharedLinkedProject{}
	valid.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": {"space@space": {}}}}
	if err := validateSpaceGrantEnvelope(valid); err != nil {
		t.Fatalf("valid envelope refused: %v", err)
	}
	huge := &m.SharedLinkedProject{}
	huge.Title = strings.Repeat("x", m.SpaceAccessMaxGraphBytes)
	if err := validateSpaceGrantEnvelope(huge); err == nil {
		t.Fatal("oversized envelope accepted")
	}
}
