package infrastructureroots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/detective"
	firebase "github.com/sneat-co/sneat-go-core/firestorepolicy"
)

const Project = "sneat-eur3-1"
const Database = "(default)"
const leaseDuration = 5 * time.Minute
const maxPending = 128
const maxSourceBytes = 32768
const maxPendingBytes = 131072

var ErrFenced = errors.New("infrastructure monitor lease superseded")
var ErrOutboxFull = errors.New("infrastructure monitor outbox full")
var ErrInvalidState = errors.New("infrastructure monitor counter invalid or exhausted")

// Options are operator-only dependencies. ListRoots must enumerate all roots
// or fail, including partial batches. It must never read collection documents.
// CatalogArtifact is the exact operator-pinned private project Check JSON.
// RegistryDigest and CatalogDigest are SHA256 hex; CatalogRevision is its Git SHA.
// Runtime uses these bytes directly; it never retrieves Git credentials.
type Options struct {
	DB                dal.DB
	RegistryDigest    string
	CatalogArtifact   []byte
	CatalogDigest     string
	CatalogRevision   string
	AuthorizeDelivery func(context.Context) error
	ListRoots         func(context.Context, string, string) ([]string, error)
	SendAlert         func(context.Context, Alert) error
	Now               func() time.Time
}
type Monitor struct {
	o        Options
	registry firebase.RootRegistry
	digest   string
	check    detective.Check
}

// Alert has metadata only. Delivery is at least once; crash after send may resend.
type Alert struct {
	ID              string
	Kind            string
	At              time.Time
	Project         string
	Database        string
	RegistryDigest  string
	CatalogDigest   string
	CatalogRevision string
	Unexpected      []string
}
type State struct {
	SuccessRegistryDigest  string
	SuccessCatalogDigest   string
	SuccessCatalogRevision string
	RegistryDigest         string
	CatalogDigest          string
	CatalogRevision        string
	Fence                  int64 // Firestore stores signed integers only.
	LeaseUntil             time.Time
	NextRun                time.Time
	LastAttempt            time.Time
	LastSuccess            time.Time
	Status                 string
	Signature              string
	Stale                  bool
	FreshnessSignature     string
	Sequence               int64
	Pending                []Alert
	DeliveryFence          int64
	DeliveryLeaseUntil     time.Time
}
type Evidence struct {
	At              time.Time
	Project         string
	Database        string
	RegistryDigest  string
	CatalogDigest   string
	CatalogRevision string
	Status          string
	Unexpected      []string
	Legacy          []string
	Run             *detective.CheckRun
}

func New(o Options) (*Monitor, error) {
	if o.ListRoots == nil {
		return nil, errors.New("missing root lister")
	}
	return NewObserver(o)
}

