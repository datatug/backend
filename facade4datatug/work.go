package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

var ErrWorkNotFound = errors.New("work item unavailable")

// WorkEnvironmentCatalog returns admitted source scopes, not source credentials.
type WorkEnvironmentCatalog func(context.Context, string, string, string) ([]m.WorkEnvironment, error)
type WorkService struct {
	watchArtifact workWatchArtifactAdmission
	watch         *workWatchBridge
	project       *SharedProjectService
	mounted       sessioncontext.MountedDatabase
	environments  WorkEnvironmentCatalog
}

func NewWorkService(project *SharedProjectService, mounted sessioncontext.MountedDatabase, environments WorkEnvironmentCatalog) (*WorkService, error) {
	if project == nil || sharedProjectPortAbsent(project.db) || mounted == nil || mounted.DB() == nil || !sameNativePort(project.db, mounted.DB()) || environments == nil {
		return nil, ErrDetectiveUnavailable
	}
	return &WorkService{project: project, mounted: mounted, environments: environments}, nil
}

type workAccess struct {
	members []m.WorkMember
	access  sharedProjectQueryAccess
}

// Authorization reads current reciprocal contact linkage in this transaction.
// Neither item assignment nor a supplied member ID creates project access.
func (s *WorkService) access(ctx context.Context, tx dal.ReadTransaction, actor, space, project string) (workAccess, error) {
	var result workAccess
	if detectiveScope(actor, space, project) != nil {
		return result, ErrDetectiveInvalid
	}
	a, err := s.project.readSharedProjectQueryAccess(ctx, tx, actor, space, project, false)
	if err != nil {
		if record.IsNotFound(err) {
			return result, ErrDetectiveUnauthorized
		}
		return result, err
	}
	result.access = a
	pr, p := m.NewSharedLinkedProjectRecord(space, project)
	if err = tx.Get(ctx, pr); err != nil {
		return result, err
	}
	ref := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(space), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: project}}
	// Both paid and demo access above already validated this identical graph
	// and role catalog in the same transaction snapshot.
	contacts, _ := readProjectContactRoles(ref.SpaceID, p.WithRelatedAndIDs, s.project.ownerLinks.catalog)
	seen := map[string]bool{}
	for contact, roles := range contacts {
		if contact.SpaceID != ref.SpaceID || len(roles) == 0 {
			continue
		}
		state, e := s.project.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, contact)
		if e != nil {
			return result, ErrDetectiveUnavailable
		}
		if !state.Exists || !state.Active || state.UserID == "" || state.Ref != contact {
			continue
		}
		if seen[state.UserID] {
			return result, ErrDetectiveUnauthorized
		}
		cr, graph := m.NewProjectContactLinkageRecord(contact)
		if e = tx.Get(ctx, cr); e != nil || graph.Validate() != nil {
			return result, ErrDetectiveUnavailable
		}
		edge, e := graphItem(*graph, contact.SpaceID, ref)
		if e != nil || !reflect.DeepEqual(rolesOf(edge, false), roles) {
			return result, ErrDetectiveUnauthorized
		}
		role := "viewer"
		if slices.Contains(roles, "owner") {
			role = "owner"
		} else if slices.Contains(roles, "contributor") {
			role = "contributor"
		}
		// Private demo grants remain creator-bound; do not turn contact presence
		// into authority to share a personal demo with another actor.
		if a.Demo && state.UserID != actor {
			continue
		}
		seen[state.UserID] = true
		title := strings.TrimSpace(state.Title)
		if title == "" {
			title = state.UserID
		}
		result.members = append(result.members, m.WorkMember{ID: state.UserID, Title: title, Role: role})
		if state.UserID == actor && role == "owner" {
			result.access.CanManageAssignments = true
		}
	}
	sort.Slice(result.members, func(i, j int) bool { return result.members[i].ID < result.members[j].ID })
	return result, nil
}

func (a workAccess) capabilities(actor string, item *m.WorkItem) m.WorkCapabilities {
	c := m.WorkCapabilities{CanRead: true, CanCreate: a.access.CanSave, CanAssign: a.access.CanManageAssignments, Transitions: []string{}}
	if item != nil {
		c.CanEdit = a.access.CanSave && (a.access.CanManageAssignments || item.Participant(actor))
		c.CanContext = c.CanEdit && item.Lifecycle != "archived"
		if c.CanEdit && item.Type != "postmortem" && (item.Type != "incident" || item.OwnerID == actor || a.access.CanManageAssignments) {
			c.Transitions = m.WorkTransitions(item.Type, item.Status)
		}
	}
	return c
}

