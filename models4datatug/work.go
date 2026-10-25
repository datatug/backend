package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

const WorkItemsCollection = "workItems"
const WorkActivityCollection = "workActivity"
const WorkLinksCollection = "workLinks"
const WorkReceiptsCollection = "workReceipts"
const WorkControlCollection = "workControl"

var ErrInvalidWork = errors.New("invalid work item")
var ErrWorkTransition = errors.New("invalid work transition")

// WorkItem is the sole current authority for operational work metadata.
// Source artefacts and immutable specialised evidence are referenced, not owned.
type WorkItem struct {
	ID                string          `json:"id"`
	SpaceID           string          `json:"spaceID"`
	ProjectID         string          `json:"projectID"`
	Type              string          `json:"type"`
	Title             string          `json:"title"`
	Description       string          `json:"description,omitempty"`
	OwnerID           string          `json:"ownerId"`
	AssigneeIDs       []string        `json:"assigneeIds"`
	PrimaryAssigneeID string          `json:"primaryAssigneeId,omitempty"`
	Status            string          `json:"status"`
	Lifecycle         string          `json:"lifecycle"`
	Priority          string          `json:"priority"`
	DueAt             *time.Time      `json:"dueAt,omitempty"`
	Criteria          string          `json:"criteria,omitempty"`
	Closure           *WorkClosure    `json:"closure,omitempty"`
	ContextSessionID  string          `json:"contextSessionId"`
	ParentID          string          `json:"parentId,omitempty"`
	Inheritance       string          `json:"inheritance,omitempty"`
	Version           int64           `json:"version"`
	CreatedBy         string          `json:"createdBy"`
	CreatedAt         time.Time       `json:"createdAt"`
	UpdatedAt         time.Time       `json:"updatedAt"`
	Incident          *WorkIncident   `json:"incident,omitempty"`
	Case              *WorkCase       `json:"case,omitempty"`
	Postmortem        *WorkPostmortem `json:"postmortem,omitempty"`
	// PostmortemRef is the denormalised presence and review state of the one
	// postmortem attached to this incident or case. It is maintained in the
	// same transaction as the postmortem item and its report transitions.
	PostmortemRef *WorkPostmortemRef `json:"postmortemRef,omitempty"`
}

// WorkPostmortemRef is the parent-side projection of the attached postmortem.
// State is one of draft, in_review, approved, closed or published.
type WorkPostmortemRef struct {
	ID        string    `json:"id"`
	ParentID  string    `json:"parentId,omitempty"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type WorkClosure struct {
	Summary string    `json:"summary"`
	ActorID string    `json:"actorId"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome,omitempty"`
}
type WorkIncident struct {
	Severity    string                 `json:"severity"`
	Impact      string                 `json:"impact,omitempty"`
	Environment string                 `json:"environment"`
	ReportedAt  time.Time              `json:"reportedAt"`
	DetectedAt  *time.Time             `json:"detectedAt,omitempty"`
	ResolvedAt  *time.Time             `json:"resolvedAt,omitempty"`
	LegacyRef   *incidents.IncidentRef `json:"legacyRef,omitempty"`
}
type WorkCase struct {
	LegacyCaseID string   `json:"legacyCaseId,omitempty"`
	ScenarioIDs  []string `json:"scenarioIds,omitempty"`
}

// WorkDraft is the only create/edit payload. Server identity, lifecycle,
// version, timestamps and context association cannot be set through this type.
type WorkDraft struct {
	Type              string     `json:"type"`
	Title             string     `json:"title"`
	Description       string     `json:"description,omitempty"`
	OwnerID           string     `json:"ownerId,omitempty"`
	AssigneeIDs       []string   `json:"assigneeIds,omitempty"`
	PrimaryAssigneeID string     `json:"primaryAssigneeId,omitempty"`
	Priority          string     `json:"priority"`
	DueAt             *time.Time `json:"dueAt,omitempty"`
	Criteria          string     `json:"criteria,omitempty"`
	Severity          string     `json:"severity,omitempty"`
	Impact            string     `json:"impact,omitempty"`
	Environment       string     `json:"environment,omitempty"`
}

