package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

var errShippingWorkReader = errors.New("injected canonical Work context read failure")

// Corrupt only the read view, leaving the real private execution selection and
// project permissions intact. Production capture must reject these inconsistencies.
type shippingWorkCoverageReader struct {
	sessioncontext.Reader
	load func(context.Context, string, string, any) (int64, error)
}

func (r shippingWorkCoverageReader) Load(ctx context.Context, collection, id string, out any) (int64, error) {
	return r.load(ctx, collection, id, out)
}

func TestShippingWorkSelectionRejectsCorruptCurrentAuthority(t *testing.T) {
	for _, mode := range []string{"project-access", "archived", "wrong-incident-environment", "nonparticipant", "invalid-binding", "missing-ancestor", "session-read", "session-identity", "bag-read", "bag-identity", "bag-scope", "entry-capacity", "entry-read", "entry-identity", "unrelated-entry", "subject", "stale-head", "revision-read", "expected-value", "fallback-value", "duplicate-value", "fallback-success"} {
		t.Run(mode, func(t *testing.T) {
			f := canonicalShippingWorkFixture(t)
			ctx := f.w.ctx
			authority, err := f.s.prepareShippingContext(ctx, "actor", f.w.space, f.w.project, f.request.Evidence)
			if err != nil {
				t.Fatal(err)
			}
			actor := "actor"
			item := f.child.Item
			canonicalEntry := f.w.context(f.child.Item.ID).Entries[0]
			if mode == "project-access" {
				actor = "outsider"
			}
			if mode == "nonparticipant" {
				actor = "work-context-viewer"
				contact := contactFixtureRef(f.w.space, "work-context-viewer")
				seedProjectContact(t, f.w.db, contact, actor, true)
				linkActivityContact(t, f.w.db, projectFixtureRef(f.w.space, f.w.project), contact, string(m.ProjectRoleViewer))
				// The deterministic demo admission belongs to one actor. Move that
				// fixture admission to the viewer so this reaches the participant
				// gate after a successful, current project-query authorization.
				admission, value := m.NewDetectiveDemoAdmissionRecord(f.w.space, f.w.project)
				if err = f.w.db.Get(ctx, admission); err != nil {
					t.Fatal(err)
				}
				value.ActorID = actor
				if err = f.w.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, admission)
				}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "archived" {
				item.Lifecycle = "archived"
			}
			if mode == "wrong-incident-environment" {
				item = f.incident.Item
				copy := *item.Incident
				copy.Environment = "different-environment"
				item.Incident = &copy
			}
			if mode == "invalid-binding" {
				item.ContextSessionID = ""
			}
			var selected m.ShippingWorkContextSelection
			err = f.w.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				base, e := authority.repo.ReaderInTransaction(tx)
				if e != nil {
					return e
				}
				var private sessioncontext.EntryRevision
				if _, e = base.Load(ctx, sessioncontext.Revisions, f.request.Evidence.Context.Bindings[0].RevisionID, &private); e != nil {
					return e
				}
				if mode == "missing-ancestor" {
					private.Source = &sessioncontext.ContextSource{SessionID: "missing-session", RevisionID: "missing-revision"}
				}
				if mode == "entry-capacity" || mode == "fallback-value" || mode == "duplicate-value" || mode == "fallback-success" {
					private.Source = nil
				}
				hook := shippingWorkCoverageReader{Reader: base}
				hook.load = func(ctx context.Context, collection, id string, out any) (int64, error) {
					if (mode == "session-read" && collection == sessioncontext.Sessions && id == item.ContextSessionID) ||
						(mode == "bag-read" && collection == sessioncontext.Bags) ||
						(mode == "entry-read" && collection == sessioncontext.Entries) ||
						(mode == "revision-read" && collection == sessioncontext.Revisions) {
						return 0, errShippingWorkReader
					}
					if id == "unrelated-entry" || id == "duplicate-entry" {
						entry := canonicalEntry
						entry.ID, entry.Version = id, 1
						if id == "duplicate-entry" {
							entry.CurrentRevisionID = "duplicate-revision"
						}
						*out.(*sessioncontext.Entry) = entry
						return 1, nil
					}
					if id == "duplicate-revision" {
						copy := private
						copy.ID, copy.EntryID = id, "duplicate-entry"
						copy.BagID = canonicalEntry.BagID
						*out.(*sessioncontext.EntryRevision) = copy
						return 1, nil
					}
					version, e := base.Load(ctx, collection, id, out)
					if e != nil {
						return version, e
					}
					switch value := out.(type) {
					case *sessioncontext.Session:
						if mode == "session-identity" && id == item.ContextSessionID {
							value.WorkItemID = "unrelated-work"
						}
					case *sessioncontext.Bag:
						if mode == "bag-identity" {
							value.SessionID = "unrelated-session"
						}
						if mode == "bag-scope" {
							value.Scope.IdentityDomain = "unrelated-source"
						}
						if len(value.EntryIDs) != 0 {
							switch mode {
							case "entry-capacity":
								entryID := value.EntryIDs[0]
								value.EntryIDs = make([]string, sessioncontext.MaxSnapshotEntries+1)
								for i := range value.EntryIDs {
									value.EntryIDs[i] = entryID
								}
							case "unrelated-entry":
								value.EntryIDs = append([]string{"unrelated-entry"}, value.EntryIDs...)
							case "duplicate-value":
								value.EntryIDs = append(value.EntryIDs, "duplicate-entry")
							}
						}
					case *sessioncontext.Entry:
						if mode == "entry-identity" {
							value.BagID = "unrelated-bag"
						}
						if mode == "subject" || mode == "entry-capacity" {
							value.Subject.ModelRevision = "different-subject"
						}
						if mode == "stale-head" {
							value.CurrentRevisionID = "new-current-head"
						}
					case *sessioncontext.EntryRevision:
						if mode == "expected-value" || mode == "fallback-value" {
							changed := apicontract.NewIntegerValue("11062")
							value.Value.Scalar = &changed
						}
					}
					return version, nil
				}
				selected, e = f.s.shippingWorkContextSelection(ctx, tx, actor, authority, hook, item, f.request.Evidence.Context.Scope, f.subject, private, true)
				return e
			})
			if mode == "unrelated-entry" || mode == "fallback-success" {
				if err != nil || selected.WorkItemID != item.ID || selected.RevisionID == "" {
					t.Fatalf("valid canonical selection denied: %+v %v", selected, err)
				}
			} else if err == nil {
				t.Fatalf("%s accepted corrupt canonical authority: %+v", mode, selected)
			}
			if mode == "session-read" || mode == "bag-read" || mode == "entry-read" || mode == "revision-read" {
				if !errors.Is(err, errShippingWorkReader) {
					t.Fatalf("reader error lost: %v", err)
				}
			}
		})
	}
}

