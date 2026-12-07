package models4datatug

import (
	"encoding/hex"
	"strings"
)

const (
	QueryActivityContextsCollection          = "queryActivityContexts"
	QueryActivityContextQuotasCollection     = "queryActivityContextQuotas"
	QueryActivityReceiptsCollection          = "queryActivityReceipts"
	QueryActivityPendingCollection           = "queryActivityPending"
	QueryActivityPeriodCheckpointsCollection = "queryActivityPeriodCheckpoints"
)

type QueryActivityKind string

const (
	QueryActivityEdit                QueryActivityKind = "query_edit"
	QueryActivityExecutionDispatched QueryActivityKind = "query_execution_dispatched"
)

func (k QueryActivityKind) Valid() bool {
	return k == QueryActivityEdit || k == QueryActivityExecutionDispatched
}

func validActivityDigest(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
