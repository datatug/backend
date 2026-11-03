package facade4datatug

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

// spaceSourceDispatch is the server-only, one-use execution fence handed from
// the Detective service to the actual native source dispatch (OVDB client.Do
// or Shipping SQLite QueryContext). It is never serialized from or to a client.
// It captures an immutable version of the trusted execution payload, mints one
// cryptorandom nonce and rejects a second invocation of the same closure.
type spaceSourceDispatch struct {
	service     *SharedProjectService
	capture     HostedSavedQueryExecution
	nonce       string
	commitment  string
	sourceCheck func(context.Context, dal.ReadwriteTransaction) error

	mu   sync.Mutex
	used bool
}

// sourceDispatchMarshalJSON/sourceDispatchUnmarshalJSON are the closed-payload
// serializer used by the capture and commitment. Production always keeps the
// real encoding/json defaults; tests that exercise the defensive post-marshal
// decode branch replace them and restore them with t.Cleanup.
var (
	sourceDispatchMarshalJSON   = json.Marshal
	sourceDispatchUnmarshalJSON = json.Unmarshal
)

// hostedSourceDispatchQualified marks the installed native adapters that
// actually invoke the dispatch hook at their source boundary. A managed
// execution through any other executor is refused before it is invoked.
type hostedSourceDispatchQualified interface {
	nativeSourceDispatchQualified()
}

func (*HostedOVDBExecutor) nativeSourceDispatchQualified()         {}
func (*HostedEmbeddedDemoExecutor) nativeSourceDispatchQualified() {}
func (*HostedDemoExecutor) nativeSourceDispatchQualified()         {}

func marshalSpaceSourceCommitment(request HostedSavedQueryExecution) (string, error) {
	payload := struct {
		Version     string
		ActorID     string
		SpaceID     string
		ProjectID   string
		QueryID     string
		Revision    string
		Environment string
		SourcePin   *m.ShippingSourcePin
		QueryJSON   []byte
		Inputs      map[string]apicontract.TypedValueOrSet
		Comparison  *m.ShippingComparisonAdmission
		Evidence    *m.ShippingEvidenceRequest
		Manifest    *m.ShippingAppliedManifest
	}{
		Version:     "datatug-source-dispatch/1",
		ActorID:     request.ActorID,
		SpaceID:     request.SpaceID,
		ProjectID:   request.ProjectID,
		QueryID:     request.QueryID,
		Revision:    request.Revision,
		Environment: request.Environment,
		SourcePin:   request.SourcePin,
		QueryJSON:   request.QueryJSON,
		Inputs:      request.Inputs,
		Comparison:  request.comparison,
		Evidence:    request.shippingEvidence,
		Manifest:    request.shippingManifest,
	}
	b, err := sourceDispatchMarshalJSON(payload)
	if err != nil {
		return "", err
	}
	return m.SpaceAccessIdentity("source-dispatch-capture", string(b)), nil
}

// cloneJSONValue gives one independent copy of a typed, possibly pointer-held
// payload. The native commitment includes these values, so the captured and
// outgoing request must never share mutable contents.
func cloneJSONValue[T any](value *T) (*T, error) {
	if value == nil {
		return nil, nil
	}
	data, err := sourceDispatchMarshalJSON(value)
	if err != nil {
		return nil, err
	}
	out := new(T)
	if err = sourceDispatchUnmarshalJSON(data, out); err != nil {
		return nil, err
	}
	return out, nil
}

