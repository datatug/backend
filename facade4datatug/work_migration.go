package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

const workLegacyMappings = "workLegacyMappings"
const workLegacyOriginals = "workLegacyOriginals"
const workMigrationControlID = "migration_v1"

var ErrWorkMigrationRequired = fmt.Errorf("%w: work migration or canonical work mutation required", ErrDetectiveConflict)

type WorkMigrationEntry struct {
	Kind          string `json:"kind"`
	SourceID      string `json:"sourceId"`
	SourceVersion int64  `json:"sourceVersion"`
	SourceSHA256  string `json:"sourceSha256"`
	WorkID        string `json:"workId"`
	Environment   string `json:"environment,omitempty"`
}
type WorkMigrationReport struct {
	SchemaVersion         int                  `json:"schemaVersion"`
	Digest                string               `json:"digest"`
	State                 string               `json:"state"`
	Cases                 int                  `json:"cases"`
	Incidents             int                  `json:"incidents"`
	RelatedLinks          int                  `json:"relatedLinks"`
	UnresolvedLegacyLinks int                  `json:"unresolvedLegacyLinks"`
	Imported              int                  `json:"imported"`
	Entries               []WorkMigrationEntry `json:"entries"`
}
type workMigrationControl struct {
	SchemaVersion         int    `json:"schemaVersion"`
	State                 string `json:"state"`
	Digest                string `json:"digest"`
	Cursor                int    `json:"cursor"`
	Total                 int    `json:"total"`
	Actor                 string `json:"actor"`
	Cases                 int    `json:"cases"`
	Incidents             int    `json:"incidents"`
	RelatedLinks          int    `json:"relatedLinks"`
	UnresolvedLegacyLinks int    `json:"unresolvedLegacyLinks"`
}
type workMigrationSource struct {
	entry     WorkMigrationEntry
	payload   json.RawMessage
	updatedAt time.Time
}

// WorkLegacyID is stable, bounded and valid under the backend identifier grammar.
func WorkLegacyID(kind, legacyID string) string {
	if kind == "case" && detectiveID(legacyID) && len(legacyID) <= 123 {
		return "case_" + legacyID
	}
	return kind + "_" + workHash([]string{kind, legacyID})
}
func workMigrationMappingID(kind, id string) string { return workHash([]string{kind, id}) }

func readWorkMigrationControl(ctx context.Context, tx dal.ReadTransaction, space, project string) (workMigrationControl, int64, error) {
	r, d, e := readDetectiveDocument(ctx, tx, space, project, m.WorkControlCollection, workMigrationControlID)
	if e != nil {
		return workMigrationControl{}, 0, e
	}
	if !r.Exists() {
		return workMigrationControl{}, 0, nil
	}
	var c workMigrationControl
	if json.Unmarshal(d.Payload, &c) != nil || c.SchemaVersion != 1 || (c.State != "migrating" && c.State != "ready") || c.Cursor < 0 || c.Cursor > c.Total {
		return c, 0, ErrDetectiveUnavailable
	}
	return c, d.Revision, nil
}

// admitCanonicalCreate establishes one authority before the first Work item is
// committed. Legacy writers read this same gate, so their concurrent creation
// must serialize with the inventory query and gate write in the enclosing tx.
// Existing migrating gates retain their already-reserved capacity semantics.
func (u *workUnit) admitCanonicalCreate(ctx context.Context, actor string) error {
	_, version, err := readWorkMigrationControl(ctx, u.tx, u.space, u.project)
	if err != nil {
		return err
	}
	if version > 0 {
		return nil
	}
	sources, inventory, err := workMigrationInventory(ctx, u.tx, u.space, u.project)
	if err != nil {
		return err
	}
	if len(sources) != 0 {
		return ErrWorkMigrationRequired
	}
	control := workMigrationControl{SchemaVersion: 1, State: "ready", Digest: inventory.Digest, Actor: actor}
	return u.put(ctx, m.WorkControlCollection, workMigrationControlID, 1, control)
}

