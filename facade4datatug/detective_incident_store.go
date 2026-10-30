package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

const hostedIncidentMaxEvents = 200
const hostedIncidentWatchPage = 100

var (
	hostedIncidentListPageSize     = 200
	hostedIncidentListMaxIncidents = 5000
)

type hostedIncidentScope struct {
	actor, space, project, environment string
}
type hostedIncidentScopeKey struct{}

func withHostedIncidentScope(ctx context.Context, actor, space, project, environment string) context.Context {
	return context.WithValue(ctx, hostedIncidentScopeKey{}, hostedIncidentScope{actor, space, project, environment})
}

// HostedIncidentStore is the Firestore Incidentius provider. Each operation
// requires a private scope inserted by the authenticated Detective facade and
// rechecks the current project grant inside its own transaction. A single
// storeID is safe because all records are under the Space/project namespace.
type HostedIncidentStore struct {
	project *SharedProjectService
	storeID string
	now     func() time.Time
	service *DetectiveService
}

var _ incidents.APIStore = (*HostedIncidentStore)(nil)

func NewHostedIncidentStore(project *SharedProjectService, storeID string) (*HostedIncidentStore, error) {
	if project == nil || sharedProjectPortAbsent(project.db) || project.now == nil || !detectiveID(storeID) {
		return nil, ErrDetectiveInvalid
	}
	return &HostedIncidentStore{project: project, storeID: storeID, now: project.now}, nil
}

func (s *HostedIncidentStore) scope(ctx context.Context) (hostedIncidentScope, error) {
	value, ok := ctx.Value(hostedIncidentScopeKey{}).(hostedIncidentScope)
	if !ok || s == nil || detectiveScope(value.actor, value.space, value.project) != nil || !detectiveID(value.environment) {
		return hostedIncidentScope{}, ErrDetectiveUnauthorized
	}
	return value, nil
}

func (s *HostedIncidentStore) authorize(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, write bool) error {
	service := s.service
	if service == nil {
		// A standalone store can read a separately proved demo project. Paid
		// environments remain unavailable until the owning facade binds them.
		service = &DetectiveService{project: s.project, now: s.now}
	}
	access, err := service.detectiveAccess(ctx, tx, scope.actor, scope.space, scope.project, write)
	if err != nil {
		if record.IsNotFound(err) {
			return ErrDetectiveUnauthorized
		}
		return err
	}
	for _, environment := range access.Environments {
		if environment == scope.environment {
			return nil
		}
	}
	return ErrDetectiveUnauthorized
}

func (s *HostedIncidentStore) projectRef(scope hostedIncidentScope) incidents.ProjectRef {
	return hostedIncidentProject(scope.space, scope.project, scope.environment)
}

func (s *HostedIncidentStore) scopedStoreID(scope hostedIncidentScope) string {
	return hostedIncidentStoreID(s.storeID, scope.space, scope.project)
}

type hostedIncidentCounter struct {
	Next uint64 `json:"next"`
}
type hostedIncidentMutationReceipt struct {
	Kind       string    `json:"kind"`
	MutationID string    `json:"mutationId"`
	Actor      string    `json:"actor"`
	Digest     string    `json:"digest"`
	IncidentID string    `json:"incidentId"`
	EventSeq   uint64    `json:"eventSeq"`
	At         time.Time `json:"at"`
}

func hostedIncidentReceiptID(mutationID string) string {
	h := sha256.Sum256([]byte("hosted-incident-receipt/1\x00" + mutationID))
	return hex.EncodeToString(h[:])
}
func hostedIncidentEventID(incidentID string, seq uint64) string {
	return fmt.Sprintf("%s-%012d", incidentID, seq)
}

func (s *HostedIncidentStore) mutationDigest(scope hostedIncidentScope, kind, mutationID string, payload any) string {
	binding, _ := detective.BindOperation(scope.project, scope.actor, "incident:"+kind, mutationID, struct {
		Space       string `json:"space"`
		Environment string `json:"environment"`
		Payload     any    `json:"payload"`
	}{scope.space, scope.environment, payload})
	return binding.PayloadDigest
}

func (s *HostedIncidentStore) readReceipt(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, mutationID string) (hostedIncidentMutationReceipt, bool, error) {
	var receipt hostedIncidentMutationReceipt
	err := readDetectiveTyped(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID(mutationID), &receipt)
	if errors.Is(err, detective.ErrNotFound) {
		return receipt, false, nil
	}
	return receipt, err == nil, err
}

