// Package quicksearch4datatug implements consent-controlled project metadata search.
package quicksearch4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const ConsentVersion = "project-quick-search/1"
const MaxDocuments = 1000

var (
	ErrInvalid         = errors.New("invalid_request")
	ErrDenied          = errors.New("project_denied")
	ErrUnavailable     = errors.New("search_unavailable")
	ErrConflict        = errors.New("operation_in_progress")
	ErrCapacity        = errors.New("index_capacity_reached")
	ErrConsent         = errors.New("consent_required")
	ErrProvider        = errors.New("provider_unavailable")
	ErrProviderUnknown = errors.New("provider_completion_unknown")
	// ErrReindexRequired: the active generation predates provider-side search.
	// ErrRateLimited: per-instance abuse limits were exceeded before any upstream call.
	ErrRateLimited     = errors.New("quick_search_rate_limited")
	ErrReindexRequired = errors.New("quick_search_reindex_required")
	// ErrUnsupportedStorage: provider-backed search does not serve hosted projects yet.
	ErrUnsupportedStorage = errors.New("quick_search_unsupported_storage")
)

// SearchSchemaVersion is the collection schema that supports provider-side matching.
// An absent persisted version means version 1 (export-based, no longer served).
const SearchSchemaVersion = 2

type Scope struct {
	Audience     string `json:"audience,omitempty"`
	Storage      string `json:"storage"`
	SpaceID      string `json:"spaceID,omitempty"`
	Project      string `json:"project"`
	Branch       string `json:"branch,omitempty"`
	RepositoryID int64  `json:"repositoryId,omitempty"`
}

func (s Scope) Key() string {
	b, _ := json.Marshal(s)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type Reference struct {
	EnvironmentID string `json:"environmentId,omitempty"`
	SourceID      string `json:"sourceId,omitempty"`
	DBModelID     string `json:"dbModelId,omitempty"`
	Schema        string `json:"schema,omitempty"`
	Table         string `json:"table,omitempty"`
	Column        string `json:"column,omitempty"`
	ObjectID      string `json:"objectId,omitempty"`
	Folder        string `json:"folder,omitempty"`
}
type Document struct {
	Kind          string    `json:"kind"`
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	QualifiedName string    `json:"qualifiedName,omitempty"`
	SourceName    string    `json:"sourceName,omitempty"`
	ParentID      string    `json:"parentId,omitempty"`
	ParentName    string    `json:"parentName,omitempty"`
	Tags          []string  `json:"tags"`
	Reference     Reference `json:"reference"`
}
type Coverage struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Count  int    `json:"count"`
	Error  string `json:"error,omitempty"`
}
type Snapshot struct {
	Consent        bool       `json:"consent"`
	ConsentVersion string     `json:"consentVersion"`
	Documents      []Document `json:"documents"`
	SourceCoverage []Coverage `json:"sourceCoverage"`
}
type Query struct {
	Q     string   `json:"q"`
	Kinds []string `json:"kinds,omitempty"`
	Tags  []string `json:"tags,omitempty"`
}
type Results struct {
	Items     []Document `json:"items"`
	ItemCount int        `json:"itemCount"`
	Tags      []string   `json:"tags"`
}
type Status struct {
	SupportsMetadataPreview bool       `json:"supportsMetadataPreview,omitempty"`
	State                   string     `json:"state"`
	CanManage               bool       `json:"canManage"`
	Eligible                bool       `json:"eligible"`
	Audience                string     `json:"audience"`
	Provider                string     `json:"provider"`
	ConsentVersion          string     `json:"consentVersion,omitempty"`
	LastIndexedAt           *time.Time `json:"lastIndexedAt,omitempty"`
	DocumentCount           int        `json:"documentCount"`
	Error                   string     `json:"error,omitempty"`
	SourceCoverage          []Coverage `json:"sourceCoverage"`
	Revision                uint64     `json:"revision"`
	SchemaVersion           int        `json:"schemaVersion,omitempty"`
	// CountsUnavailable explains why documentCount and coverage counts are omitted
	// ("not_eligible", "unsupported_storage"); zero is never reported as truth.
	CountsUnavailable string `json:"countsUnavailable,omitempty"`
	// Warning is "default_branch_changed" for a manager when no consented scope covers the
	// repository's current default branch.
	Warning string `json:"warning,omitempty"`
}

