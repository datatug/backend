package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestNativeCanonicalProjectionPreservesRichEntityAndRollback(t *testing.T) {
	for _, mode := range []string{"success", "revision", "entity-write", "receipt-write"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request := nativeSemanticMappingFixture(t)
			prior, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.EntityID)
			assetAssert.NoError(t, err)
			rich := prior.Entity
			rich.Title = "Résumé 雪"
			rich.Tags = []string{"canonical", "日本語"}
			rich.Tables = datatug.TableKeys{
				datatug.NewTableKey("Orders", "ops", "warehouse", record.NewKeyWithID("tenants", int64(9223372036854775807))),
				datatug.NewViewKey("RecentOrders", "reporting", "warehouse", record.NewKeyWithID("tenants", "001")),
			}
			rich.Fields[0].Title = "Identifiant 雪"
			rich.Fields[0].NamePatterns = datatug.StringPatterns{{Type: "exact", Value: "request_id", CaseSensitive: true}}
			saved, err := s.SaveProjectEntity(ctx, "actor", a.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "rich-canonical-edit", IfMatch: prior.Revision}, Entity: rich})
			assetAssert.NoError(t, err)
			before, err := json.Marshal(saved.Entity)
			assetAssert.NoError(t, err)
			// Decode the expected value independently through the owning canonical codec;
			// the response kept by the caller must not become an alias of the next edit.
			var expected datatug.Entity
			assetAssert.NoError(t, strictAssetDecode(before, &expected))
			for _, f := range expected.Fields {
				if f.ID == request.FieldID {
					f.Mappings = append(f.Mappings, datatug.PhysicalRef{Source: request.SourceID, Collection: request.Selection.Collection, Column: request.Selection.Column})
				}
			}
			want, err := json.Marshal(expected)
			assetAssert.NoError(t, err)
			request.IfMatch = saved.Revision
			base := s.project.db
			switch mode {
			case "revision":
				request.IfMatch = prior.Revision
			case "entity-write":
				s.project.db = assetOrderDB{DB: base, failWrite: true, failCollection: "entities"}
			case "receipt-write":
				s.project.db = componentFaultDB{DB: base, failWrite: 1}
			}
			result, err := s.AddNativeSemanticMapping(ctx, "actor", request)
			s.project.db = base
			if mode == "success" {
				assetAssert.NoError(t, err)
				got, marshalErr := json.Marshal(result.Entity)
				assetAssert.NoError(t, marshalErr)
				if !bytes.Equal(want, got) {
					t.Fatalf("canonical metadata or mapping changed: want %s got %s", want, got)
				}
				retry, retryErr := s.AddNativeSemanticMapping(ctx, "actor", request)
				assetAssert.NoError(t, retryErr)
				assetAssert.Equal(t, result, retry)
			} else if err == nil || !reflect.DeepEqual(result, dto.SaveEntityResponse{}) {
				t.Fatal("failed mutation published an acknowledgement")
			}
			callerBytes, err := json.Marshal(saved.Entity)
			assetAssert.NoError(t, err)
			if !bytes.Equal(before, callerBytes) {
				t.Fatal("mutation changed prior caller-owned entity")
			}
			current, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.EntityID)
			assetAssert.NoError(t, err)
			currentBytes, err := json.Marshal(current.Entity)
			assetAssert.NoError(t, err)
			if mode == "success" {
				if !bytes.Equal(want, currentBytes) {
					t.Fatal("persisted entity lost rich canonical metadata")
				}
			} else if current.Revision != saved.Revision || !bytes.Equal(before, currentBytes) {
				t.Fatal("failed mutation changed persisted entity or revision")
			}
		})
	}
}
