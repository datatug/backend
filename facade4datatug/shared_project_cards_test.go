package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

func cardWidget(t *testing.T, wire string) *datatug.BoardWidget {
	t.Helper()
	var w datatug.BoardWidget
	if err := json.Unmarshal([]byte(wire), &w); err != nil {
		t.Fatal(err)
	}
	return &w
}

func cardFixture(t *testing.T) (*DetectiveService, dto.SaveCardRequest, string) {
	t.Helper()
	s, board, space := assetFixture(t)
	q := embeddedDemoQueries()[0]
	id := q.FolderPath + "/" + q.ID
	card := datatug.Card{
		ID:    "customer",
		Title: "Customer",
		Parameters: []datatug.CardParameterDef{
			{ParameterDef: datatug.ParameterDef{ID: "customerId", Type: "string", IsRequired: true}, Match: []datatug.CardMatchRule{{Column: "CustomerID"}}},
			{ParameterDef: datatug.ParameterDef{ID: "row", Type: "record"}},
			{ParameterDef: datatug.ParameterDef{ID: "rows", Type: "recordset"}},
		},
		Widget: cardWidget(t, `{"name":"tabs","data":{"tabs":[
			{"id":"overview","title":"Overview","widgets":[
				{"name":"fields","data":{"title":"Profile","source":{"queryId":"`+id+`"}}},
				{"name":"fields","data":{"source":{"parameter":"row"}}},
				{"name":"text","data":{"markdown":"Customer **{{customerId}}**"}}]},
			{"id":"legacy","title":"Legacy","widget":{"name":"SQL","data":{"sql":{"queryId":"`+id+`"}}}}]}}`),
	}
	request := dto.SaveCardRequest{AssetWriteCondition: board.AssetWriteCondition, Card: card}
	request.OperationID = "save-card"
	return s, request, space
}

func TestSharedCardsRoundTripConditionsAndActorRights(t *testing.T) {
	s, r, space := cardFixture(t)
	ctx := context.Background()
	first, err := s.SaveProjectCard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	assetAssert.NotEmpty(t, first.Revision)
	retry, err := s.SaveProjectCard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	read, err := s.ReadProjectCard(ctx, "actor", space, r.ProjectID, "demo", r.Card.ID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Revision, read.Revision)
	assetAssert.Equal(t, "Customer", read.Card.Title)
	list, err := s.ListProjectCards(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, list, 3-2)
	assetAssert.Equal(t, "record", list[0].Parameters[1].Type)
	assetAssert.Equal(t, datatug.CardMatchRule{Column: "CustomerID"}, list[0].Parameters[0].Match[0])

	changed := r
	changed.Card.Title = "Changed"
	_, err = s.SaveProjectCard(ctx, "actor", space, changed)
	assetAssert.ErrorIs(t, err, dto.ErrOperationConflict)
	changed.OperationID = "second-create"
	_, err = s.SaveProjectCard(ctx, "actor", space, changed)
	assetAssert.ErrorIs(t, err, dto.ErrAssetRevisionConflict)
	changed.IfNoneMatch = false
	changed.IfMatch = first.Revision
	updated, err := s.SaveProjectCard(ctx, "actor", space, changed)
	assetAssert.NoError(t, err)
	assetAssert.NotEqual(t, first.Revision, updated.Revision)
	changed.OperationID = "stale-update"
	_, err = s.SaveProjectCard(ctx, "actor", space, changed)
	assetAssert.ErrorIs(t, err, dto.ErrAssetRevisionConflict)

	_, err = s.SaveProjectCard(ctx, "stranger", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.ReadProjectCard(ctx, "stranger", space, r.ProjectID, "demo", r.Card.ID)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.ListProjectCards(ctx, "actor", space, r.ProjectID, "production")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.ReadProjectCard(ctx, "actor", space, r.ProjectID, "demo", "missing")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)

	var absent *DetectiveService
	_, err = absent.ReadProjectCard(ctx, "actor", space, r.ProjectID, "demo", "x")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, err = absent.ListProjectCards(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)

	invalid := r
	invalid.StoreID = "github"
	_, err = s.SaveProjectCard(ctx, "actor", space, invalid)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	invalid = r
	invalid.Card.Title = ""
	_, err = s.SaveProjectCard(ctx, "actor", space, invalid)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
}

