package quicksearch4datatug

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Provider calls have a hard deadline, but a timeout does not prove completion.
// Lease expiry never permits deletion without an authoritative recovery barrier.
const operationTimeout = 30 * time.Second
const leaseDuration = 10 * time.Minute

// Bound failed cleanup resources before creating another provider collection.
const MaxTrackedCollections = 128

type Service struct {
	store     Store
	provider  Provider
	authority Authority
	now       func() time.Time
}

func NewService(store Store, provider Provider, authority Authority) (*Service, error) {
	if store == nil || provider == nil || authority == nil {
		return nil, ErrUnavailable
	}
	return &Service{store: store, provider: provider, authority: authority, now: time.Now}, nil
}
func (s *Service) resolveSource(ctx context.Context, actor string, scope Scope, manage, paid bool) (Access, error) {
	ctx = withActor(ctx, actor)
	a, e := s.authority.Resolve(ctx, actor, scope)
	if e != nil {
		return Access{}, e
	}
	if a.Scope.Project == "" || a.Audience != "public" && a.Audience != "private" || manage && (actor == "" || !a.CanManage) || paid && !a.Eligible {
		return Access{}, ErrDenied
	}
	a.Scope.Audience = a.Audience
	return a, nil
}
func (s *Service) resolve(ctx context.Context, actor string, scope Scope, manage, paid bool) (Access, error) {
	a, e := s.resolveSource(ctx, actor, scope, manage, paid)
	if e != nil {
		return Access{}, e
	}
	if a.Scope.Storage == "github.com" {
		gate, err := s.catalogue(ctx, a.Scope)
		if err != nil {
			return Access{}, ErrUnavailable
		}
		if gate.Phase == "deleting" {
			return Access{}, ErrConsent
		}
	}
	return a, nil
}
func (s *Service) Status(ctx context.Context, actor string, scope Scope) (Status, error) {
	result, e := s.currentStatus(ctx, actor, scope)
	if scope.Storage == "github.com" && actor != "" && (e != nil || result.State == "disabled") {
		cleanup, _, err := s.repositoryStatus(ctx, actor, scope)
		if err == nil && (e != nil || cleanup.State != "disabled") {
			cleanup.Warning = result.Warning
			return cleanup, nil
		}
	}
	if e == nil && actor != "" && result.Eligible {
		_, result.SupportsMetadataPreview = s.authority.(MetadataAuthority)
	}
	return result, e
}
func (s *Service) currentStatus(ctx context.Context, actor string, scope Scope) (Status, error) {
	if enabled, err := s.anonymousGate(ctx, actor, scope); err != nil {
		return Status{}, err
	} else if !enabled {
		return Status{State: "disabled", Provider: "Typesense", SourceCoverage: []Coverage{}}, nil
	}
	done := stage(ctx, "auth")
	a, e := s.resolveSource(ctx, actor, scope, false, false)
	done()
	if e != nil {
		return Status{}, e
	}
	// Status reads persisted state only: no provider read and no item admission.
	done = stage(ctx, "state")
	st, gate, e := s.readStateAndGate(ctx, a.Scope)
	done()
	if e != nil {
		return Status{}, e
	}
	if st.Active != "" && st.ConsentVersion == ConsentVersion && !st.bindingMatches(a) {
		return Status{}, ErrDenied
	}
	result := status(st, a)
	result.SchemaVersion = st.SchemaVersion
	result.SourceCoverage = append([]Coverage{}, st.Coverage...)
	if st.Active == "" || st.ConsentVersion != ConsentVersion {
		result.DocumentCount = 0
		for i := range result.SourceCoverage {
			result.SourceCoverage[i].Count = 0
		}
	}
	if a.CanManage && st.ConsentVersion != ConsentVersion && a.DefaultBranch != "" && len(gate.KnownScopes) > 0 {
		covered := false
		for _, known := range gate.KnownScopes {
			covered = covered || known.Branch == a.DefaultBranch
		}
		if !covered {
			result.Warning = "default_branch_changed"
		}
	}
	switch {
	case a.Scope.Storage == "firestore":
		result.Error = "unsupported_storage"
		result.CountsUnavailable = "unsupported_storage"
	case !a.Eligible:
		result.CountsUnavailable = "not_eligible"
	}
	if result.CountsUnavailable != "" {
		result.DocumentCount = 0
		for i := range result.SourceCoverage {
			result.SourceCoverage[i].Count = 0
		}
	}
	return result, nil
}

