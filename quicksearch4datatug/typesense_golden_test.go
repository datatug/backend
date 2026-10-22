package quicksearch4datatug

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// The golden matching test runs the real Typesense (30.2) behind the adapter. It is gated by
//
//	DATATUG_QS_TYPESENSE_TEST_ORIGIN (e.g. http://127.0.0.1:18199) and DATATUG_QS_TYPESENSE_TEST_KEY.
//
// Production NewTypesense keeps requiring https; this file builds the adapter struct directly
// so no production validation is weakened.
func goldenService(t *testing.T) (*Service, Scope) {
	t.Helper()
	origin, key := os.Getenv("DATATUG_QS_TYPESENSE_TEST_ORIGIN"), os.Getenv("DATATUG_QS_TYPESENSE_TEST_KEY")
	if origin == "" || key == "" {
		t.Skip("DATATUG_QS_TYPESENSE_TEST_ORIGIN / DATATUG_QS_TYPESENSE_TEST_KEY not set")
	}
	provider := &Typesense{origin: strings.TrimRight(origin, "/"), key: key, searchKey: key, prefix: "datatug_project_", client: &http.Client{Timeout: 20 * time.Second}}
	m := &memoryState{data: map[string]State{}}
	s, _ := NewService(m, provider, &testAuthority{})
	return s, Scope{Storage: "github.com", Project: "golden", Branch: "main", RepositoryID: 4242}
}

func goldenSnapshot() Snapshot {
	doc := func(kind, id, name string, tags ...string) Document {
		d := NamedDocument(kind, id, name, tags, Reference{ObjectID: id})
		return d
	}
	docs := []Document{
		doc("query", "q1", "customer", "sales"),
		doc("query", "q2", "customers", "sales", "vip"),
		doc("query", "q3", "dimcustomer", "sales"),
		doc("query", "q4", "dim_customer_address", "vip"),
		doc("query", "q5", "orders", "sales"),
		doc("query", "q6", "order_items"),
		doc("dashboard", "d1", "Ünïcode Straße"),
		doc("dashboard", "d2", "Chinook.Album-Track"),
		doc("dashboard", "d3", "a/b/path_part"),
		doc("dashboard", "d4", "Customers overview", "sales", "vip"),
		doc("check", "c1", "Revenue check", "finance"),
	}
	cover := map[string]int{}
	for _, d := range docs {
		cover[d.Kind]++
	}
	snap := Snapshot{Consent: true, ConsentVersion: ConsentVersion, Documents: docs}
	for _, kind := range []string{"query", "dashboard", "check"} {
		snap.SourceCoverage = append(snap.SourceCoverage, Coverage{Kind: kind, Status: "complete", Count: cover[kind]})
	}
	return snap
}

