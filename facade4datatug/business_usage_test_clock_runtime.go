package facade4datatug

import (
	"context"
	"strings"

	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
)

// BusinessUsageTestClockRuntime is a Space-scoped TEST harness surface. It
// deliberately omits the global lifecycle worker and refreshes its provider
// capability before every exposed operation.
type BusinessUsageTestClockRuntime struct {
	runtime      *BusinessUsageRuntime
	clock        *contract4paymentus.ServiceTestClockCapability
	spaceID      string
	refreshClock func(ctx context.Context) error
}

// NewBusinessUsageTestClockRuntime composes the normal native runtime with a
// verified, exact-Space TEST clock. Caller-provided clocks are never accepted.
func NewBusinessUsageTestClockRuntime(options BusinessUsageRuntimeOptions, clock *contract4paymentus.ServiceTestClockCapability, spaceID string) (*BusinessUsageTestClockRuntime, error) {
	if options.Mode != contract4paymentus.ModeTest || clock == nil || clock.Mode() != contract4paymentus.ModeTest ||
		!validBusinessUsageRuntimePolicyScope(clock.Scope()) || clock.Scope().SpaceID != spaceID ||
		models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || options.CurrentService == nil || options.CurrentService.Mode() != contract4paymentus.ModeTest ||
		!clock.MatchesDatabase(options.DB) {
		return nil, ErrBusinessUsageRuntimeUnavailable
	}
	bound, ok := options.CurrentService.(interface {
		TestClockCapability() *contract4paymentus.ServiceTestClockCapability
	})
	if !ok || bound.TestClockCapability() != clock {
		return nil, ErrBusinessUsageRuntimeUnavailable
	}
	options.Now = clock.LogicalTime
	options.testClock = clock
	runtime, err := newBusinessUsageRuntime(options)
	if err != nil {
		return nil, err
	}
	return &BusinessUsageTestClockRuntime{runtime: runtime, clock: clock, spaceID: spaceID}, nil
}

// IssueContext and Report are the only activity operations exposed to the
// harness; the server refreshes the clock before entering existing authority.
func (r *BusinessUsageTestClockRuntime) IssueContext(ctx context.Context, actorID, spaceID, projectID string) (QueryActivityContextResponse, error) {
	if err := r.refresh(ctx, spaceID); err != nil {
		return QueryActivityContextResponse{}, err
	}
	return r.runtime.Activity.IssueContext(ctx, actorID, spaceID, projectID)
}

func (r *BusinessUsageTestClockRuntime) Report(ctx context.Context, actorID, spaceID string, request QueryActivityReport) (QueryActivityReportResult, error) {
	if err := r.refresh(ctx, spaceID); err != nil {
		return QueryActivityReportResult{}, err
	}
	return r.runtime.Activity.Report(ctx, actorID, spaceID, request)
}

