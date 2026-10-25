package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/facade4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

type QuickSearchRouteOptions struct{ Service *qs.Service }

func RegisterQuickSearchRoutes(handle extension.HTTPHandleFunc, o QuickSearchRouteOptions) {
	for _, op := range []string{"status", "enable", "refresh", "search", "disable", "preview"} {
		method := http.MethodPost
		if op == "status" {
			method = http.MethodGet
		}
		handle(method, "/v0/datatug/project/quick-search/"+op, quickSearchHTTP(o, op))
	}
}
func quickSearchHTTP(o QuickSearchRouteOptions, op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if o.Service == nil {
			quickSearchError(w, qs.ErrUnavailable)
			return
		}
		q, e := strictActivityQuery(r, "storage", "spaceID", "project", "branch")
		if e != nil || !singleQueryValue(q, "storage") || !singleQueryValue(q, "project") || (q.Has("spaceID") && !singleQueryValue(q, "spaceID")) || (q.Has("branch") && !singleQueryValue(q, "branch")) {
			quickSearchError(w, qs.ErrInvalid)
			return
		}
		scope := qs.Scope{Storage: q.Get("storage"), SpaceID: q.Get("spaceID"), Project: q.Get("project"), Branch: q.Get("branch")}
		if scope.Storage != "firestore" && scope.Storage != "github.com" {
			quickSearchError(w, qs.ErrInvalid)
			return
		}
		if (op == "search" || op == "status") && !quickSearchLimits.allow(clientIP(r), scope.Storage+"\x00"+scope.SpaceID+"\x00"+qs.CanonicalProjectKey(scope.Project)+"\x00"+scope.Branch) {
			w.Header().Set("Retry-After", "1")
			quickSearchError(w, qs.ErrRateLimited)
			return
		}
		ctx := r.Context()
		actor := ""
		if scope.Storage == "firestore" || op != "search" && op != "status" || r.Header.Get("Authorization") != "" {
			verified, err := verifyAuthenticatedRequest(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(-1)))
			if err != nil {
				return
			}
			actor, err = verifiedFirebaseUID(verified)
			if err != nil {
				quickSearchError(w, qs.ErrDenied)
				return
			}
			ctx = verified
		}
		started := time.Now()
		ctx, timings := qs.WithTimings(ctx)
		ctx = context.WithValue(ctx, quickSearchCacheKey{}, &quickSearchRequestCache{readers: map[string]func(string) ([]byte, error){}})
		var result any
		switch op {
		case "preview":
			var request qs.PreviewRequest
			if !decodeQuickSearch(w, r, &request) {
				return
			}
			result, e = o.Service.Preview(ctx, actor, scope, request)
		case "status":
			result, e = o.Service.Status(ctx, actor, scope)
		case "disable":
			var empty struct{}
			if !decodeQuickSearch(w, r, &empty) {
				return
			}
			result, e = o.Service.Disable(ctx, actor, scope)
		case "enable", "refresh":
			var snapshot qs.Snapshot
			if !decodeQuickSearch(w, r, &snapshot) {
				return
			}
			result, e = o.Service.Index(ctx, actor, scope, snapshot, op == "enable")
		case "search":
			var query qs.Query
			if !decodeQuickSearch(w, r, &query) {
				return
			}
			result, e = o.Service.Search(ctx, actor, scope, query)
		}
		if op == "search" || op == "status" {
			recordQuickSearchTiming(w, op, timings, time.Since(started), e)
		}
		if e != nil {
			quickSearchError(w, e)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}
func decodeQuickSearch(w http.ResponseWriter, r *http.Request, target any) bool {
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/json" {
		quickSearchError(w, qs.ErrInvalid)
		return false
	}
	body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if e != nil || validateUniqueJSONMembers(body) != nil {
		quickSearchError(w, qs.ErrInvalid)
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || ensureJSONEnd(decoder) != nil {
		quickSearchError(w, qs.ErrInvalid)
		return false
	}
	return true
}
func quickSearchError(w http.ResponseWriter, e error) {
	code := qs.ErrUnavailable.Error()
	status := http.StatusServiceUnavailable
	switch {
	case errors.Is(e, qs.ErrInvalid):
		status, code = 400, qs.ErrInvalid.Error()
	case errors.Is(e, qs.ErrDenied):
		status, code = 403, qs.ErrDenied.Error()
	case errors.Is(e, qs.ErrConsent):
		status, code = 409, qs.ErrConsent.Error()
	case errors.Is(e, qs.ErrCapacity):
		status, code = 409, qs.ErrCapacity.Error()
	case errors.Is(e, qs.ErrConflict):
		status, code = 409, qs.ErrConflict.Error()
	case errors.Is(e, qs.ErrRateLimited):
		status, code = 429, qs.ErrRateLimited.Error()
	case errors.Is(e, qs.ErrReindexRequired):
		status, code = 409, qs.ErrReindexRequired.Error()
	case errors.Is(e, qs.ErrUnsupportedStorage):
		status, code = 409, qs.ErrUnsupportedStorage.Error()
	case errors.Is(e, qs.ErrProvider):
		code = qs.ErrProvider.Error()
	}
	sharedProjectError(w, status, code)
}

// NewQuickSearchAuthority composes current domain admission and fresh fixed-host
// GitHub visibility. It does not use the anonymous registry trust boundary.
func NewQuickSearchAuthority(shared *facade4datatug.SharedProjectService, detective *facade4datatug.DetectiveService, github GitHubProjectRouteOptions, public *qs.PublicGitHubVerifier) (qs.Authority, error) {
	if shared == nil || detective == nil || public == nil {
		return nil, qs.ErrUnavailable
	}
	return quickSearchAuthority{shared: shared, detective: detective, github: github, public: public}, nil
}

