package quicksearch4datatug

import (
	"context"
	"errors"
	"testing"
)

type previewAuthority struct {
	testAuthority
	result MetadataSnapshot
	err    error
	after  func()
	reads  int
}

func (a *previewAuthority) ReadMetadata(context.Context, string, Access, string) (MetadataSnapshot, error) {
	a.reads++
	if a.after != nil {
		a.after()
	}
	return a.result, a.err
}
func TestMetadataPreviewRequiresCurrentReadAndNeverTouchesIndex(t *testing.T) {
	ctx := context.Background()
	base, m, p, _, scope := setup()
	_ = base
	a := &previewAuthority{result: MetadataSnapshot{Documents: []Document{}, SourceCoverage: []Coverage{{Kind: "table", Status: "complete"}}}}
	a.reader = true
	s, _ := NewService(m, p, a)
	if _, e := s.Preview(ctx, "", scope, PreviewRequest{}); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
	if _, e := s.Preview(ctx, "actor", scope, PreviewRequest{EnvironmentID: "\n"}); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if _, e := s.Preview(ctx, "actor", scope, PreviewRequest{}); e != nil {
		t.Fatal(e)
	}
	if p.calls != 0 || len(m.data) != 0 {
		t.Fatal("preview changed index", p.calls, m.data)
	}
	a.denied = true
	if _, e := s.Preview(ctx, "actor", scope, PreviewRequest{}); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
	a.denied = false
	a.err = ErrUnavailable
	if _, e := s.Preview(ctx, "actor", scope, PreviewRequest{}); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	a.err = nil
	a.result.SourceCoverage = nil
	if _, e := s.Preview(ctx, "actor", scope, PreviewRequest{}); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	a.result.SourceCoverage = []Coverage{{Kind: "table", Status: "complete"}}
	for _, mutate := range []func(){func() { a.denied = true }, func() { a.expired = true }, func() { a.scopeProject = "other" }} {
		a.after = mutate
		if _, e := s.Preview(ctx, "actor", scope, PreviewRequest{}); !errors.Is(e, ErrDenied) {
			t.Fatal("stale authority", e)
		}
		a.denied = false
		a.expired = false
		a.scopeProject = ""
	}
	s.authority = &testAuthority{}
	if _, e := s.Preview(ctx, "actor", scope, PreviewRequest{}); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
}

type repositoryPreviewAuthority struct{ *changingRepositoryAuthority }

func (repositoryPreviewAuthority) ReadMetadata(context.Context, string, Access, string) (MetadataSnapshot, error) {
	return MetadataSnapshot{}, ErrUnavailable
}
func TestPreviewCapabilityIsCurrentAuthenticatedStatusOnly(t *testing.T) {
	s, _, _, authority, input, _ := repositoryFixture(t)
	s.authority = repositoryPreviewAuthority{authority}
	ctx := context.Background()
	st, e := s.Status(ctx, "actor", input)
	if e != nil || !st.SupportsMetadataPreview {
		t.Fatal(st, e)
	}
	st, e = s.Status(ctx, "", input)
	if e != nil || st.SupportsMetadataPreview {
		t.Fatal(st, e)
	}
	authority.audience = "private"
	st, e = s.Status(ctx, "actor", input)
	if e != nil || st.SupportsMetadataPreview || st.Eligible || st.State == "disabled" {
		t.Fatal("cleanup fallback advertised preview", st, e)
	}
	_, m, p, _, scope := setup()
	a := &previewAuthority{}
	a.expired = true
	s, _ = NewService(m, p, a)
	st, e = s.Status(ctx, "actor", scope)
	if e != nil || st.SupportsMetadataPreview {
		t.Fatal("expired capability", st, e)
	}
}