func workMigrationInventory(ctx context.Context, tx dal.ReadTransaction, space, project string) ([]workMigrationSource, WorkMigrationReport, error) {
	sources := []workMigrationSource{}
	report := WorkMigrationReport{SchemaVersion: 1, State: "planned", Entries: []WorkMigrationEntry{}}
	for _, collection := range []string{m.DetectiveCasesCollection, m.DetectiveIncidentRecordsCollection} {
		err := listDetectiveDocumentsWithID(ctx, tx, space, project, collection, "", 5201, func(id string, _ []byte) error {
			record, doc := m.NewDetectiveDocumentRecord(space, project, collection, id)
			if e := tx.Get(ctx, record); e != nil {
				return e
			}
			// The listing validated this exact document key in the same snapshot.
			raw := doc.Payload
			if doc.WorkItemID != "" {
				kind := "case"
				if collection == m.DetectiveIncidentRecordsCollection {
					kind = "incident"
				}
				mr, md, e := readDetectiveDocument(ctx, tx, space, project, workLegacyMappings, workMigrationMappingID(kind, id))
				if e != nil {
					return e
				}
				if !mr.Exists() {
					return nil
				} // Created directly through canonical Work.
				var mapping WorkMigrationEntry
				if json.Unmarshal(md.Payload, &mapping) != nil || mapping.WorkID != doc.WorkItemID {
					return ErrDetectiveUnavailable
				}
				_, original, e := readDetectiveDocument(ctx, tx, space, project, workLegacyOriginals, workMigrationMappingID(kind, id))
				if e != nil {
					return e
				}
				if workHash(json.RawMessage(original.Payload)) != mapping.SourceSHA256 {
					return ErrDetectiveUnavailable
				}
				sources = append(sources, workMigrationSource{mapping, append(json.RawMessage(nil), original.Payload...), original.UpdatedAt})
				if kind == "case" {
					report.Cases++
				} else {
					report.Incidents++
				}
				return nil
			}
			entry := WorkMigrationEntry{SourceID: id, SourceVersion: doc.Revision, SourceSHA256: workHash(json.RawMessage(raw))}
			if collection == m.DetectiveCasesCollection {
				var c detective.Case
				if json.Unmarshal(raw, &c) != nil || c.ID != id || c.Version != doc.Revision || m.WorkLifecycle("case", c.Status) == "" {
					return ErrDetectiveUnavailable
				}
				entry.Kind = "case"
				entry.WorkID = WorkLegacyID("case", id)
				report.Cases++
			} else {
				var incident incidents.Incident
				if json.Unmarshal(raw, &incident) != nil || incident.Ref.IncidentID != id || incident.Ref.Validate() != nil || incident.LastSeq > math.MaxInt64 || int64(incident.LastSeq) != doc.Revision || m.WorkLifecycle("incident", string(incident.Status)) == "" {
					return ErrDetectiveUnavailable
				}
				// Multi-project ownership must be resolved explicitly, never duplicated.
				if len(incident.Projects) != 1 || incident.Projects[0].StoreID != m.FirestoreStoreID || incident.Projects[0].ProjectID != hostedIncidentProjectScope(space, project) || !detectiveID(incident.Projects[0].Environment) {
					return ErrWorkMigrationRequired
				}
				entry.Kind = "incident"
				entry.WorkID = WorkLegacyID("incident", incident.Ref.String())
				entry.Environment = incident.Projects[0].Environment
				report.Incidents++
			}
			if report.Cases > 200 || report.Incidents > 5000 {
				return ErrDetectiveCapacity
			}
			sources = append(sources, workMigrationSource{entry, append(json.RawMessage(nil), raw...), doc.UpdatedAt})
			return nil
		})
		if err != nil {
			return nil, report, err
		}
	}
	// Incidents precede Cases, so imported links never point at future records.
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].entry.Kind != sources[j].entry.Kind {
			return sources[i].entry.Kind == "incident"
		}
		return sources[i].entry.WorkID < sources[j].entry.WorkID
	})
	incidentIDs := map[string]string{}
	for _, source := range sources {
		if source.entry.Kind == "incident" {
			var item incidents.Incident
			if json.Unmarshal(source.payload, &item) != nil {
				return nil, report, ErrDetectiveUnavailable
			}
			incidentIDs[item.Ref.String()] = source.entry.WorkID
		}
	}
	for _, source := range sources {
		if source.entry.Kind != "case" {
			continue
		}
		var item detective.Case
		if json.Unmarshal(source.payload, &item) != nil {
			return nil, report, ErrDetectiveUnavailable
		}
		if len(item.IncidentRefs) > 20 {
			return nil, report, ErrDetectiveCapacity
		}
		seen := map[string]bool{}
		for _, ref := range item.IncidentRefs {
			if seen[ref] {
				continue
			}
			seen[ref] = true
			if incidentIDs[ref] == "" {
				report.UnresolvedLegacyLinks++
			} else {
				report.RelatedLinks++
			}
		}
	}
	for _, source := range sources {
		report.Entries = append(report.Entries, source.entry)
	}
	report.Digest = workHash(report.Entries)
	return sources, report, nil
}

