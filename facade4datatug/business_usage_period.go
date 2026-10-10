package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
)

const BusinessUsageCloseGrace = 48 * time.Hour

var ErrBusinessUsagePeriodUnavailable = errors.New("business usage period is unavailable")

// BusinessUsageCloseTerms is server-derived close authority. A request's
// capacity digest and pricing choices are not accepted unless this port
// independently resolves the same frozen terms from the caller's transaction.
type BusinessUsageCloseTerms struct {
	Capacity           contract4paymentus.UsageCapacityEvidence
	BaseEvent          contract4paymentus.UsageBaseEvent
	BillMonthlyOverage bool
	DiscountPercent    int
}

// BusinessUsageCloseTermsReader must verify all capacity and pricing inputs
// from the supplied transaction. It must not use a provider or open a nested
// transaction. The native implementation refuses any non-empty prepaid basis
// until DataTug's partial-window coverage policy is approved.
type BusinessUsageCloseTermsReader interface {
	ReadBusinessUsageCloseTerms(context.Context, dal.ReadTransaction, contract4paymentus.UsagePeriodSnapshot) (BusinessUsageCloseTerms, error)
}

// NativeBusinessUsageCloseTermsReader composes the existing native paid-lot
// reader with the immutable Business anchor and exact open usage period. Empty
// paid-capacity basis is the only supported close today; it does not choose an
// unapproved lot-window rule.
type NativeBusinessUsageCloseTermsReader struct {
	db            dal.DB
	mode          contract4paymentus.Mode
	initialStarts contract4paymentus.InitialServiceStartReader
	periods       contract4paymentus.UsagePeriodReader
}

func NewNativeBusinessUsageCloseTermsReader(mode contract4paymentus.Mode, db dal.DB, initialStarts contract4paymentus.InitialServiceStartReader, periods contract4paymentus.UsagePeriodReader) (*NativeBusinessUsageCloseTermsReader, error) {
	if !validBusinessUsageMode(mode) || sharedProjectPortAbsent(db) || sharedProjectPortAbsent(initialStarts) || sharedProjectPortAbsent(periods) {
		return nil, ErrBusinessUsagePeriodUnavailable
	}
	return &NativeBusinessUsageCloseTermsReader{db: db, mode: mode, initialStarts: initialStarts, periods: periods}, nil
}

func (r *NativeBusinessUsageCloseTermsReader) ReadBusinessUsageCloseTerms(ctx context.Context, tx dal.ReadTransaction, period contract4paymentus.UsagePeriodSnapshot) (BusinessUsageCloseTerms, error) {
	var zero BusinessUsageCloseTerms
	if r == nil || sharedProjectPortAbsent(r.db) || sharedProjectPortAbsent(r.initialStarts) || sharedProjectPortAbsent(r.periods) ||
		ctx == nil || sharedProjectPortAbsent(tx) || !validBusinessUsageSnapshot(period) || period.Ref.Scope.Mode != r.mode {
		return zero, ErrBusinessUsagePeriodUnavailable
	}
	scope := contract4paymentus.ServicePurchaseScope{
		Mode: r.mode, SpaceID: period.Ref.Scope.SpaceID, ServiceID: BusinessProjectServiceID,
	}
	initial, err := r.initialStarts.ReadInitialServiceStart(ctx, tx, scope)
	if err != nil || !validBusinessInitialServiceStart(initial, scope) || !usagePeriodMatchesOriginalStart(period, initial) {
		return zero, ErrBusinessUsagePeriodUnavailable
	}
	state, err := r.periods.ReadPeriod(ctx, tx, period.Ref)
	if err != nil || state.Snapshot != period || state.Closed {
		return zero, ErrBusinessUsagePeriodUnavailable
	}
	owner := contract4paymentus.CapacityOwner{
		Mode: r.mode, SpaceID: period.Ref.Scope.SpaceID,
		ProductID: BusinessProjectProductID, PayerID: period.Ref.Scope.SpaceID,
	}
	ledger, err := contract4paymentus.NewDalgoPaidCapacityLedger(r.db, businessUsageCapacityReadAuthority{
		mode: r.mode, initialStarts: r.initialStarts, periods: r.periods, period: period,
	})
	if err != nil {
		return zero, ErrBusinessUsagePeriodUnavailable
	}
	basis, err := ledger.ReadLotBasis(ctx, tx, owner)
	if err != nil {
		return zero, ErrBusinessUsagePeriodUnavailable
	}
	return businessUsageCloseTermsForBasis(r.mode, period, basis)
}

func businessUsageCloseTermsForBasis(mode contract4paymentus.Mode, period contract4paymentus.UsagePeriodSnapshot, basis contract4paymentus.CapacityBasis) (BusinessUsageCloseTerms, error) {
	var zero BusinessUsageCloseTerms
	wantOwner := contract4paymentus.CapacityOwner{
		Mode: mode, SpaceID: period.Ref.Scope.SpaceID,
		ProductID: BusinessProjectProductID, PayerID: period.Ref.Scope.SpaceID,
	}
	if !validBusinessUsageSnapshot(period) || period.Ref.Scope.Mode != mode || basis.Owner != wantOwner || basis.Revision != 0 || basis.Digest != "" || len(basis.Lots) != 0 {
		return zero, ErrBusinessUsagePeriodUnavailable
	}
	capacityDigest, err := emptyBusinessCapacityDigest(period, basis)
	if err != nil {
		return zero, ErrBusinessUsagePeriodUnavailable
	}
	return BusinessUsageCloseTerms{
		Capacity: contract4paymentus.UsageCapacityEvidence{
			Revision: "empty-" + strconv.FormatInt(basis.Revision, 10), Digest: capacityDigest, EffectivePrepaidUnits: 0,
		},
		// The base subscription is charged on its normal provider schedule. Usage
		// close bills only monthly overage; Paymentus derives the intro waiver from
		// the immutable period snapshot, and overage is never launch-discounted.
		BaseEvent: contract4paymentus.UsageBaseNone, BillMonthlyOverage: true, DiscountPercent: 0,
	}, nil
}

