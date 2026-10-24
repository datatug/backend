package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/datatug-core/pkg/datatug"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// Runtime configuration is private server deployment state. In particular it
// must never be serialized into project files, Watch definitions or responses.
type WorkWatchConfig struct {
	Bindings []WorkWatchBinding `json:"bindings"`
}
type WorkWatchBinding struct {
	ID                 string                    `json:"id"`
	SpaceID            string                    `json:"spaceId"`
	ProjectID          string                    `json:"projectId"`
	Endpoint           string                    `json:"endpoint"`
	Namespace          string                    `json:"namespace"`
	CoordinatorProject string                    `json:"coordinatorProject"`
	Environment        string                    `json:"environment"`
	Actors             map[string]WorkWatchActor `json:"actors"`
	Checks             []WorkWatchCheckMapping   `json:"checks"`
}
type WorkWatchActor struct {
	ActorID string `json:"actorId"`
	Token   string `json:"token"`
}
type WorkWatchCheckMapping struct {
	CheckID      string                  `json:"checkId"`
	CheckVersion string                  `json:"checkVersion"`
	WorkCheckID  string                  `json:"workCheckId"`
	Scope        sessioncontext.Scope    `json:"scope"`
	Inputs       []WorkWatchInputMapping `json:"inputs"`
}
type WorkWatchInputMapping struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	SubjectID string `json:"subjectId"`
}

type workWatchBridge struct {
	bindings []WorkWatchBinding
	client   *http.Client
}
type workWatchNativeEvent struct {
	m.WorkWatchEvent
	Owner      string                          `json:"owner"`
	Visibility string                          `json:"visibility"`
	Inputs     map[string]detective.InputValue `json:"inputs"`
}
type workWatchRemote struct {
	binding     WorkWatchBinding
	actor       WorkWatchActor
	definitions []m.WorkWatchDefinition
	events      []workWatchNativeEvent
}

// PublishWatchCoordination is a trusted deployment operation, subject to current
// project assignment-manager rights. It publishes only the configured endpoint
// and namespace, never credentials. Patch the existing manifest atomically so
// unrelated project fields and concurrent environment metadata are preserved.
func (s *WorkService) PublishWatchCoordination(ctx context.Context, actor, space, project string) error {
	b, _, e := s.watchBinding(actor, space, project)
	if e != nil {
		return e
	}
	descriptor := &datatug.WatchCoordination{Endpoint: b.Endpoint, Namespace: b.Namespace}
	if descriptor.Validate() != nil {
		return ErrDetectiveInvalid
	}
	return s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		a, e := s.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		if !a.access.CanSave || !a.access.CanManageAssignments {
			return ErrDetectiveUnauthorized
		}
		if e = s.project.verifyQueryProjectWriteService(ctx, tx, a.access, s.project.now().UTC()); e != nil {
			return e
		}
		r, _ := m.NewSharedLinkedProjectRecord(space, project)
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("coordination", descriptor)})
	})
}