func status(st State, a Access) Status {
	phase := st.Phase
	if phase == "" {
		phase = "disabled"
	}
	return Status{State: phase, CanManage: a.CanManage, Eligible: a.Eligible, Audience: a.Audience, Provider: "Typesense", ConsentVersion: st.ConsentVersion, LastIndexedAt: st.LastIndexedAt, DocumentCount: st.Count, Error: st.Error, SourceCoverage: st.Coverage, Revision: st.Generation}
}
func token() string {
	var b [16]byte
	// crypto/rand.Read guarantees a full read or irrecoverably terminates.
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func (s *Service) Index(ctx context.Context, actor string, scope Scope, snapshot Snapshot, enable bool) (Status, error) {
	a, e := s.resolve(ctx, actor, scope, true, true)
	if e != nil {
		return Status{}, e
	}
	if a.Scope.Storage == "firestore" {
		return Status{}, ErrUnsupportedStorage
	}
	gate, err := s.catalogue(ctx, a.Scope)
	if err != nil {
		return Status{}, ErrUnavailable
	}
	epoch := gate.CleanupEpoch
	if snapshot.Validate() != nil {
		return Status{}, ErrInvalid
	}
	if enable && (!snapshot.Consent || snapshot.ConsentVersion != ConsentVersion) {
		return Status{}, ErrConsent
	}
	for _, admission := range s.admitDocuments(ctx, actor, a, snapshot.Documents) {
		if admission != nil {
			return Status{}, ErrDenied
		}
	}
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	key := a.Scope.Key()
	op := token()
	collection := ""
	var generation uint64
	e = s.claim(ctx, a.Scope, epoch, func(st *State) error {
		now := s.now().UTC()
		if len(st.Collections) >= MaxTrackedCollections {
			return ErrCapacity
		}
		if st.Lease != "" || st.Phase == "deleting" {
			return ErrConflict
		}
		if enable {
			if st.ConsentVersion != "" {
				return ErrConflict
			}
			st.ConsentActor = actor
			st.ConsentAt = now
			st.ConsentVersion = ConsentVersion
		} else if st.ConsentVersion != ConsentVersion {
			return ErrConsent
		}
		if !enable {
			for _, old := range st.Coverage {
				if old.Status != "complete" {
					continue
				}
				complete := false
				for _, next := range snapshot.SourceCoverage {
					if next.Kind == old.Kind && next.Status == "complete" {
						complete = true
					}
				}
				if !complete {
					return ErrInvalid
				}
			}
		}
		st.Scope = a.Scope
		st.Generation++
		generation = st.Generation
		collection = key + "_" + op
		st.Collections = append(st.Collections, collection)
		st.Lease = op
		st.CredentialGeneration = s.providerCredentialGeneration()
		st.LeaseUntil = now.Add(leaseDuration)
		st.Phase = "indexing"
		st.Error = ""
		return nil
	})
	if e != nil {
		return Status{}, e
	}
	docs := make([]ProviderDocument, len(snapshot.Documents))
	for i, d := range snapshot.Documents {
		tags := []string{}
		seenTags := map[string]bool{}
		for _, tag := range d.Tags {
			tag = strings.TrimSpace(tag)
			if !seenTags[tag] {
				tags = append(tags, tag)
				seenTags[tag] = true
			}
		}
		d.Tags = tags
		docs[i] = ProviderDocument{Document: d, Partition: key, Generation: generation, Key: metadataKey(d)}
	}
	callCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	callCtx = context.WithValue(callCtx, writerFenceKey{}, func() error {
		if err := s.checkCatalogue(callCtx, a.Scope, epoch); err != nil {
			return err
		}
		current, err := s.store.Read(callCtx, key)
		if err != nil || current.Lease != op || current.Generation != generation || current.ConsentVersion != ConsentVersion {
			return ErrConflict
		}
		return nil
	})
	if e = checkWriterFence(callCtx); e == nil {
		e = s.provider.Replace(callCtx, collection, docs)
	}
	cancel()
	if e == nil {
		var final Access
		final, e = s.resolve(ctx, actor, scope, true, true)
		if e == nil && (final.Scope.Key() != a.Scope.Key() || final.Audience != a.Audience || final.RegisteredSpaceID != a.RegisteredSpaceID || final.SharedProjectID != a.SharedProjectID || final.OwnerID != a.OwnerID) {
			e = ErrDenied
		}
	}
	var names, previousNames []string
	if a.Audience == "public" {
		names = nameKeysFor(scope, a.Scope, a.DefaultBranch)
	}
	// Publication is fenced by both consent generation and the durable writer identity.
	stale := false
	var obsolete []string
	publishErr := s.store.Update(context.WithoutCancel(ctx), key, func(st *State) error {
		if st.Lease != op {
			return ErrConflict
		}
		if errors.Is(e, ErrProviderUnknown) {
			st.Error = "writer_pending"
			if st.ConsentVersion != "" {
				st.Phase = "error"
			}
			return nil
		}
		st.Lease = ""
		st.LeaseUntil = time.Time{}
		if e != nil {
			st.Error = "index_failed"
			if st.ConsentVersion != "" {
				st.Phase = "error"
			}
			return nil
		}
		if st.Generation != generation || st.ConsentVersion != ConsentVersion {
			stale = true
			return nil
		}
		now := s.now().UTC()
		obsolete = nil
		if st.CleanupOwners == nil {
			st.CleanupOwners = map[string]string{}
		}
		for _, old := range st.Collections {
			if old != collection && st.CleanupOwners[old] == "" {
				st.CleanupOwners[old] = op
				obsolete = append(obsolete, old)
			}
		}
		st.Active = collection
		st.ActiveGeneration = generation
		st.LastIndexedAt = &now
		st.Count = len(docs)
		st.SchemaVersion = SearchSchemaVersion
		st.RegisteredSpaceID = a.RegisteredSpaceID
		st.SharedProjectID = a.SharedProjectID
		st.OwnerID = a.OwnerID
		previousNames, st.NameKeys = st.NameKeys, names
		st.Coverage = append([]Coverage(nil), snapshot.SourceCoverage...)
		st.Phase = "ready"
		return nil
	})
	if publishErr != nil || e != nil || stale { // Candidate remains durably tracked even if cleanup fails.
		// A timed out provider request may still complete. Keep its resource
		// and writer tracked until a provider fence or trusted barrier proves safety.
		if !errors.Is(e, ErrProviderUnknown) {
			cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), operationTimeout)
			_ = s.provider.Delete(cleanupCtx, collection)
			stop()
		}
		if e != nil {
			return Status{}, ErrProvider
		}
		if stale {
			return Status{}, ErrConflict
		}
		return Status{}, publishErr
	}
	// Aliases are recorded on the published state above and written only now, after the fenced
	// publication; cleanup always finds them through State.NameKeys.
	nameErr := s.syncNames(context.WithoutCancel(ctx), a.Scope, generation, names, previousNames)
	// Remove obsolete resources without ever touching a future generation.
	s.cleanupOld(context.WithoutCancel(ctx), key, op, obsolete)
	if nameErr != nil {
		return Status{}, nameErr
	}
	return s.Status(ctx, actor, scope)
}