func TestSharedCardCurrentReferenceAdmissionOnReadListAndReplay(t *testing.T) {
	for _, mode := range []string{"deleted-query", "revoked-source"} {
		t.Run(mode, func(t *testing.T) {
			s, r, space := cardFixture(t)
			ctx := context.Background()
			sources := immutableDemoAssetSources()
			s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: sources}}}
			_, err := s.SaveProjectCard(ctx, "actor", space, r)
			assetAssert.NoError(t, err)
			switch mode {
			case "deleted-query":
				q := embeddedDemoQueries()[0]
				rec, _ := models4datatug.NewSharedProjectQueryRecord(space, r.ProjectID, q.FolderPath, q.ID)
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, rec.Key()) }))
			case "revoked-source":
				s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://revoked.invalid", Database: "other", Collection: "other"}}}}}
			}
			read, err := s.ReadProjectCard(ctx, "actor", space, r.ProjectID, "demo", r.Card.ID)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, read.Card.ID)
			// The list leaves out the card the actor can no longer admit.
			list, err := s.ListProjectCards(ctx, "actor", space, r.ProjectID, "demo")
			assetAssert.NoError(t, err)
			assetAssert.Len(t, list, 0)
			retry, err := s.SaveProjectCard(ctx, "actor", space, r)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, retry.Card.ID)
		})
	}
}

func TestSharedCardAdmissionRefusesUnsafeDefinitions(t *testing.T) {
	s, r, space := cardFixture(t)
	q := embeddedDemoQueries()[0]
	id := q.FolderPath + "/" + q.ID
	admit := func(mutate func(*datatug.Card)) error {
		card := r.Card
		card.Parameters = append([]datatug.CardParameterDef(nil), r.Card.Parameters...)
		mutate(&card)
		return s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			access, err := s.assetAccess(ctx, tx, "actor", space, r.ProjectID, "demo", false)
			if err != nil {
				return err
			}
			return s.admitCard(ctx, tx, "actor", space, r.ProjectID, "demo", &card, access)
		})
	}
	assetAssert.NoError(t, admit(func(*datatug.Card) {}))
	// fields may take a recordset too (its first row), as the web validator allows.
	assetAssert.NoError(t, admit(func(c *datatug.Card) {
		c.Widget = cardWidget(t, `{"name":"fields","data":{"source":{"parameter":"rows"}}}`)
	}))
	// A grid may take its rows from a record or a recordset parameter.
	for _, parameter := range []string{"row", "rows"} {
		assetAssert.NoError(t, admit(func(c *datatug.Card) {
			c.Widget = cardWidget(t, `{"name":"SQL","data":{"source":{"parameter":"`+parameter+`"}}}`)
		}))
	}
	for name, mutate := range map[string]func(*datatug.Card){
		"invalid card": func(c *datatug.Card) { c.Title = "" },
		"record with default": func(c *datatug.Card) {
			c.Parameters[1].DefaultValue = "x"
		},
		"record multi-value": func(c *datatug.Card) { c.Parameters[1].IsMultiValue = true },
		"record with lookup": func(c *datatug.Card) {
			c.Parameters[1].Lookup = &datatug.ParameterLookup{DB: "d", SQL: "select 1"}
		},
		"duplicate record": func(c *datatug.Card) {
			c.Parameters = append(c.Parameters, datatug.CardParameterDef{ParameterDef: datatug.ParameterDef{ID: "row", Type: "record"}})
		},
		"record id shadows a scalar": func(c *datatug.Card) {
			c.Parameters = append(c.Parameters, datatug.CardParameterDef{ParameterDef: datatug.ParameterDef{ID: "customerId", Type: "record"}})
		},
		"scalar of unsupported type": func(c *datatug.Card) {
			c.Parameters = append(c.Parameters, datatug.CardParameterDef{ParameterDef: datatug.ParameterDef{ID: "x", Type: "blob"}})
		},
		"SQL source on an undeclared parameter": func(c *datatug.Card) {
			c.Widget = cardWidget(t, `{"name":"SQL","data":{"source":{"parameter":"nope"}}}`)
		},
		"SQL source on a scalar parameter": func(c *datatug.Card) {
			c.Widget = cardWidget(t, `{"name":"SQL","data":{"source":{"parameter":"customerId"}}}`)
		},
		"fields reads an undeclared parameter": func(c *datatug.Card) {
			c.Widget = cardWidget(t, `{"name":"fields","data":{"source":{"parameter":"nope"}}}`)
		},
		"fields reads a scalar parameter": func(c *datatug.Card) {
			c.Widget = cardWidget(t, `{"name":"fields","data":{"source":{"parameter":"customerId"}}}`)
		},
		"fields unknown query": func(c *datatug.Card) {
			c.Widget = cardWidget(t, `{"name":"fields","data":{"source":{"queryId":"missing"}}}`)
		},
		"fields unknown key": func(c *datatug.Card) {
			c.Widget = &datatug.BoardWidget{Name: "fields", Data: map[string]any{"source": map[string]any{"queryId": id}, "extra": 1}}
		},
		"text unknown key": func(c *datatug.Card) {
			c.Widget = &datatug.BoardWidget{Name: "text", Data: map[string]any{"markdown": "x", "html": "<b>"}}
		},
		"binding to an undeclared card parameter": func(c *datatug.Card) {
			c.Widget = cardWidget(t, `{"name":"SQL","data":{"sql":{"queryId":"`+id+`","parameters":[{"id":"x","boardParameterId":"nope"}]}}}`)
		},
	} {
		if err := admit(mutate); err == nil {
			t.Errorf("%s: admitted", name)
		}
	}
}