// MarshalJSON omits every count when CountsUnavailable is set.
func (s Status) MarshalJSON() ([]byte, error) {
	type plain Status
	if s.CountsUnavailable == "" {
		return json.Marshal(plain(s))
	}
	type coverage struct {
		Kind   string `json:"kind"`
		Status string `json:"status"`
		Error  string `json:"error,omitempty"`
	}
	covered := make([]coverage, len(s.SourceCoverage))
	for i, c := range s.SourceCoverage {
		covered[i] = coverage{Kind: c.Kind, Status: c.Status, Error: c.Error}
	}
	p := plain(s)
	return json.Marshal(struct {
		plain
		DocumentCount  *int       `json:"documentCount,omitempty"`
		SourceCoverage []coverage `json:"sourceCoverage"`
	}{plain: p, SourceCoverage: covered})
}

// Access is always server-derived, including the immutable canonical scope.
type Access struct {
	Scope                   Scope
	CanManage, Eligible     bool
	Audience                string
	GitHubOwner, GitHubName string
	// OwnerID is the immutable GitHub owner ID of a public repository (0 otherwise).
	OwnerID int64
	// DefaultBranch is the repository's current default branch when known.
	DefaultBranch string
	// RegisteredSpaceID and SharedProjectID bind a private GitHub scope to the
	// registration that authorized it; both are empty for public repositories.
	RegisteredSpaceID, SharedProjectID string
}
type Authority interface {
	Resolve(context.Context, string, Scope) (Access, error)
	Admit(context.Context, string, Access, Document) error
}
type State struct {
	CatalogueInitialized bool
	KnownScopes          []Scope
	CleanupEpoch         uint64
	CredentialGeneration string
	Scope                Scope
	Generation           uint64
	ConsentActor         string
	ConsentAt            time.Time
	ConsentVersion       string
	Phase                string
	Active               string
	ActiveGeneration     uint64
	Collections          []string
	CleanupOwners        map[string]string
	Lease                string
	LeaseUntil           time.Time
	LastIndexedAt        *time.Time
	Count                int
	Coverage             []Coverage
	Error                string
	// SchemaVersion is the provider collection schema of the active generation (absent = 1).
	SchemaVersion int `json:",omitempty"`
	// RegisteredSpaceID and SharedProjectID are the private registration persisted at publication.
	RegisteredSpaceID string `json:",omitempty"`
	SharedProjectID   string `json:",omitempty"`
	// OwnerID is the public repository owner ID observed at publication.
	OwnerID int64 `json:",omitempty"`
	// NameKeys lists the anonymous name-index entries written for this scope at publication.
	NameKeys []string `json:",omitempty"`
}

// Store serializes mutations durably across processes. A missing scope is a zero State.
type Store interface {
	Update(context.Context, string, func(*State) error) error
	Read(context.Context, string) (State, error)
}

// TransactionalStore atomically validates the repository catalogue and claims lifecycle state.
type TransactionalStore interface {
	UpdateMany(context.Context, []string, func(map[string]*State) error) error
}

// CleanupAuthority grants only deletion of retained metadata, independently of source read access.
type CleanupAuthority interface {
	ResolveCleanup(context.Context, string, Scope) (Scope, error)
}

type ProviderDocument struct {
	Document
	Partition  string `json:"partition"`
	Generation uint64 `json:"generation"`
	Key        string `json:"key"`
	// Score is the engine text-match score of a search hit; it is never stored.
	Score int64 `json:"-"`
}