// WorkTarget preserves source scope; an ID alone is not an artefact identity.
type WorkTarget struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	StoreID     string `json:"storeId,omitempty"`
	ProjectID   string `json:"projectId,omitempty"`
	Folder      string `json:"folder,omitempty"`
	Environment string `json:"environment,omitempty"`
}
type WorkLink struct {
	Deleted   bool       `json:"deleted,omitempty"`
	ID        string     `json:"id"`
	SourceID  string     `json:"sourceId"`
	Relation  string     `json:"relation"`
	Target    WorkTarget `json:"target"`
	CreatedBy string     `json:"createdBy"`
	CreatedAt time.Time  `json:"createdAt"`
}
type WorkActivity struct {
	ID      string       `json:"id"`
	ItemID  string       `json:"itemId"`
	Version int64        `json:"version"`
	ActorID string       `json:"actorId"`
	Action  string       `json:"action"`
	Fields  []string     `json:"fields,omitempty"`
	Comment string       `json:"comment,omitempty"`
	Summary string       `json:"summary,omitempty"`
	Outcome string       `json:"outcome,omitempty"`
	Changes []WorkChange `json:"changes,omitempty"`
	At      time.Time    `json:"at"`
}
type WorkChange struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// All commands are scoped and idempotent; the HTTP boundary rejects fields not
// applicable to the chosen action. Principal identity is never a JSON field.
type WorkAction struct {
	EarlyDraft           bool                      `json:"earlyDraft,omitempty"`
	SpaceID              string                    `json:"spaceID"`
	ProjectID            string                    `json:"projectID"`
	OperationID          string                    `json:"operationId"`
	Action               string                    `json:"action"`
	ItemID               string                    `json:"itemId,omitempty"`
	ExpectedVersion      int64                     `json:"expectedVersion,omitempty"`
	Draft                *WorkDraft                `json:"draft,omitempty"`
	Status               string                    `json:"status,omitempty"`
	Summary              string                    `json:"summary,omitempty"`
	Outcome              string                    `json:"outcome,omitempty"`
	CriteriaAccepted     bool                      `json:"criteriaAccepted,omitempty"`
	Comment              string                    `json:"comment,omitempty"`
	Relation             string                    `json:"relation,omitempty"`
	Target               *WorkTarget               `json:"target,omitempty"`
	LinkID               string                    `json:"linkId,omitempty"`
	ParentID             string                    `json:"parentId,omitempty"`
	ParentVersion        int64                     `json:"parentVersion,omitempty"`
	Inheritance          string                    `json:"inheritance,omitempty"`
	ContextScope         *sessioncontext.Scope     `json:"contextScope,omitempty"`
	ContextCommand       *sessioncontext.Command   `json:"contextCommand,omitempty"`
	ProposalID           string                    `json:"proposalId,omitempty"`
	TargetItemID         string                    `json:"targetItemId,omitempty"`
	TargetVersion        int64                     `json:"targetVersion,omitempty"`
	SourceSessionVersion int64                     `json:"sourceSessionVersion,omitempty"`
	TargetSessionVersion int64                     `json:"targetSessionVersion,omitempty"`
	Selection            []sessioncontext.EntryRef `json:"selection,omitempty"`
}
type WorkProposal struct {
	ID                   string                    `json:"id"`
	SourceID             string                    `json:"sourceId"`
	TargetID             string                    `json:"targetId"`
	SourceVersion        int64                     `json:"sourceVersion"`
	TargetVersion        int64                     `json:"targetVersion"`
	SourceSessionVersion int64                     `json:"sourceSessionVersion"`
	TargetSessionVersion int64                     `json:"targetSessionVersion"`
	Selection            []sessioncontext.EntryRef `json:"selection"`
	ActorID              string                    `json:"actorId"`
	State                string                    `json:"state"`
	CreatedAt            time.Time                 `json:"createdAt"`
}
type WorkEnvironment struct {
	EnvironmentID  string        `json:"environmentId"`
	IdentityDomain string        `json:"identityDomain"`
	Title          string        `json:"title"`
	Subjects       []WorkSubject `json:"subjects"`
}
type WorkSubject struct {
	ID      string                 `json:"id"`
	Label   string                 `json:"label"`
	Subject sessioncontext.Subject `json:"subject"`
	Type    string                 `json:"type"`
	Shape   string                 `json:"shape"`
}
type WorkMember struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Role  string `json:"role"`
}
type WorkCapabilities struct {
	CanRead     bool     `json:"canRead"`
	CanCreate   bool     `json:"canCreate"`
	CanEdit     bool     `json:"canEdit"`
	CanAssign   bool     `json:"canAssign"`
	CanContext  bool     `json:"canContext"`
	Transitions []string `json:"transitions"`
}
type WorkDetail struct {
	WatchEvidence      []WorkWatchEvidence      `json:"watchEvidence"`
	HasEarlierActivity bool                     `json:"hasEarlierActivity,omitempty"`
	Item               WorkItem                 `json:"item"`
	Links              []WorkLink               `json:"links"`
	RelatedItems       []WorkRelatedItem        `json:"relatedItems"`
	Activity           []WorkActivity           `json:"activity"`
	Members            []WorkMember             `json:"members"`
	Capabilities       WorkCapabilities         `json:"capabilities"`
	Context            *sessioncontext.Snapshot `json:"context,omitempty"`
	Environments       []WorkEnvironment        `json:"environments"`
	Proposals          []WorkProposal           `json:"proposals"`
	ExecutionSessionID string                   `json:"executionSessionId,omitempty"`
}