type WorkFilter struct {
	Type, Owner, Assignee, Status, Priority, Due, Search, Cursor string
	// Parent narrows the list to the direct children of one Work item.
	Parent string
	// Postmortem filters incident/case items by their attached postmortem:
	// none, any, or one of the postmortemRefStates values.
	Postmortem string
	Limit      int
}
type workCursor struct {
	Binding, ID string
	At          time.Time
}

func workHash(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *WorkService) List(ctx context.Context, actor, space, project string, f WorkFilter) (m.WorkPage, error) {
	out := m.WorkPage{Items: []m.WorkItem{}, Members: []m.WorkMember{}}
	if s == nil || detectiveScope(actor, space, project) != nil || len(f.Search) > 256 || f.Limit < 0 || f.Limit > 100 || f.Due != "" && f.Due != "overdue" && f.Due != "scheduled" && f.Due != "none" {
		return out, ErrDetectiveInvalid
	}
	if f.Type != "" && !slices.Contains([]string{"incident", "case", "task", "postmortem"}, f.Type) || f.Priority != "" && !slices.Contains([]string{"low", "normal", "high", "urgent"}, f.Priority) {
		return out, ErrDetectiveInvalid
	}
	if f.Postmortem != "" && f.Postmortem != "none" && f.Postmortem != "any" && !slices.Contains(postmortemRefStates, f.Postmortem) || f.Parent != "" && !detectiveID(f.Parent) {
		return out, ErrDetectiveInvalid
	}
	if f.Status != "" {
		valid := false
		for _, kind := range []string{"incident", "case", "task", "postmortem"} {
			if (f.Type == "" || f.Type == kind) && m.WorkLifecycle(kind, f.Status) != "" {
				valid = true
			}
		}
		if !valid {
			return out, ErrDetectiveInvalid
		}
	}
	if f.Limit == 0 {
		f.Limit = 50
	}
	var cursor workCursor
	filters := f
	filters.Cursor = ""
	binding := workHash([]any{actor, space, project, filters})
	if f.Cursor != "" {
		b, e := base64.RawURLEncoding.DecodeString(f.Cursor)
		if e != nil || json.Unmarshal(b, &cursor) != nil || cursor.Binding != binding {
			return out, ErrDetectiveInvalid
		}
	}
	envs, _ := s.environments(ctx, actor, space, project)
	var err error
	out.Environments = envs
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		a, e := s.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		out.Members = a.members
		s.applyWriteCapability(ctx, tx, &a)
		out.Capabilities = a.capabilities(actor, nil)
		all := []m.WorkItem{}
		e = listDetectiveDocuments(ctx, tx, space, project, m.WorkItemsCollection, "", 5001, func(raw []byte) error {
			var item m.WorkItem
			if json.Unmarshal(raw, &item) != nil || item.SpaceID != space || item.ProjectID != project {
				return ErrDetectiveUnavailable
			}
			all = append(all, item)
			return nil
		})
		if e != nil {
			return e
		}
		if len(all) > 5000 {
			return ErrDetectiveCapacity
		}
		refs := map[string]m.WorkPostmortemRef{}
		if e = listDetectiveDocuments(ctx, tx, space, project, WorkPostmortemRefsCollection, "", 5001, func(raw []byte) error {
			var ref m.WorkPostmortemRef
			if json.Unmarshal(raw, &ref) != nil || ref.ID == "" || ref.ParentID == "" {
				return ErrDetectiveUnavailable
			}
			refs[ref.ParentID] = ref
			return nil
		}); e != nil {
			return e
		}
		derived := map[string]*m.WorkPostmortemRef{}
		for _, item := range all {
			if item.Type != "postmortem" || item.ParentID == "" {
				continue
			}
			if _, ok := refs[item.ParentID]; ok {
				continue
			}
			ref := &m.WorkPostmortemRef{ID: item.ID, ParentID: item.ParentID, State: postmortemState(item), UpdatedAt: item.UpdatedAt}
			if prior := derived[item.ParentID]; prior == nil || ref.UpdatedAt.After(prior.UpdatedAt) || ref.UpdatedAt.Equal(prior.UpdatedAt) && ref.ID < prior.ID {
				derived[item.ParentID] = ref
			}
		}
		for i := range all {
			if ref, ok := refs[all[i].ID]; ok {
				copied := ref
				all[i].PostmortemRef = &copied
			} else if ref := derived[all[i].ID]; ref != nil {
				copied := *ref
				all[i].PostmortemRef = &copied
			}
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].UpdatedAt.Equal(all[j].UpdatedAt) {
				return all[i].ID < all[j].ID
			}
			return all[i].UpdatedAt.After(all[j].UpdatedAt)
		})
		visibility, visibilityErr := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.FirestoreStoreID, SpaceID: space, Project: project}, nil)
		if visibilityErr != nil {
			return visibilityErr
		}
		search := strings.ToLower(strings.TrimSpace(f.Search))
		now := s.project.now().UTC()
		for _, item := range all {
			if ref := (datatug.ProjectObjectRef{Kind: "work", ID: item.ID}); item.Lifecycle == "archived" || visibility.archived[ref] || visibility.deleted[ref] {
				continue
			}
			if cursor.ID != "" && (item.UpdatedAt.After(cursor.At) || item.UpdatedAt.Equal(cursor.At) && item.ID <= cursor.ID) {
				continue
			}
			if f.Type != "" && item.Type != f.Type || f.Owner != "" && item.OwnerID != f.Owner || f.Assignee != "" && !slices.Contains(item.AssigneeIDs, f.Assignee) || f.Status != "" && item.Status != f.Status || f.Priority != "" && item.Priority != f.Priority || search != "" && !strings.Contains(strings.ToLower(item.Title+" "+item.Description), search) || f.Due == "overdue" && !item.Overdue(now) || f.Due == "none" && item.DueAt != nil || f.Due == "scheduled" && item.DueAt == nil || f.Parent != "" && item.ParentID != f.Parent || f.Postmortem != "" && (item.Type != "incident" && item.Type != "case" || !postmortemRefMatches(item.PostmortemRef, f.Postmortem)) {
				continue
			}
			if len(out.Items) == f.Limit {
				out.HasMore = true
				break
			}
			out.Items = append(out.Items, item)
		}
		if out.HasMore {
			last := out.Items[len(out.Items)-1]
			b, _ := json.Marshal(workCursor{binding, last.ID, last.UpdatedAt})
			out.NextCursor = base64.RawURLEncoding.EncodeToString(b)
		}
		if briefs := workParentBriefs(all, out.Items); len(briefs) > 0 {
			out.ParentBriefs = briefs
		}
		return nil
	})
	return out, err
}