type businessUsageCapacityReadAuthority struct {
	mode          contract4paymentus.Mode
	initialStarts contract4paymentus.InitialServiceStartReader
	periods       contract4paymentus.UsagePeriodReader
	period        contract4paymentus.UsagePeriodSnapshot
}

func (a businessUsageCapacityReadAuthority) VerifyCapacityAction(ctx context.Context, tx dal.ReadTransaction, operation contract4paymentus.CapacityOperation) error {
	if operation.Action != contract4paymentus.CapacityRead || ctx == nil || sharedProjectPortAbsent(tx) ||
		sharedProjectPortAbsent(a.initialStarts) || sharedProjectPortAbsent(a.periods) || !validBusinessUsageSnapshot(a.period) || a.period.Ref.Scope.Mode != a.mode || operation.Owner != (contract4paymentus.CapacityOwner{
		Mode: a.mode, SpaceID: a.period.Ref.Scope.SpaceID,
		ProductID: BusinessProjectProductID, PayerID: a.period.Ref.Scope.SpaceID,
	}) {
		return contract4paymentus.ErrCapacityAuthority
	}
	scope := contract4paymentus.ServicePurchaseScope{
		Mode: a.mode, SpaceID: a.period.Ref.Scope.SpaceID, ServiceID: BusinessProjectServiceID,
	}
	initial, err := a.initialStarts.ReadInitialServiceStart(ctx, tx, scope)
	if err != nil || !validBusinessInitialServiceStart(initial, scope) || !usagePeriodMatchesOriginalStart(a.period, initial) {
		return contract4paymentus.ErrCapacityAuthority
	}
	state, err := a.periods.ReadPeriod(ctx, tx, a.period.Ref)
	if err != nil || state.Snapshot != a.period || state.Closed {
		return contract4paymentus.ErrCapacityAuthority
	}
	return nil
}

func emptyBusinessCapacityDigest(period contract4paymentus.UsagePeriodSnapshot, basis contract4paymentus.CapacityBasis) (string, error) {
	payload := struct {
		Version  string
		Period   contract4paymentus.UsagePeriodRef
		Owner    contract4paymentus.CapacityOwner
		Revision int64
		Digest   string
		Lots     int
	}{Version: "datatug-business-empty-paid-capacity/1", Period: period.Ref, Owner: basis.Owner, Revision: basis.Revision, Digest: basis.Digest, Lots: len(basis.Lots)}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

type BusinessUsagePeriodAuthorityOptions struct {
	Mode          contract4paymentus.Mode
	Access        *BusinessProjectAccessVerifier
	InitialStarts contract4paymentus.InitialServiceStartReader
	Periods       contract4paymentus.UsagePeriodReader
	CloseTerms    BusinessUsageCloseTermsReader
	// Pricing resolves the current server-approved config for new periods. It
	// is a server-owned dependency, never request input. Existing periods keep
	// the config frozen in their native snapshot.
	Pricing func() contract4paymentus.UsagePricingConfig
	Now     func() time.Time
}

// NativeBusinessUsagePeriodAuthority combines current paid access for Open,
// the immutable original start for both Open and historical Close, and the
// accepted-receipt completeness checkpoint. It never grants new query access.
type NativeBusinessUsagePeriodAuthority struct {
	mode          contract4paymentus.Mode
	access        *BusinessProjectAccessVerifier
	initialStarts contract4paymentus.InitialServiceStartReader
	periods       contract4paymentus.UsagePeriodReader
	closeTerms    BusinessUsageCloseTermsReader
	pricing       func() contract4paymentus.UsagePricingConfig
	now           func() time.Time
}

func NewNativeBusinessUsagePeriodAuthority(options BusinessUsagePeriodAuthorityOptions) (*NativeBusinessUsagePeriodAuthority, error) {
	if !validBusinessUsageMode(options.Mode) || sharedProjectPortAbsent(options.Access) || options.Access.Mode() != options.Mode || sharedProjectPortAbsent(options.InitialStarts) ||
		sharedProjectPortAbsent(options.Periods) || sharedProjectPortAbsent(options.CloseTerms) || options.Now == nil {
		return nil, ErrBusinessUsagePeriodUnavailable
	}
	if options.Pricing == nil {
		options.Pricing = contract4paymentus.DataTugBusinessUsagePricing
	}
	return &NativeBusinessUsagePeriodAuthority{
		mode: options.Mode, access: options.Access, initialStarts: options.InitialStarts, periods: options.Periods,
		closeTerms: options.CloseTerms, pricing: options.Pricing, now: options.Now,
	}, nil
}

func (a *NativeBusinessUsagePeriodAuthority) VerifyUsage(ctx context.Context, tx dal.ReadTransaction, operation contract4paymentus.UsageOperation) error {
	if a == nil || sharedProjectPortAbsent(a.access) || sharedProjectPortAbsent(a.initialStarts) ||
		sharedProjectPortAbsent(a.closeTerms) || ctx == nil || sharedProjectPortAbsent(tx) ||
		!validBusinessUsageSnapshot(operation.Period) || operation.Period.Ref.Scope.Mode != a.mode ||
		operation.Period.Ref.Scope.ProductID != BusinessProjectProductID || operation.Period.Ref.Scope.ServiceID != BusinessProjectServiceID {
		return contract4paymentus.ErrUsageAuthority
	}
	switch operation.Action {
	case contract4paymentus.UsageAdmit, contract4paymentus.UsageRecordLate:
		return NewQueryActivityUsageAuthority().VerifyUsage(ctx, tx, operation)
	case contract4paymentus.UsageOpen:
		return a.verifyOpen(ctx, tx, operation)
	case contract4paymentus.UsageClose:
		return a.verifyClose(ctx, tx, operation)
	default:
		return contract4paymentus.ErrUsageAuthority
	}
}

func (a *NativeBusinessUsagePeriodAuthority) verifyOpen(ctx context.Context, tx dal.ReadTransaction, operation contract4paymentus.UsageOperation) error {
	if !validQueryActivityTime(operation.ObservedAtUTC) {
		return contract4paymentus.ErrUsageAuthority
	}
	access, initial, expected, err := a.readCurrentOpenFacts(ctx, tx, operation.Period.Ref.Scope.SpaceID, operation.ObservedAtUTC)
	if err != nil || !sameBusinessUsageWindow(expected, operation.Period) || !validBusinessUsageSnapshot(operation.Period) ||
		!usagePeriodMatchesOriginalStart(operation.Period, initial) || !operation.ObservedAtUTC.Before(access.PaidUntilUTC) {
		return contract4paymentus.ErrUsageAuthority
	}
	if expected.Config != operation.Period.Config {
		// A retry may encounter a period that was already opened under the
		// previous approved pricing config. Accept it only when the native
		// ledger itself proves that exact frozen snapshot is already stored.
		state, readErr := a.periods.ReadPeriod(ctx, tx, operation.Period.Ref)
		if readErr != nil || state.Snapshot != operation.Period || state.Closed {
			return contract4paymentus.ErrUsageAuthority
		}
	}
	checkpoint, err := readBusinessUsageCheckpoint(ctx, tx, operation.Period.Ref)
	if err != nil || checkpoint.Validate() != nil || checkpoint.Snapshot != operation.Period ||
		checkpoint.AnchorUTC != models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC) ||
		checkpoint.AnchorProofDigest != businessInitialStartDigest(initial) ||
		(checkpoint.State != models4datatug.QueryActivityCheckpointOpening && checkpoint.State != models4datatug.QueryActivityCheckpointReady) {
		return contract4paymentus.ErrUsageAuthority
	}
	return nil
}

