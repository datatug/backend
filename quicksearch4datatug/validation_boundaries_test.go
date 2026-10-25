package quicksearch4datatug

import (
	"fmt"
	"strings"
	"testing"
)

func TestQuickSearchMetadataValidationBoundaries(t *testing.T) {
	base := snapshot("Customers").Documents[0]
	for name, change := range map[string]func(*Document){"kind": func(d *Document) { d.Kind = "sql" }, "long": func(d *Document) { d.Name = strings.Repeat("x", 257) }, "empty": func(d *Document) { d.Name = " " }, "utf8": func(d *Document) { d.Name = string([]byte{255}) }, "qualification": func(d *Document) { d.QualifiedName = "secret\n" }, "tag": func(d *Document) { d.Tags = []string{""} }, "tag-control": func(d *Document) { d.Tags = []string{"secret\n"} }, "too-many-tags": func(d *Document) { d.Tags = make([]string, 33) }, "no-reference": func(d *Document) { d.Reference = Reference{} }} {
		t.Run(name, func(t *testing.T) {
			d := base
			change(&d)
			if d.Validate() == nil {
				t.Fatal("invalid metadata accepted")
			}
		})
	}
	for name, change := range map[string]func(*Snapshot){"count": func(s *Snapshot) { s.SourceCoverage[0].Count = 99 }, "unknown-kind": func(s *Snapshot) { s.SourceCoverage[0].Kind = "sql" }, "duplicate-document": func(s *Snapshot) { s.Documents = append(s.Documents, s.Documents[0]) }, "duplicate-coverage": func(s *Snapshot) { s.SourceCoverage = append(s.SourceCoverage, s.SourceCoverage[0]) }, "missing-category": func(s *Snapshot) { s.SourceCoverage = []Coverage{{Kind: "tag", Status: "complete"}} }, "invalid-document": func(s *Snapshot) { s.Documents[0].Name = "" }, "empty-coverage": func(s *Snapshot) { s.SourceCoverage = nil }, "excess-documents": func(s *Snapshot) { s.Documents = make([]Document, MaxDocuments+1) }} {
		t.Run(name, func(t *testing.T) {
			s := snapshot("Customers")
			change(&s)
			if s.Validate() == nil {
				t.Fatal("invalid snapshot accepted")
			}
		})
	}
	s := Snapshot{SourceCoverage: []Coverage{{Kind: "table", Status: "complete", Count: 400}}}
	for i := 0; i < 400; i++ {
		d := base
		d.ID = fmt.Sprint(i)
		d.Tags = nil
		d.Reference = Reference{ObjectID: strings.Repeat("x", 512), SourceID: strings.Repeat("x", 512), EnvironmentID: strings.Repeat("x", 512), Schema: strings.Repeat("x", 512), Table: strings.Repeat("x", 512), Column: strings.Repeat("x", 512)}
		s.Documents = append(s.Documents, d)
	}
	if s.Validate() == nil {
		t.Fatal("oversized snapshot accepted")
	}
	s = snapshot("Customers")
	for i := 0; i < 999; i++ {
		d := base
		d.ID = fmt.Sprint(i)
		d.Tags = []string{fmt.Sprint(i)}
		s.Documents = append(s.Documents, d)
	}
	s.SourceCoverage[0].Count = len(s.Documents)
	if s.Validate() == nil {
		t.Fatal("unbounded derived tag results accepted")
	}
}
func TestQuickSearchMatchingRelevanceBoundaries(t *testing.T) {
	for _, pair := range [][2]string{{"cat", "cut"}, {"cart", "cat"}, {"cat", "cart"}, {"cat", "cats"}, {"abcd", "xyzq"}, {"", "a"}, {"abcdef", "ab"}} {
		_ = oneEdit(pair[0], pair[1])
	}
	if oneEdit("abcd", "xyzq") || oneEdit("abcdef", "ab") {
		t.Fatal("excessive typo matched")
	}
	for i, d := range []Document{{Name: "Customers"}, {Name: "CustomersArchive"}, {Name: "OldCustomers"}, {Name: "Revenue", QualifiedName: "dbo.Customers"}, {Name: "Revenue"}} {
		if got := relevance(d, "customers"); got != i {
			t.Fatal(i, got)
		}
	}
	if textMatches("Customers", "xx") {
		t.Fatal("short nonmatch")
	}
}
