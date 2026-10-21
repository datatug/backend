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
			return cleanup, nil
		}
	}
	if e == nil && actor != "" && result.Eligible {
		_, result.SupportsMetadataPreview = s.authority.(MetadataAuthority)
	}
	return result, e
}
func (s *Service) currentStatus(ctx context.Context, actor string, scope Scope) (Status, error) {
	a, e := s.resolve(ctx, actor, scope, false, false)
	if e != nil {
		return Status{}, e
	}
	st, e := s.store.Read(ctx, a.Scope.Key())
	if e != nil {
		return Status{}, ErrUnavailable
	}
	result := status(st, a)
	result.DocumentCount = 0
	result.SourceCoverage = append([]Coverage{}, st.Coverage...)
	for i := range result.SourceCoverage {
		result.SourceCoverage[i].Count = 0
	}
	if st.Active != "" && st.ConsentVersion == ConsentVersion && a.Eligible {
		call, cancel := context.WithTimeout(ctx, operationTimeout)
		docs, err := s.provider.Read(call, st.Active)
		cancel()
		if err != nil || len(docs) > MaxDocuments || len(docs) != st.Count {
			result.Error = "status_counts_unavailable"
			return s.finishStatus(ctx, actor, scope, a, st, result)
		}
		counts := map[string]int{}
		seen := map[string]bool{}
		for _, doc := range docs {
			if doc.Partition != a.Scope.Key() || doc.Generation != st.ActiveGeneration || doc.Validate() != nil || doc.Key != metadataKey(doc.Document) || seen[doc.Key] {
				return Status{}, ErrProvider
			}
			seen[doc.Key] = true
		}
		documents := make([]Document, len(docs))
		for i, doc := range docs {
			documents[i] = doc.Document
		}
		outcomes := s.admitDocuments(ctx, actor, a, documents)
		if err := ctx.Err(); err != nil {
			return Status{}, err
		}
		for i, doc := range docs {
			if outcomes[i] == nil {
				result.DocumentCount++
				counts[doc.Kind]++
			}
		}
		for i := range result.SourceCoverage {
			result.SourceCoverage[i].Count = counts[result.SourceCoverage[i].Kind]
		}
	}
	return s.finishStatus(ctx, actor, scope, a, st, result)
}
func (s *Service) finishStatus(ctx context.Context, actor string, scope Scope, a Access, st State, result Status) (Status, error) {
	final, err := s.resolve(ctx, actor, scope, false, false)
	if err != nil || final.Scope.Key() != a.Scope.Key() || final.Audience != a.Audience {
		return Status{}, ErrDenied
	}
	result.Eligible = final.Eligible
	result.CanManage = final.CanManage
	if !final.Eligible {
		result.DocumentCount = 0
		for i := range result.SourceCoverage {
			result.SourceCoverage[i].Count = 0
		}
	}
	current, err := s.store.Read(ctx, a.Scope.Key())
	if err != nil || current.Generation != st.Generation || current.Active != st.Active || current.ConsentVersion != st.ConsentVersion {
		return Status{}, ErrConflict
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
	var epoch uint64
	if a.Scope.Storage == "github.com" {
		gate, err := s.catalogue(ctx, a.Scope)
		if err != nil {
			return Status{}, ErrUnavailable
		}
		epoch = gate.CleanupEpoch
	}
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
		if e == nil && (final.Scope.Key() != a.Scope.Key() || final.Audience != a.Audience) {
			e = ErrDenied
		}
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
	// Remove obsolete resources without ever touching a future generation.
	s.cleanupOld(context.WithoutCancel(ctx), key, op, obsolete)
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