func (s *HostedIncidentStore) writeReceipt(ctx context.Context, tx dal.ReadwriteTransaction, scope hostedIncidentScope, receipt hostedIncidentMutationReceipt) error {
	r, doc := models4datatug.NewDetectiveDocumentRecord(scope.space, scope.project, models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID(receipt.MutationID))
	return writeDetectiveDocument(ctx, tx, r, doc, scope.space, scope.project, models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID(receipt.MutationID), 1, receipt, receipt.At)
}

func (s *HostedIncidentStore) verifyReceipt(scope hostedIncidentScope, saved hostedIncidentMutationReceipt, kind, mutationID, digest string) error {
	if saved.Kind != kind || saved.MutationID != mutationID || saved.Actor != scope.actor || saved.IncidentID == "" || saved.EventSeq == 0 || saved.EventSeq > hostedIncidentMaxEvents {
		return incidents.ErrMutationConflict
	}
	savedCore := detective.OperationReceipt{ID: mutationID, Project: scope.project, Actor: saved.Actor, Action: "incident:" + kind, ResourceID: mutationID, ResourceVersion: int64(saved.EventSeq), PayloadDigest: saved.Digest, At: saved.At}
	current := detective.OperationBinding{Project: scope.project, Actor: scope.actor, Action: "incident:" + kind, ResourceID: mutationID, PayloadDigest: digest}
	if detective.CheckOperationReplay(savedCore, current) != nil {
		return incidents.ErrMutationConflict
	}
	return nil
}

func (s *HostedIncidentStore) readProjection(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, ref incidents.IncidentRef) (incidents.Incident, error) {
	var item incidents.Incident
	if ref.StoreID != s.scopedStoreID(scope) || ref.Validate() != nil {
		return item, ErrDetectiveUnauthorized
	}
	if err := readDetectiveTyped(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID, &item); err != nil {
		return item, err
	}
	if item.Ref != ref || !incidentBelongsToProject(item, s.projectRef(scope)) {
		return incidents.Incident{}, ErrDetectiveUnauthorized
	}
	return item, nil
}

func (s *HostedIncidentStore) readEvent(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, ref incidents.IncidentRef, seq uint64) (incidents.Event, error) {
	var event incidents.Event
	if err := readDetectiveTyped(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, seq), &event); err != nil {
		return event, err
	}
	if event.Incident != ref || event.Seq != seq || event.Validate() != nil {
		return incidents.Event{}, ErrDetectiveUnavailable
	}
	return event, nil
}

func (s *HostedIncidentStore) foldThrough(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, ref incidents.IncidentRef, seq uint64, at *time.Time) (incidents.Incident, error) {
	if seq == 0 || seq > hostedIncidentMaxEvents {
		return incidents.Incident{}, ErrDetectiveCapacity
	}
	events := make([]incidents.Event, 0, seq)
	for i := uint64(1); i <= seq; i++ {
		event, err := s.readEvent(ctx, tx, scope, ref, i)
		if err != nil {
			return incidents.Incident{}, err
		}
		events = append(events, event)
	}
	return incidents.Fold(events, at)
}

func (s *HostedIncidentStore) writeEventAndProjection(ctx context.Context, tx dal.ReadwriteTransaction, scope hostedIncidentScope, event incidents.Event, projection incidents.Incident, at time.Time) error {
	if projection.LastSeq == 0 || projection.LastSeq > hostedIncidentMaxEvents {
		return ErrDetectiveCapacity
	}
	p, pd, err := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentRecordsCollection, projection.Ref.IncidentID)
	if err != nil {
		return err
	}
	eventID := hostedIncidentEventID(event.Incident.IncidentID, event.Seq)
	e, ed := models4datatug.NewDetectiveDocumentRecord(scope.space, scope.project, models4datatug.DetectiveIncidentEventsCollection, eventID)
	if err := writeDetectiveDocument(ctx, tx, e, ed, scope.space, scope.project, models4datatug.DetectiveIncidentEventsCollection, eventID, 1, event, at); err != nil {
		return err
	}
	return writeDetectiveDocument(ctx, tx, p, pd, scope.space, scope.project, models4datatug.DetectiveIncidentRecordsCollection, projection.Ref.IncidentID, int64(projection.LastSeq), projection, at)
}