// ProviderSearchRequest is engine-agnostic: Query is already folded, TagKeys are
// TagKey values (never raw tag text) and Generation selects the published documents.
// The adapter owns paging and must return the complete matched set.
type ProviderSearchRequest struct {
	Partition  string
	Query      string
	Generation uint64
	TagKeys    []string
}
type Provider interface {
	Replace(context.Context, string, []ProviderDocument) error
	// Search performs matching in the engine over a bounded collection.
	Search(context.Context, string, ProviderSearchRequest) ([]ProviderDocument, error)
	// Read exports the whole collection; maintenance and migration only, never on the search path.
	Read(context.Context, string) ([]ProviderDocument, error)
	Delete(context.Context, string) error
}

// TagKey is the filterable form of a tag: hex(sha256(Fold(tag))).
func TagKey(tag string) string {
	h := sha256.Sum256([]byte(Fold(tag)))
	return hex.EncodeToString(h[:])
}

func Fold(s string) string { return cases.Fold().String(norm.NFKC.String(strings.TrimSpace(s))) }
func validText(s string, max int, required bool) bool {
	if required && strings.TrimSpace(s) == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func validKind(k string) bool {
	switch k {
	case "table", "column", "view", "query", "dashboard", "check", "entity", "server", "environment", "tag":
		return true
	}
	return false
}
func (d Document) Validate() error {
	if !validKind(d.Kind) || !validText(d.ID, 256, true) || !validText(d.Name, 256, true) || len(d.Tags) > 32 {
		return ErrInvalid
	}
	for _, s := range []string{d.QualifiedName, d.SourceName, d.ParentID, d.ParentName, d.Reference.EnvironmentID, d.Reference.SourceID, d.Reference.DBModelID, d.Reference.Schema, d.Reference.Table, d.Reference.Column, d.Reference.ObjectID, d.Reference.Folder} {
		if !validText(s, 512, false) {
			return ErrInvalid
		}
	}
	for _, t := range d.Tags {
		if !validText(t, 128, true) {
			return ErrInvalid
		}
	}
	if d.Kind != "tag" && d.Reference.ObjectID == "" && d.Reference.DBModelID == "" && d.Reference.SourceID == "" && d.Reference.EnvironmentID == "" {
		return ErrInvalid
	}
	return nil
}
func (s Snapshot) Validate() error {
	if len(s.Documents) > MaxDocuments || len(s.SourceCoverage) == 0 || len(s.SourceCoverage) > 10 {
		return ErrInvalid
	}
	counts := map[string]int{}
	seenTags := map[string]bool{}
	seen := map[string]bool{}
	for _, d := range s.Documents {
		if d.Validate() != nil {
			return ErrInvalid
		}
		b, _ := json.Marshal(d.Reference)
		key := d.Kind + "\x00" + d.ID + "\x00" + string(b)
		if seen[key] {
			return ErrInvalid
		}
		seen[key] = true
		counts[d.Kind]++
		for _, tag := range d.Tags {
			seenTags[Fold(tag)] = true
		}
		if len(seenTags)+len(s.Documents) > MaxDocuments {
			return ErrInvalid
		}
	}
	covered := map[string]bool{}
	for _, c := range s.SourceCoverage {
		if !validKind(c.Kind) || covered[c.Kind] || (c.Status != "complete" && c.Status != "unavailable") || c.Count != counts[c.Kind] || (c.Error != "" && c.Error != "source_unavailable" && c.Error != "unsupported_source") || (c.Status == "unavailable" && c.Count != 0) || (c.Status == "complete" && c.Error != "") {
			return ErrInvalid
		}
		covered[c.Kind] = true
	}
	for k := range counts {
		if !covered[k] {
			return ErrInvalid
		}
	}
	b, _ := json.Marshal(s)
	if len(b) > 1<<20 {
		return ErrInvalid
	}
	return nil
}
