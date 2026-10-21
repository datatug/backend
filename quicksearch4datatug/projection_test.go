package quicksearch4datatug

import (
	"context"
	"testing"
)

func TestQuickSearchProjectionRejectsEveryFabricatedField(t *testing.T) {
	canonical := SchemaDocument("chinook", "Chinook", "dbo", "Customers", "Name", "table", []string{"customer"})
	mutations := map[string]func(*Document){"name": func(d *Document) { d.Name = "private-secret" }, "id": func(d *Document) { d.ID = "other" }, "kind": func(d *Document) { d.Kind = "table" }, "qualified": func(d *Document) { d.QualifiedName = "private-secret" }, "source": func(d *Document) { d.SourceName = "private-secret" }, "parentId": func(d *Document) { d.ParentID = "other" }, "parentName": func(d *Document) { d.ParentName = "other" }, "tags": func(d *Document) { d.Tags = []string{"fabricated"} }, "reference": func(d *Document) { d.Reference.ObjectID = "injected-navigation" }}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			forged := canonical
			mutate(&forged)
			if EqualMetadata(forged, canonical) {
				t.Fatal("forged projection accepted")
			}
		})
	}
	if !EqualMetadata(canonical, canonical) {
		t.Fatal("canonical projection rejected")
	}
}
func TestQuickSearchDerivedTagsOnlyFromAdmittedItems(t *testing.T) {
	s, _, _, a, scope := setup()
	ctx := context.Background()
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	r, e := s.Search(ctx, "owner", scope, Query{Q: "sales", Kinds: []string{"tag"}})
	if e != nil || len(r.Items) != 1 || r.Items[0].Kind != "tag" || r.Items[0].Name != "sales" {
		t.Fatal(r, e)
	}
	a.revoked = "Customers"
	r, e = s.Search(ctx, "owner", scope, Query{Q: "sales", Kinds: []string{"tag"}})
	if e != nil || len(r.Items) != 0 || len(r.Tags) != 0 {
		t.Fatal("revoked tag leaked", r, e)
	}
	status, e := s.Status(ctx, "owner", scope)
	if e != nil || status.DocumentCount != 0 || status.SourceCoverage[0].Count != 0 {
		t.Fatal("revoked status count leaked", status, e)
	}
}