func (s *HostedIncidentStore) Create(ctx context.Context, mutation incidents.CreateMutation) (incidents.CreateResult, error) {
	var result incidents.CreateResult
	scope, err := s.scope(ctx)
	if err != nil {
		return result, err
	}
	if mutation.Validate() != nil || mutation.StoreID != s.scopedStoreID(scope) || mutation.Reporter.ID != scope.actor || mutation.PrimaryProject != s.projectRef(scope) || len(mutation.Projects) != 0 {
		return result, ErrDetectiveUnauthorized
	}
	digest := s.mutationDigest(scope, "create", mutation.MutationID, mutation)
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := s.authorize(txCtx, tx, scope, true); err != nil {
			return err
		}
		if prior, found, err := s.readReceipt(txCtx, tx, scope, mutation.MutationID); err != nil {
			return err
		} else if found {
			if err := s.verifyReceipt(scope, prior, "create", mutation.MutationID, digest); err != nil {
				return err
			}
			ref := incidents.IncidentRef{StoreID: s.scopedStoreID(scope), IncidentID: prior.IncidentID}
			result.Event, err = s.readEvent(txCtx, tx, scope, ref, prior.EventSeq)
			if err != nil {
				return err
			}
			result.Projection, err = s.foldThrough(txCtx, tx, scope, ref, prior.EventSeq, nil)
			result.Replayed = err == nil
			return err
		}
		if _, err = workLegacyAuthority(txCtx, tx, scope.space, scope.project, "incident", "new-incident"); err != nil {
			return err
		}
		counterRecord, counterDoc, err := readDetectiveDocument(txCtx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentCountersCollection, "counter")
		if err != nil {
			return err
		}
		counter := hostedIncidentCounter{Next: 1}
		if counterRecord.Exists() && json.Unmarshal(counterDoc.Payload, &counter) != nil {
			return ErrDetectiveUnavailable
		}
		if counter.Next == 0 || counter.Next > 5000 {
			return ErrDetectiveCapacity
		}
		ref := incidents.IncidentRef{StoreID: s.scopedStoreID(scope), IncidentID: "INC-" + strconv.FormatUint(counter.Next, 10)}
		counter.Next++
		at := s.now().UTC()
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: scope.actor, Storage: models4datatug.FirestoreStoreID, SpaceID: scope.space, Project: scope.project}, at)
		if err != nil {
			return err
		}
		payload, err := detectiveJSON(incidents.CreatedPayload{UID: mutation.UID, Title: mutation.Title, Description: mutation.Description, Projects: []incidents.ProjectRef{mutation.PrimaryProject}, Reporter: mutation.Reporter, CanonicalContext: mutation.CanonicalContext})
		if err != nil {
			return err
		}
		event := incidents.Event{ID: mutation.MutationID, Seq: 1, At: mutation.At.UTC(), VisibleAt: at, Incident: ref, Actor: mutation.Reporter, Type: incidents.EventIncidentCreated, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: payload}
		projection, _ := incidents.Fold([]incidents.Event{event}, nil)
		if err := s.writeEventAndProjection(txCtx, tx, scope, event, projection, at); err != nil {
			return err
		}
		if err := writeDetectiveDocument(txCtx, tx, counterRecord, counterDoc, scope.space, scope.project, models4datatug.DetectiveIncidentCountersCollection, "counter", int64(counter.Next), counter, at); err != nil {
			return err
		}
		if err := s.writeReceipt(txCtx, tx, scope, hostedIncidentMutationReceipt{Kind: "create", MutationID: mutation.MutationID, Actor: scope.actor, Digest: digest, IncidentID: ref.IncidentID, EventSeq: 1, At: at}); err != nil {
			return err
		}
		result = incidents.CreateResult{Event: event, Projection: projection}
		return persistReferences()
	})
	return result, err
}

func (s *HostedIncidentStore) Projection(ctx context.Context, ref incidents.IncidentRef, at *time.Time) (incidents.Incident, error) {
	var result incidents.Incident
	scope, err := s.scope(ctx)
	if err != nil {
		return result, err
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if err := s.authorize(txCtx, tx, scope, false); err != nil {
			return err
		}
		result, err = s.readProjection(txCtx, tx, scope, ref)
		if err != nil || at == nil {
			return err
		}
		result, err = s.foldThrough(txCtx, tx, scope, ref, result.LastSeq, at)
		return err
	})
	return result, err
}

func (s *HostedIncidentStore) Events(ctx context.Context, ref incidents.IncidentRef, afterSeq uint64) ([]incidents.Event, error) {
	scope, err := s.scope(ctx)
	if err != nil {
		return nil, err
	}
	var result []incidents.Event
	err = s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if err := s.authorize(txCtx, tx, scope, false); err != nil {
			return err
		}
		projection, err := s.readProjection(txCtx, tx, scope, ref)
		if err != nil {
			return err
		}
		if afterSeq > projection.LastSeq {
			return ErrDetectiveInvalid
		}
		if projection.LastSeq-afterSeq > hostedIncidentMaxEvents {
			return ErrDetectiveCapacity
		}
		for seq := afterSeq + 1; seq <= projection.LastSeq; seq++ {
			event, err := s.readEvent(txCtx, tx, scope, ref, seq)
			if err != nil {
				return err
			}
			result = append(result, event)
		}
		return nil
	})
	return result, err
}

