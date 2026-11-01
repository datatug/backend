package models4datatug

import (
	"encoding/json"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func nativeCodecQuery(query datatug.QueryDefWithFolderPath) SharedProjectQuery {
	return SharedProjectQuery{Version: 1, SpaceID: "space", ProjectID: "project", FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: SharedProjectQueryRevision(query), UpdatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
}

func nativeCodecReceipt(query datatug.QueryDefWithFolderPath) SharedProjectQuerySaveReceipt {
	return SharedProjectQuerySaveReceipt{Version: 1, ActorID: "actor", SpaceID: "space", ProjectID: "project", OperationID: "operation", Kind: "query_save", RequestDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Result: dto.SaveQueryResponse{Query: query, Revision: SharedProjectQueryRevision(query)}, CreatedAtUTC: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
}

func TestNativeQueryNumbersRetainExactRevisionAndReceipt(t *testing.T) {
	query := modelSharedQuery()
	query.Parameters = datatug.Parameters{
		{ID: "wide", Type: "integer", DefaultValue: json.Number("9007199254740993")},
		{ID: "maximum", Type: "integer", DefaultValue: json.Number("9223372036854775807")},
		{ID: "minimum", Type: "integer", DefaultValue: json.Number("-9223372036854775808")},
		{ID: "decimal", Type: "number", DefaultValue: json.Number("0.12345678901234567890123456789")},
		{ID: "exponent", Type: "number", DefaultValue: json.Number("1e-200")},
		{ID: "text", Type: "string", DefaultValue: "9007199254740993"},
		{ID: "native", Type: "integer", DefaultValue: json.Number("12")},
		{ID: "bit", Type: "bit", DefaultValue: json.Number("1")},
	}
	if err := query.Validate(); err != nil {
		t.Fatal(err)
	}
	canonical := nativeCodecQuery(query)
	if err := canonical.Validate(); err != nil || !reflect.DeepEqual(canonical.Query, query) {
		t.Fatalf("already-typed canonical defaults changed: %v", err)
	}
	stored, receipt := nativeCodecQuery(query), nativeCodecReceipt(query)
	stored.Query.Parameters = append(datatug.Parameters(nil), query.Parameters...)
	receipt.Result.Query.Parameters = append(datatug.Parameters(nil), query.Parameters...)
	for i, parameter := range query.Parameters {
		if number, ok := parameter.DefaultValue.(json.Number); ok {
			stored.Query.Parameters[i].DefaultValue = string(number)
			receipt.Result.Query.Parameters[i].DefaultValue = string(number)
		}
	}
	stored.Query.Parameters[6].DefaultValue = int64(12)
	receipt.Result.Query.Parameters[6].DefaultValue = int64(12)
	nativeAlias := stored.Query.Parameters
	if err := stored.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := receipt.Validate(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Query, query) || !reflect.DeepEqual(receipt.Result.Query, query) {
		t.Fatal("native default hydration changed exact query semantics")
	}
	if _, ok := nativeAlias[0].DefaultValue.(string); !ok {
		t.Fatal("validation mutated an aliased native parameter slice")
	}
	if stored.Revision != SharedProjectQueryRevision(query) || receipt.Result.Revision != stored.Revision {
		t.Fatal("numeric hydration changed immutable revisions")
	}
}

func TestNativeQueryNumberValidationFailureNeverMutatesModels(t *testing.T) {
	for _, bad := range []string{"", " 1", "1 ", "1 2", "1junk", "NaN", "Infinity", "01", "+1", "\"1\"", "null", "true", "[]", "{}", "1e9999"} {
		t.Run(bad, func(t *testing.T) {
			query := modelSharedQuery()
			query.Parameters = datatug.Parameters{{ID: "first", Type: "integer", DefaultValue: json.Number("1")}, {ID: "amount", Type: "number", DefaultValue: json.Number("1")}}
			stored, receipt := nativeCodecQuery(query), nativeCodecReceipt(query)
			stored.Query.Parameters = datatug.Parameters{{ID: "first", Type: "integer", DefaultValue: "1"}, {ID: "amount", Type: "number", DefaultValue: bad}}
			receipt.Result.Query.Parameters = append(datatug.Parameters(nil), stored.Query.Parameters...)
			beforeStored, beforeReceipt := stored, receipt
			beforeStored.Query.Parameters = append(datatug.Parameters(nil), stored.Query.Parameters...)
			beforeReceipt.Result.Query.Parameters = append(datatug.Parameters(nil), receipt.Result.Query.Parameters...)
			if stored.Validate() == nil || receipt.Validate() == nil {
				t.Fatal("invalid native number accepted")
			}
			if !reflect.DeepEqual(beforeStored, stored) || !reflect.DeepEqual(beforeReceipt, receipt) {
				t.Fatal("failed validation changed caller state")
			}
		})
	}
	for _, mode := range []string{"revision", "empty revision", "scope", "creation", "clone JSON", "receipt scope", "receipt revision", "empty receipt revision", "integer range"} {
		t.Run(mode, func(t *testing.T) {
			query := modelSharedQuery()
			query.Parameters = datatug.Parameters{{ID: "amount", Type: "integer", DefaultValue: json.Number("1")}}
			stored, receipt := nativeCodecQuery(query), nativeCodecReceipt(query)
			stored.Query.Parameters = datatug.Parameters{{ID: "amount", Type: "integer", DefaultValue: "1"}}
			receipt.Result.Query.Parameters = append(datatug.Parameters(nil), stored.Query.Parameters...)
			switch mode {
			case "revision":
				stored.Revision = "tampered"
			case "empty revision":
				stored.Revision = ""
			case "scope":
				stored.SpaceID = "bad space"
			case "creation":
				stored.Query.CreatedAt = ""
			case "clone JSON":
				stored.CloneDefinition = "{"
			case "receipt scope":
				receipt.SpaceID = "bad space"
			case "receipt revision":
				receipt.Result.Revision = "tampered"
			case "empty receipt revision":
				receipt.Result.Revision = ""
			case "integer range":
				stored.Query.Parameters[0].DefaultValue = "9223372036854775808"
			}
			beforeStored, beforeReceipt := stored, receipt
			beforeStored.Query.Parameters = append(datatug.Parameters(nil), stored.Query.Parameters...)
			beforeReceipt.Result.Query.Parameters = append(datatug.Parameters(nil), receipt.Result.Query.Parameters...)
			if mode == "receipt scope" || mode == "receipt revision" || mode == "empty receipt revision" {
				if receipt.Validate() == nil || !reflect.DeepEqual(beforeReceipt, receipt) {
					t.Fatal("invalid receipt hydrated or mutated")
				}
			} else if stored.Validate() == nil || !reflect.DeepEqual(beforeStored, stored) {
				t.Fatal("invalid query hydrated or mutated")
			}
		})
	}
	var missingQuery *SharedProjectQuery
	var missingReceipt *SharedProjectQuerySaveReceipt
	if missingQuery.Validate() == nil || missingReceipt.Validate() == nil {
		t.Fatal("nil native model accepted")
	}
}

func TestNativeQueryHydrationRequiresACompleteNonemptyContentHash(t *testing.T) {
	for _, native := range []any{"1", int64(1)} {
		query := modelSharedQuery()
		query.Parameters = datatug.Parameters{{ID: "amount", Type: "number", DefaultValue: json.Number("1")}, {ID: "corrupt", Type: "number", DefaultValue: math.NaN()}}
		stored, receipt := nativeCodecQuery(query), nativeCodecReceipt(query)
		if stored.Revision != "" || receipt.Result.Revision != "" {
			t.Fatal("unencodable content unexpectedly has a revision")
		}
		stored.Query.Parameters = append(datatug.Parameters(nil), query.Parameters...)
		receipt.Result.Query.Parameters = append(datatug.Parameters(nil), query.Parameters...)
		stored.Query.Parameters[0].DefaultValue = native
		receipt.Result.Query.Parameters[0].DefaultValue = native
		if stored.Validate() == nil || receipt.Validate() == nil {
			t.Fatal("empty failed-encoding hash attested numeric hydration")
		}
		if stored.Query.Parameters[0].DefaultValue != native || receipt.Result.Query.Parameters[0].DefaultValue != native {
			t.Fatal("unattested candidate mutated storage models")
		}
	}
}

// Already-typed validation is read-only. The race run guards against assigning
// the unchanged Query struct while independent consumers inspect one model.
func TestNativeQueryCanonicalValidationIsReadOnly(t *testing.T) {
	query := modelSharedQuery()
	query.Parameters = datatug.Parameters{{ID: "amount", Type: "number", DefaultValue: json.Number("1")}}
	stored, receipt := nativeCodecQuery(query), nativeCodecReceipt(query)
	var workers sync.WaitGroup
	errors := make(chan error, 32)
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := stored.Validate(); err != nil {
				errors <- err
			}
			if err := receipt.Validate(); err != nil {
				errors <- err
			}
		}()
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Query, query) || !reflect.DeepEqual(receipt.Result.Query, query) {
		t.Fatal("canonical validation changed current query")
	}
}