// WorkRelatedItem is a read projection of current canonical metadata, never a
// second persisted copy of a related item's title or lifecycle.
type WorkRelatedItem struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
}
type WorkPage struct {
	Items        []WorkItem        `json:"items"`
	NextCursor   string            `json:"nextCursor,omitempty"`
	HasMore      bool              `json:"hasMore"`
	Members      []WorkMember      `json:"members"`
	Capabilities WorkCapabilities  `json:"capabilities"`
	Environments []WorkEnvironment `json:"environments"`
	// ParentBriefs carries the id, type and title of the parents referenced by
	// the returned items, so a list can show the parent without a second read.
	ParentBriefs map[string]WorkParentBrief `json:"parentBriefs,omitempty"`
}

// WorkParentBrief is a read-only projection of one parent Work item.
type WorkParentBrief struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

var workTransitions = map[string]map[string][]string{
	"incident": {
		"open":          {"investigating", "mitigating"},
		"investigating": {"mitigating", "recovering"},
		"mitigating":    {"investigating", "recovering"},
		"recovering":    {"investigating", "resolved"},
		"resolved":      {"watching", "closed", "investigating"},
		"watching":      {"investigating", "closed"},
		"closed":        {"investigating"},
	},
	"case":       {"active": {"closed", "archived"}, "closed": {"active", "archived"}, "archived": {"active"}},
	"postmortem": {"draft": {"in-review"}, "in-review": {"draft", "approved"}, "approved": {"draft", "closed"}, "closed": {"draft"}},
	"task":       {"open": {"in-progress", "cancelled"}, "in-progress": {"blocked", "done", "cancelled"}, "blocked": {"in-progress", "cancelled"}, "done": {"open"}, "cancelled": {"open"}},
}

func WorkTransitions(kind, status string) []string {
	return append([]string{}, workTransitions[kind][status]...)
}
func WorkLifecycle(kind, status string) string {
	if _, ok := workTransitions[kind][status]; !ok {
		return ""
	}
	switch status {
	case "open", "draft":
		return "open"
	case "closed", "resolved", "done", "cancelled":
		return "done"
	case "archived":
		return "archived"
	default:
		return "active"
	}
}
func (w WorkItem) Overdue(now time.Time) bool {
	category := WorkLifecycle(w.Type, w.Status)
	return category != "" && category != "done" && category != "archived" && w.DueAt != nil && w.DueAt.Before(now)
}
func (w WorkItem) Participant(actor string) bool {
	return actor != "" && (w.OwnerID == actor || slices.Contains(w.AssigneeIDs, actor))
}

