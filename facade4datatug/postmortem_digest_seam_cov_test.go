package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

// TestPostmortemCoverageQueryDigestFailure exercises the defensive path where the
// request digest cannot be computed. A JSON-decoded proposal can always be
// re-marshaled, so the digest seam is substituted to prove the error propagates
// instead of being treated as an absent receipt.
func TestPostmortemCoverageQueryDigestFailure(t *testing.T) {
	cloud := newWatchAuthorityFixture(t)
	native := &NativePostmortemPromoter{Detective: cloud.s.detective}
	item := m.WorkItem{SpaceID: cloud.scope.SpaceID, ProjectID: cloud.scope.ProjectID}
	query := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
	encoded, e := json.Marshal(query)
	if e != nil {
		t.Fatal(e)
	}
	original := postmortemQueryRequestDigest
	postmortemQueryRequestDigest = func(string, dto.SaveQueryRequest) (string, error) {
		return "", errWatchAuthority
	}
	t.Cleanup(func() { postmortemQueryRequestDigest = original })
	_, _, _, err := native.Lookup(context.Background(), "actor", item, m.PostmortemRecommendation{Kind: "query", DTO: encoded}, "coverage-digest-failure")
	if !errors.Is(err, errWatchAuthority) {
		t.Fatalf("digest failure was not propagated: %v", err)
	}
}