func (a *NativeBusinessUsagePeriodAuthority) verifyClose(ctx context.Context, tx dal.ReadTransaction, operation contract4paymentus.UsageOperation) error {
	period := operation.Period
	serverNow := a.now().UTC()
	if operation.Close.Ref != period.Ref || !businessUsageCloseTimeAllowed(period.EndUTC, operation.ObservedAtUTC, serverNow) {
		return contract4paymentus.ErrUsageAuthority
	}
	initial, err := a.readInitialStart(ctx, tx, period.Ref.Scope.SpaceID)
	if err != nil || !usagePeriodMatchesOriginalStart(period, initial) {
		return contract4paymentus.ErrUsageAuthority
	}
	checkpoint, err := readBusinessUsageCheckpoint(ctx, tx, period.Ref)
	if err != nil || checkpoint.Validate() != nil || checkpoint.Snapshot != period ||
		checkpoint.AnchorUTC != models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC) ||
		checkpoint.AnchorProofDigest != businessInitialStartDigest(initial) ||
		(checkpoint.State != models4datatug.QueryActivityCheckpointClosing && checkpoint.State != models4datatug.QueryActivityCheckpointClosed) ||
		checkpoint.CloseRequest != operation.Close || checkpoint.DeliveredThrough != checkpoint.AcceptedCount {
		return contract4paymentus.ErrUsageAuthority
	}
	storedPeriod, err := a.periods.ReadPeriod(ctx, tx, period.Ref)
	if err != nil || storedPeriod.Snapshot != period || storedPeriod.DistinctMAU != checkpoint.AcceptedCount {
		return contract4paymentus.ErrUsageAuthority
	}
	if storedPeriod.Closed {
		if storedPeriod.Closure.Request != operation.Close {
			return contract4paymentus.ErrUsageAuthority
		}
		return nil
	}
	if checkpoint.State != models4datatug.QueryActivityCheckpointClosing {
		return contract4paymentus.ErrUsageAuthority
	}
	terms, err := a.closeTerms.ReadBusinessUsageCloseTerms(ctx, tx, period)
	if err != nil || operation.Close.Capacity != terms.Capacity || operation.Close.BaseEvent != terms.BaseEvent ||
		operation.Close.BillMonthlyOverage != terms.BillMonthlyOverage || operation.Close.DiscountPercent != terms.DiscountPercent {
		return contract4paymentus.ErrUsageAuthority
	}
	return nil
}

func businessUsageCloseTimeAllowed(periodEndUTC, operationAtUTC, serverNowUTC time.Time) bool {
	if !validQueryActivityTime(periodEndUTC) || !validQueryActivityTime(operationAtUTC) || !validQueryActivityTime(serverNowUTC) {
		return false
	}
	eligibleAt := periodEndUTC.Add(BusinessUsageCloseGrace)
	return !operationAtUTC.Before(eligibleAt) && !serverNowUTC.Before(eligibleAt) && !operationAtUTC.After(serverNowUTC)
}