// cleanupOld only consumes the immutable obsolete resource claims committed
// during this publication. It never discovers candidates from a later writer.
func (s *Service) cleanupOld(ctx context.Context, key, owner string, obsolete []string) {
	for _, collection := range obsolete {
		err := s.store.Update(ctx, key, func(st *State) error {
			if st.CleanupOwners[collection] != owner || st.Active == collection {
				return ErrConflict
			}
			return nil
		})
		if err != nil {
			continue
		}
		call, cancel := context.WithTimeout(ctx, operationTimeout)
		err = s.provider.Delete(call, collection)
		cancel()
		if err != nil {
			continue
		}
		_ = s.store.Update(ctx, key, func(st *State) error {
			if st.CleanupOwners[collection] != owner || st.Active == collection {
				return ErrConflict
			}
			st.Collections = remove(st.Collections, collection)
			delete(st.CleanupOwners, collection)
			return nil
		})
	}
}

func remove(values []string, value string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != value {
			out = append(out, v)
		}
	}
	return out
}
func (s *Service) Disable(ctx context.Context, actor string, scope Scope) (Status, error) {
	if scope.Storage == "github.com" {
		result, err := s.disableRepository(ctx, actor, scope)
		if err == nil && result.State == "disabled" {
			// Cleanup authority survives source loss. An optional current read
			// improves the response without making completed deletion depend on it.
			fresh, readErr := s.Status(ctx, actor, scope)
			if readErr == nil && (fresh.Eligible || fresh.State != "disabled") {
				return fresh, nil
			}
		}
		return result, err
	}
	a, e := s.resolve(ctx, actor, scope, true, false)
	if e != nil {
		return Status{}, e
	}
	if e = s.disableState(ctx, a.Scope); e != nil {
		return Status{}, e
	}
	return s.Status(ctx, actor, scope)
}
func (s *Service) disableState(ctx context.Context, scope Scope) error {
	var e error
	key := scope.Key()
	if e = s.clearNames(ctx, key); e != nil {
		return e
	}
	op := token()
	var collections []string
	e = s.store.Update(ctx, key, func(st *State) error {
		st.Generation++
		st.ConsentVersion = ""
		st.ConsentActor = ""
		st.ConsentAt = time.Time{}
		st.Active = ""
		st.Count = 0
		st.Coverage = nil
		st.NameKeys = nil
		st.Phase = "deleting"
		st.Error = ""
		if st.Lease != "" {
			st.Error = "writer_pending"
			return nil
		}
		st.Lease = op
		st.LeaseUntil = s.now().Add(leaseDuration)
		st.CredentialGeneration = s.providerCredentialGeneration()
		collections = append([]string{}, st.Collections...)
		return nil
	})
	if e != nil {
		return e
	}
	st, e := s.store.Read(ctx, key)
	if e != nil {
		return ErrUnavailable
	}
	if st.Lease != op {
		return nil
	}
	failed := false
	for _, c := range collections {
		call, cancel := context.WithTimeout(ctx, operationTimeout)
		err := s.provider.Delete(call, c)
		cancel()
		if err != nil {
			failed = true
			continue
		}
		if err = s.store.Update(context.WithoutCancel(ctx), key, func(st *State) error {
			if st.Lease != op {
				return ErrConflict
			}
			st.Collections = remove(st.Collections, c)
			delete(st.CleanupOwners, c)
			return nil
		}); err != nil {
			failed = true
		}
	}
	e = s.store.Update(context.WithoutCancel(ctx), key, func(st *State) error {
		if st.Lease != op {
			return ErrConflict
		}
		st.Lease = ""
		st.LeaseUntil = time.Time{}
		if failed || len(st.Collections) > 0 {
			st.Phase = "deleting"
			st.Error = "delete_failed"
		} else {
			st.Phase = "disabled"
			st.Error = ""
		}
		return nil
	})
	if e != nil {
		return e
	}
	return nil
}

func (s *Service) providerCredentialGeneration() string {
	if versioned, ok := s.provider.(interface{ CredentialGeneration() string }); ok {
		return versioned.CredentialGeneration()
	}
	return ""
}