func (s *HostedIncidentStore) List(ctx context.Context, query incidents.CandidateListQuery) ([]incidents.Incident, error) {
	scope, err := s.scope(ctx)
	if err != nil {
		return nil, err
	}
	project := s.projectRef(scope)
	if query.Validate() != nil || query.ProjectStoreID != project.StoreID || query.ProjectID != project.ProjectID || query.Environment != project.Environment {
		return nil, ErrDetectiveUnauthorized
	}
	var result []incidents.Incident
	err = s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		result = nil
		if err := s.authorize(txCtx, tx, scope, false); err != nil {
			return err
		}
		after := ""
		for count := 0; ; {
			pageCount := 0
			err := listDetectiveDocumentsWithID(txCtx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentRecordsCollection, after, hostedIncidentListPageSize, func(id string, raw []byte) error {
				pageCount++
				count++
				if count > hostedIncidentListMaxIncidents {
					return ErrDetectiveCapacity
				}
				var item incidents.Incident
				if json.Unmarshal(raw, &item) != nil || item.Validate() != nil || item.Ref.StoreID != s.scopedStoreID(scope) || item.Ref.IncidentID != id || len(item.Projects) != 1 || item.Projects[0].ValidateFactScope() != nil || item.Projects[0].StoreID != project.StoreID || item.Projects[0].ProjectID != project.ProjectID {
					return ErrDetectiveUnavailable
				}
				after = id
				if item.Projects[0].Environment != project.Environment {
					return nil
				}
				for _, status := range query.Statuses {
					if status == item.Status {
						result = append(result, item)
						return nil
					}
				}
				if len(query.Statuses) == 0 {
					result = append(result, item)
				}
				return nil
			})
			if err != nil {
				return err
			}
			if pageCount < hostedIncidentListPageSize {
				return nil
			}
		}
	})
	return result, err
}

type hostedIncidentCursor struct {
	Scope      string `json:"scope"`
	IncidentID string `json:"incidentId"`
	Seq        uint64 `json:"seq"`
}

func (s *HostedIncidentStore) cursorScope(scope hostedIncidentScope) string {
	h := sha256.Sum256([]byte(scope.space + "\x00" + scope.project + "\x00" + scope.environment))
	return hex.EncodeToString(h[:12])
}
func (s *HostedIncidentStore) Watch(ctx context.Context, query incidents.WatchQuery) (incidents.EventStream, error) {
	scope, err := s.scope(ctx)
	if err != nil {
		return nil, err
	}
	if query.Validate() != nil || query.Incident == nil || query.Incident.StoreID != s.scopedStoreID(scope) {
		return nil, ErrDetectiveInvalid
	}
	seq := uint64(0)
	if query.Since != "" {
		data, err := base64.RawURLEncoding.DecodeString(string(query.Since))
		var cursor hostedIncidentCursor
		if err != nil || len(data) > 256 || json.Unmarshal(data, &cursor) != nil || cursor.Scope != s.cursorScope(scope) || cursor.IncidentID != query.Incident.IncidentID {
			return nil, ErrDetectiveInvalid
		}
		seq = cursor.Seq
	}
	events, err := s.Events(ctx, *query.Incident, seq)
	if err != nil {
		return nil, err
	}
	if len(events) > hostedIncidentWatchPage {
		events = events[:hostedIncidentWatchPage]
	}
	return &hostedIncidentStream{events: events, scope: s.cursorScope(scope)}, nil
}

type hostedIncidentStream struct {
	events []incidents.Event
	scope  string
	index  int
	closed bool
}

func (s *hostedIncidentStream) Next(ctx context.Context) (incidents.StreamItem, error) {
	if s.closed || s.index >= len(s.events) {
		return incidents.StreamItem{}, io.EOF
	}
	if err := ctx.Err(); err != nil {
		return incidents.StreamItem{}, err
	}
	event := s.events[s.index]
	s.index++
	data, _ := json.Marshal(hostedIncidentCursor{Scope: s.scope, IncidentID: event.Incident.IncidentID, Seq: event.Seq})
	return incidents.StreamItem{Cursor: incidents.EventCursor(base64.RawURLEncoding.EncodeToString(data)), Event: event}, nil
}
func (s *hostedIncidentStream) Close() error { s.closed = true; s.events = nil; return nil }