func TestSharedWidgetAdmissionRefusesMalformedTextAndFields(t *testing.T) {
	s, r, space := cardFixture(t)
	a := assetBoardAdmission{service: s, ctx: context.Background(), actor: "actor", space: space, project: r.ProjectID, environment: "demo", queries: map[string]*datatug.QueryDefWithFolderPath{}}
	for _, widget := range []datatug.BoardWidget{
		{Name: "text", Data: map[string]any{"markdown": "x", "html": "<b>"}},
		{Name: "fields", Data: map[string]any{"source": map[string]any{"parameter": "p"}, "extra": 1}},
		{Name: "SQL", Data: map[string]any{"source": map[string]any{"parameter": "p"}, "extra": 1}},
		{Name: "SQL", Data: map[string]any{"title": "no query and no source"}},
		{Name: "SQL", Data: map[string]any{"source": map[string]any{"parameter": "p"}, "sql": map[string]any{"queryId": "q"}}},
	} {
		assetAssert.Error(t, a.visit(widget, 0))
	}
}

func TestSharedBoardAdmitsCardRefsAndTabWidgets(t *testing.T) {
	s, r, space := assetFixture(t)
	q := embeddedDemoQueries()[0]
	id := q.FolderPath + "/" + q.ID
	admit := func(mutate func(*datatug.Board)) error {
		board := r.Board
		board.Parameters = []datatug.ParameterDef{{ID: "customer", Type: "string"}}
		board.Rows = datatug.BoardRows{{Cards: datatug.BoardCards{
			{ID: "ref", Title: "Customer", Ref: &datatug.BoardCardRef{CardID: "customer", Parameters: datatug.WidgetParameterBindings{{ID: "customerId", BoardParameterID: "customer"}, {ID: "constant", Value: "x"}}}},
			{ID: "inline", Title: "Inline", Widget: cardWidget(t, `{"name":"tabs","data":{"tabs":[{"title":"T","widgets":[{"name":"text","data":{"markdown":"hi"}},{"name":"fields","data":{"source":{"queryId":"`+id+`"}}}]}]}}`)},
		}}}
		mutate(&board)
		return s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			access, err := s.assetAccess(ctx, tx, "actor", space, r.ProjectID, "demo", false)
			if err != nil {
				return err
			}
			return s.admitBoard(ctx, tx, "actor", space, r.ProjectID, "demo", &board, access)
		})
	}
	if err := admit(func(*datatug.Board) {}); err != nil {
		t.Fatal(err)
	}
	if err := admit(func(b *datatug.Board) {
		b.Rows[0].Cards[0].Ref.Parameters[0].BoardParameterID = "undeclared"
	}); err == nil {
		t.Error("a ref bound to an undeclared board parameter was admitted")
	}
	// Nor can a dashboard grid.
	if err := admit(func(b *datatug.Board) {
		b.Rows[0].Cards[1].Widget = cardWidget(t, `{"name":"SQL","data":{"source":{"parameter":"row"}}}`)
	}); err == nil {
		t.Error("a board SQL widget reading a parameter was admitted")
	}
	// A dashboard cannot read rows from a parameter: it has no record parameters.
	if err := admit(func(b *datatug.Board) {
		b.Rows[0].Cards[1].Widget = cardWidget(t, `{"name":"fields","data":{"source":{"parameter":"row"}}}`)
	}); err == nil {
		t.Error("a board fields widget reading a parameter was admitted")
	}
	// A saved board with a ref round-trips through the store.
	board := r
	board.Board.Rows = datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "ref", Title: "Customer", Ref: &datatug.BoardCardRef{CardID: "customer"}}}}}
	board.OperationID = "save-ref-board"
	saved, err := s.SaveProjectBoard(context.Background(), "actor", space, board)
	assetAssert.NoError(t, err)
	read, err := s.ReadProjectBoard(context.Background(), "actor", space, r.ProjectID, "demo", board.Board.ID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, saved.Board.Rows[0].Cards[0].Ref, read.Board.Rows[0].Cards[0].Ref)
}