// PlanMigration is a non-mutating inventory. It deliberately refuses ambiguous
// Incident project placement instead of inventing an authoritative project.
func (s *WorkService) PlanMigration(ctx context.Context, actor, space, project string) (WorkMigrationReport, error) {
	var out WorkMigrationReport
	if s == nil || detectiveScope(actor, space, project) != nil {
		return out, ErrDetectiveUnavailable
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		a, e := s.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		if !a.access.CanManageAssignments {
			return ErrDetectiveUnauthorized
		}
		_, out, e = workMigrationInventory(ctx, tx, space, project)
		if e != nil {
			return e
		}
		control, version, e := readWorkMigrationControl(ctx, tx, space, project)
		if e != nil {
			return e
		}
		if version > 0 {
			if control.Digest != out.Digest {
				return ErrDetectiveConflict
			}
			out.State = control.State
			out.Imported = control.Cursor
		}
		return nil
	})
	return out, err
}

// MigrateLegacy imports at most 20 records atomically per call. The supplied
// plan digest binds every source version and payload. Repeated calls resume the
// committed cursor; changed sources fail closed. Every legacy writer MUST read
// workLegacyAuthority in its transaction before this method is enabled.
func (s *WorkService) MigrateLegacy(ctx context.Context, actor, space, project, digest string) (WorkMigrationReport, error) {
	var out WorkMigrationReport
	if s == nil || detectiveScope(actor, space, project) != nil || len(digest) != 64 {
		return out, ErrDetectiveInvalid
	}
	envs, err := s.environments(ctx, actor, space, project)
	if err != nil {
		return out, err
	}
	if len(envs) == 0 {
		return out, ErrDetectiveUnavailable
	}
	repo, err := s.guardedContextRepository(actor, space, project)
	if err != nil {
		return out, err
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		a, e := s.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		if !a.access.CanManageAssignments {
			return ErrDetectiveUnauthorized
		}
		if e = s.project.verifyQueryProjectWriteService(ctx, tx, a.access, s.project.now().UTC()); e != nil {
			return e
		}
		control, controlVersion, e := readWorkMigrationControl(ctx, tx, space, project)
		if e != nil {
			return e
		}
		if controlVersion > 0 && control.Digest != digest {
			return ErrDetectiveConflict
		}
		if control.State == "ready" {
			out = WorkMigrationReport{SchemaVersion: 1, State: "ready", Digest: digest, Imported: control.Cursor, Cases: control.Cases, Incidents: control.Incidents, RelatedLinks: control.RelatedLinks, UnresolvedLegacyLinks: control.UnresolvedLegacyLinks, Entries: []WorkMigrationEntry{}}
			return nil
		}
		sources, report, e := workMigrationInventory(ctx, tx, space, project)
		if e != nil {
			return e
		}
		if report.Digest != digest {
			return ErrDetectiveConflict
		}
		if controlVersion == 0 {
			control = workMigrationControl{SchemaVersion: 1, State: "migrating", Digest: digest, Total: len(sources), Actor: actor, Cases: report.Cases, Incidents: report.Incidents, RelatedLinks: report.RelatedLinks, UnresolvedLegacyLinks: report.UnresolvedLegacyLinks}
		}
		if control.Total != len(sources) {
			return ErrDetectiveConflict
		}
		at := dal.NormalizeTime(s.project.now().UTC())
		u := &workUnit{tx: tx, space: space, project: project, at: at}
		u.persistReferences, e = prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.FirestoreStoreID, SpaceID: space, Project: project}, at)
		if e != nil {
			return e
		}
		// Repository construction succeeded above and this callback owns a
		// nonnil DALGO transaction; these are the adapter's only preconditions.
		buffer, _ := repo.BufferInTransaction(tx)
		// Reserve transaction space for both original and stripped extension,
		// canonical records, audit, bag records and up to 20 relationships/item.
		// Limit estimated writes to 4 MiB before the provider's 10 MiB request cap.
		end, estimatedBytes := control.Cursor, 0
		for end < len(sources) && end < control.Cursor+20 {
			cost := 2*len(sources[end].payload) + 36*1024
			if end > control.Cursor && estimatedBytes+cost > 4*1024*1024 {
				break
			}
			estimatedBytes += cost
			end++
		}
		// Reserve the full import once so later canonical creates cannot consume
		// remaining migration capacity and strand an in-progress migration.
		if controlVersion == 0 {
			if e = u.reserveItems(ctx, len(sources)); e != nil {
				return e
			}
		}
		incidentIDs := map[string]string{}
		for _, source := range sources {
			if source.entry.Kind == "incident" {
				var incident incidents.Incident
				// Inventory validated these copied, immutable bytes as an Incident.
				_ = json.Unmarshal(source.payload, &incident)
				incidentIDs[incident.Ref.String()] = source.entry.WorkID
			}
		}
		graphRecord, graphDoc, e := readDetectiveDocument(ctx, tx, space, project, m.WorkControlCollection, "graph")
		if e != nil {
			return e
		}
		graphVersion := int64(1)
		if graphRecord.Exists() {
			graphVersion = graphDoc.Revision + 1
		}
		linksChanged := false
		relatedCounts := map[string]int{}
		reserveLink := func(id string) error {
			n, known := relatedCounts[id]
			if !known {
				if e := listWorkRelated(ctx, tx, space, project, m.WorkLinksCollection, id, 201, func([]byte) error { n++; return nil }); e != nil {
					return e
				}
			}
			if n >= 200 {
				return ErrDetectiveCapacity
			}
			relatedCounts[id] = n + 1
			return nil
		}
		for _, source := range sources[control.Cursor:end] {
			wr, _, e := readDetectiveDocument(ctx, tx, space, project, m.WorkItemsCollection, source.entry.WorkID)
			if e != nil {
				return e
			}
			if wr.Exists() {
				return ErrDetectiveConflict
			}
			mapID := workMigrationMappingID(source.entry.Kind, source.entry.SourceID)
			mapping, _, e := readDetectiveDocument(ctx, tx, space, project, workLegacyMappings, mapID)
			if e != nil {
				return e
			}
			if mapping.Exists() {
				return ErrDetectiveConflict
			}
			original, _, e := readDetectiveDocument(ctx, tx, space, project, workLegacyOriginals, mapID)
			if e != nil {
				return e
			}
			if original.Exists() {
				return ErrDetectiveConflict
			}
			item, e := workItemFromLegacy(source, actor, space, project, at)
			if e != nil {
				return e
			}
			if item.Incident != nil {
				var created incidents.Event
				if e = readDetectiveTyped(ctx, tx, space, project, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(source.entry.SourceID, 1), &created); e != nil {
					return e
				}
				if created.Type != incidents.EventIncidentCreated || created.Incident != *item.Incident.LegacyRef {
					return ErrDetectiveUnavailable
				}
				item.CreatedAt = created.At
				item.Incident.ReportedAt = created.At
				if item.Incident.ResolvedAt != nil {
					var legacy incidents.Incident
					// workItemFromLegacy already decoded this immutable Incident payload.
					_ = json.Unmarshal(source.payload, &legacy)
					found := false
					if legacy.LastSeq > hostedIncidentMaxEvents {
						return ErrDetectiveCapacity
					}
					for seq := uint64(2); seq <= legacy.LastSeq; seq++ {
						var event incidents.Event
						if e = readDetectiveTyped(ctx, tx, space, project, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(source.entry.SourceID, seq), &event); e != nil {
							return e
						}
						if event.ID == legacy.ResolutionEventID && event.Type == incidents.EventIncidentResolved {
							resolvedAt := event.At
							item.Incident.ResolvedAt = &resolvedAt
							found = true
							break
						}
					}
					if !found {
						return ErrDetectiveUnavailable
					}
				}
			}
			scope := sessioncontext.Scope{EnvironmentID: envs[0].EnvironmentID, IdentityDomain: envs[0].IdentityDomain}
			if item.Incident != nil {
				found := false
				for _, env := range envs {
					if env.EnvironmentID == item.Incident.Environment {
						scope = sessioncontext.Scope{EnvironmentID: env.EnvironmentID, IdentityDomain: env.IdentityDomain}
						found = true
						break
					}
				}
				if !found {
					return ErrDetectiveUnauthorized
				}
			}
			// Inventory and scope admission established safe derived IDs and a
			// nonempty creator/project; the repository already validated the
			// mounted database ID. Buffer and policy are nonnil here.
			service, p, _ := s.workContext(buffer, actor, item, envs, true)
			_, e = service.Execute(ctx, p, sessioncontext.Command{OpID: "migrate_" + workHash(source.entry.WorkID), Action: "createSession", SessionID: item.ContextSessionID, DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, BagID: "wb_" + workHash(item.ID), Title: item.Title, Scope: &scope})
			if e != nil {
				return e
			}
			// Store original bytes separately; no wrapper can push a maximum-sized
			// legacy payload over the existing document-size contract.
			if e = u.put(ctx, workLegacyOriginals, mapID, source.entry.SourceVersion, source.payload); e != nil {
				return e
			}
			if e = u.put(ctx, workLegacyMappings, mapID, 1, source.entry); e != nil {
				return e
			}
			if e = u.put(ctx, m.WorkItemsCollection, item.ID, 1, item); e != nil {
				return e
			}
			collection := m.DetectiveCasesCollection
			if source.entry.Kind == "incident" {
				collection = m.DetectiveIncidentRecordsCollection
			}
			if e = u.putExtension(ctx, collection, source.entry.SourceID, item.ID, source.entry.SourceVersion, source.payload); e != nil {
				return e
			}
			if item.Case != nil {
				var legacy detective.Case
				// workItemFromLegacy already decoded this immutable Case payload.
				_ = json.Unmarshal(source.payload, &legacy)
				seen := map[string]bool{}
				for _, ref := range legacy.IncidentRefs {
					targetID := incidentIDs[ref]
					if targetID == "" || seen[targetID] {
						continue
					}
					seen[targetID] = true
					// Inventory sorts every Incident before every Case. A Case in this
					// batch therefore links only to prior or same-batch Incidents.
					if e = reserveLink(item.ID); e != nil {
						return e
					}
					if e = reserveLink(targetID); e != nil {
						return e
					}
					link := m.WorkLink{SourceID: item.ID, Relation: "related", Target: m.WorkTarget{Kind: "work", ID: targetID}, CreatedBy: actor, CreatedAt: at}
					link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
					r, _, e := readDetectiveDocument(ctx, tx, space, project, m.WorkLinksCollection, link.ID)
					if e != nil {
						return e
					}
					if r.Exists() {
						return ErrDetectiveConflict
					}
					if e = u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
						return e
					}
					linksChanged = true
				}
			}
			eventID := workHash([]string{"migration", item.ID})
			if e = u.put(ctx, m.WorkActivityCollection, eventID, 1, m.WorkActivity{ID: eventID, ItemID: item.ID, Version: 1, ActorID: actor, Action: "migrated", Fields: []string{"legacy-reference", "contextSessionId"}, At: at}); e != nil {
				return e
			}
		}
		if linksChanged {
			if e = u.put(ctx, m.WorkControlCollection, "graph", graphVersion, struct {
				Generation int64 `json:"generation"`
			}{graphVersion}); e != nil {
				return e
			}
		}
		control.Cursor = end
		if end == len(sources) {
			control.State = "ready"
		}
		if e = u.put(ctx, m.WorkControlCollection, workMigrationControlID, controlVersion+1, control); e != nil {
			return e
		}
		if e = buffer.PrepareFlush(ctx); e != nil {
			return e
		}
		if e = u.flush(ctx); e != nil {
			return e
		}
		if e = buffer.Flush(ctx); e != nil {
			return e
		}
		out = report
		out.State = control.State
		out.Imported = control.Cursor
		return nil
	})
	return out, err
}

