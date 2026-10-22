package models4datatug

import (
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/semantic"
)

// NativeSemanticSource is observed current identity, never a submitted grant.
type NativeSemanticSource struct {
	SourceID        string `json:"sourceId"`
	Environment     string `json:"environment"`
	Generation      string `json:"generation"`
	Revision        int    `json:"revision"`
	SHA256          string `json:"sha256"`
	BindingRevision int64  `json:"bindingRevision"`
	SchemaSHA256    string `json:"schemaSHA256"`
}
type NativeSemanticColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}
type NativeSemanticForeignKey struct {
	Columns           []string `json:"columns"`
	Collection        string   `json:"collection"`
	ReferencedColumns []string `json:"referencedColumns"`
}
type NativeSemanticKey struct {
	Columns []string `json:"columns"`
}
type NativeSemanticCollection struct {
	Name        string                     `json:"name"`
	Kind        string                     `json:"kind"`
	Columns     []NativeSemanticColumn     `json:"columns"`
	PrimaryKey  *NativeSemanticKey         `json:"primaryKey,omitempty"`
	ForeignKeys []NativeSemanticForeignKey `json:"foreignKeys"`
}
type NativeSemanticSchema struct {
	SchemaToken string                     `json:"schemaToken"`
	Source      NativeSemanticSource       `json:"source"`
	Collections []NativeSemanticCollection `json:"collections"`
}
type NativeSemanticScope struct {
	SpaceID     string                  `json:"spaceID"`
	ProjectID   string                  `json:"projectId"`
	Environment string                  `json:"environment"`
	SourceID    string                  `json:"sourceId"`
	Evidence    ShippingEvidenceRequest `json:"evidence"`
}
type NativeSemanticSelection struct {
	SchemaToken string `json:"schemaToken"`
	Collection  string `json:"collection"`
	RowToken    string `json:"rowToken"`
	Column      string `json:"column"`
}
type NativeSemanticBrowseRequest struct {
	NativeSemanticScope
	SchemaToken string `json:"schemaToken"`
	Collection  string `json:"collection"`
}
type NativeSemanticRow struct {
	RowToken string                   `json:"rowToken"`
	Cells    []apicontract.TypedValue `json:"cells"`
}
type NativeSemanticRows struct {
	SchemaToken string                 `json:"schemaToken"`
	Collection  string                 `json:"collection"`
	Columns     []NativeSemanticColumn `json:"columns"`
	Rows        []NativeSemanticRow    `json:"rows"`
	Truncated   bool                   `json:"truncated"`
}
type NativeSemanticSelectionRequest struct {
	NativeSemanticScope
	Selection NativeSemanticSelection `json:"selection"`
}
type NativeSemanticResolution struct {
	Column     string                 `json:"column"`
	Value      apicontract.TypedValue `json:"value"`
	Entity     string                 `json:"entity,omitempty"`
	Field      string                 `json:"field,omitempty"`
	Provenance semantic.Provenance    `json:"provenance,omitempty"`
	Rule       string                 `json:"rule,omitempty"`
}
type NativeSemanticLookup struct {
	SourceID   string              `json:"sourceId"`
	Collection string              `json:"collection"`
	Column     string              `json:"column"`
	Kind       semantic.LookupKind `json:"kind"`
	Via        string              `json:"via"`
}
type NativeSemanticRelated struct {
	Selection   NativeSemanticSelection `json:"selection"`
	Lookups     []NativeSemanticLookup  `json:"lookups"`
	Unsupported []string                `json:"unsupported"`
}
type NativeSemanticRelatedReadRequest struct {
	NativeSemanticSelectionRequest
	Lookup NativeSemanticLookup `json:"lookup"`
}
type NativeSemanticMappingRequest struct {
	NativeSemanticSelectionRequest
	OperationID string `json:"operationId"`
	EntityID    string `json:"entityId"`
	FieldID     string `json:"fieldId"`
	IfMatch     string `json:"ifMatch"`
}

// Query Ready describes admitted parameter binding, never a predicted
// execution or passing outcome. Unsupported proof stays false.
type NativeSemanticSuggestion struct {
	ID                string                                 `json:"id"`
	Revision          string                                 `json:"revision"`
	Ready             bool                                   `json:"ready"`
	Bindings          map[string]apicontract.TypedValueOrSet `json:"bindings"`
	MissingInputs     []string                               `json:"missingInputs"`
	UnsupportedReason string                                 `json:"unsupportedReason,omitempty"`
}

// NativeSemanticCheckSuggestion proves binding applicability only. Neither
// Ready nor preflight grants execution/source access or predicts an outcome.
// Revision is the actual saved Check version as a canonical decimal string.
// DefinitionDigest identifies the full canonical admitted executable closure.
type NativeSemanticCheckSuggestion struct {
	Title            string                          `json:"title"`
	ID               string                          `json:"id"`
	Revision         string                          `json:"revision"`
	DefinitionDigest string                          `json:"definitionDigest"`
	Ready            bool                            `json:"ready"`
	Bindings         map[string]detective.InputValue `json:"bindings"`
	Preflight        detective.BindingPreflight      `json:"preflight"`
}

type NativeSemanticApplicable struct {
	Queries []NativeSemanticSuggestion      `json:"queries"`
	Checks  []NativeSemanticCheckSuggestion `json:"checks"`
}