func TestGoldenTypesenseMatching(t *testing.T) {
	s, scope := goldenService(t)
	ctx := context.Background()
	if _, e := s.Index(ctx, "owner", scope, goldenSnapshot(), true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _, _ = s.Disable(context.Background(), "owner", scope) })
	names := func(q Query) []string {
		r, e := s.Search(ctx, "owner", scope, q)
		if e != nil {
			t.Fatal(q, e)
		}
		out := []string{}
		for _, item := range r.Items {
			out = append(out, item.Name)
		}
		return out
	}
	has := func(list []string, want string) bool {
		for _, v := range list {
			if v == want {
				return true
			}
		}
		return false
	}
	type goldenCase struct {
		name  string
		query Query
		check func([]string) bool
	}
	cases := []goldenCase{
		{"exact name ranks first", Query{Q: "customer", Kinds: []string{"query"}}, func(r []string) bool { return len(r) > 0 && r[0] == "customer" }},
		{"prefix", Query{Q: "custo", Kinds: []string{"query"}}, func(r []string) bool { return has(r, "customer") && has(r, "customers") }},
		{"infix in first token", Query{Q: "custom", Kinds: []string{"query"}}, func(r []string) bool { return has(r, "dimcustomer") }},
		{"one typo on 4+ chars", Query{Q: "custmer", Kinds: []string{"query"}}, func(r []string) bool { return has(r, "customer") }},
		{"one typo, short word", Query{Q: "oders", Kinds: []string{"query"}}, func(r []string) bool { return has(r, "orders") }},
		{"infix plus typo", Query{Q: "ustomer", Kinds: []string{"query"}}, func(r []string) bool { return has(r, "dimcustomer") }},
		{"multi-word needs every token", Query{Q: "dim customer"}, func(r []string) bool {
			return has(r, "dim_customer_address") && !has(r, "orders") && !has(r, "Revenue check")
		}},
		{"multi-token ordering: all-token match first", Query{Q: "customers overview"}, func(r []string) bool { return len(r) > 0 && r[0] == "Customers overview" }},
		{"underscore separated", Query{Q: "items", Kinds: []string{"query"}}, func(r []string) bool { return has(r, "order_items") }},
		{"dot separated", Query{Q: "album"}, func(r []string) bool { return has(r, "Chinook.Album-Track") }},
		{"dash separated", Query{Q: "track"}, func(r []string) bool { return has(r, "Chinook.Album-Track") }},
		{"slash separated", Query{Q: "path"}, func(r []string) bool { return has(r, "a/b/path_part") }},
		{"separated, two tokens", Query{Q: "chinook album"}, func(r []string) bool { return has(r, "Chinook.Album-Track") }},
		{"unicode and case folding", Query{Q: "ÜNÏCODE"}, func(r []string) bool { return has(r, "Ünïcode Straße") }},
		{"sharp s folds to ss", Query{Q: "STRASSE"}, func(r []string) bool { return has(r, "Ünïcode Straße") }},
		{"tag filter AND", Query{Q: "customer", Tags: []string{"sales", "vip"}}, func(r []string) bool {
			return has(r, "customers") && has(r, "Customers overview") && !has(r, "customer") && !has(r, "dimcustomer") && !has(r, "dim_customer_address")
		}},
		{"tag filter single", Query{Q: "customer", Tags: []string{"VIP"}}, func(r []string) bool { return has(r, "dim_customer_address") && !has(r, "customer") }},
		{"kind filter", Query{Q: "customer", Kinds: []string{"dashboard"}}, func(r []string) bool { return len(r) == 1 && r[0] == "Customers overview" }},
		{"leading minus is not an exclusion", Query{Q: "-customer", Kinds: []string{"query"}}, func(r []string) bool { return len(r) > 0 && r[0] == "customer" && has(r, "customers") }},
		{"double quotes are not a phrase", Query{Q: `"dim customer"`}, func(r []string) bool { return has(r, "dim_customer_address") && has(r, "dimcustomer") }},
		{"quoted single token", Query{Q: `"customer"`, Kinds: []string{"query"}}, func(r []string) bool { return len(r) > 0 && r[0] == "customer" }},
		{"no match", Query{Q: "zzzzqq"}, func(r []string) bool { return len(r) == 0 }},
	}
	for _, c := range cases {
		got := names(c.query)
		status := "PASS"
		if !c.check(got) {
			status = "FAIL"
			t.Errorf("%s: q=%q tags=%v kinds=%v -> %v", c.name, c.query.Q, c.query.Tags, c.query.Kinds, got)
		}
		t.Logf("GOLDEN | %-44s | q=%-20q | %-4s | %v", c.name, c.query.Q, status, got)
	}
}

func TestGoldenTypesenseRejectsMatchEverything(t *testing.T) {
	s, scope := goldenService(t)
	scope.Project = "golden-operators"
	if _, e := s.Index(context.Background(), "owner", scope, goldenSnapshot(), true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _, _ = s.Disable(context.Background(), "owner", scope) })
	for _, q := range []string{"*", "-", `""`} {
		if _, e := s.Search(context.Background(), "owner", scope, Query{Q: q}); !errors.Is(e, ErrInvalid) {
			t.Fatal(q, e)
		}
	}
}

// Group completeness against the real engine: more than one provider page of same-name documents.
func TestGoldenTypesenseGroupCompletenessAcrossPages(t *testing.T) {
	s, scope := goldenService(t)
	scope.Project = "golden-pages"
	ctx := context.Background()
	docs := []Document{}
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("p%03d", i)
		docs = append(docs, NamedDocument("query", id, "Same Name", nil, Reference{ObjectID: id}))
	}
	snap := Snapshot{Consent: true, ConsentVersion: ConsentVersion, Documents: docs, SourceCoverage: []Coverage{{Kind: "query", Status: "complete", Count: len(docs)}}}
	if _, e := s.Index(ctx, "owner", scope, snap, true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _, _ = s.Disable(context.Background(), "owner", scope) })
	r, e := s.Search(ctx, "owner", scope, Query{Q: "same name"})
	if e != nil || r.ItemCount != 600 {
		t.Fatal(r.ItemCount, e)
	}
}
