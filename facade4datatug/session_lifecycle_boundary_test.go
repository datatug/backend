package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestHostedSessionAdmissionRejectsForeignAndMalformedRetainedDescriptors(t *testing.T) {
	f := newHostedSessionFixture(t)
	repo, err := SessionNativeRepository(f.bridge.options.Mounted, f.scope)
	if err != nil {
		t.Fatal(err)
	}
	namespace := repo.NativeNamespace()
	admission := hostedSessionWriteAdmission{project: f.detective.project, namespace: namespace, coLocated: true, selected: f.scope, actor: "actor"}
	after := sessioncontext.Session{ID: "session", DatabaseID: namespace.DatabaseID, ProjectID: namespace.ProjectID, Version: 1, State: "active"}
	raw, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"foreign namespace", "after schema", "after identity", "before schema"} {
		t.Run(mode, func(t *testing.T) {
			actual := namespace
			change := sessioncontext.RetainedWrite{After: sessioncontext.RetainedDocument{Collection: sessioncontext.Sessions, ID: after.ID, SessionID: after.ID, Version: after.Version, Payload: raw}}
			switch mode {
			case "foreign namespace":
				actual.ProjectID = "foreign"
			case "after schema":
				change.After.Payload = []byte(`{"future":true}`)
			case "after identity":
				change.After.SessionID = "other"
			case "before schema":
				change.Before = &sessioncontext.RetainedDocument{Payload: []byte(`{"future":true}`)}
			}
			if persist, e := admission.prepare(context.Background(), nil, actual, []sessioncontext.RetainedWrite{change}); e == nil || persist != nil {
				t.Fatal("invalid session descriptor acquired write closure", persist != nil, e)
			}
		})
	}
	if _, e := f.detective.project.GuardedSessionRepository(f.bridge.options.Mounted, f.scope, ""); e == nil {
		t.Fatal("anonymous session writer bound")
	}
}