func TestSharedCardCorruptReceiptRefused(t *testing.T) {
	for _, corrupt := range []string{"missing", "revision", "invalid-body"} {
		t.Run(corrupt, func(t *testing.T) {
			s, r, space := cardFixture(t)
			ctx := context.Background()
			_, err := s.SaveProjectCard(ctx, "actor", space, r)
			assetAssert.NoError(t, err)
			err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				id := models4datatug.DetectiveProjectScopeKey("asset-operation", "actor", r.OperationID)
				rr, doc, err := readDetectiveDocument(ctx, tx, space, r.ProjectID, projectAssetReceipts, id)
				if err != nil {
					return err
				}
				var receipt sharedAssetReceipt
				if err = strictAssetDecode(doc.Payload, &receipt); err != nil {
					return err
				}
				switch corrupt {
				case "missing":
					receipt.Card = nil
				case "revision":
					receipt.Card.Revision = "wrong"
				case "invalid-body":
					receipt.Card.Card.ID = ""
				}
				doc.Payload, err = json.Marshal(receipt)
				if err != nil {
					return err
				}
				return tx.Set(ctx, rr)
			})
			assetAssert.NoError(t, err)
			out, err := s.SaveProjectCard(ctx, "actor", space, r)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, out.Card.ID)
		})
	}
}