// workParentBriefs resolves the parents referenced by one page from the items
// already read for the list, so showing a parent never adds a read per row.
func workParentBriefs(all, page []m.WorkItem) map[string]m.WorkParentBrief {
	byID := make(map[string]m.WorkItem, len(all))
	for _, item := range all {
		byID[item.ID] = item
	}
	briefs := map[string]m.WorkParentBrief{}
	for _, item := range page {
		if item.ParentID == "" {
			continue
		}
		if parent, ok := byID[item.ParentID]; ok {
			briefs[parent.ID] = m.WorkParentBrief{ID: parent.ID, Type: parent.Type, Title: parent.Title}
		}
	}
	return briefs
}

func readWork(ctx context.Context, tx dal.ReadTransaction, space, project, id string) (m.WorkItem, error) {
	var w m.WorkItem
	r, d, e := readDetectiveDocument(ctx, tx, space, project, m.WorkItemsCollection, id)
	if e != nil {
		return w, e
	}
	if !r.Exists() {
		return w, ErrWorkNotFound
	}
	if json.Unmarshal(d.Payload, &w) != nil || w.ID != id || w.SpaceID != space || w.ProjectID != project || w.Version != d.Revision {
		return w, ErrDetectiveUnavailable
	}
	return w, nil
}

func workRelated(ctx context.Context, tx dal.ReadTransaction, space, project, id string) ([]m.WorkLink, []m.WorkActivity, []m.WorkProposal, error) {
	links := []m.WorkLink{}
	events := []m.WorkActivity{}
	proposals := []m.WorkProposal{}
	err := listWorkRelated(ctx, tx, space, project, m.WorkLinksCollection, id, 201, func(b []byte) error {
		var l m.WorkLink
		if e := json.Unmarshal(b, &l); e != nil {
			return e
		}
		if !l.Deleted && (l.SourceID == id || l.Target.Kind == "work" && l.Target.ID == id) {
			links = append(links, l)
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	err = listWorkRelated(ctx, tx, space, project, m.WorkActivityCollection, id, 101, func(b []byte) error {
		var a m.WorkActivity
		if e := json.Unmarshal(b, &a); e != nil {
			return e
		}
		if a.ItemID == id {
			events = append(events, a)
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	err = listWorkRelated(ctx, tx, space, project, "workProposals", id, 101, func(b []byte) error {
		var p m.WorkProposal
		if e := json.Unmarshal(b, &p); e != nil {
			return e
		}
		if p.SourceID == id || p.TargetID == id {
			proposals = append(proposals, p)
		}
		return nil
	})
	sort.Slice(events, func(i, j int) bool { return events[i].Version < events[j].Version })
	return links, events, proposals, err
}

func (s *WorkService) Get(ctx context.Context, actor, space, project, id string) (m.WorkDetail, error) {
	var out m.WorkDetail
	if s == nil || detectiveScope(actor, space, project) != nil || !detectiveID(id) {
		return out, ErrDetectiveInvalid
	}
	envs, _ := s.environments(ctx, actor, space, project)
	out.Environments = envs
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		a, e := s.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		w, e := readWork(ctx, tx, space, project, id)
		if e != nil {
			return e
		}
		ref, e := readPostmortemRef(ctx, tx, space, project, w.ID)
		if e != nil {
			return e
		}
		if ref == nil && (w.Type == "incident" || w.Type == "case") {
			// Lazy reconciliation for reports written before the reference index.
			if ref, e = derivePostmortemRef(ctx, tx, space, project, w.ID); e != nil {
				return e
			}
		}
		w.PostmortemRef = ref
		out.Item = w
		out.Members = a.members
		s.applyWriteCapability(ctx, tx, &a)
		out.Capabilities = a.capabilities(actor, &w)
		out.Links, out.Activity, out.Proposals, e = workRelated(ctx, tx, space, project, id)
		if e != nil {
			return e
		}
		out.RelatedItems, e = workRelatedItems(ctx, tx, space, project, id, out.Links)
		if e != nil {
			return e
		}
		out.WatchEvidence, e = readWorkWatchEvidence(ctx, tx, space, project, id)
		if len(out.Activity) > 100 {
			out.Activity = out.Activity[len(out.Activity)-100:]
			out.HasEarlierActivity = true
		}
		return e
	})
	return out, err
}

type workWrite struct{ record record.Record }
type workUnit struct {
	tx                dal.ReadwriteTransaction
	space, project    string
	at                time.Time
	writes            []workWrite
	persistReferences func() error
}

// Prepare before any native participant writes. Nested/coupled units can share
// the same read generation; each persistence closure only writes that fence.
func (u *workUnit) prepareReferences(ctx context.Context, actor string) error {
	if u == nil || sharedProjectPortAbsent(u.tx) {
		return ErrDetectiveUnavailable
	}
	if u.at.IsZero() {
		return ErrDetectiveInvalid
	}
	if u.persistReferences != nil {
		return nil
	}
	persist, err := prepareUnprojectedProjectWrite(ctx, u.tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.FirestoreStoreID, SpaceID: u.space, Project: u.project}, u.at)
	if err != nil {
		return err
	}
	u.persistReferences = persist
	return nil
}

func (u *workUnit) put(ctx context.Context, collection, id string, version int64, value any) error {
	if event, ok := value.(m.WorkActivity); ok {
		return u.putActivity(ctx, event)
	}
	r, d, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, collection, id)
	if e != nil {
		return e
	}
	if e = prepareDetectiveDocument(d, u.space, u.project, collection, id, version, value, u.at, time.Time{}); e != nil {
		return e
	}
	switch v := value.(type) {
	case m.WorkLink:
		if !v.Deleted {
			d.WorkSubjects = []string{v.SourceID}
			if v.Target.Kind == "work" {
				d.WorkSubjects = append(d.WorkSubjects, v.Target.ID)
			} else {
				d.WorkSubjects = append(d.WorkSubjects, workArtifactSubject(v.Target))
			}
		}
	case m.WorkProposal:
		if v.State == "proposed" {
			d.WorkSubjects = []string{v.SourceID, v.TargetID}
		}
	case m.WorkWatchEvidence:
		d.WorkSubjects = []string{v.ItemID}
	}
	u.writes = append(u.writes, workWrite{r})
	return nil
}
func (u *workUnit) flush(ctx context.Context) error {
	if u.persistReferences != nil {
		if err := u.persistReferences(); err != nil {
			return err
		}
	}
	for _, w := range u.writes {
		if e := u.tx.Set(ctx, w.record); e != nil {
			return e
		}
	}
	return nil
}

type workReceipt struct {
	Actor, Operation, Digest, ItemID string
	Version                          int64
	ExecutionSessionID               string
}

func validateWorkAction(r m.WorkAction) error {
	if r.EarlyDraft && (r.Action != "create" || r.Draft == nil || r.Draft.Type != "postmortem") {
		return ErrDetectiveInvalid
	}
	if !detectiveID(r.OperationID) || r.ExpectedVersion < 0 {
		return ErrDetectiveInvalid
	}
	if r.Action == "create" {
		if r.Draft == nil || r.ItemID != "" || r.ExpectedVersion != 0 {
			return ErrDetectiveInvalid
		}
	} else if !detectiveID(r.ItemID) || r.ExpectedVersion < 1 {
		return ErrDetectiveInvalid
	}
	allowed := map[string]bool{"create": true, "edit": true, "transition": true, "comment": true, "link": true, "unlink": true, "context": true, "propose-context": true, "accept-context": true, "reject-context": true, "cancel-context": true, "refresh-context": true, "execution-snapshot": true}
	if !allowed[r.Action] {
		return ErrDetectiveInvalid
	}
	if r.Draft != nil && r.Action != "create" && r.Action != "edit" || r.Status != "" && r.Action != "transition" || r.Summary != "" && r.Action != "transition" || r.Comment != "" && r.Action != "comment" || r.Target != nil && r.Action != "link" || r.LinkID != "" && r.Action != "unlink" || r.ContextCommand != nil && r.Action != "context" || r.ParentID != "" && r.Action != "create" {
		return ErrDetectiveInvalid
	}
	if (r.Outcome != "" || r.CriteriaAccepted) && r.Action != "transition" || r.Relation != "" && r.Action != "link" || r.ContextScope != nil && r.Action != "create" || (r.ParentVersion != 0 || r.Inheritance != "") && (r.Action != "create" || r.ParentID == "") || r.ProposalID != "" && r.Action != "accept-context" && r.Action != "reject-context" && r.Action != "cancel-context" || (r.TargetItemID != "" || r.TargetVersion != 0) && r.Action != "propose-context" || len(r.Selection) > 0 && r.Action != "propose-context" && r.Action != "execution-snapshot" || (r.SourceSessionVersion != 0 || r.TargetSessionVersion != 0) && r.Action != "propose-context" && r.Action != "refresh-context" && r.Action != "execution-snapshot" {
		return ErrDetectiveInvalid
	}
	return nil
}

func (s *WorkService) Action(ctx context.Context, actor string, r m.WorkAction) (m.WorkDetail, error) {
	var out m.WorkDetail
	if s == nil || detectiveScope(actor, r.SpaceID, r.ProjectID) != nil || validateWorkAction(r) != nil {
		return out, ErrDetectiveInvalid
	}
	var envs []m.WorkEnvironment
	var err error
	if slices.Contains([]string{"create", "context", "propose-context", "accept-context", "refresh-context", "execution-snapshot"}, r.Action) {
		envs, err = s.environments(ctx, actor, r.SpaceID, r.ProjectID)
		if err != nil {
			return out, err
		}
	}
	if r.Action == "link" && r.Target != nil && r.Target.Kind != "work" && r.Target.Environment != "" {
		admitted, e := s.environments(ctx, actor, r.SpaceID, r.ProjectID)
		if e != nil {
			return out, e
		}
		found := false
		for _, env := range admitted {
			found = found || env.EnvironmentID == r.Target.Environment
		}
		if !found {
			return out, ErrDetectiveUnauthorized
		}
	}
	id := r.ItemID
	if r.Action == "create" {
		id = "w-" + workHash([]string{actor, r.SpaceID, r.ProjectID, r.OperationID})[:32]
	}
	digest := workHash(r)
	receiptID := workHash([]string{actor, r.OperationID})
	if r.Action == "create" && r.ParentID != "" && r.Draft != nil && r.Draft.Type == "postmortem" {
		// One postmortem per parent, including reports written before the index.
		exists, e := legacyPostmortemForParent(ctx, s.project, r.SpaceID, r.ProjectID, r.ParentID)
		if e != nil {
			return out, e
		}
		if exists {
			return out, ErrDetectiveConflict
		}
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		a, e := s.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if e != nil {
			return e
		}
		if e = s.project.verifyQueryProjectWriteService(ctx, tx, a.access, s.project.now().UTC()); e != nil {
			return e
		}
		rr, rd, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.ProjectID, m.WorkReceiptsCollection, receiptID)
		if e != nil {
			return e
		}
		if rr.Exists() {
			var receipt workReceipt
			if json.Unmarshal(rd.Payload, &receipt) != nil || receipt.Actor != actor || receipt.Operation != r.OperationID || receipt.Digest != digest {
				return ErrDetectiveConflict
			}
			id = receipt.ItemID
			out.ExecutionSessionID = receipt.ExecutionSessionID
			return nil
		}
		at := dal.NormalizeTime(s.project.now().UTC())
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: at}
		u.persistReferences, e = prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.FirestoreStoreID, SpaceID: r.SpaceID, Project: r.ProjectID}, at)
		if e != nil {
			return e
		}
		var item m.WorkItem
		var previous m.WorkItem
		if r.Action == "create" {
			if !a.access.CanSave {
				return ErrDetectiveUnauthorized
			}
			if e = u.admitCanonicalCreate(ctx, actor); e != nil {
				return e
			}
			if e = u.reserveItems(ctx, 1); e != nil {
				return e
			}
			item = m.WorkItem{ID: id, SpaceID: r.SpaceID, ProjectID: r.ProjectID, Version: 1, CreatedBy: actor, CreatedAt: at, UpdatedAt: at, ContextSessionID: "ws_" + id, AssigneeIDs: []string{}}
			if e = applyWorkDraft(&item, *r.Draft, actor, a, true); e != nil {
				return e
			}
			item.Status = "open"
			if item.Type == "postmortem" {
				item.Status = "draft"
				item.Postmortem = &m.WorkPostmortem{}
				if r.ParentID == "" {
					return ErrDetectiveInvalid
				}
			}
			if item.Type == "case" {
				item.Status = "active"
			}
			item.Lifecycle = m.WorkLifecycle(item.Type, item.Status)
			if r.ParentID != "" {
				parent, e := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ParentID)
				if e != nil {
					return e
				}
				if parent.Version != r.ParentVersion {
					return ErrDetectiveConflict
				}
				if item.Type == "postmortem" && (parent.Type != "incident" && parent.Type != "case" || parent.Lifecycle != "done" && !r.EarlyDraft) {
					return ErrDetectiveInvalid
				}
				if parent.Lifecycle == "archived" {
					return ErrDetectiveConflict
				}
				// One postmortem per incident or case. The reference index is read
				// in this transaction and written below, so a concurrent create loses.
				if item.Type == "postmortem" {
					existing, e := readPostmortemRef(ctx, tx, r.SpaceID, r.ProjectID, parent.ID)
					if e != nil {
						return e
					}
					if existing != nil {
						return ErrDetectiveConflict
					}
				}
				if r.Inheritance != "snapshot" && r.Inheritance != "follow-parent" {
					return ErrDetectiveInvalid
				}
				if e = u.validateParentDepth(ctx, parent); e != nil {
					return e
				}
				item.ParentID = r.ParentID
				item.Inheritance = r.Inheritance
			}
		} else {
			item, e = readWork(ctx, tx, r.SpaceID, r.ProjectID, id)
			if e != nil {
				return e
			}
			previous = item
			if item.Version != r.ExpectedVersion {
				return ErrDetectiveConflict
			}
			caps := a.capabilities(actor, &item)
			if !caps.CanEdit {
				return ErrDetectiveUnauthorized
			}
			// Workflow status edits cannot bypass the full retained-reference
			// admission required for archive or restore.
			if r.Action == "transition" && (r.Status == "archived" || item.Lifecycle == "archived") {
				return datatug.ErrProjectUsageIncomplete
			}
			if item.Lifecycle == "archived" && r.Action != "transition" {
				return ErrDetectiveConflict
			}
			item.Version++
			item.UpdatedAt = at
		}
		fields := []string{}
		switch r.Action {
		case "create":
			fields = []string{"type", "title", "ownerId", "assigneeIds", "dueAt", "contextSessionId"}
			if item.ParentID != "" {
				fields = append(fields, "parentId", "inheritance", "links")
			}
		case "edit":
			if r.Draft == nil {
				return ErrDetectiveInvalid
			}
			if e = applyWorkDraft(&item, *r.Draft, actor, a, false); e != nil {
				return e
			}
			fields = []string{"title", "description", "ownerId", "assigneeIds", "primaryAssigneeId", "priority", "dueAt", "criteria"}
		case "transition":
			if item.Type == "postmortem" {
				return ErrDetectiveInvalid
			}
			if item.Type == "incident" && item.OwnerID != actor && !a.access.CanManageAssignments {
				return ErrDetectiveUnauthorized
			}
			if e = item.Transition(r.Status, r.Summary, r.Outcome, actor, r.CriteriaAccepted, at); e != nil {
				return e
			}
			fields = []string{"status", "closure"}
		case "comment":
			if strings.TrimSpace(r.Comment) == "" || len(r.Comment) > 4096 {
				return ErrDetectiveInvalid
			}
		case "link", "unlink":
			if e = s.workLink(ctx, u, actor, item, r); e != nil {
				return e
			}
			fields = []string{"links"}
		case "reject-context", "cancel-context":
			if e = s.dismissProposal(ctx, u, actor, a, item, r); e != nil {
				return e
			}
			fields = []string{"contextProposal"}
		case "context", "propose-context", "accept-context", "refresh-context", "execution-snapshot":
			fields = []string{"context"}
		}
		buffer, e := s.contextMutation(ctx, u, actor, a, &item, r, envs, &out)
		if e != nil {
			return e
		}
		if r.Action == "create" && item.Incident != nil {
			found := false
			for _, env := range envs {
				found = found || env.EnvironmentID == item.Incident.Environment
			}
			if !found {
				return ErrDetectiveUnauthorized
			}
		}
		if e = s.specializedMutation(ctx, u, actor, &item, r); e != nil {
			return e
		}
		if r.Action == "create" && item.ParentID != "" {
			if e = u.reserveRelated(ctx, m.WorkLinksCollection, item.ParentID); e != nil {
				return e
			}
			link := m.WorkLink{SourceID: item.ParentID, Relation: "parent", Target: m.WorkTarget{Kind: "work", ID: item.ID}, CreatedBy: actor, CreatedAt: at}
			link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
			if e = u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
				return e
			}
		}
		if e = u.put(ctx, m.WorkItemsCollection, id, item.Version, item); e != nil {
			return e
		}
		if item.Type == "postmortem" {
			if e = writePostmortemRef(ctx, u, item); e != nil {
				return e
			}
		}
		event := m.WorkActivity{ID: receiptID, ItemID: id, Version: item.Version, ActorID: actor, Action: r.Action, Fields: fields, At: at}
		event.Changes = workChanges(previous, item)
		switch r.Action {
		case "create":
			if item.ParentID != "" {
				event.Changes = append(event.Changes, m.WorkChange{Field: "linkId", After: m.WorkLinkID(item.ParentID, "parent", m.WorkTarget{Kind: "work", ID: item.ID})})
			}
		case "link":
			event.Changes = append(event.Changes, m.WorkChange{Field: "linkId", After: m.WorkLinkID(item.ID, r.Relation, *r.Target)})
		case "unlink":
			event.Changes = append(event.Changes, m.WorkChange{Field: "linkId", Before: r.LinkID})
		}
		if r.Action == "transition" {
			event.Summary, event.Outcome = r.Summary, r.Outcome
		}
		if r.Action == "comment" {
			event.Comment = strings.TrimSpace(r.Comment)
		}
		if e = u.put(ctx, m.WorkActivityCollection, receiptID, 1, event); e != nil {
			return e
		}
		if e = u.put(ctx, m.WorkReceiptsCollection, receiptID, 1, workReceipt{actor, r.OperationID, digest, id, item.Version, out.ExecutionSessionID}); e != nil {
			return e
		}
		if buffer != nil {
			if e = buffer.PrepareFlush(ctx); e != nil {
				return e
			}
		}
		if e = u.flush(ctx); e != nil {
			return e
		}
		if buffer != nil {
			return buffer.Flush(ctx)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	execution := out.ExecutionSessionID
	out, err = s.Get(ctx, actor, r.SpaceID, r.ProjectID, id)
	out.ExecutionSessionID = execution
	return out, err
}

