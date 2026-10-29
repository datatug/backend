package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"sort"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type hostedSessionNamespaceCandidate struct {
	parent                  *record.Key
	space, project, storage string
	documents               int
}

// Discover leaf rows, including orphans, before selecting repositories. A
// current project's reconstructed parent cannot prove reverse native targets.
// Healthy foreign namespaces are excluded only by owning typed descriptors;
// unknown/erased/ordinary/legacy histories remain unavailable, never guessed.
func (p *hostedProjectLifecycleInventory) unrelatedHostedSessionSources(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, budget *projectUsageReadBudget) (bool, error) {
	candidates := map[string]*hostedSessionNamespaceCandidate{}
	for _, collection := range sessioncontext.Collections() {
		rows, err := readHostedLifecycleGroup(ctx, tx, scope, collection, budget)
		if err != nil {
			return false, err
		}
		for _, row := range rows {
			parent := row.key.Parent()
			owned := false
			for at := parent; at != nil; at = at.Parent() {
				if at.Collection() == "ext" && at.ID == "datatug" {
					owned = true
					break
				}
			}
			if !owned {
				continue
			}
			if parent == nil || parent.Collection() != "sessionProjects" {
				return false, datatug.ErrProjectUsageIncomplete
			}
			id, ok := parent.ID.(string)
			extension := parent.Parent()
			if !ok || len(id) != 64 || !shippingHex(id) || extension == nil || extension.Collection() != "ext" || extension.ID != "datatug" {
				return false, datatug.ErrProjectUsageIncomplete
			}
			space := extension.Parent()
			if space == nil || space.Collection() != "spaces" || space.Parent() != nil {
				return false, datatug.ErrProjectUsageIncomplete
			}
			spaceID, ok := space.ID.(string)
			if !ok || m.ValidateSharedProjectIdentifier(spaceID) != nil {
				return false, datatug.ErrProjectUsageIncomplete
			}
			candidate := candidates[parent.String()]
			if candidate == nil {
				candidate = &hostedSessionNamespaceCandidate{parent: parent, space: spaceID}
				candidates[parent.String()] = candidate
			}
			candidate.documents++
			if collection != sessioncontext.Sessions {
				continue
			}
			payload, ok := row.raw["payload"].(string)
			var session sessioncontext.Session
			if !ok || strictAssetDecode([]byte(payload), &session) != nil || m.ValidateSharedProjectIdentifier(session.ProjectID) != nil || candidate.project != "" && candidate.project != session.ProjectID {
				return false, datatug.ErrProjectUsageIncomplete
			}
			candidate.project = session.ProjectID
			for _, storage := range []string{m.FirestoreStoreID, m.GithubStoreID} {
				sum := sha256.Sum256([]byte(storage + "\x00" + session.ProjectID))
				if hex.EncodeToString(sum[:]) == id {
					candidate.storage = storage
				}
			}
		}
	}
	names := make([]string, 0, len(candidates))
	for name := range candidates {
		names = append(names, name)
	}
	sort.Strings(names)
	known := true
	for _, name := range names {
		candidate := candidates[name]
		if candidate.project == "" || candidate.storage == "" {
			return false, datatug.ErrProjectUsageIncomplete
		}
		selected, err := SessionOperationScopeFor(p.mounted, candidate.storage, candidate.project, candidate.space, candidate.project)
		if err != nil {
			return false, err
		}
		repo, err := SessionNativeRepository(p.mounted, selected)
		if err != nil {
			return false, err
		}
		inventory, err := repo.RetainedInventoryInTransaction(ctx, tx, sessioncontext.RetainedInventoryLimits{MaxDocuments: candidate.documents, MaxBytes: 16 << 20})
		if err != nil {
			return false, err
		}
		if len(inventory.Documents) != candidate.documents {
			return false, datatug.ErrProjectUsageIncomplete
		}
		sources, err := sessioncontext.ProjectRetainedSessionSources(ctx, inventory)
		if err != nil {
			return false, err
		}
		// Bound descriptor amplification across all discovered repositories, not
		// independently for each repository's already bounded owning projector.
		output, err := json.Marshal(sources)
		if err != nil || len(output) > budget.Bytes {
			return false, datatug.ErrProjectUsageIncomplete
		}
		budget.Bytes -= len(output)
		known = foreignEmbeddedSessionSources(scope, inventory.Namespace, sources) && known
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return known, nil
}

// Scope and Subject are owning semantic source contracts. Exact immutable Demo
// subjects contain no project object references; ConceptID/ModelRef are never
// reinterpreted as project IDs. Native queries/checks/validators are scoped by
// the explicit dispatch target, independently of the operational namespace.
func foreignEmbeddedSessionSources(scope datatug.ProjectLifecycleScope, namespace sessioncontext.NativeNamespace, sources sessioncontext.RetainedSessionSources) bool {
	if namespace.SpaceID == scope.SpaceID && namespace.ProjectID == scope.Project || len(sources.Ordinary) != 0 {
		return false
	}
	scopesKnown := func(scopes []sessioncontext.Scope) bool {
		for _, source := range scopes {
			expected, _, err := EmbeddedDemoSessionScope(namespace.SpaceID, namespace.ProjectID, source.EnvironmentID)
			if err != nil || source != expected {
				return false
			}
		}
		return true
	}
	subjectsKnown := func(subjects []sessioncontext.RetainedScopedSubject) bool {
		for _, subject := range subjects {
			expectedScope, expectedSubject, err := EmbeddedDemoSessionScope(namespace.SpaceID, namespace.ProjectID, subject.Scope.EnvironmentID)
			if err != nil || subject.Scope != expectedScope || !reflect.DeepEqual(subject.Subject, expectedSubject) {
				return false
			}
		}
		return true
	}
	for _, binding := range sources.Contexts {
		if binding.WorkItemID != "" || binding.LegacySourceID != "" || binding.SourceDigest != "" || !scopesKnown(binding.Scopes) || !subjectsKnown(binding.Subjects) {
			return false
		}
	}
	for _, provenance := range sources.Provenance {
		if provenance.LegacySourceID != "" || provenance.SourceDigest != "" || !scopesKnown(provenance.Scopes) {
			return false
		}
	}
	templates := embeddedDemoQueries()
	for _, native := range sources.Native {
		target := native.Dispatch
		if target.NativeStoreID != m.FirestoreStoreID || target.NativeSpaceID != namespace.SpaceID || target.NativeProjectID != namespace.ProjectID || !scopesKnown([]sessioncontext.Scope{native.Scope}) || !subjectsKnown(native.Subjects) {
			return false
		}
		for _, pin := range native.Definition.Queries {
			var query datatug.QueryDefWithFolderPath
			if strictAssetDecode(pin.DefinitionJSON, &query) != nil {
				return false
			}
			query.CreatedAt = ""
			found := false
			for _, template := range templates {
				if template.FolderPath+"/"+template.ID == pin.QueryID && reflect.DeepEqual(query, template) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	return true
}

func hostedLifecycleSessionCollection(collection string) bool {
	return slices.Contains(sessioncontext.Collections(), collection)
}