// NewObserver constructs a freshness/delivery worker without a root lister.
func NewObserver(o Options) (*Monitor, error) {
	r, digest, err := firebase.DefaultRootRegistry()
	return newObserver(o, r, digest, err)
}
func newObserver(o Options, r firebase.RootRegistry, digest string, err error) (*Monitor, error) {
	if err != nil {
		return nil, err
	}
	if o.DB == nil || o.AuthorizeDelivery == nil || o.SendAlert == nil || o.RegistryDigest != digest || r.Project != Project || r.Database != Database {
		return nil, errors.New("invalid operator root monitor configuration")
	}
	if len(o.CatalogArtifact) > 65536 {
		return nil, errors.New("root check artifact too large")
	}
	var check detective.Check
	dec := jsontext.NewDecoder(bytes.NewReader(o.CatalogArtifact))
	if err := json.UnmarshalDecode(dec, &check, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, errors.New("trailing root check artifact")
	}
	expected, _ := (catalogReader{}).defaultCheck()
	sum := sha256.Sum256(o.CatalogArtifact)
	if !reflect.DeepEqual(check, expected) || o.CatalogDigest != hex.EncodeToString(sum[:]) || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(o.CatalogRevision) {
		return nil, errors.New("invalid pinned root check artifact")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Monitor{o: o, registry: r, digest: digest, check: check}, nil
}
func rootKey() *record.Key { return record.NewKeyWithID("ext", "datatug") }
func stateKey() *record.Key {
	return record.NewKeyWithParentAndID(rootKey(), "infrastructureWatchState", "firestore-roots")
}
func readState(ctx context.Context, tx dal.ReadTransaction) (State, error) {
	var s State
	err := tx.Get(ctx, record.NewRecordWithData(stateKey(), &s))
	if record.IsNotFound(err) {
		err = nil
	}
	if err == nil && (s.Fence < 0 || s.Sequence < 0 || s.DeliveryFence < 0) {
		err = ErrInvalidState
	}
	return s, err
}

// Increment only after checking the persisted range: zero remains the local
// sentinel for no lease, and a fence/event ID is never reused through wraparound.
func advanceCounter(counter *int64) error {
	if *counter == math.MaxInt64 {
		return ErrInvalidState
	}
	*counter += 1
	return nil
}

func saveState(ctx context.Context, tx dal.ReadwriteTransaction, s *State) error {
	return tx.Set(ctx, record.NewRecordWithData(stateKey(), s))
}
func hash(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (m *Monitor) enqueue(s *State, kind string, at time.Time, names []string) error {
	if len(s.Pending) >= maxPending {
		return ErrOutboxFull
	}
	if err := advanceCounter(&s.Sequence); err != nil {
		return err
	}
	pending := append(append([]Alert(nil), s.Pending...), Alert{ID: fmt.Sprintf("roots-alert-%d", s.Sequence), Kind: kind, At: at, Project: Project, Database: Database, RegistryDigest: m.digest, CatalogDigest: m.o.CatalogDigest, CatalogRevision: m.o.CatalogRevision, Unexpected: append([]string(nil), names...)})
	encoded, _ := json.Marshal(pending)
	if len(encoded) > maxPendingBytes {
		s.Sequence--
		return ErrOutboxFull
	}
	s.Pending = pending
	return nil
}

// RunDue saves fenced metadata evidence and durable transition alerts. Source
// failure retries in 15 minutes and preserves LastSuccess; success is daily.
func (m *Monitor) RunDue(ctx context.Context) (bool, error) {
	if m.o.ListRoots == nil {
		return false, errors.New("observer cannot enumerate roots")
	}
	now := m.o.Now().UTC()
	var fence int64
	err := m.o.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		fence = 0
		s, err := readState(ctx, tx)
		if err != nil {
			return err
		}
		samePin := s.RegistryDigest == m.digest && s.CatalogDigest == m.o.CatalogDigest && s.CatalogRevision == m.o.CatalogRevision
		if (samePin && now.Before(s.NextRun)) || now.Before(s.LeaseUntil) {
			return nil
		}
		if len(s.Pending) >= maxPending {
			return ErrOutboxFull
		}
		if err := advanceCounter(&s.Fence); err != nil {
			return err
		}
		fence = s.Fence
		s.LeaseUntil = now.Add(leaseDuration)
		s.LastAttempt = now
		return saveState(ctx, tx, &s)
	})
	if err != nil || fence == 0 {
		return false, err
	}
	workCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	names, sourceErr := m.o.ListRoots(workCtx, Project, Database)
	encodedNames, _ := json.Marshal(names)
	if len(names) > 1000 || len(encodedNames) > maxSourceBytes {
		sourceErr = errors.New("root enumeration exceeds limit")
	}
	for _, name := range names {
		if len(name) == 0 || len(name) > 1500 || !utf8.ValidString(name) || strings.Contains(name, "/") {
			sourceErr = errors.New("invalid root metadata")
			break
		}
	}
	evidence := Evidence{At: now, Project: Project, Database: Database, RegistryDigest: m.digest, CatalogDigest: m.o.CatalogDigest, CatalogRevision: m.o.CatalogRevision, Status: "source-failure"}
	if sourceErr == nil {
		comparison := m.registry.CompareRoots(names)
		// Historical observation names are not approved roots. Include them in
		// the check so recreating a retired operational collection also alerts.
		evidence.Legacy = comparison.Legacy
		evidence.Unexpected = append(append([]string{}, comparison.Unexpected...), comparison.Legacy...)
		sort.Strings(evidence.Unexpected)
		run, e := evaluate(workCtx, m.check, fmt.Sprintf("roots-%d", fence), evidence.Unexpected)
		if e != nil {
			sourceErr = e
		} else {
			evidence.Run = &run
			evidence.Status = "healthy"
			if run.ExecutionStatus != "completed" || run.Outcome != "pass" {
				evidence.Status = "unexpected-roots"
			}
		}
	}
	err = m.o.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		s, err := readState(ctx, tx)
		if err != nil {
			return err
		}
		if s.Fence != fence || !m.o.Now().Before(s.LeaseUntil) {
			return ErrFenced
		}
		signature := evidence.Status + ":" + hash([]any{evidence.Unexpected, m.digest, m.o.CatalogDigest, m.o.CatalogRevision})
		if signature != s.Signature && (evidence.Status != "healthy" || s.Signature != "") {
			if err := m.enqueue(&s, evidence.Status, now, evidence.Unexpected); err != nil {
				return err
			}
		}
		s.RegistryDigest, s.CatalogDigest, s.CatalogRevision = m.digest, m.o.CatalogDigest, m.o.CatalogRevision
		s.Status, s.Signature = evidence.Status, signature
		s.LeaseUntil = time.Time{}
		s.NextRun = now.Add(24 * time.Hour)
		if sourceErr == nil {
			s.LastSuccess = now
			s.SuccessRegistryDigest = m.digest
			s.SuccessCatalogDigest = m.o.CatalogDigest
			s.SuccessCatalogRevision = m.o.CatalogRevision
		} else {
			s.NextRun = now.Add(15 * time.Minute)
		}
		key := record.NewKeyWithParentAndID(rootKey(), "infrastructureEvidence", fmt.Sprintf("roots-%d", fence))
		if err := tx.Set(ctx, record.NewRecordWithData(key, &evidence)); err != nil {
			return err
		}
		return saveState(ctx, tx, &s)
	})
	if err != nil {
		return true, err
	}
	return true, sourceErr
}

