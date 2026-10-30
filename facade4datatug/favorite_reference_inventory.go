package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"sort"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// A server-only group scan finds every user's retained favorite, including
// legacy documents and orphan subcollections. No current-user or UI visibility
// cutoff can establish reference completeness. We never expose owner identity.
// It proves only this source family; external GitHub authority remains separate.
func readHostedFavoriteReferences(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, budget *projectUsageReadBudget) (out []datatug.ProjectObjectUsage, retErr error) {
	if ctx == nil || tx == nil || !validHostedLifecycleScope(scope) || budget == nil || budget.Documents < 0 || budget.Documents > 10000 || budget.Bytes < 0 || budget.Bytes > 16<<20 {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := dal.From(dal.NewCollectionGroupRef("favorites", "")).NewQuery().Limit(budget.Documents + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey("favorites", reflect.String, nil), new(map[string]any))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil && retErr == nil {
			out, retErr = nil, closeErr
		}
	}()
	seen := map[string]bool{}
	out = []datatug.ProjectObjectUsage{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := reader.Next()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			sort.Slice(out, func(i, j int) bool { return out[i].Ref.ID < out[j].Ref.ID })
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if budget.Documents == 0 || row == nil || row.Key() == nil || row.Key().Validate() != nil {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		budget.Documents--
		key := row.Key()
		// Collection groups cross product boundaries. Charge a neutral envelope
		// before classifying ancestry, without decoding a foreign product schema.
		rawPointer, ok := row.Data().(*map[string]any)
		if !ok || rawPointer == nil || *rawPointer == nil {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		cost := len(key.String()) + 128
		if cost > budget.Bytes {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		budget.Bytes -= cost
		if !chargeNeutralInventoryValue(reflect.ValueOf(*rawPointer), &budget.Bytes, 0) {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		// Other products may own a collection with the same leaf name.
		owned := false
		for p := key.Parent(); p != nil; p = p.Parent() {
			if p.Collection() == "ext" && p.ID == "datatug" {
				owned = true
				break
			}
		}
		if !owned {
			continue
		}
		ext := key.Parent()
		if key.Collection() != "favorites" || ext == nil || ext.Collection() != "ext" || ext.ID != "datatug" {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		user := ext.Parent()
		if user == nil || user.Collection() != "users" || user.Parent() != nil {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		uid, ok := user.ID.(string)
		id, idOK := key.ID.(string)
		if !ok || uid == "" || len(uid) > 256 || strings.ContainsAny(uid, "/\\\x00\r\n") || !idOK || seen[key.String()] {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		seen[key.String()] = true
		encoded, err := json.Marshal(*rawPointer)
		if err != nil {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		var data m.Favorites
		if strictAssetDecode(encoded, &data) != nil || data.ValidateReferenceIndex() != nil || id != data.Project.Key() {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		p := data.Project
		if p.StoreID != m.FirestoreStoreID || p.SpaceID != scope.SpaceID || p.ProjectID != scope.Project {
			continue
		}
		if p.Branch != "" {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		for _, item := range data.Items {
			ref := datatug.ProjectObjectRef{Kind: item.Type, ID: item.ID}
			if ref.Validate() != nil {
				return nil, datatug.ErrProjectUsageIncomplete
			}
			out = append(out, datatug.ProjectObjectUsage{
				Ref:   datatug.ProjectObjectRef{Kind: "favorite", ID: projectLifecycleHash([]string{"private-favorite/1", key.String(), item.Key()})},
				Title: "Private favorite", Historical: true, ContentRevision: projectLifecycleHash(item), References: []datatug.ProjectObjectRef{ref},
			})
			if len(out) > 10000 {
				return nil, datatug.ErrProjectUsageIncomplete
			}
		}
	}
}

// Admission precedes product-specific JSON decoding. Neutral database values
// include nonfinite floats, timestamps, bytes and native reference structs.
// JSON serializability is not a foreign product requirement. Each visited node
// costs bytes, bounding traversal too; strings use worst-case JSON escape size.
func chargeNeutralInventoryValue(value reflect.Value, remaining *int, depth int) bool {
	charge := func(n int) bool {
		if n < 0 || n > *remaining {
			return false
		}
		*remaining -= n
		return true
	}
	if depth > 64 || !charge(32) {
		return false
	}
	if !value.IsValid() {
		return true
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		return value.IsNil() || chargeNeutralInventoryValue(value.Elem(), remaining, depth+1)
	case reflect.String:
		return value.Len() <= *remaining/6 && charge(value.Len()*6)
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return true
	case reflect.Slice, reflect.Array:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return value.Len() <= *remaining/2 && charge(value.Len()*2)
		}
		for i := 0; i < value.Len(); i++ {
			if !chargeNeutralInventoryValue(value.Index(i), remaining, depth+1) {
				return false
			}
		}
		return true
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			return false
		}
		iter := value.MapRange()
		for iter.Next() {
			if !chargeNeutralInventoryValue(iter.Key(), remaining, depth+1) || !chargeNeutralInventoryValue(iter.Value(), remaining, depth+1) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for i := 0; i < value.NumField(); i++ {
			if value.Type().Field(i).PkgPath == "" && !chargeNeutralInventoryValue(value.Field(i), remaining, depth+1) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