func (a *NativeBusinessUsagePeriodAuthority) readCurrentOpenFacts(ctx context.Context, tx dal.ReadTransaction, spaceID string, observedAt time.Time) (SpaceServiceAccess, contract4paymentus.ServiceInitialServiceStart, contract4paymentus.UsagePeriodSnapshot, error) {
	var zeroAccess SpaceServiceAccess
	var zeroInitial contract4paymentus.ServiceInitialServiceStart
	var zeroPeriod contract4paymentus.UsagePeriodSnapshot
	if !validQueryActivityTime(observedAt) {
		return zeroAccess, zeroInitial, zeroPeriod, ErrBusinessUsagePeriodUnavailable
	}
	access, err := a.access.ReadCurrent(ctx, tx, spaceID)
	if err != nil || access.Mode != string(a.mode) || access.ProductID != BusinessProjectProductID ||
		access.ServiceID != BusinessProjectServiceID || access.PayerSpaceID != spaceID || access.State != "active" ||
		!access.PaidUntilUTC.After(observedAt) {
		return zeroAccess, zeroInitial, zeroPeriod, ErrBusinessUsagePeriodUnavailable
	}
	initial, err := a.readInitialStart(ctx, tx, spaceID)
	if err != nil {
		return zeroAccess, zeroInitial, zeroPeriod, err
	}
	scope := contract4paymentus.UsageScope{Mode: a.mode, SpaceID: spaceID, ProductID: BusinessProjectProductID, PayerID: spaceID, ServiceID: BusinessProjectServiceID}
	period, err := contract4paymentus.UsagePeriodForAnchor(scope, a.pricing(), initial.AnchorUTC, observedAt)
	if err != nil {
		return zeroAccess, zeroInitial, zeroPeriod, err
	}
	fresh := a.now().UTC()
	if !validQueryActivityTime(fresh) || fresh.Before(observedAt) || fresh.Before(access.checkedAtUTC) || !fresh.Before(access.PaidUntilUTC) {
		return zeroAccess, zeroInitial, zeroPeriod, ErrBusinessUsagePeriodUnavailable
	}
	return access, initial, period, nil
}

func (a *NativeBusinessUsagePeriodAuthority) readInitialStart(ctx context.Context, tx dal.ReadTransaction, spaceID string) (contract4paymentus.ServiceInitialServiceStart, error) {
	scope := contract4paymentus.ServicePurchaseScope{Mode: a.mode, SpaceID: spaceID, ServiceID: BusinessProjectServiceID}
	initial, err := a.initialStarts.ReadInitialServiceStart(ctx, tx, scope)
	if err != nil || !validBusinessInitialServiceStart(initial, scope) {
		return contract4paymentus.ServiceInitialServiceStart{}, ErrBusinessUsagePeriodUnavailable
	}
	return initial, nil
}

func usagePeriodMatchesOriginalStart(period contract4paymentus.UsagePeriodSnapshot, initial contract4paymentus.ServiceInitialServiceStart) bool {
	if !validBusinessUsageMode(initial.Scope.Mode) || initial.Scope.ServiceID != BusinessProjectServiceID ||
		initial.PayerID != initial.Scope.SpaceID || !validBusinessInitialServiceStart(initial, initial.Scope) || period.Ref.Scope != (contract4paymentus.UsageScope{
		Mode: initial.Scope.Mode, SpaceID: initial.Scope.SpaceID, ProductID: BusinessProjectProductID,
		PayerID: initial.Scope.SpaceID, ServiceID: BusinessProjectServiceID,
	}) {
		return false
	}
	// Asking for the period at its exact start verifies the complete anchored
	// UTC half-open window using the config frozen in this native snapshot.
	expected, err := contract4paymentus.UsagePeriodForAnchor(period.Ref.Scope, period.Config, initial.AnchorUTC, period.StartUTC)
	return err == nil && expected == period
}

func validBusinessUsageSnapshot(period contract4paymentus.UsagePeriodSnapshot) bool {
	if !validBusinessUsageMode(period.Ref.Scope.Mode) || period.Ref.Scope.ProductID != BusinessProjectProductID ||
		period.Ref.Scope.ServiceID != BusinessProjectServiceID || period.Ref.Scope.PayerID != period.Ref.Scope.SpaceID ||
		period.StartUTC.IsZero() || period.EndUTC.IsZero() || period.AnchorUTC.IsZero() ||
		period.StartUTC.Location() != time.UTC || period.EndUTC.Location() != time.UTC || period.AnchorUTC.Location() != time.UTC ||
		!period.EndUTC.After(period.StartUTC) {
		return false
	}
	// The native snapshot owns its validated pricing config. Current config is
	// consulted only when deriving a new Open; historical validation must not
	// reprice an already-open period.
	expected, err := contract4paymentus.UsagePeriodForAnchor(period.Ref.Scope, period.Config, period.AnchorUTC, period.StartUTC)
	return err == nil && expected == period
}

func sameBusinessUsageWindow(left, right contract4paymentus.UsagePeriodSnapshot) bool {
	return left.Ref == right.Ref && left.AnchorUTC.Equal(right.AnchorUTC) && left.StartUTC.Equal(right.StartUTC) && left.EndUTC.Equal(right.EndUTC)
}

func readBusinessUsageCheckpoint(ctx context.Context, tx dal.ReadTransaction, period contract4paymentus.UsagePeriodRef) (*models4datatug.QueryActivityPeriodCheckpoint, error) {
	checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(period)
	if err := tx.Get(ctx, checkpointRecord); err != nil {
		if record.IsNotFound(err) {
			return nil, ErrBusinessUsagePeriodUnavailable
		}
		return nil, err
	}
	return checkpoint, nil
}

func businessInitialStartDigest(initial contract4paymentus.ServiceInitialServiceStart) string {
	initial.AnchorUTC = models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC)
	initial.InitialPeriodEndUTC = models4datatug.CanonicalQueryActivityTime(initial.InitialPeriodEndUTC)
	initial.ObservedAtUTC = models4datatug.CanonicalQueryActivityTime(initial.ObservedAtUTC)
	encoded, _ := json.Marshal(initial)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// BusinessUsagePeriodService makes the staged open/close sequence externally
