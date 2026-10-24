package models4datatug

import (
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"time"
)

// WorkWatchEvent is safe evidence metadata. Native input values never enter
// activity or relationship projections; explicitly allowed values use Context.
type WorkWatchEvent struct {
	ID                string    `json:"id"`
	Namespace         string    `json:"namespace"`
	Project           string    `json:"project"`
	Environment       string    `json:"environment"`
	WatchID           string    `json:"watchId"`
	RunID             string    `json:"runId"`
	DefinitionVersion int64     `json:"definitionVersion"`
	Title             string    `json:"title"`
	Kind              string    `json:"kind"`
	Previous          string    `json:"previous"`
	Outcome           string    `json:"outcome"`
	OccurredAt        time.Time `json:"occurredAt"`
	CheckID           string    `json:"checkId"`
	CheckVersion      string    `json:"checkVersion,omitempty"`
	SourceFingerprint string    `json:"sourceFingerprint,omitempty"`
	CheckRunRef       string    `json:"checkRunRef,omitempty"`
}
type WorkWatchObservation struct {
	Value          string    `json:"value"`
	LastKnown      string    `json:"lastKnown"`
	LastRunID      string    `json:"lastRunId,omitempty"`
	LastObservedAt time.Time `json:"lastObservedAt,omitempty"`
	Availability   string    `json:"availability"`
}
type WorkWatchDefinition struct {
	WorkCheckID  string                `json:"workCheckId,omitempty"`
	ID           string                `json:"id"`
	Namespace    string                `json:"namespace"`
	Project      string                `json:"project"`
	Environment  string                `json:"environment"`
	Version      int64                 `json:"version"`
	Title        string                `json:"title"`
	Owner        string                `json:"owner"`
	Visibility   string                `json:"visibility"`
	CheckID      string                `json:"checkId"`
	CheckVersion string                `json:"checkVersion,omitempty"`
	Mode         string                `json:"mode"`
	Lifecycle    string                `json:"lifecycle"`
	Enabled      bool                  `json:"enabled"`
	Observation  *WorkWatchObservation `json:"observation,omitempty"`
}
type WorkWatchContextEntry struct {
	Name      string                       `json:"name"`
	Label     string                       `json:"label"`
	SubjectID string                       `json:"subjectId"`
	Subject   sessioncontext.Subject       `json:"subject"`
	Type      string                       `json:"type"`
	Value     sessioncontext.ValueEnvelope `json:"value"`
}
type WorkWatchContextPreview struct {
	RequiresSharing bool                    `json:"requiresSharing"`
	EventID         string                  `json:"eventId"`
	Scope           sessioncontext.Scope    `json:"scope"`
	Entries         []WorkWatchContextEntry `json:"entries"`
	Omitted         []string                `json:"omitted"`
}
type WorkWatchView struct {
	Deliveries    []WorkWatchDelivery       `json:"deliveries"`
	Notifications []WorkWatchNotification   `json:"notifications"`
	Watches       []WorkWatchDefinition     `json:"watches"`
	Events        []WorkWatchEvent          `json:"events"`
	LinkedItems   []WorkItem                `json:"linkedItems"`
	Contexts      []WorkWatchContextPreview `json:"contexts"`
	Members       []WorkMember              `json:"members"`
	Capabilities  WorkCapabilities          `json:"capabilities"`
	Environments  []WorkEnvironment         `json:"environments"`
}
type WorkWatchDelivery struct {
	ID        string    `json:"id"`
	EventID   string    `json:"eventId,omitempty"`
	WatchID   string    `json:"watchId"`
	Channel   string    `json:"channel"`
	State     string    `json:"state"`
	Attempts  int       `json:"attempts"`
	CreatedAt time.Time `json:"createdAt"`
}
type WorkWatchNotification struct {
	ID        string    `json:"id"`
	EventID   string    `json:"eventId,omitempty"`
	WatchID   string    `json:"watchId"`
	RunID     string    `json:"runId"`
	Title     string    `json:"title"`
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"createdAt"`
	ReadAt    time.Time `json:"readAt,omitempty"`
}
type WorkWatchAction struct {
	SpaceID         string     `json:"spaceID"`
	ProjectID       string     `json:"projectID"`
	OperationID     string     `json:"operationId"`
	Action          string     `json:"action"`
	WatchID         string     `json:"watchId"`
	EventID         string     `json:"eventId,omitempty"`
	SharePersonal   bool       `json:"sharePersonal"`
	Draft           *WorkDraft `json:"draft,omitempty"`
	ItemID          string     `json:"itemId,omitempty"`
	ExpectedVersion int64      `json:"expectedVersion,omitempty"`
}
type WorkWatchEvidence struct {
	ID              string         `json:"id"`
	ItemID          string         `json:"itemId"`
	WatchID         string         `json:"watchId"`
	Event           WorkWatchEvent `json:"event"`
	ImportedAt      time.Time      `json:"importedAt"`
	ImportedBy      string         `json:"importedBy"`
	SharedBy        string         `json:"sharedBy,omitempty"`
	ContextEntryIDs []string       `json:"contextEntryIds"`
}