// ConfigureWatch is called during host construction, before serving requests.
// An absent bridge does not disable ordinary Work; Watch operations fail closed.
func (s *WorkService) ConfigureWatch(config WorkWatchConfig) error {
	if s == nil || len(config.Bindings) == 0 || len(config.Bindings) > 100 {
		return ErrDetectiveInvalid
	}
	seen := map[string]bool{}
	for _, b := range config.Bindings {
		u, e := url.Parse(b.Endpoint)
		if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || u.Host == "" || (u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost" && (net.ParseIP(u.Hostname()) == nil || !net.ParseIP(u.Hostname()).IsLoopback()))) || !detectiveID(b.ID) || detectiveScope("configured", b.SpaceID, b.ProjectID) != nil || !detectiveID(b.Namespace) || !detectiveID(b.CoordinatorProject) || !detectiveID(b.Environment) || len(b.Actors) == 0 || len(b.Checks) == 0 {
			return ErrDetectiveInvalid
		}
		key := b.SpaceID + "\x00" + b.ProjectID
		if seen[key] {
			return ErrDetectiveInvalid
		}
		seen[key] = true
		for id, a := range b.Actors {
			if !detectiveID(id) || !detectiveID(a.ActorID) || strings.TrimSpace(a.Token) == "" || len(a.Token) > 8192 || strings.ContainsAny(a.Token, "\r\n") {
				return ErrDetectiveInvalid
			}
		}
		checks := map[string]bool{}
		for _, c := range b.Checks {
			key := c.CheckID + "\x00" + c.CheckVersion
			if !detectiveID(c.CheckID) || c.CheckVersion == "" || !detectiveID(c.WorkCheckID) || c.Scope.EnvironmentID == "" || c.Scope.IdentityDomain == "" || checks[key] || len(c.Inputs) > 100 {
				return ErrDetectiveInvalid
			}
			checks[key] = true
			inputs := map[string]bool{}
			for _, i := range c.Inputs {
				if !detectiveID(i.Name) || i.Type == "" || i.SubjectID == "" || inputs[i.Name] {
					return ErrDetectiveInvalid
				}
				inputs[i.Name] = true
			}
		}
	}
	// No redirects: credentials must remain at the fixed trusted endpoint.
	s.watch = &workWatchBridge{bindings: config.Bindings, client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	return nil
}
func (s *WorkService) ConfigureWatchFile(path string) error {
	root, e := os.OpenRoot(filepath.Dir(path))
	if e != nil {
		return ErrDetectiveInvalid
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(path)
	info, e := root.Lstat(name)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 1<<20 {
		return ErrDetectiveInvalid
	}
	f, e := root.Open(name)
	if e != nil {
		return ErrDetectiveUnavailable
	}
	defer func() { _ = f.Close() }()
	decoder := json.NewDecoder(io.LimitReader(f, 1<<20))
	decoder.DisallowUnknownFields()
	var config WorkWatchConfig
	if decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF {
		return ErrDetectiveInvalid
	}
	return s.ConfigureWatch(config)
}
func (s *WorkService) watchBinding(actor, space, project string) (WorkWatchBinding, WorkWatchActor, error) {
	if s == nil || s.watch == nil {
		return WorkWatchBinding{}, WorkWatchActor{}, ErrDetectiveUnavailable
	}
	for _, b := range s.watch.bindings {
		if b.SpaceID == space && b.ProjectID == project {
			a, ok := b.Actors[actor]
			if !ok {
				return b, a, ErrDetectiveUnauthorized
			}
			return b, a, nil
		}
	}
	return WorkWatchBinding{}, WorkWatchActor{}, ErrDetectiveUnavailable
}
func (b WorkWatchBinding) sameScope(namespace, project, environment string) bool {
	return b.Namespace == namespace && b.CoordinatorProject == project && b.Environment == environment
}
func (b WorkWatchBinding) check(id, version string) (WorkWatchCheckMapping, bool) {
	for _, c := range b.Checks {
		if c.CheckID == id && c.CheckVersion == version {
			return c, true
		}
	}
	return WorkWatchCheckMapping{}, false
}
func (s *WorkService) watchGet(ctx context.Context, b WorkWatchBinding, a WorkWatchActor, path string, q url.Values, out any) error {
	if q == nil {
		q = url.Values{}
	}
	q.Set("namespace", b.Namespace)
	q.Set("project", b.CoordinatorProject)
	q.Set("environment", b.Environment)
	request, e := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.Endpoint, "/")+"/v1/watch/"+path+"?"+q.Encode(), nil)
	if e != nil {
		return ErrDetectiveUnavailable
	}
	request.Header.Set("Authorization", "Bearer "+a.Token)
	response, e := s.watch.client.Do(request)
	if e != nil {
		return ErrDetectiveUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrDetectiveUnauthorized
	case http.StatusNotFound:
		return ErrWorkNotFound
	default:
		return ErrDetectiveUnavailable
	}
	body, e := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if e != nil || len(body) > 1<<20 || json.Unmarshal(body, out) != nil {
		return ErrDetectiveUnavailable
	}
	return nil
}
func (s *WorkService) watchRemote(ctx context.Context, actor, space, project, watchID, eventID string) (workWatchRemote, error) {
	var result workWatchRemote
	b, a, e := s.watchBinding(actor, space, project)
	if e != nil {
		return result, e
	}
	result.binding, result.actor = b, a
	if e = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, e := s.access(ctx, tx, actor, space, project); e != nil {
			return e
		}
		return watchProjectBinding(ctx, tx, b)
	}); e != nil {
		return result, e
	}
	// Validate credential-to-principal mapping rather than trusting its label.
	var identity struct{ ID, Namespace, Project, Environment string }
	if e = s.watchGet(ctx, b, a, "identity", nil, &identity); e != nil {
		return result, e
	}
	if identity.ID != a.ActorID || !b.sameScope(identity.Namespace, identity.Project, identity.Environment) {
		return result, ErrDetectiveUnauthorized
	}
	if eventID != "" {
		var single struct {
			Event workWatchNativeEvent `json:"event"`
		}
		if e = s.watchGet(ctx, b, a, "event", url.Values{"id": {eventID}}, &single); e != nil {
			return result, e
		}
		if single.Event.ID != eventID || single.Event.WatchID != watchID {
			return result, ErrDetectiveInvalid
		}
		result.events = []workWatchNativeEvent{single.Event}
	}
	if watchID != "" {
		var single struct {
			Definition m.WorkWatchDefinition `json:"definition"`
		}
		if e = s.watchGet(ctx, b, a, "definition", url.Values{"id": {watchID}}, &single); e != nil {
			return result, e
		}
		result.definitions = []m.WorkWatchDefinition{single.Definition}
	} else {
		var list struct {
			Definitions []m.WorkWatchDefinition `json:"definitions"`
		}
		if e = s.watchGet(ctx, b, a, "definitions", nil, &list); e != nil {
			return result, e
		}
		result.definitions = list.Definitions
	}
	if len(result.definitions) > 20 {
		return result, ErrDetectiveCapacity
	}
	for _, d := range result.definitions {
		if !detectiveID(d.ID) || !b.sameScope(d.Namespace, d.Project, d.Environment) || d.Visibility != "shared" && d.Owner != a.ActorID || d.Lifecycle == "deleted" {
			return result, ErrDetectiveUnauthorized
		}
		if watchID != "" && d.ID != watchID {
			return result, ErrDetectiveInvalid
		}
		if eventID == "" {
			cursor := ""
			seen := map[string]bool{}
			for {
				var page struct {
					Events     []workWatchNativeEvent `json:"events"`
					NextCursor string                 `json:"nextCursor"`
				}
				q := url.Values{"watchId": {d.ID}, "limit": {"5"}}
				if cursor != "" {
					q.Set("before", cursor)
				}
				if e = s.watchGet(ctx, b, a, "events", q, &page); e != nil {
					return result, e
				}
				if len(page.Events) > 100 || len(result.events)+len(page.Events) > 200 {
					return result, ErrDetectiveCapacity
				}
				for _, event := range page.Events {
					if seen[event.ID] || event.WatchID != d.ID {
						return result, ErrDetectiveUnavailable
					}
					seen[event.ID] = true
				}
				result.events = append(result.events, page.Events...)
				if page.NextCursor == "" {
					break
				}
				if len(page.Events) == 0 || page.NextCursor == cursor {
					return result, ErrDetectiveUnavailable
				}
				cursor = page.NextCursor
			}
		}
	}
	for _, event := range result.events {
		if !b.sameScope(event.Namespace, event.Project, event.Environment) || !detectiveID(event.ID) || !detectiveID(event.WatchID) || !detectiveID(event.RunID) || event.DefinitionVersion < 1 || event.Kind != "trigger" && event.Kind != "recovery" || event.Outcome != "pass" && event.Outcome != "fail" || event.OccurredAt.IsZero() || len(event.Inputs) > 100 {
			return result, ErrDetectiveInvalid
		}
		if event.Visibility != "shared" && event.Visibility != "personal" || event.Visibility == "personal" && event.Owner != a.ActorID {
			return result, ErrDetectiveUnauthorized
		}
		if event.Previous != "true" && event.Previous != "false" && event.Previous != "never" || len(event.Title) > 256 || len(event.CheckRunRef) > 1024 || event.CheckVersion == "" {
			return result, ErrDetectiveInvalid
		}
	}
	return result, nil
}

func watchProjectBinding(ctx context.Context, tx dal.ReadTransaction, b WorkWatchBinding) error {
	r, project := m.NewSharedLinkedProjectRecord(b.SpaceID, b.ProjectID)
	if e := tx.Get(ctx, r); e != nil {
		return e
	}
	if project.Coordination == nil || project.Coordination.Validate() != nil || strings.TrimRight(project.Coordination.Endpoint, "/") != strings.TrimRight(b.Endpoint, "/") || project.Coordination.Namespace != b.Namespace {
		return ErrDetectiveUnavailable
	}
	return nil
}