// idempotent. A partial stage leaves a non-ready checkpoint that cannot admit
// reports or close; retry completes only after the native ledger confirms the
// exact stored period.
type BusinessUsagePeriodService struct {
	db        dal.DB
	authority *NativeBusinessUsagePeriodAuthority
	ledger    contract4paymentus.UsageLedger
	periods   contract4paymentus.UsagePeriodReader
	now       func() time.Time
}

func NewBusinessUsagePeriodService(db dal.DB, authority *NativeBusinessUsagePeriodAuthority, ledger contract4paymentus.UsageLedger, now func() time.Time) (*BusinessUsagePeriodService, error) {
	if sharedProjectPortAbsent(db) || sharedProjectPortAbsent(authority) || sharedProjectPortAbsent(ledger) ||
		sharedProjectPortAbsent(authority.periods) || sharedProjectPortAbsent(authority.closeTerms) || now == nil {
		return nil, ErrBusinessUsagePeriodUnavailable
	}
	return &BusinessUsagePeriodService{db: db, authority: authority, ledger: ledger, periods: authority.periods, now: now}, nil
}

func (s *BusinessUsagePeriodService) OpenCurrent(ctx context.Context, spaceID string) (contract4paymentus.UsagePeriodSnapshot, error) {
	return s.openCurrent(ctx, spaceID, nil)
}

// readPeriod returns a validated native period whose DataTug checkpoint proves
// the original Business start and confirms the accepted activity has drained.
// It is intentionally historical: reading a closed period does not reacquire
// current paid access.
func (s *BusinessUsagePeriodService) readPeriod(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodState, error) {
	var result contract4paymentus.UsagePeriodState
	if s == nil || ctx == nil || sharedProjectPortAbsent(s.db) || sharedProjectPortAbsent(s.authority) ||
		sharedProjectPortAbsent(s.periods) || !validBusinessUsageRef(ref) || ref.Scope.Mode != s.authority.mode {
		return result, ErrBusinessUsagePeriodUnavailable
	}
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		checkpoint, err := readBusinessUsageCheckpoint(txCtx, tx, ref)
		if err != nil {
			return err
		}
		if checkpoint.Validate() != nil || checkpoint.Period != ref ||
			(checkpoint.State != models4datatug.QueryActivityCheckpointReady &&
				checkpoint.State != models4datatug.QueryActivityCheckpointClosing &&
				checkpoint.State != models4datatug.QueryActivityCheckpointClosed) ||
			checkpoint.DeliveredThrough != checkpoint.AcceptedCount {
			return ErrBusinessUsagePeriodUnavailable
		}
		initial, err := s.authority.readInitialStart(txCtx, tx, ref.Scope.SpaceID)
		if err != nil || !validBusinessInitialServiceStart(initial, contract4paymentus.ServicePurchaseScope{
			Mode: ref.Scope.Mode, SpaceID: ref.Scope.SpaceID, ServiceID: BusinessProjectServiceID,
		}) || !usagePeriodMatchesOriginalStart(checkpoint.Snapshot, initial) ||
			checkpoint.AnchorUTC != models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC) ||
			checkpoint.AnchorProofDigest != businessInitialStartDigest(initial) {
			return ErrBusinessUsagePeriodUnavailable
		}
		state, err := s.periods.ReadPeriod(txCtx, tx, ref)
		if err != nil {
			return err
		}
		if state.Snapshot != checkpoint.Snapshot || state.DistinctMAU != checkpoint.AcceptedCount {
			return ErrBusinessUsagePeriodUnavailable
		}
		switch checkpoint.State {
		case models4datatug.QueryActivityCheckpointReady:
			if state.Closed {
				return ErrBusinessUsagePeriodUnavailable
			}
		case models4datatug.QueryActivityCheckpointClosing:
			if state.Closed && !businessUsagePeriodClosureMatches(state, checkpoint) {
				return ErrBusinessUsagePeriodUnavailable
			}
		case models4datatug.QueryActivityCheckpointClosed:
			if !state.Closed || !businessUsagePeriodClosureMatches(state, checkpoint) ||
				checkpoint.DeliveredThrough != checkpoint.AcceptedCount {
				return ErrBusinessUsagePeriodUnavailable
			}
		}
		result = state
		return nil
	})
	if err != nil {
		return contract4paymentus.UsagePeriodState{}, err
	}
	return result, nil
}

func businessUsagePeriodClosureMatches(state contract4paymentus.UsagePeriodState, checkpoint *models4datatug.QueryActivityPeriodCheckpoint) bool {
	return checkpoint != nil && state.Closure.Period == checkpoint.Snapshot &&
		state.Closure.Request == checkpoint.CloseRequest && state.Closure.DistinctMAU == checkpoint.AcceptedCount
}

// ResumeOpening recovers an Opening checkpoint without granting current access.
// If the native Open never committed, it may retry only while the exact same
// anchored period is still current and independently authorized.
func (s *BusinessUsagePeriodService) ResumeOpening(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodSnapshot, error) {
	if s == nil || sharedProjectPortAbsent(s.db) || sharedProjectPortAbsent(s.authority) || s.now == nil ||
		!validBusinessUsageRef(ref) || ref.Scope.Mode != s.authority.mode {
		return contract4paymentus.UsagePeriodSnapshot{}, ErrBusinessUsagePeriodUnavailable
	}
	recovered, missingNative, err := s.recoverOpening(ctx, ref)
	if err != nil {
		return contract4paymentus.UsagePeriodSnapshot{}, err
	}
	if !missingNative {
		return recovered, nil
	}
	return s.openCurrent(ctx, ref.Scope.SpaceID, &ref)
}