func applyWorkDraft(item *m.WorkItem, d m.WorkDraft, actor string, a workAccess, create bool) error {
	if create {
		if d.OwnerID == "" {
			d.OwnerID = actor
		}
		if len(d.AssigneeIDs) == 0 {
			d.AssigneeIDs = []string{actor}
			d.PrimaryAssigneeID = actor
		}
	}
	if e := d.Validate(); e != nil {
		return e
	}
	if !create && d.Type != item.Type {
		return m.ErrInvalidWork
	}
	if !create && item.Incident != nil && item.Incident.Environment != d.Environment {
		return m.ErrInvalidWork
	}
	if !a.access.CanManageAssignments {
		if create {
			if d.OwnerID != actor || len(d.AssigneeIDs) != 1 || d.AssigneeIDs[0] != actor {
				return ErrDetectiveUnauthorized
			}
		} else if d.OwnerID != item.OwnerID || !slices.Equal(d.AssigneeIDs, item.AssigneeIDs) || d.PrimaryAssigneeID != item.PrimaryAssigneeID {
			return ErrDetectiveUnauthorized
		}
	}
	member := map[string]bool{}
	for _, v := range a.members {
		member[v.ID] = true
	}
	if !member[d.OwnerID] {
		return ErrDetectiveUnauthorized
	}
	for _, id := range d.AssigneeIDs {
		if !member[id] {
			return ErrDetectiveUnauthorized
		}
	}
	item.Type = d.Type
	item.Title = strings.TrimSpace(d.Title)
	item.Description = d.Description
	item.OwnerID = d.OwnerID
	item.AssigneeIDs = append([]string{}, d.AssigneeIDs...)
	item.PrimaryAssigneeID = d.PrimaryAssigneeID
	item.Priority = d.Priority
	item.DueAt = d.DueAt
	item.Criteria = d.Criteria
	if item.DueAt != nil {
		at := item.DueAt.UTC()
		item.DueAt = &at
	}
	if d.Type == "incident" {
		if item.Incident == nil {
			item.Incident = &m.WorkIncident{ReportedAt: item.CreatedAt}
		}
		item.Incident.Severity = d.Severity
		item.Incident.Impact = d.Impact
		item.Incident.Environment = d.Environment
	}
	if d.Type == "case" && item.Case == nil {
		item.Case = &m.WorkCase{}
	}
	return nil
}

