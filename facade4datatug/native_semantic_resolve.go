package facade4datatug

import (
	"context"
	"fmt"
	"reflect"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/semantic"
)

// semanticEntities projects only physically admitted mappings. It never rewrites
// canonical stored definitions or treats a legacy raw mapping as certification.
func semanticEntities(read nativeSemanticRead) []*datatug.Entity {
	out := []*datatug.Entity{}
	for _, e := range read.entities {
		if e == nil {
			continue
		}
		copy := *e
		copy.Fields = datatug.EntityFields{}
		for _, f := range e.Fields {
			if f == nil {
				continue
			}
			field := *f
			field.Mappings = datatug.PhysicalRefs{}
			for _, m := range f.Mappings {
				if m.Source != read.pin.SourceID {
					continue
				}
				c, ok := semanticCollection(read.schema, m.Collection)
				if !ok {
					continue
				}
				col, i := semanticColumn(c, m.Column)
				if i >= 0 && semanticType(col.Type) == f.Type {
					field.Mappings = append(field.Mappings, m)
				}
			}
			copy.Fields = append(copy.Fields, &field)
		}
		out = append(out, &copy)
	}
	return out
}

// semanticUniqueResolution uses Core's matching rules one canonical field at a
// time, before Core's lexical tie-break can discard competing owners. Declared
// candidates retain priority over inferred candidates; ambiguity never certifies
// a selected cell or a same-field target. Rule remains presentation-only.
func semanticUniqueResolution(entities []*datatug.Entity, source, collection string, col semantic.Column) (semantic.Resolution, error) {
	var declared, inferred []semantic.Resolution
	patternError := false
	for _, e := range entities {
		for _, f := range e.Fields {
			one := *e
			one.Fields = datatug.EntityFields{f}
			for _, r := range semantic.Resolve([]*datatug.Entity{&one}, source, collection, []semantic.Column{col}) {
				if r.Err != nil {
					patternError = true
					continue
				}
				if r.Provenance == semantic.Declared {
					declared = append(declared, r)
				} else {
					inferred = append(inferred, r)
				}
			}
		}
	}
	candidates := declared
	if len(candidates) == 0 {
		candidates = inferred
	}
	if len(candidates) > 1 || (len(candidates) == 0 && patternError) {
		return semantic.Resolution{}, ErrDetectiveUnavailable
	}
	if len(candidates) == 0 {
		return semantic.Resolution{}, nil
	}
	return candidates[0], nil
}
func semanticResolveSelection(ctx context.Context, actor string, request models4datatug.NativeSemanticSelectionRequest, read nativeSemanticRead) (models4datatug.NativeSemanticResolution, semantic.SemanticValue, error) {
	c, value, err := semanticSelect(ctx, actor, request.NativeSemanticScope, read, request.Selection)
	if err != nil {
		return models4datatug.NativeSemanticResolution{}, semantic.SemanticValue{}, err
	}
	col, _ := semanticColumn(c, request.Selection.Column)
	out := models4datatug.NativeSemanticResolution{Column: col.Name, Value: value}
	r, err := semanticUniqueResolution(semanticEntities(read), read.pin.SourceID, c.Name, semantic.Column{Name: col.Name, Type: semanticType(col.Type)})
	if err != nil {
		return models4datatug.NativeSemanticResolution{}, semantic.SemanticValue{}, err
	}
	out.Entity, out.Field, out.Provenance, out.Rule = r.Entity, r.Field, r.Provenance, r.Rule
	// Name-pattern candidates can describe meaning but may not bypass type safety.
	if out.Entity != "" {
		valid := false
		for _, e := range read.entities {
			if e.ID == out.Entity {
				for _, f := range e.Fields {
					if f != nil && f.ID == out.Field && f.Type == string(value.Type) {
						valid = true
					}
				}
			}
		}
		if !valid {
			return models4datatug.NativeSemanticResolution{}, semantic.SemanticValue{}, ErrDetectiveInvalid
		}
	}
	selected := semantic.SemanticValue{Entity: out.Entity, Field: out.Field, Value: value, Source: read.pin.SourceID, Collection: c.Name, Column: col.Name, Provenance: out.Provenance}
	return out, selected, nil
}
func (s *DetectiveService) ResolveNativeSemantic(ctx context.Context, actor string, request models4datatug.NativeSemanticSelectionRequest) (models4datatug.NativeSemanticResolution, error) {
	read, err := s.prepareNativeSemantic(ctx, actor, request.NativeSemanticScope, request.Selection.SchemaToken)
	if err != nil {
		return models4datatug.NativeSemanticResolution{}, err
	}
	out, _, err := semanticResolveSelection(ctx, actor, request, read)
	if err != nil {
		return models4datatug.NativeSemanticResolution{}, err
	}
	if err = semanticResponseCapacity(out); err != nil {
		return models4datatug.NativeSemanticResolution{}, err
	}
	if err = s.finishNativeSemantic(ctx, actor, request.NativeSemanticScope, read); err != nil {
		return models4datatug.NativeSemanticResolution{}, err
	}
	return out, nil
}
func semanticRelated(read nativeSemanticRead, selection models4datatug.NativeSemanticSelection, selected semantic.SemanticValue) models4datatug.NativeSemanticRelated {
	schemas := map[semantic.SchemaKey]semantic.TableSchema{}
	for _, c := range read.schema.Collections {
		key := semantic.SchemaKey{Source: read.pin.SourceID, Collection: c.Name}
		table := semantic.TableSchema{}
		if c.PrimaryKey != nil {
			table.PrimaryKey = &datatug.UniqueKey{Columns: append([]string(nil), c.PrimaryKey.Columns...)}
		}
		for i, fk := range c.ForeignKeys {
			if len(fk.Columns) != 1 || len(fk.ReferencedColumns) != 1 || fk.ReferencedColumns[0] == "" {
				continue
			}
			target, ok := semanticCollection(read.schema, fk.Collection)
			if !ok {
				continue
			}
			a, _ := semanticColumn(c, fk.Columns[0])
			b, index := semanticColumn(target, fk.ReferencedColumns[0])
			if index < 0 || semanticType(a.Type) == "" || a.Type != b.Type {
				continue
			}
			table.ForeignKeys = append(table.ForeignKeys, &datatug.ForeignKey{Name: fmt.Sprintf("fk-%s-%d", c.Name, i), Columns: fk.Columns, RefTable: datatug.NewTableKey(target.Name, "", "", nil), RefColumns: fk.ReferencedColumns})
		}
		schemas[key] = table
	}
	// Populate reverse relationships only when the declared target is the actual
	// single-column primary key; Core's reverse API cannot encode arbitrary targets.
	for key, table := range schemas {
		for _, fk := range table.ForeignKeys {
			targetKey := semantic.SchemaKey{Source: key.Source, Collection: fk.RefTable.Name()}
			target := schemas[targetKey]
			if target.PrimaryKey == nil || len(target.PrimaryKey.Columns) != 1 || target.PrimaryKey.Columns[0] != fk.RefColumns[0] {
				continue
			}
			target.ReferencedBy = append(target.ReferencedBy, &datatug.ReferencedBy{DBCollectionKey: datatug.NewTableKey(key.Collection, "", "", nil), ForeignKeys: []*datatug.RefByForeignKey{{Name: fk.Name, Columns: fk.Columns}}})
			schemas[targetKey] = target
		}
	}
	out := models4datatug.NativeSemanticRelated{Selection: selection, Lookups: []models4datatug.NativeSemanticLookup{}, Unsupported: []string{}}
	for _, lookup := range semantic.RelatedLookups(semanticEntities(read), schemas, selected) {
		target, ok := semanticCollection(read.schema, lookup.Collection)
		col, index := semanticColumn(target, lookup.Column)
		if !ok || index < 0 || lookup.Source != read.pin.SourceID || !semanticOwnedCollection(target) || semanticType(col.Type) != string(selected.Value.(apicontract.TypedValue).Type) {
			out.Unsupported = append(out.Unsupported, "Related target has no admitted compatible scalar selected-order lookup.")
			continue
		}
		if lookup.Kind == semantic.LookupSameField {
			owner, err := semanticUniqueResolution(semanticEntities(read), lookup.Source, target.Name, semantic.Column{Name: col.Name, Type: semanticType(col.Type)})
			if err != nil || owner.Entity != selected.Entity || owner.Field != selected.Field {
				out.Unsupported = append(out.Unsupported, "Related target has no unique matching semantic owner.")
				continue
			}
		}
		out.Lookups = append(out.Lookups, models4datatug.NativeSemanticLookup{SourceID: lookup.Source, Collection: lookup.Collection, Column: lookup.Column, Kind: lookup.Kind, Via: lookup.Via})
	}
	return out
}
func (s *DetectiveService) RelatedNativeSemantic(ctx context.Context, actor string, request models4datatug.NativeSemanticSelectionRequest) (models4datatug.NativeSemanticRelated, error) {
	read, err := s.prepareNativeSemantic(ctx, actor, request.NativeSemanticScope, request.Selection.SchemaToken)
	if err != nil {
		return models4datatug.NativeSemanticRelated{}, err
	}
	_, selected, err := semanticResolveSelection(ctx, actor, request, read)
	if err != nil {
		return models4datatug.NativeSemanticRelated{}, err
	}
	out := semanticRelated(read, request.Selection, selected)
	if err = semanticResponseCapacity(out); err != nil {
		return models4datatug.NativeSemanticRelated{}, err
	}
	if err = s.finishNativeSemantic(ctx, actor, request.NativeSemanticScope, read); err != nil {
		return models4datatug.NativeSemanticRelated{}, err
	}
	return out, nil
}
func (s *DetectiveService) ReadNativeSemanticRelated(ctx context.Context, actor string, request models4datatug.NativeSemanticRelatedReadRequest) (models4datatug.NativeSemanticRows, error) {
	read, err := s.prepareNativeSemantic(ctx, actor, request.NativeSemanticScope, request.Selection.SchemaToken)
	if err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	_, selected, err := semanticResolveSelection(ctx, actor, request.NativeSemanticSelectionRequest, read)
	if err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	offers := semanticRelated(read, request.Selection, selected)
	found := false
	for _, offer := range offers.Lookups {
		if reflect.DeepEqual(offer, request.Lookup) {
			found = true
		}
	}
	if !found {
		return models4datatug.NativeSemanticRows{}, ErrDetectiveInvalid
	}
	value := selected.Value.(apicontract.TypedValue)
	out, err := semanticReadRows(ctx, actor, request.NativeSemanticScope, read, request.Lookup.Collection, request.Lookup.Column, &value)
	if err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	if err = s.finishNativeSemantic(ctx, actor, request.NativeSemanticScope, read); err != nil {
		return models4datatug.NativeSemanticRows{}, err
	}
	return out, nil
}