func (s *BusinessUsagePeriodService) recoverOpening(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (snapshot contract4paymentus.UsagePeriodSnapshot, missingNative bool, err error) {
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(ref)
		if err := tx.Get(txCtx, checkpointRecord); err != nil || checkpoint.Validate() != nil ||
			checkpoint.Period != ref ||
			(checkpoint.State != models4datatug.QueryActivityCheckpointOpening && checkpoint.State != models4datatug.QueryActivityCheckpointReady) {
			return ErrBusinessUsagePeriodUnavailable
		}
		wasOpening := checkpoint.State == models4datatug.QueryActivityCheckpointOpening
		if wasOpening && (checkpoint.AcceptedCount != 0 || checkpoint.DeliveredThrough != 0) {
			return ErrBusinessUsagePeriodUnavailable
		}
		initial, err := s.authority.readInitialStart(txCtx, tx, ref.Scope.SpaceID)
		if err != nil || !usagePeriodMatchesOriginalStart(checkpoint.Snapshot, initial) ||
			checkpoint.AnchorUTC != models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC) ||
			checkpoint.AnchorProofDigest != businessInitialStartDigest(initial) {
			return ErrBusinessUsagePeriodUnavailable
		}
		state, err := s.periods.ReadPeriod(txCtx, tx, ref)
		if errors.Is(err, contract4paymentus.ErrUsagePeriodMissing) {
			if !wasOpening {
				return ErrBusinessUsagePeriodUnavailable
			}
			missingNative = true
			return nil
		}
		if err != nil || state.Snapshot != checkpoint.Snapshot || state.Closed ||
			state.DistinctMAU != checkpoint.AcceptedCount || wasOpening && state.DistinctMAU != 0 {
			return ErrBusinessUsagePeriodUnavailable
		}
		if wasOpening {
			checkpoint.State = models4datatug.QueryActivityCheckpointReady
			checkpoint.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(s.now())
			if checkpoint.Validate() != nil {
				return ErrBusinessUsagePeriodUnavailable
			}
			if err := tx.Set(txCtx, checkpointRecord); err != nil {
				return err
			}
		}
		snapshot = checkpoint.Snapshot
		return nil
	})
	return snapshot, missingNative, err
}

func (s *BusinessUsagePeriodService) openCurrent(ctx context.Context, spaceID string, requiredRef *contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodSnapshot, error) {
	var snapshot contract4paymentus.UsagePeriodSnapshot
	wasReady := false
	if s == nil || sharedProjectPortAbsent(s.db) || sharedProjectPortAbsent(s.authority) || sharedProjectPortAbsent(s.ledger) || s.now == nil ||
		models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || requiredRef != nil && requiredRef.Scope.Mode != s.authority.mode {
		return snapshot, ErrBusinessUsagePeriodUnavailable
	}
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		observedAt := s.now().UTC()
		if !validQueryActivityTime(observedAt) {
			return ErrBusinessUsagePeriodUnavailable
		}
		_, initial, expected, err := s.authority.readCurrentOpenFacts(txCtx, tx, spaceID, observedAt)
		if err != nil {
			return err
		}
		if requiredRef != nil && expected.Ref != *requiredRef {
			return ErrBusinessUsagePeriodUnavailable
		}
		checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(expected.Ref)
		if err := tx.Get(txCtx, checkpointRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		digest := businessInitialStartDigest(initial)
		if checkpointRecord.Exists() {
			if checkpoint.Validate() != nil || !sameBusinessUsageWindow(checkpoint.Snapshot, expected) || checkpoint.AnchorUTC != models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC) || checkpoint.AnchorProofDigest != digest {
				return ErrBusinessUsagePeriodUnavailable
			}
			if checkpoint.State != models4datatug.QueryActivityCheckpointOpening && checkpoint.State != models4datatug.QueryActivityCheckpointReady {
				return ErrBusinessUsagePeriodUnavailable
			}
			wasReady = checkpoint.State == models4datatug.QueryActivityCheckpointReady
			if checkpoint.Snapshot.Config != expected.Config {
				// A staged retry may retain older rates only when the native
				// ledger confirms that exact frozen period already exists. An
				// uncommitted checkpoint alone cannot pin superseded pricing.
				state, readErr := s.periods.ReadPeriod(txCtx, tx, expected.Ref)
				if readErr != nil || state.Snapshot != checkpoint.Snapshot || state.Closed {
					return ErrBusinessUsagePeriodUnavailable
				}
				expected = checkpoint.Snapshot
			}
		} else {
			*checkpoint = models4datatug.QueryActivityPeriodCheckpoint{
				Version: 1, Period: expected.Ref, Snapshot: expected,
				AnchorUTC: models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC), AnchorProofDigest: digest,
				State: models4datatug.QueryActivityCheckpointOpening, UpdatedAtUTC: models4datatug.CanonicalQueryActivityTime(observedAt),
			}
			if checkpoint.Validate() != nil {
				return ErrBusinessUsagePeriodUnavailable
			}
			if err := tx.Insert(txCtx, checkpointRecord); err != nil {
				return err
			}
		}
		snapshot = expected
		return nil
	})
	if err != nil {
		return contract4paymentus.UsagePeriodSnapshot{}, err
	}
	if err := s.ledger.Open(ctx, snapshot); err != nil {
		return contract4paymentus.UsagePeriodSnapshot{}, err
	}
	var state contract4paymentus.UsagePeriodState
	err = s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		var err error
		state, err = s.periods.ReadPeriod(txCtx, tx, snapshot.Ref)
		return err
	})
	if err != nil || state.Snapshot != snapshot || state.Closed || (!wasReady && state.DistinctMAU != 0) {
		return contract4paymentus.UsagePeriodSnapshot{}, ErrBusinessUsagePeriodUnavailable
	}
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(snapshot.Ref)
		if err := tx.Get(txCtx, checkpointRecord); err != nil || checkpoint.Validate() != nil || checkpoint.Snapshot != snapshot ||
			(checkpoint.State != models4datatug.QueryActivityCheckpointOpening && checkpoint.State != models4datatug.QueryActivityCheckpointReady) {
			return ErrBusinessUsagePeriodUnavailable
		}
		checkpoint.State = models4datatug.QueryActivityCheckpointReady
		checkpoint.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(s.now())
		if checkpoint.Validate() != nil {
			return ErrBusinessUsagePeriodUnavailable
		}
		return tx.Set(txCtx, checkpointRecord)
	})
	if err != nil {
		return contract4paymentus.UsagePeriodSnapshot{}, err
	}
	return snapshot, nil
}

