package facade4datatug

import (
	"context"
	"errors"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

var (
	ErrQueryActivityUnavailable  = errors.New("query activity is unavailable")
	ErrQueryActivityUnauthorized = errors.New("query activity is unauthorized")
	ErrQueryActivityInvalid      = errors.New("invalid query activity request")
	ErrQueryActivityConflict     = errors.New("query activity identity conflicts")
	ErrQueryActivityRateLimited  = errors.New("query activity rate limit exceeded")
)

// BusinessActivityActorVerifier must bind actorID to the authenticated server
// identity for this request. Implementations must use only the supplied
// transaction and must not trust an actor ID copied from a request body.
type BusinessActivityActorVerifier interface {
	VerifyBusinessActivityActor(context.Context, dal.ReadTransaction, string) error
}

type QueryActivityContextResponse struct {
	ContextID    string    `json:"contextID"`
	ExpiresAtUTC time.Time `json:"expiresAtUTC"`
}

type QueryActivityReport struct {
	ContextID   string                           `json:"contextID"`
	OperationID string                           `json:"operationID"`
	Kind        models4datatug.QueryActivityKind `json:"kind"`
}

type QueryActivityReportResult struct {
	Accepted  bool   `json:"accepted"`
	Coalesced bool   `json:"coalesced"`
	ReceiptID string `json:"receiptID,omitempty"`
}