type quickSearchAuthority struct {
	shared    *facade4datatug.SharedProjectService
	detective *facade4datatug.DetectiveService
	github    GitHubProjectRouteOptions
	public    *qs.PublicGitHubVerifier
	// accessOverride replaces the shared-project membership read in tests.
	accessOverride func(ctx context.Context, actor, space, project string, github bool) (manage, eligible bool, err error)
}

func (a quickSearchAuthority) quickSearchAccess(ctx context.Context, actor, space, project string, github bool) (bool, bool, error) {
	if a.accessOverride != nil {
		return a.accessOverride(ctx, actor, space, project, github)
	}
	return a.shared.ReadQuickSearchAccess(ctx, actor, space, project, github)
}

func (a quickSearchAuthority) Resolve(ctx context.Context, actor string, scope qs.Scope) (qs.Access, error) {
	access := qs.Access{Scope: scope, Audience: "private"}
	if scope.Storage == "firestore" {
		if scope.Branch != "" || scope.SpaceID == "" {
			return access, qs.ErrInvalid
		}
		manage, eligible, e := a.quickSearchAccess(ctx, actor, scope.SpaceID, scope.Project, false)
		access.CanManage, access.Eligible = manage, eligible
		return access, e
	}
	if scope.Storage != "github.com" || scope.Branch == "" || scope.SpaceID != "" {
		return access, qs.ErrInvalid
	}
	repo, owner, folder, ok := parseGitHubProjectKey(scope.Project)
	if !ok {
		return access, qs.ErrInvalid
	}
	access.GitHubOwner, access.GitHubName = owner, repo
	// The search path needs only live repository visibility: one GitHub call, no manifest
	// read and no CanManage lookup. Status and Index keep both.
	searching := qs.IsSearchPath(ctx)
	var public qs.PublicRepository
	var e error
	if searching {
		public, e = a.public.ResolveRepository(ctx, owner, repo, folder, scope.Branch)
	} else {
		public, e = a.public.Resolve(ctx, owner, repo, folder, scope.Branch)
	}
	if errors.Is(e, qs.ErrUnavailable) {
		return access, qs.ErrUnavailable
	}
	if e == nil {
		scope.RepositoryID = public.RepositoryID
		scope.Branch = public.Branch
		scope.Project = folder
		access.Scope = scope
		access.Audience = "public"
		access.OwnerID = public.OwnerID
		access.DefaultBranch = public.DefaultBranch
		access.Eligible = true
		if !searching && actor != "" && a.github.provider() != nil {
			selected, err := a.github.provider().ResolveRepositoryByName(ctx, actor, owner, repo)
			access.CanManage = err == nil && selected.ID == public.RepositoryID && selected.Permissions.Admin
		}
		return access, nil
	}
	if actor == "" || a.github.provider() == nil || a.github.service() == nil {
		return access, qs.ErrDenied
	}
	selected, _, registered, e := authorizeRegisteredGitHubProject(ctx, a.github, actor, repo, owner, folder)
	if e != nil {
		return access, qs.ErrDenied
	}
	scope.RepositoryID = selected.ID
	if scope.Branch == "HEAD" {
		scope.Branch = selected.DefaultBranch
		if scope.Branch == "" {
			return access, qs.ErrDenied
		}
	}
	scope.Project = folder
	access.Scope = scope
	access.DefaultBranch = selected.DefaultBranch
	access.RegisteredSpaceID, access.SharedProjectID = registered.SpaceID, registered.SharedProjectID
	manage, eligible, e := a.quickSearchAccess(ctx, actor, registered.SpaceID, registered.SharedProjectID, true)
	access.CanManage = manage && selected.Permissions.Admin
	access.Eligible = eligible
	return access, e
}
func (a quickSearchAuthority) Admit(ctx context.Context, actor string, access qs.Access, d qs.Document) error {
	scope := access.Scope
	if scope.Storage == "firestore" {
		return a.detective.AdmitQuickSearchItem(ctx, actor, scope.SpaceID, scope.Project, d)
	}
	return a.admitGitHub(ctx, actor, access, d)
}

type quickSearchCacheKey struct{}

// Request-only readers share a verified source snapshot across columns. No
// permission/visibility evidence is cached across requests or final Resolve.
type quickSearchRequestCache struct {
	mu      sync.Mutex
	readers map[string]func(string) ([]byte, error)
	pending map[string]*quickSearchReaderCall
}

// ResolveCleanup proves current repository administration without reading project contents.
// It grants no search, indexing, source-read or paid-project mutation capability.
func (a quickSearchAuthority) ResolveCleanup(ctx context.Context, actor string, input qs.Scope) (qs.Scope, error) {
	if actor == "" || a.github.provider() == nil || input.Storage != "github.com" || input.SpaceID != "" {
		return qs.Scope{}, qs.ErrDenied
	}
	repo, owner, folder, ok := parseGitHubProjectKey(input.Project)
	if !ok {
		return qs.Scope{}, qs.ErrInvalid
	}
	selected, e := a.github.provider().ResolveRepositoryByName(ctx, actor, owner, repo)
	if e != nil || selected.ID <= 0 || !selected.Permissions.Admin || !strings.EqualFold(selected.Owner, owner) || !strings.EqualFold(selected.Name, repo) {
		return qs.Scope{}, qs.ErrDenied
	}
	return qs.Scope{Storage: "github.com", RepositoryID: selected.ID, Project: folder}, nil
}