func (s *BusinessUsagePeriodService) Close(ctx context.Context, request contract4paymentus.UsageCloseRequest) (contract4paymentus.UsagePeriodClose, error) {
	if s == nil || sharedProjectPortAbsent(s.db) || sharedProjectPortAbsent(s.ledger) || sharedProjectPortAbsent(s.authority) || sharedProjectPortAbsent(s.authority.periods) {
		return contract4paymentus.UsagePeriodClose{}, ErrBusinessUsagePeriodUnavailable
	}
	if !validBusinessUsageRef(request.Ref) || request.Ref.Scope.Mode != s.authority.mode {
		return contract4paymentus.UsagePeriodClose{}, ErrBusinessUsagePeriodUnavailable
	}
	if err := s.prepareClose(ctx, request); err != nil {
		return contract4paymentus.UsagePeriodClose{}, err
	}
	closed, err := s.ledger.Close(ctx, request)
	if err != nil {
		return contract4paymentus.UsagePeriodClose{}, err
	}
	var state contract4paymentus.UsagePeriodState
	err = s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		var err error
		state, err = s.authority.periods.ReadPeriod(txCtx, tx, request.Ref)
		return err
	})
	if err != nil || !state.Closed || state.Closure.Request != request || state.Closure != closed {
		return contract4paymentus.UsagePeriodClose{}, ErrBusinessUsagePeriodUnavailable
	}
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(request.Ref)
		if err := tx.Get(txCtx, checkpointRecord); err != nil || checkpoint.Validate() != nil || checkpoint.Snapshot != closed.Period ||
			checkpoint.DeliveredThrough != checkpoint.AcceptedCount ||
			(checkpoint.State != models4datatug.QueryActivityCheckpointClosing && checkpoint.State != models4datatug.QueryActivityCheckpointClosed) || checkpoint.CloseRequest != request {
			return ErrBusinessUsagePeriodUnavailable
		}
		checkpoint.State = models4datatug.QueryActivityCheckpointClosed
		checkpoint.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(s.now())
		if checkpoint.Validate() != nil {
			return ErrBusinessUsagePeriodUnavailable
		}
		return tx.Set(txCtx, checkpointRecord)
	})
	if err != nil {
		return contract4paymentus.UsagePeriodClose{}, err
	}
	return closed, nil
}

// CloseDue derives the close request from the server clock, the stored
// completeness checkpoint, the frozen native period, and server-verified
// close terms. Callers cannot select a close time, capacity, or price inputs.
// A previously staged or completed close reuses its immutable request.
func (s *BusinessUsagePeriodService) CloseDue(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodClose, error) {
	if s == nil || sharedProjectPortAbsent(s.db) || sharedProjectPortAbsent(s.ledger) || sharedProjectPortAbsent(s.authority) ||
		sharedProjectPortAbsent(s.authority.periods) || sharedProjectPortAbsent(s.authority.closeTerms) || !validBusinessUsageRef(ref) || ref.Scope.Mode != s.authority.mode {
		return contract4paymentus.UsagePeriodClose{}, ErrBusinessUsagePeriodUnavailable
	}
	var request contract4paymentus.UsageCloseRequest
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(ref)
		if err := tx.Get(txCtx, checkpointRecord); err != nil || checkpoint.Validate() != nil || checkpoint.Period != ref ||
			checkpoint.DeliveredThrough != checkpoint.AcceptedCount ||
			(checkpoint.State != models4datatug.QueryActivityCheckpointReady && checkpoint.State != models4datatug.QueryActivityCheckpointClosing && checkpoint.State != models4datatug.QueryActivityCheckpointClosed) {
			return ErrBusinessUsagePeriodUnavailable
		}
		if checkpoint.State == models4datatug.QueryActivityCheckpointClosing || checkpoint.State == models4datatug.QueryActivityCheckpointClosed {
			request = checkpoint.CloseRequest
			return nil
		}
		now := s.now().UTC()
		if !businessUsageCloseTimeAllowed(checkpoint.Snapshot.EndUTC, now, now) {
			return ErrBusinessUsagePeriodUnavailable
		}
		state, err := s.periods.ReadPeriod(txCtx, tx, ref)
		if err != nil || state.Snapshot != checkpoint.Snapshot || state.Closed || state.DistinctMAU != checkpoint.AcceptedCount {
			return ErrBusinessUsagePeriodUnavailable
		}
		terms, err := s.authority.closeTerms.ReadBusinessUsageCloseTerms(txCtx, tx, checkpoint.Snapshot)
		if err != nil {
			return ErrBusinessUsagePeriodUnavailable
		}
		request = contract4paymentus.UsageCloseRequest{
			Ref: ref, Capacity: terms.Capacity, BaseEvent: terms.BaseEvent,
			BillMonthlyOverage: terms.BillMonthlyOverage, DiscountPercent: terms.DiscountPercent,
		}
		request.CloseID = businessUsageCloseID(checkpoint, request)
		if !validQueryActivityID(request.CloseID) {
			return ErrBusinessUsagePeriodUnavailable
		}
		return nil
	})
	if err != nil {
		return contract4paymentus.UsagePeriodClose{}, err
	}
	return s.Close(ctx, request)
}