func workItemFromLegacy(source workMigrationSource, actor, space, project string, at time.Time) (m.WorkItem, error) {
	e := source.entry
	item := m.WorkItem{ID: e.WorkID, SpaceID: space, ProjectID: project, Type: e.Kind, OwnerID: actor, AssigneeIDs: []string{}, Priority: "normal", ContextSessionID: "ws_" + workHash(e.WorkID), Version: 1, CreatedBy: actor, CreatedAt: source.updatedAt, UpdatedAt: source.updatedAt}
	switch e.Kind {
	case "case":
		var c detective.Case
		if json.Unmarshal(source.payload, &c) != nil {
			return item, ErrDetectiveUnavailable
		}
		item.Title = c.Title
		item.Status = c.Status
		item.CreatedAt = c.CreatedAt
		item.UpdatedAt = c.UpdatedAt
		item.Case = &m.WorkCase{LegacyCaseID: c.ID, ScenarioIDs: append([]string(nil), c.ScenarioRefs...)}
		if c.Status == "closed" || c.Status == "archived" {
			item.Closure = &m.WorkClosure{Summary: c.ClosureReason, ActorID: actor, At: c.UpdatedAt}
		}
	case "incident":
		var incident incidents.Incident
		if json.Unmarshal(source.payload, &incident) != nil {
			return item, ErrDetectiveUnavailable
		}
		item.Title = incident.Title
		item.Description = incident.Description
		item.Status = string(incident.Status)
		ref := incident.Ref
		item.Incident = &m.WorkIncident{Severity: "informational", Environment: e.Environment, LegacyRef: &ref, ReportedAt: source.updatedAt}
		if incident.Resolution != nil {
			resolvedAt := source.updatedAt
			item.Incident.ResolvedAt = &resolvedAt
		}
		if incident.Status == incidents.StatusResolved || incident.Status == incidents.StatusClosed || incident.Status == incidents.StatusWatching {
			item.Closure = &m.WorkClosure{Summary: "Imported legacy lifecycle; original evidence retained", ActorID: actor, At: source.updatedAt, Outcome: string(incident.Outcome)}
		}
	default:
		return item, ErrDetectiveInvalid
	}
	item.Lifecycle = m.WorkLifecycle(item.Type, item.Status)
	if strings.TrimSpace(item.Title) == "" || item.Lifecycle == "" {
		return item, ErrDetectiveUnavailable
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = at
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	return item, nil
}

// workLegacyAuthority is a same-transaction fence for every legacy mutation.
// All writers read the migration gate; the canonical marker is honored even
// before legacy migration. Returning an item is not permission to mutate it.
func workLegacyAuthority(ctx context.Context, tx dal.ReadTransaction, space, project, kind, id string) (*m.WorkItem, error) {
	control, version, e := readWorkMigrationControl(ctx, tx, space, project)
	if e != nil {
		return nil, e
	}
	if version > 0 && control.State != "ready" {
		return nil, ErrWorkMigrationRequired
	}
	collection := m.DetectiveCasesCollection
	if kind == "incident" {
		collection = m.DetectiveIncidentRecordsCollection
	} else if kind != "case" {
		return nil, ErrDetectiveInvalid
	}
	r, d, e := readDetectiveDocument(ctx, tx, space, project, collection, id)
	if e != nil {
		return nil, e
	}
	if !r.Exists() || d.WorkItemID == "" {
		if version > 0 {
			return nil, ErrWorkMigrationRequired
		}
		return nil, nil
	}
	item, e := readWork(ctx, tx, space, project, d.WorkItemID)
	if e != nil {
		return nil, e
	}
	// readDetectiveDocument hydrated this extension above, checking the same
	// canonical type and legacy identifier in this transaction's snapshot.
	return &item, nil
}