// Drain delivers one bounded page from this Space's native activity outbox.
// It never invokes the global lifecycle worker or scans another Space.
func (r *BusinessUsageTestClockRuntime) Drain(ctx context.Context, spaceID string, request QueryActivityDrainRequest) (QueryActivityDrainResult, error) {
	var result QueryActivityDrainResult
	if r == nil || ctx == nil || r.runtime == nil || r.runtime.activity == nil || spaceID != r.spaceID ||
		models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || request.Limit < 1 || request.Limit > QueryActivityMaxDrainBatchSize ||
		!validQueryActivityDrainCursor(request.AfterID) {
		return result, ErrBusinessUsageRuntimeUnavailable
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := r.refresh(ctx, spaceID); err != nil {
		return result, err
	}
	return r.runtime.activity.Drain(ctx, spaceID, request)
}

func (r *BusinessUsageTestClockRuntime) OpenCurrent(ctx context.Context, spaceID string) (contract4paymentus.UsagePeriodSnapshot, error) {
	if err := r.refresh(ctx, spaceID); err != nil {
		return contract4paymentus.UsagePeriodSnapshot{}, err
	}
	return r.runtime.Periods.OpenCurrent(ctx, spaceID)
}

func (r *BusinessUsageTestClockRuntime) CloseDue(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodClose, error) {
	if err := r.refreshRef(ctx, ref); err != nil {
		return contract4paymentus.UsagePeriodClose{}, err
	}
	return r.runtime.Periods.CloseDue(ctx, ref)
}

func (r *BusinessUsageTestClockRuntime) PrepareInvoice(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsageInvoiceResult, error) {
	if err := r.refreshRef(ctx, ref); err != nil {
		return contract4paymentus.UsageInvoiceResult{}, err
	}
	return r.runtime.Invoices.Prepare(ctx, ref)
}

func (r *BusinessUsageTestClockRuntime) ProcessInvoice(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsageInvoiceResult, error) {
	if err := r.refreshRef(ctx, ref); err != nil {
		return contract4paymentus.UsageInvoiceResult{}, err
	}
	return r.runtime.Invoices.Process(ctx, ref)
}

func (r *BusinessUsageTestClockRuntime) ReadInvoice(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsageInvoiceResult, error) {
	if err := r.refreshRef(ctx, ref); err != nil {
		return contract4paymentus.UsageInvoiceResult{}, err
	}
	return r.runtime.Invoices.Read(ctx, ref)
}

// ReadPeriod returns only the native verified ledger state for this exact
// TEST Space. The period service validates its original anchor and checkpoint
// in one read-only transaction; it does not reacquire current paid access.
func (r *BusinessUsageTestClockRuntime) ReadPeriod(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodState, error) {
	var result contract4paymentus.UsagePeriodState
	if r == nil || r.runtime == nil || r.runtime.Periods == nil {
		return result, ErrBusinessUsageRuntimeUnavailable
	}
	if err := r.refreshRef(ctx, ref); err != nil {
		return result, err
	}
	return r.runtime.Periods.readPeriod(ctx, ref)
}

// ReplayPendingInvoicePaid retries one previously verified signed invoice
// event through Paymentus' opaque capability-bound invoice replay. The signed
// service constructs its native router internally; this wrapper never exposes
// or mutates that router.
func (r *BusinessUsageTestClockRuntime) ReplayPendingInvoicePaid(ctx context.Context, spaceID, eventID string, signed *contract4paymentus.ServiceSignedEventService) error {
	if r == nil || ctx == nil || signed == nil || spaceID != r.spaceID ||
		models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || !validBusinessUsageEventID(eventID) {
		return ErrBusinessUsageRuntimeUnavailable
	}
	if r.runtime == nil || r.runtime.Invoices == nil {
		return ErrBusinessUsageRuntimeUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.refresh(ctx, spaceID); err != nil {
		return err
	}
	return signed.ReplayPendingUsageInvoiceEventWithInvoices(ctx, r.clock, eventID, r.runtime.Invoices)
}

// UsageInvoiceBuyerLookup exposes only the Paymentus read-only actor lookup
// bound to this runtime's native invoice service and exact TEST capability.
// It accepts no scope or buyer selectors from callers.
func (r *BusinessUsageTestClockRuntime) UsageInvoiceBuyerLookup() (contract4paymentus.UsageInvoiceBuyerLookup, error) {
	if r == nil || r.runtime == nil || r.runtime.Invoices == nil || r.clock == nil ||
		r.clock.Mode() != contract4paymentus.ModeTest || r.clock.Scope().Mode != contract4paymentus.ModeTest ||
		!validBusinessUsageRuntimePolicyScope(r.clock.Scope()) || r.clock.Scope().SpaceID != r.spaceID ||
		r.clock.Scope().ServiceID != BusinessProjectServiceID {
		return nil, ErrBusinessUsageRuntimeUnavailable
	}
	lookup, err := contract4paymentus.NewDalgoTestClockUsageInvoiceBuyerLookup(r.runtime.Invoices, r.clock)
	if err != nil || lookup == nil || lookup.Mode() != contract4paymentus.ModeTest {
		return nil, ErrBusinessUsageRuntimeUnavailable
	}
	return lookup, nil
}

func validBusinessUsageEventID(id string) bool {
	if id == "" || len(id) > 256 || id == "." || id == ".." || strings.TrimSpace(id) != id {
		return false
	}
	for _, char := range id {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '-' || char == '_' || char == '.' {
			continue
		}
		return false
	}
	return true
}

func (r *BusinessUsageTestClockRuntime) refreshRef(ctx context.Context, ref contract4paymentus.UsagePeriodRef) error {
	if r == nil || ref.Scope.Mode != contract4paymentus.ModeTest || ref.Scope.SpaceID != r.spaceID || ref.Scope.ProductID != BusinessProjectProductID ||
		ref.Scope.PayerID != r.spaceID || ref.Scope.ServiceID != BusinessProjectServiceID {
		return ErrBusinessUsageRuntimeUnavailable
	}
	return r.refresh(ctx, ref.Scope.SpaceID)
}

func (r *BusinessUsageTestClockRuntime) refresh(ctx context.Context, spaceID string) error {
	if r == nil || r.runtime == nil || r.clock == nil || ctx == nil || spaceID != r.spaceID ||
		r.clock.Mode() != contract4paymentus.ModeTest || r.clock.Scope().Mode != contract4paymentus.ModeTest ||
		r.clock.Scope().SpaceID != r.spaceID || r.clock.Scope().ServiceID != BusinessProjectServiceID {
		return ErrBusinessUsageRuntimeUnavailable
	}
	var refreshErr error
	if r.refreshClock != nil {
		refreshErr = r.refreshClock(ctx)
	} else {
		refreshErr = r.clock.Refresh(ctx)
	}
	if refreshErr != nil || !validBusinessServiceTime(r.clock.LogicalTime()) {
		return ErrBusinessUsageRuntimeUnavailable
	}
	return nil
}

var _ interface {
	IssueContext(context.Context, string, string, string) (QueryActivityContextResponse, error)
	Report(context.Context, string, string, QueryActivityReport) (QueryActivityReportResult, error)
	OpenCurrent(context.Context, string) (contract4paymentus.UsagePeriodSnapshot, error)
	CloseDue(context.Context, contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodClose, error)
	PrepareInvoice(context.Context, contract4paymentus.UsagePeriodRef) (contract4paymentus.UsageInvoiceResult, error)
	ProcessInvoice(context.Context, contract4paymentus.UsagePeriodRef) (contract4paymentus.UsageInvoiceResult, error)
	ReadInvoice(context.Context, contract4paymentus.UsagePeriodRef) (contract4paymentus.UsageInvoiceResult, error)
	Drain(context.Context, string, QueryActivityDrainRequest) (QueryActivityDrainResult, error)
	ReadPeriod(context.Context, contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodState, error)
	ReplayPendingInvoicePaid(context.Context, string, string, *contract4paymentus.ServiceSignedEventService) error
	UsageInvoiceBuyerLookup() (contract4paymentus.UsageInvoiceBuyerLookup, error)
} = (*BusinessUsageTestClockRuntime)(nil)