func businessUsageCloseID(checkpoint *models4datatug.QueryActivityPeriodCheckpoint, request contract4paymentus.UsageCloseRequest) string {
	if checkpoint == nil {
		return ""
	}
	encoded, err := json.Marshal(struct {
		Version   string                                   `json:"version"`
		Period    contract4paymentus.UsagePeriodRef        `json:"period"`
		Snapshot  contract4paymentus.UsagePeriodSnapshot   `json:"snapshot"`
		Count     int64                                    `json:"count"`
		Capacity  contract4paymentus.UsageCapacityEvidence `json:"capacity"`
		BaseEvent contract4paymentus.UsageBaseEvent        `json:"baseEvent"`
		Bill      bool                                     `json:"bill"`
		Discount  int                                      `json:"discount"`
	}{"datatug-business-usage-close/1", checkpoint.Period, checkpoint.Snapshot, checkpoint.AcceptedCount,
		request.Capacity, request.BaseEvent, request.BillMonthlyOverage, request.DiscountPercent})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func (s *BusinessUsagePeriodService) prepareClose(ctx context.Context, request contract4paymentus.UsageCloseRequest) error {
	if s == nil || sharedProjectPortAbsent(s.authority) || !validBusinessUsageRef(request.Ref) || request.Ref.Scope.Mode != s.authority.mode {
		return ErrBusinessUsagePeriodUnavailable
	}
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		observedAt := s.now().UTC()
		if !validQueryActivityTime(observedAt) {
			return ErrBusinessUsagePeriodUnavailable
		}
		checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(request.Ref)
		if err := tx.Get(txCtx, checkpointRecord); err != nil || checkpoint.Validate() != nil || checkpoint.Period != request.Ref ||
			checkpoint.DeliveredThrough != checkpoint.AcceptedCount ||
			(checkpoint.State != models4datatug.QueryActivityCheckpointReady && checkpoint.State != models4datatug.QueryActivityCheckpointClosing && checkpoint.State != models4datatug.QueryActivityCheckpointClosed) {
			return ErrBusinessUsagePeriodUnavailable
		}
		initial, err := s.authority.readInitialStart(txCtx, tx, request.Ref.Scope.SpaceID)
		if err != nil || !usagePeriodMatchesOriginalStart(checkpoint.Snapshot, initial) ||
			checkpoint.AnchorUTC != models4datatug.CanonicalQueryActivityTime(initial.AnchorUTC) || checkpoint.AnchorProofDigest != businessInitialStartDigest(initial) ||
			!businessUsageCloseTimeAllowed(checkpoint.Snapshot.EndUTC, observedAt, observedAt) {
			return ErrBusinessUsagePeriodUnavailable
		}
		state, err := s.authority.periods.ReadPeriod(txCtx, tx, request.Ref)
		if err != nil || state.Snapshot != checkpoint.Snapshot || state.DistinctMAU != checkpoint.AcceptedCount {
			return ErrBusinessUsagePeriodUnavailable
		}
		if state.Closed {
			if (checkpoint.State == models4datatug.QueryActivityCheckpointClosing || checkpoint.State == models4datatug.QueryActivityCheckpointClosed) && checkpoint.CloseRequest == request && state.Closure.Request == request {
				return nil
			}
			return ErrBusinessUsagePeriodUnavailable
		}
		if checkpoint.State == models4datatug.QueryActivityCheckpointClosing || checkpoint.State == models4datatug.QueryActivityCheckpointClosed {
			if checkpoint.CloseRequest != request {
				return ErrBusinessUsagePeriodUnavailable
			}
			if state.Closed {
				return nil
			}
			if checkpoint.State == models4datatug.QueryActivityCheckpointClosed {
				return ErrBusinessUsagePeriodUnavailable
			}
		}
		terms, err := s.authority.closeTerms.ReadBusinessUsageCloseTerms(txCtx, tx, checkpoint.Snapshot)
		if err != nil || request.Ref != checkpoint.Period || request.Capacity != terms.Capacity || request.BaseEvent != terms.BaseEvent ||
			request.BillMonthlyOverage != terms.BillMonthlyOverage || request.DiscountPercent != terms.DiscountPercent {
			return ErrBusinessUsagePeriodUnavailable
		}
		if checkpoint.State == models4datatug.QueryActivityCheckpointReady {
			checkpoint.State = models4datatug.QueryActivityCheckpointClosing
			checkpoint.CloseRequest = request
			checkpoint.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(observedAt)
			if checkpoint.Validate() != nil {
				return ErrBusinessUsagePeriodUnavailable
			}
			return tx.Set(txCtx, checkpointRecord)
		}
		return nil
	})
}

func validBusinessUsageRef(ref contract4paymentus.UsagePeriodRef) bool {
	return validBusinessUsageMode(ref.Scope.Mode) && ref.Scope.ProductID == BusinessProjectProductID &&
		ref.Scope.ServiceID == BusinessProjectServiceID && ref.Scope.PayerID == ref.Scope.SpaceID &&
		models4datatug.ValidateSharedProjectIdentifier(ref.Scope.SpaceID) == nil && validQueryActivityID(ref.PeriodID)
}

func validBusinessUsageMode(mode contract4paymentus.Mode) bool {
	return mode == contract4paymentus.ModeTest || mode == contract4paymentus.ModeLive
}