func TestSharedCardStorageFaults(t *testing.T) {
	s, r, space := cardFixture(t)
	ctx := context.Background()
	base := s.project.db
	s.project.db = detectivePersistenceFaultDB{DB: base, collection: "cards", err: errors.New("read fault")}
	_, err := s.ReadProjectCard(ctx, "actor", space, r.ProjectID, "demo", "c")
	assetAssert.Error(t, err)
	s.project.db = assetQueryFaultDB{base}
	list, err := s.ListProjectCards(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Nil(t, list)
	s.project.db = base
	_, err = loadProjectAsset(ctx, nil, "unsupported", "id")
	assetAssert.Error(t, err)
	assetAssert.Error(t, normalizeProjectAsset([]byte(`{"unknown":true}`), new(datatug.Card)))
}

// A malformed match rule is admitted on purpose, and a lookup on a scalar is not.
func TestSharedCardMatchRulesAndLookupParity(t *testing.T) {
	s, r, space := cardFixture(t)
	ctx := context.Background()
	odd := r
	odd.Card.Parameters = append([]datatug.CardParameterDef(nil), r.Card.Parameters...)
	odd.Card.Parameters[0].Match = []datatug.CardMatchRule{{Table: "Orders"}, {}}
	_, err := s.SaveProjectCard(ctx, "actor", space, odd)
	assetAssert.NoError(t, err)

	bad := r
	bad.OperationID = "lookup-card"
	bad.Card.ID = "lookup"
	bad.Card.Parameters = append([]datatug.CardParameterDef(nil), r.Card.Parameters...)
	bad.Card.Parameters[0].Lookup = &datatug.ParameterLookup{DB: "d", SQL: "select 1"}
	_, err = s.SaveProjectCard(ctx, "actor", space, bad)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
}

func TestSharedCardAdmissionFailuresOnSaveAndList(t *testing.T) {
	s, r, space := cardFixture(t)
	ctx := context.Background()
	_, err := s.SaveProjectCard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)

	// A save whose query the actor cannot see is refused after validation.
	unknown := r
	unknown.OperationID = "unknown-query"
	unknown.Card.ID = "unknown"
	unknown.Card.Widget = cardWidget(t, `{"name":"fields","data":{"source":{"queryId":"missing"}}}`)
	_, err = s.SaveProjectCard(ctx, "actor", space, unknown)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)

	// An infrastructure failure while admitting is not hidden by skipping the card.
	base := s.project.db
	s.project.db = detectivePersistenceFaultDB{DB: base, collection: "queries", err: errors.New("read fault")}
	list, err := s.ListProjectCards(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Nil(t, list)
	s.project.db = base
}

// A transient failure (the sources cannot be resolved right now) is not "the
// actor cannot admit this card": the list fails instead of silently shrinking.
func TestSharedCardListPropagatesUnavailable(t *testing.T) {
	s, r, space := cardFixture(t)
	ctx := context.Background()
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: immutableDemoAssetSources()}}}
	_, err := s.SaveProjectCard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	s.paidEnvironments = mockHostedProjectEnvironmentProvider{fn: func(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
		return nil, ErrDetectiveUnavailable
	}}
	list, err := s.ListProjectCards(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	assetAssert.Nil(t, list)
}

func TestSharedCardCreatedAtRevisionAndReplayStayAligned(t *testing.T) {
	s, r, space := cardFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	first, err := s.SaveProjectCard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, datatug.NewCreatedAt(now), first.Card.CreatedAt)
	read, err := s.ReadProjectCard(ctx, "actor", space, r.ProjectID, "demo", r.Card.ID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Revision, read.Revision)
	now = now.Add(time.Hour)
	replay, err := s.SaveProjectCard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, replay)
	update := r
	update.OperationID = "update-created-card"
	update.IfNoneMatch = false
	update.IfMatch = first.Revision
	update.Card.Title = "Updated"
	update.Card.CreatedAt = datatug.NewCreatedAt(now)
	saved, err := s.SaveProjectCard(ctx, "actor", space, update)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Card.CreatedAt, saved.Card.CreatedAt)
	assetAssert.NotEqual(t, first.Revision, saved.Revision)
	read, err = s.ReadProjectCard(ctx, "actor", space, r.ProjectID, "demo", r.Card.ID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, saved.Revision, read.Revision)
	replay, err = s.SaveProjectCard(ctx, "actor", space, update)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, saved, replay)
}

func TestSharedCardCreatedAtCapacityFailureLeavesNoCardOrReceipt(t *testing.T) {
	s, r, space := cardFixture(t)
	r.Card.Parameters[0].DefaultValue = "x"
	body, err := json.Marshal(r.Card)
	assetAssert.NoError(t, err)
	r.Card.Parameters[0].DefaultValue = strings.Repeat("x", dalgostore.MaxProjectAssetBytes-len(body))
	body, err = json.Marshal(r.Card)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, dalgostore.MaxProjectAssetBytes-1, len(body))
	assetAssert.NoError(t, r.Validate())
	_, err = s.SaveProjectCard(context.Background(), "actor", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	_, err = s.ReadProjectCard(context.Background(), "actor", space, r.ProjectID, "demo", r.Card.ID)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	// The same operation ID remains available: no failed-card receipt was written.
	r.Card.Parameters[0].DefaultValue = nil
	_, err = s.SaveProjectCard(context.Background(), "actor", space, r)
	assetAssert.NoError(t, err)
}
