package quicksearch4datatug

import (
	"context"
	"errors"
	"testing"
)

type postDeleteAuthority struct {
	*changingRepositoryAuthority
	expired bool
	readErr error
	onRead  func()
	reads   int
}

func (a *postDeleteAuthority) Resolve(ctx context.Context, actor string, scope Scope) (Access, error) {
	a.reads++
	if a.onRead != nil {
		a.onRead()
	}
	if a.readErr != nil {
		return Access{}, a.readErr
	}
	out, err := a.changingRepositoryAuthority.Resolve(ctx, actor, scope)
	out.Eligible = !a.expired
	return out, err
}
func (*postDeleteAuthority) ReadMetadata(context.Context, string, Access, string) (MetadataSnapshot, error) {
	return MetadataSnapshot{}, ErrUnavailable
}

func postDeleteFixture(t *testing.T, audience string) (*Service, *memoryState, *testProvider, *postDeleteAuthority, Scope) {
	t.Helper()
	_, store, p, _, _ := setup()
	a := &postDeleteAuthority{changingRepositoryAuthority: &changingRepositoryAuthority{audience: audience, branch: "main", repoID: 91}}
	s, err := NewService(store, p, a)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
	if _, err = s.Index(context.Background(), "admin", scope, snapshot("Customers"), true); err != nil {
		t.Fatal(err)
	}
	return s, store, p, a, scope
}

func TestDisableReturnsCurrentAudienceRevisionAndPreviewWithoutReindexing(t *testing.T) {
	for _, audience := range []string{"public", "private"} {
		t.Run(audience, func(t *testing.T) {
			s, _, p, a, scope := postDeleteFixture(t, audience)
			before := p.calls
			got, err := s.Disable(context.Background(), "admin", scope)
			if err != nil || got.State != "disabled" || got.Audience != audience || !got.Eligible || !got.CanManage || !got.SupportsMetadataPreview || got.Revision == 0 || got.ConsentVersion != "" || got.DocumentCount != 0 {
				t.Fatal(got, err)
			}
			if p.calls != before+1 || len(p.data) != 0 || a.reads == 0 {
				t.Fatal("cleanup reindexed or skipped fresh authority", p.calls, before)
			}
		})
	}
}

func TestDisableReadFailureNeverUndoesCompletedCleanup(t *testing.T) {
	for _, mode := range []string{"expired", "missing-manifest", "registration-lost", "unavailable", "authority-lost-after-delete"} {
		t.Run(mode, func(t *testing.T) {
			s, store, p, a, scope := postDeleteFixture(t, "private")
			switch mode {
			case "expired":
				a.expired = true
			case "missing-manifest", "registration-lost":
				a.readErr = ErrDenied
			case "unavailable":
				a.readErr = ErrUnavailable
			case "authority-lost-after-delete":
				a.onRead = func() { a.adminDenied = true; a.readErr = ErrUnavailable }
			}
			before := p.calls
			got, err := s.Disable(context.Background(), "admin", scope)
			if err != nil || got.State != "disabled" || !got.CanManage || got.Eligible || got.Audience != "" || got.Revision != 0 || got.DocumentCount != 0 || got.LastIndexedAt != nil || got.SupportsMetadataPreview || len(got.SourceCoverage) != 0 {
				t.Fatal(got, err)
			}
			if p.calls != before+1 || len(p.data) != 0 {
				t.Fatal("read error changed cleanup", p.calls, before)
			}
			gate, _ := s.catalogue(context.Background(), Scope{Storage: "github.com", RepositoryID: 91, Project: "project"})
			if gate.Phase != "disabled" || len(gate.KnownScopes) != 0 || !gate.CatalogueInitialized {
				t.Fatal(gate, store.data)
			}
		})
	}
}

func TestDisablePendingWriterDoesNotAttemptOptionalSourceRead(t *testing.T) {
	s, store, p, a, scope := postDeleteFixture(t, "public")
	canonical := Scope{Storage: "github.com", RepositoryID: 91, Project: "project", Branch: "main", Audience: "public"}
	_ = store.Update(context.Background(), canonical.Key(), func(st *State) error { st.Lease = "unknown-writer"; return nil })
	a.onRead = func() { t.Fatal("pending cleanup attempted ordinary source read") }
	before := p.calls
	got, err := s.Disable(context.Background(), "admin", scope)
	if err != nil || got.State != "deleting" || p.calls != before {
		t.Fatal(got, err)
	}
}

func TestDisableReportsConcurrentFreshConsentHonestly(t *testing.T) {
	for _, expireAfterPublish := range []bool{false, true} {
		t.Run(map[bool]string{false: "ready", true: "ready-expired"}[expireAfterPublish], func(t *testing.T) {
			s, _, p, a, scope := postDeleteFixture(t, "public")
			a.onRead = func() {
				a.onRead = nil
				if _, err := s.Index(context.Background(), "admin", scope, snapshot("NewCustomers"), true); err != nil {
					t.Fatal(err)
				}
				a.expired = expireAfterPublish
			}
			got, err := s.Disable(context.Background(), "admin", scope)
			if err != nil || got.State != "ready" || got.Eligible == expireAfterPublish || len(p.data) != 1 {
				t.Fatal(got, err)
			}
			if expireAfterPublish && got.DocumentCount != 0 {
				t.Fatal("expired counts leaked", got)
			}
			if !expireAfterPublish && got.DocumentCount != 1 {
				t.Fatal(got)
			}
		})
	}
}

func TestDisableRepositoryFailureDoesNotTrySourceRead(t *testing.T) {
	s, _, _, a, scope := postDeleteFixture(t, "public")
	a.adminDenied = true
	a.onRead = func() { t.Fatal("failed cleanup attempted source read") }
	if _, err := s.Disable(context.Background(), "admin", scope); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
}