func TestShippingWorkAncestryAuthorizesEveryIntermediateSource(t *testing.T) {
	for _, mode := range []string{"private-source", "private-other-owner", "private-wrong-scope", "source-read", "source-project", "source-cycle", "source-value", "source-bag", "revision-read", "work-source", "work-missing", "work-reciprocal", "work-binding"} {
		t.Run(mode, func(t *testing.T) {
			f := canonicalShippingWorkFixture(t)
			ctx := f.w.ctx
			authority, err := f.s.prepareShippingContext(ctx, "actor", f.w.space, f.w.project, f.request.Evidence)
			if err != nil {
				t.Fatal(err)
			}
			var expected *sessioncontext.ContextSource
			err = f.w.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				base, e := authority.repo.ReaderInTransaction(tx)
				if e != nil {
					return e
				}
				var private sessioncontext.EntryRevision
				if _, e = base.Load(ctx, sessioncontext.Revisions, f.request.Evidence.Context.Bindings[0].RevisionID, &private); e != nil {
					return e
				}
				workSource := len(mode) >= 5 && mode[:5] == "work-"
				if !workSource {
					private.Source = &sessioncontext.ContextSource{SessionID: "shipping-session", BagID: "shipping-bag", EntryID: "shipping-order", RevisionID: "shipping-order-r1"}
				}
				if mode == "source-bag" {
					private.Source.BagID = "wrong-source-bag"
				}
				principal := sessioncontext.Principal{Actor: "actor", DatabaseID: authority.repo.NativeNamespace().DatabaseID, ProjectID: f.w.project}
				if mode == "work-binding" {
					principal.DatabaseID = "invalid database id"
				}
				hook := shippingWorkCoverageReader{Reader: base}
				hook.load = func(ctx context.Context, collection, id string, out any) (int64, error) {
					if mode == "source-read" && collection == sessioncontext.Sessions || mode == "revision-read" && collection == sessioncontext.Revisions {
						return 0, errShippingWorkReader
					}
					version, e := base.Load(ctx, collection, id, out)
					if e != nil {
						return version, e
					}
					switch value := out.(type) {
					case *sessioncontext.Session:
						switch mode {
						case "private-other-owner":
							value.Owner = "another-actor"
						case "source-project":
							value.ProjectID = "another-project"
						case "work-missing":
							value.WorkItemID = "missing-work"
						case "work-reciprocal":
							value.WorkItemID = f.incident.Item.ID
						case "work-binding":
							value.DatabaseID = principal.DatabaseID
						}
					case *sessioncontext.Bag:
						if mode == "private-wrong-scope" {
							value.Scope.IdentityDomain = "unrelated-source"
						}
					case *sessioncontext.EntryRevision:
						if mode == "source-cycle" {
							copy := *private.Source
							value.Source = &copy
						}
						if mode == "source-value" {
							changed := apicontract.NewIntegerValue("11062")
							value.Value.Scalar = &changed
						}
					}
					return version, nil
				}
				expected, e = f.s.shippingWorkAncestor(ctx, tx, hook, principal, f.w.space, f.request.Evidence.Context.Scope, private, f.incident.Item.ContextSessionID)
				return e
			})
			switch mode {
			case "private-source":
				if err != nil || expected != nil {
					t.Fatalf("actor-owned private source must be readable without inventing Work lineage: %+v %v", expected, err)
				}
			case "work-source":
				if err != nil || expected == nil || expected.SessionID != f.incident.Item.ContextSessionID {
					t.Fatalf("valid reciprocal Work ancestry denied: %+v %v", expected, err)
				}
			default:
				if err == nil {
					t.Fatalf("%s admitted unauthorised intermediate ancestry", mode)
				}
				if (mode == "source-read" || mode == "revision-read") && !errors.Is(err, errShippingWorkReader) {
					t.Fatalf("source read error lost: %v", err)
				}
			}
		})
	}
}
