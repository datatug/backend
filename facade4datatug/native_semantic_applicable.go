package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"sort"
	"strconv"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/semantic"
)

func semanticQuerySuggestion(q datatug.QueryDefWithFolderPath, values []semantic.SemanticValue) (models4datatug.NativeSemanticSuggestion, error) {
	out := models4datatug.NativeSemanticSuggestion{ID: q.FolderPath + "/" + q.ID, Bindings: map[string]apicontract.TypedValueOrSet{}, MissingInputs: []string{}}
	out.Revision = models4datatug.SharedProjectQueryRevision(q)
	if out.Revision == "" {
		return out, ErrDetectiveUnavailable
	}
	applicable, missing := semantic.Applicable([]*datatug.QueryDef{&q.QueryDef}, values)
	if len(missing) > 0 {
		out.MissingInputs = append(out.MissingInputs, missing[0].Missing...)
	}
	if len(applicable) > 0 {
		for _, binding := range applicable[0].Bindings {
			value, ok := binding.Value.(apicontract.TypedValue)
			if !ok || value.Validate() != nil {
				return out, ErrDetectiveInvalid
			}
			out.Bindings[binding.Parameter] = apicontract.ScalarValue(value)
		}
	}
	for _, p := range q.Parameters {
		if p.IsRequired {
			if _, ok := out.Bindings[p.ID]; !ok {
				out.MissingInputs = append(out.MissingInputs, p.ID)
			}
		}
	}
	out.Ready = len(out.MissingInputs) == 0 && validateHostedQueryInputs(q.QueryDef, out.Bindings) == nil
	return out, nil
}
func semanticListQueries(ctx context.Context, tx dal.ReadTransaction, space, project string) ([]datatug.QueryDefWithFolderPath, error) {
	parent, _ := models4datatug.NewSharedProjectRecord(space, project)
	query := dal.From(dal.NewCollectionRef(models4datatug.SharedProjectQueriesCollection, "", parent.Key())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(maxSharedProjectQueryList + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(models4datatug.SharedProjectQueriesCollection, reflect.String, new(models4datatug.SharedProjectQuery))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	out := []datatug.QueryDefWithFolderPath{}
	for {
		row, e := reader.Next()
		if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
			return out, nil
		}
		if e != nil {
			return nil, e
		}
		if len(out) >= maxSharedProjectQueryList {
			return nil, ErrDetectiveCapacity
		}
		item, ok := row.Data().(*models4datatug.SharedProjectQuery)
		if !ok || item.Validate() != nil || item.SpaceID != space || item.ProjectID != project {
			return nil, ErrDetectiveUnavailable
		}
		out = append(out, item.Query)
	}
}

func semanticFenceQueries(ctx context.Context, tx dal.ReadTransaction, space, project string, queries []datatug.QueryDefWithFolderPath) error {
	for _, expected := range queries {
		r, current := models4datatug.NewSharedProjectQueryRecord(space, project, expected.FolderPath, expected.ID)
		if err := tx.Get(ctx, r); err != nil || current.Validate() != nil || current.SpaceID != space || current.ProjectID != project || models4datatug.SharedProjectQueryRevision(current.Query) != models4datatug.SharedProjectQueryRevision(expected) {
			return keepTxAbort(ErrDetectiveConflict, err)
		}
	}
	return nil
}

func (s *DetectiveService) ApplicableNativeSemantic(ctx context.Context, actor string, request models4datatug.NativeSemanticSelectionRequest) (models4datatug.NativeSemanticApplicable, error) {
	var zero models4datatug.NativeSemanticApplicable
	read, err := s.prepareNativeSemantic(ctx, actor, request.NativeSemanticScope, request.Selection.SchemaToken)
	if err != nil {
		return zero, err
	}
	_, selected, err := semanticResolveSelection(ctx, actor, request, read)
	if err != nil {
		return zero, err
	}
	// Resolve the actual native order field before adding the selected physical
	// value; caller labels or property-name heuristics never supply meaning.
	values := []semantic.SemanticValue{}

	order, e := semanticUniqueResolution(semanticEntities(read), read.pin.SourceID, "requests", semantic.Column{Name: "order_id", Type: "integer"})
	if e != nil {
		return zero, e
	}
	if order.Entity != "" {
		values = append(values, semantic.SemanticValue{Entity: order.Entity, Field: order.Field, Source: read.pin.SourceID, Collection: "requests", Column: "order_id", Provenance: order.Provenance, Value: *read.inputs["order_id"].Scalar})
	}
	checkInputs := semanticCheckContextInputs(read, request.NativeSemanticScope, order)
	if selected.Entity != "" {
		values = append(values, selected)
	}
	out := models4datatug.NativeSemanticApplicable{Queries: []models4datatug.NativeSemanticSuggestion{}, Checks: []models4datatug.NativeSemanticCheckSuggestion{}}
	var admittedQueries []datatug.QueryDefWithFolderPath
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if e := s.fenceNativeSemantic(ctx, tx, actor, request.NativeSemanticScope, read, false); e != nil {
			return e
		}
		access, e := s.detectiveExecutionAccess(ctx, tx, actor, request.SpaceID, request.ProjectID)
		if e != nil {
			return e
		}
		queries, e := semanticListQueries(ctx, tx, request.SpaceID, request.ProjectID)
		if e != nil {
			return e
		}
		admitted := map[string]bool{}
		admittedDefinitions := map[string]models4datatug.DetectiveAcceptedQuery{}
		for _, q := range queries {
			if q.ConnectionID != models4datatug.ShippingSourceID {
				continue
			}
			body, e := json.Marshal(q)
			if e != nil {
				return e
			}
			if _, e = s.admitExecutionSource(ctx, tx, request.SpaceID, request.ProjectID, request.Environment, body, access, &read.pin); e != nil {
				return e
			}
			// q was just encoded successfully above. Both available values come
			// from the validated native input/selected-cell owners; Core Applicable
			// copies those TypedValues unchanged into its bindings. This native
			// call cannot reach the generic helper's revision/type errors.
			suggestion, _ := semanticQuerySuggestion(q, values)
			admitted[suggestion.ID] = true
			admittedDefinitions[suggestion.ID] = models4datatug.DetectiveAcceptedQuery{Revision: suggestion.Revision, JSON: body, SourcePin: &read.pin}
			admittedQueries = append(admittedQueries, q)
			out.Queries = append(out.Queries, suggestion)
		}
		return listDetectiveDocuments(ctx, tx, request.SpaceID, request.ProjectID, models4datatug.DetectiveChecksCollection, "", detectiveCatalogLimit, func(body []byte) error {
			var check detective.Check
			if strictAssetDecode(body, &check) != nil || detective.ValidateCheck(check) != nil {
				return ErrDetectiveUnavailable
			}
			catalog, e := detective.LoadCatalog(ctx, check.ID, "", detectiveCatalogReader{tx: tx, space: request.SpaceID, project: request.ProjectID})
			if e != nil {
				return e
			}
			all := true
			for _, node := range catalog.Checks {
				for _, step := range node.Steps {
					if step.Kind == "query" && !admitted[step.QueryID] {
						all = false
					}
				}
			}
			for id := range catalog.QueryValidators {
				if !admitted[id] {
					all = false
				}
			}
			if !all {
				return nil
			}

			suggestion, e := semanticCheckSuggestion(ctx, check.ID, catalog, admittedDefinitions, checkInputs)
			if e != nil {
				return e
			}
			out.Checks = append(out.Checks, suggestion)
			return nil
		})
	})
	if err != nil {
		return zero, err
	}
	sort.Slice(out.Queries, func(i, j int) bool { return out.Queries[i].ID < out.Queries[j].ID })
	sort.Slice(out.Checks, func(i, j int) bool { return out.Checks[i].ID < out.Checks[j].ID })
	if err = semanticResponseCapacity(out); err != nil {
		return zero, err
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if e := s.fenceNativeSemantic(ctx, tx, actor, request.NativeSemanticScope, read, false); e != nil {
			return e
		}
		if e := semanticFenceQueries(ctx, tx, request.SpaceID, request.ProjectID, admittedQueries); e != nil {
			return e
		}
		scope := hostedIncidentScope{actor: actor, space: request.SpaceID, project: request.ProjectID, environment: request.Environment}
		for _, expected := range out.Checks {
			definition, digest, e := s.admitCriterionDefinition(ctx, tx, scope, expected.ID, &read.pin)
			if e != nil {
				return e
			}
			if definition.Check.Title != expected.Title || definition.Check.ID != expected.ID || strconv.FormatInt(definition.Check.Version, 10) != expected.Revision || digest != expected.DefinitionDigest {
				return ErrDetectiveConflict
			}
		}
		return nil
	})
	if err != nil {
		return zero, err
	}
	return out, nil
}