// CheckFreshness must run independently. Missing or 30h-old successful scans
// are stale even if the source is still being attempted. It never enumerates.
func (m *Monitor) CheckFreshness(ctx context.Context) error {
	now := m.o.Now().UTC()
	return m.o.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		s, err := readState(ctx, tx)
		if err != nil {
			return err
		}
		registryDigest, catalogDigest, catalogRevision := s.SuccessRegistryDigest, s.SuccessCatalogDigest, s.SuccessCatalogRevision
		// Older state can be migrated only when its last attempt was successful.
		if registryDigest == "" && (s.Status == "healthy" || s.Status == "unexpected-roots") {
			registryDigest, catalogDigest, catalogRevision = s.RegistryDigest, s.CatalogDigest, s.CatalogRevision
		}
		samePins := registryDigest == m.digest && catalogDigest == m.o.CatalogDigest && catalogRevision == m.o.CatalogRevision
		stale := s.LastSuccess.IsZero() || !now.Before(s.LastSuccess.Add(30*time.Hour)) || !samePins
		kind := "freshness-recovered"
		if stale {
			kind = "stale"
		}
		if !s.LastSuccess.IsZero() && !samePins {
			kind = "config-mismatch"
		}
		signature := hash([]string{kind, m.digest, m.o.CatalogDigest, m.o.CatalogRevision, registryDigest, catalogDigest, catalogRevision})
		if signature == s.FreshnessSignature || s.FreshnessSignature == "" && !stale && !s.Stale {
			return nil
		}

		if err = m.enqueue(&s, kind, now, nil); err != nil {
			return err
		}
		s.Stale = stale
		s.FreshnessSignature = signature
		return saveState(ctx, tx, &s)
	})
}

// DeliverPending sends at most one oldest event and durably acknowledges it.
// Fencing prevents concurrent normal delivery. Crashes can cause duplicates.
func (m *Monitor) DeliverPending(ctx context.Context) (bool, error) {
	now := m.o.Now().UTC()
	var alert Alert
	var fence int64
	err := m.o.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		fence = 0
		s, err := readState(ctx, tx)
		if err != nil {
			return err
		}
		if len(s.Pending) == 0 || now.Before(s.DeliveryLeaseUntil) {
			return nil
		}
		if err := advanceCounter(&s.DeliveryFence); err != nil {
			return err
		}
		fence = s.DeliveryFence
		s.DeliveryLeaseUntil = now.Add(leaseDuration)
		alert = s.Pending[0]
		return saveState(ctx, tx, &s)
	})
	if err != nil || fence == 0 {
		return false, err
	}
	sendCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	sendErr := m.o.AuthorizeDelivery(sendCtx)
	if sendErr == nil {
		sendErr = m.o.SendAlert(sendCtx, alert)
	}
	err = m.o.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		s, err := readState(ctx, tx)
		if err != nil {
			return err
		}
		if s.DeliveryFence != fence || !m.o.Now().Before(s.DeliveryLeaseUntil) {
			return ErrFenced
		}
		if sendErr == nil {
			s.Pending = s.Pending[1:]
		}
		s.DeliveryLeaseUntil = time.Time{}
		return saveState(ctx, tx, &s)
	})
	if err != nil {
		return true, err
	}
	return true, sendErr
}