func (d WorkDraft) Validate() error {
	if workTransitions[d.Type] == nil || strings.TrimSpace(d.Title) == "" || utf8.RuneCountInString(d.Title) > 256 || len(d.Description) > 16<<10 || len(d.Criteria) > 16<<10 || len(d.Impact) > 4096 || !slices.Contains([]string{"low", "normal", "high", "urgent"}, d.Priority) || len(d.AssigneeIDs) > 20 {
		return ErrInvalidWork
	}
	if d.OwnerID != "" && !validWorkActor(d.OwnerID) {
		return ErrInvalidWork
	}
	seen := map[string]bool{}
	for _, id := range d.AssigneeIDs {
		if !validWorkActor(id) || seen[id] {
			return ErrInvalidWork
		}
		seen[id] = true
	}
	if len(seen) > 0 && !seen[d.PrimaryAssigneeID] || len(seen) == 0 && d.PrimaryAssigneeID != "" {
		return ErrInvalidWork
	}
	if d.DueAt != nil && (d.DueAt.IsZero() || d.DueAt.Year() < 2000 || d.DueAt.Year() > 9999) {
		return ErrInvalidWork
	}
	if d.Type == "incident" {
		if !slices.Contains([]string{"critical", "major", "minor", "informational"}, d.Severity) || ValidateSharedProjectIdentifier(d.Environment) != nil {
			return ErrInvalidWork
		}
	} else if d.Severity != "" || d.Impact != "" {
		return ErrInvalidWork
	}
	return nil
}
func validWorkActor(actor string) bool {
	return strings.TrimSpace(actor) == actor && len(actor) > 0 && len(actor) <= 128 && !strings.ContainsAny(actor, "/\\\x00\r\n")
}

// Transition validates lifecycle only. The facade must additionally verify
// current roles and Incident resolution evidence in its transaction.
func (w *WorkItem) Transition(status, summary, outcome, actor string, criteriaAccepted bool, now time.Time) error {
	if !slices.Contains(WorkTransitions(w.Type, w.Status), status) || strings.TrimSpace(summary) == "" || len(summary) > 4096 || !validWorkActor(actor) || now.IsZero() || outcome != "" && (w.Type != "incident" || status != "resolved" && status != "watching" && status != "closed") {
		return ErrWorkTransition
	}
	closing := WorkLifecycle(w.Type, status) == "done"
	if closing && w.Criteria != "" && !criteriaAccepted {
		return ErrWorkTransition
	}
	if w.Type == "incident" && (status == "resolved" || status == "watching" || status == "closed") && !slices.Contains([]string{"resolved", "false-alarm", "accepted", "handed-off", "unresolved"}, outcome) {
		return ErrWorkTransition
	}
	previous := w.Lifecycle
	reopening := w.Type == "incident" && status == "investigating" && (w.Status == "resolved" || w.Status == "watching" || w.Status == "closed")
	w.Status, w.Lifecycle = status, WorkLifecycle(w.Type, status)
	if closing || w.Type == "incident" && status == "watching" {
		w.Closure = &WorkClosure{Summary: strings.TrimSpace(summary), ActorID: actor, At: now.UTC(), Outcome: outcome}
	} else if reopening || previous == "done" || previous == "archived" {
		w.Closure = nil
	}
	if w.Incident != nil {
		switch status {
		case "resolved":
			at := now.UTC()
			w.Incident.ResolvedAt = &at
		case "investigating":
			w.Incident.ResolvedAt = nil
		}
	}
	return nil
}

func WorkLinkID(source, relation string, target WorkTarget) string {
	if target.Kind == "work" && (relation == "related" || relation == "duplicates") && target.ID < source {
		source, target.ID = target.ID, source
	}
	b, _ := json.Marshal([]any{source, relation, target})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type WorkActivityPage struct {
	Items      []WorkActivity `json:"items"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

type WorkArtifactLinks struct {
	Items []WorkItem `json:"items"`
	Links []WorkLink `json:"links"`
}