func cloneTypedInputs(inputs map[string]apicontract.TypedValueOrSet) (map[string]apicontract.TypedValueOrSet, error) {
	if inputs == nil {
		return nil, nil
	}
	data, err := sourceDispatchMarshalJSON(inputs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]apicontract.TypedValueOrSet, len(inputs))
	if err = sourceDispatchUnmarshalJSON(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// cloneShippingEvidenceRequest is an explicit deep copy of the small, closed
// ShippingEvidenceRequest DTO: strings, one int64, a scope of strings and a
// binding slice. It preserves nil versus empty and never shares the slice.
func cloneShippingEvidenceRequest(request *m.ShippingEvidenceRequest) *m.ShippingEvidenceRequest {
	if request == nil {
		return nil
	}
	out := *request
	if request.Context.Bindings != nil {
		out.Context.Bindings = make([]m.ShippingEvidenceBinding, len(request.Context.Bindings))
		copy(out.Context.Bindings, request.Context.Bindings)
	}
	return &out
}

// cloneHostedSavedQueryExecution deep-copies every mutable payload, including
// the unexported comparison/evidence/manifest association and the single-use
// dispatch pointer (which is deliberately cleared).
func cloneHostedSavedQueryExecution(request HostedSavedQueryExecution) (HostedSavedQueryExecution, error) {
	out := request
	out.dispatch = nil
	if request.QueryJSON != nil {
		out.QueryJSON = append([]byte(nil), request.QueryJSON...)
	}
	inputs, err := cloneTypedInputs(request.Inputs)
	if err != nil {
		return HostedSavedQueryExecution{}, err
	}
	out.Inputs = inputs
	if request.SourcePin != nil {
		if out.SourcePin, err = cloneJSONValue(request.SourcePin); err != nil {
			return HostedSavedQueryExecution{}, err
		}
	}
	if request.comparison != nil {
		if out.comparison, err = cloneJSONValue(request.comparison); err != nil {
			return HostedSavedQueryExecution{}, err
		}
	}
	out.shippingEvidence = cloneShippingEvidenceRequest(request.shippingEvidence)
	if request.shippingManifest != nil {
		if out.shippingManifest, err = cloneJSONValue(request.shippingManifest); err != nil {
			return HostedSavedQueryExecution{}, err
		}
	}
	return out, nil
}

// newSpaceSourceDispatch deep-copies the mutable execution payload into an
// immutable capture AND a separate outgoing execution snapshot, binds the full
// trusted context (including the unexported comparison/evidence/manifest
// association) into one commitment and mints the single-use nonce.
func (s *DetectiveService) newSpaceSourceDispatch(request HostedSavedQueryExecution) (HostedSavedQueryExecution, *spaceSourceDispatch, error) {
	if s == nil || s.project == nil || s.project.db == nil {
		return request, nil, ErrDetectiveUnavailable
	}
	capture, err := cloneHostedSavedQueryExecution(request)
	if err != nil {
		return request, nil, ErrDetectiveUnavailable
	}
	commitment, err := marshalSpaceSourceCommitment(capture)
	if err != nil {
		return request, nil, ErrDetectiveUnavailable
	}
	outgoing, err := cloneHostedSavedQueryExecution(capture)
	if err != nil {
		return request, nil, ErrDetectiveUnavailable
	}
	nonce := make([]byte, 16)
	// crypto/rand.Read is specified to fill the buffer and return a nil error on
	// supported Go; an underlying entropy failure is fatal, not a returned error.
	_, _ = rand.Read(nonce)
	dispatch := &spaceSourceDispatch{service: s.project, capture: capture, nonce: hex.EncodeToString(nonce), commitment: commitment}
	outgoing.dispatch = dispatch
	return outgoing, dispatch, nil
}

// spaceAccessNativeSourceFingerprint is the versioned trusted source identity.
// It is derived only from current native facts and never from a browser field.
func spaceAccessNativeSourceFingerprint(parts ...string) string {
	return m.SpaceAccessIdentity(append([]string{"native-source/1"}, parts...)...)
}

func (d *spaceSourceDispatch) fence(ctx context.Context, actual HostedSavedQueryExecution, sourceID string, wirePayload []byte) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	if d.used {
		d.mu.Unlock()
		return ErrDetectiveConflict
	}
	d.used = true
	d.mu.Unlock()
	if d.service == nil || d.service.db == nil || d.service.now == nil || len(sourceID) != 64 || len(wirePayload) == 0 {
		return ErrDetectiveUnauthorized
	}
	// The native executor must hand back the exact request it is about to use.
	// A changed request gets no fresh ticket: it is compared to the immutable
	// capture before issue/consume, so a mutated QueryJSON/Inputs/association
	// cannot be laundered into a newly valid digest.
	actualCommitment, err := marshalSpaceSourceCommitment(actual)
	if err != nil || actualCommitment != d.commitment {
		return ErrDetectiveUnauthorized
	}
	payload := sha256.Sum256(wirePayload)
	digest := m.SpaceAccessIdentity(d.commitment, sourceID, hex.EncodeToString(payload[:]))
	op := m.SpaceAccessOperation{
		ActorID:       d.capture.ActorID,
		ProjectRef:    m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: d.capture.SpaceID, ProjectID: d.capture.ProjectID},
		SourceID:      sourceID,
		OperationID:   d.nonce,
		RequestDigest: digest,
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ticket, err := d.service.IssueSpaceAccessDispatchTicket(ctx, op)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = d.service.consumeSpaceAccessDispatchTicket(ctx, op, ticket, d.sourceCheck); err != nil {
		return err
	}
	return ctx.Err()
}

// requireManagedDispatchQualification refuses a managed project before an
// executor that cannot prove it invokes the actual source-bound hook. Private
// and unmanaged execution keeps its own independent guards.
func (s *DetectiveService) requireManagedDispatchQualification(ctx context.Context, request HostedSavedQueryExecution) error {
	if _, ok := s.execute.(hostedSourceDispatchQualified); ok {
		return nil
	}
	managed := false
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(request.SpaceID, request.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		managed = managedSpaceProject(p)
		return nil
	})
	if err != nil {
		return ErrDetectiveUnavailable
	}
	if managed {
		return ErrDetectiveUnauthorized
	}
	return nil
}
