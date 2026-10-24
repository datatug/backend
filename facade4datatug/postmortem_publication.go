package facade4datatug

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"slices"
	"strings"
	"time"
)

type storedPostmortemLink struct {
	Link m.PostmortemLink `json:"link"`
	Hash string           `json:"hash"`
}

func newPostmortemToken() string {
	b := make([]byte, 32)
	// crypto/rand.Read guarantees a full buffer and no returned error; an OS
	// entropy failure terminates the process rather than returning partial data.
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func publicToken(space, project, secret string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(space)) + "." + base64.RawURLEncoding.EncodeToString([]byte(project)) + "." + secret
}
func (s *PostmortemService) publishInTx(ctx context.Context, u *workUnit, w *m.WorkItem, actor string, r m.PostmortemAction) error {
	b, e := json.Marshal(r.Publication)
	if e != nil || len(b) > 64<<10 || len(r.Publication.Sections) > 13 || len(r.Publication.SafeCitationLabels) > 100 || len(r.Publication.ProposalSummaries) > 20 {
		return ErrDetectiveCapacity
	}
	total := 0
	seen := map[string]bool{}
	for _, sec := range r.Publication.Sections {
		if !slices.Contains(postmortemSections, sec.Name) || seen[sec.Name] || !slices.Contains([]string{"fact", "hypothesis", "unknown"}, sec.Classification) {
			return ErrDetectiveInvalid
		}
		seen[sec.Name] = true
		total += len(sec.Text)
		if len(sec.EvidenceIDs) > 0 {
			return ErrDetectiveInvalid
		}
	}
	if total > 48<<10 {
		return ErrDetectiveCapacity
	}
	if len(w.Postmortem.PublicationIDs) >= 20 {
		return ErrDetectiveCapacity
	}
	id := "pub_" + workHash([]string{w.ID, actor, r.OperationID})[:32]
	p := m.PostmortemPublication{ID: id, WorkItemID: w.ID, Revision: w.Postmortem.ApprovedRevision, Digest: workHash(r.Publication), Content: *r.Publication, ApprovedBy: actor, CreatedAt: u.at}
	w.Postmortem.PublicationIDs = append(w.Postmortem.PublicationIDs, id)
	return u.put(ctx, m.PostmortemPublicationsCollection, id, 1, p)
}
func (s *PostmortemService) createLinkInTx(ctx context.Context, u *workUnit, w *m.WorkItem, r m.PostmortemAction, secret string) error {
	p, e := postmortemRead[m.PostmortemPublication](ctx, u.tx, w.SpaceID, w.ProjectID, m.PostmortemPublicationsCollection, r.PublicationID)
	if e != nil {
		return e
	}
	if p.WorkItemID != w.ID || p.Digest != workHash(p.Content) {
		return ErrDetectiveUnauthorized
	}
	expires := u.at.Add(7 * 24 * time.Hour)
	if r.ExpiresAt != nil {
		expires = *r.ExpiresAt
	}
	if !expires.After(u.at) || expires.After(u.at.Add(30*24*time.Hour)) {
		return ErrDetectiveInvalid
	}
	active := []string{}
	for _, id := range w.Postmortem.LinkIDs {
		prior, e := postmortemRead[storedPostmortemLink](ctx, u.tx, w.SpaceID, w.ProjectID, m.PostmortemLinksCollection, id)
		if e != nil {
			return e
		}
		if !prior.Link.Revoked && prior.Link.ExpiresAt.After(u.at) {
			active = append(active, id)
		}
	}
	if len(active) >= 20 {
		return ErrDetectiveCapacity
	}
	w.Postmortem.LinkIDs = active
	token := publicToken(w.SpaceID, w.ProjectID, secret)
	hash := workHash(token)
	link := m.PostmortemLink{ID: hash, WorkItemID: w.ID, PublicationID: p.ID, ExpiresAt: expires, CreatedAt: u.at}
	w.Postmortem.LinkIDs = append(w.Postmortem.LinkIDs, hash)
	return u.put(ctx, m.PostmortemLinksCollection, hash, 1, storedPostmortemLink{Link: link, Hash: hash})
}
func (s *PostmortemService) revokeLinkInTx(ctx context.Context, u *workUnit, w m.WorkItem, r m.PostmortemAction) error {
	p, e := postmortemRead[storedPostmortemLink](ctx, u.tx, w.SpaceID, w.ProjectID, m.PostmortemLinksCollection, r.LinkID)
	if e != nil {
		return e
	}
	if p.Link.WorkItemID != w.ID {
		return ErrDetectiveUnauthorized
	}
	p.Link.Revoked = true
	return u.put(ctx, m.PostmortemLinksCollection, r.LinkID, 2, p)
}
func (s *PostmortemService) Shared(ctx context.Context, token string) (m.PostmortemPublication, error) {
	var out m.PostmortemPublication
	if s == nil || s.Work == nil || len(token) > 1024 {
		return out, ErrWorkNotFound
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(parts[2]) < 43 {
		return out, ErrWorkNotFound
	}
	space, e := base64.RawURLEncoding.DecodeString(parts[0])
	if e != nil {
		return out, ErrWorkNotFound
	}
	project, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil || m.ValidateSharedProjectIdentifier(string(space)) != nil || m.ValidateSharedProjectIdentifier(string(project)) != nil {
		return out, ErrWorkNotFound
	}
	e = s.Work.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		l, e := postmortemRead[storedPostmortemLink](ctx, tx, string(space), string(project), m.PostmortemLinksCollection, workHash(token))
		if e != nil || l.Hash != workHash(token) || l.Link.Revoked || !l.Link.ExpiresAt.After(s.Work.project.now().UTC()) {
			return ErrWorkNotFound
		}
		projectRecord, _ := m.NewSharedProjectRecord(string(space), string(project))
		if tx.Get(ctx, projectRecord) != nil {
			return ErrWorkNotFound
		}
		item, e := readWork(ctx, tx, string(space), string(project), l.Link.WorkItemID)
		if e != nil || item.Type != "postmortem" {
			return ErrWorkNotFound
		}
		out, e = postmortemRead[m.PostmortemPublication](ctx, tx, string(space), string(project), m.PostmortemPublicationsCollection, l.Link.PublicationID)
		if e != nil || out.WorkItemID != l.Link.WorkItemID || out.Digest != workHash(out.Content) {
			return ErrWorkNotFound
		}
		out.ApprovedBy = ""
		out.WorkItemID = ""
		return nil
	})
	return out, e
}