func workChanges(before, after m.WorkItem) []m.WorkChange {
	date := func(at *time.Time) string {
		if at == nil {
			return ""
		}
		return at.UTC().Format(time.RFC3339)
	}
	changes := []m.WorkChange{}
	for _, v := range []m.WorkChange{{Field: "parentId", Before: before.ParentID, After: after.ParentID}, {Field: "inheritance", Before: before.Inheritance, After: after.Inheritance}, {Field: "ownerId", Before: before.OwnerID, After: after.OwnerID}, {Field: "assigneeIds", Before: strings.Join(before.AssigneeIDs, ","), After: strings.Join(after.AssigneeIDs, ",")}, {Field: "primaryAssigneeId", Before: before.PrimaryAssigneeID, After: after.PrimaryAssigneeID}, {Field: "status", Before: before.Status, After: after.Status}, {Field: "dueAt", Before: date(before.DueAt), After: date(after.DueAt)}, {Field: "priority", Before: before.Priority, After: after.Priority}} {
		if v.Before != v.After {
			changes = append(changes, v)
		}
	}
	return changes
}

// Read access survives ended service. Capabilities reflect current write
// admission, while Action independently rechecks the same proof in its commit.
func (s *WorkService) applyWriteCapability(ctx context.Context, tx dal.ReadTransaction, a *workAccess) {
	if a.access.CanSave && s.project.verifyQueryProjectWriteService(ctx, tx, a.access, s.project.now().UTC()) != nil {
		a.access.CanSave = false
		a.access.CanManageAssignments = false
	}
}
