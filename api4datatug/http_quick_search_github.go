package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/githubstore4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"strings"
)

func (a quickSearchAuthority) admitGitHub(ctx context.Context, actor string, access qs.Access, d qs.Document) error {
	read, err := a.gitHubReader(ctx, actor, access)
	if err != nil {
		return err
	}

	r := d.Reference
	if d.Kind == "tag" {
		body, e := read("datatug-project.json")
		if e != nil {
			return qs.ErrDenied
		}
		var manifest map[string]any
		if json.Unmarshal(body, &manifest) != nil {
			return qs.ErrDenied
		}
		if currentTagExists(manifest["tags"], d.Name) && qs.EqualMetadata(d, qs.NamedDocument("tag", d.Name, d.Name, []string{d.Name}, qs.Reference{ObjectID: d.Name})) {
			return nil
		}
		return qs.ErrDenied
	}
	if d.Kind == "table" || d.Kind == "column" || d.Kind == "view" {
		return admitGitHubSchema(read, d)
	}

	var files []string
	simple := func(s string) bool { return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\") }
	if d.Kind == "query" {
		if !simple(r.ObjectID) {
			return qs.ErrDenied
		}
		prefix := "queries/"
		if r.Folder != "" && r.Folder != "~" {
			for _, segment := range strings.Split(r.Folder, "/") {
				if !simple(segment) {
					return qs.ErrDenied
				}
			}
			prefix += r.Folder + "/"
		}
		files = []string{prefix + r.ObjectID + ".query.json", prefix + r.ObjectID + ".sql.json"}
	} else {
		id := r.ObjectID
		if !simple(id) {
			return qs.ErrDenied
		}
		switch d.Kind {
		case "dashboard":
			files = []string{"boards/" + id + ".board.json", "boards/" + id + "/board.json"}
		case "entity":
			files = []string{"entities/" + id + ".entity.json", "entities/" + id + "/entity.json", "entities/" + id + "/" + id + ".entity.json"}
		case "environment":
			files = []string{"environments/" + id + ".env.json", "environments/" + id + "/" + id + ".env.json"}
		case "server":
			files = []string{"servers/" + id + ".server.json", "dbservers/" + id + ".dbserver.json"}
		case "check":
			files = []string{"checks/" + id + ".json"}
		default:
			return qs.ErrDenied
		}
	}
	for _, file := range files {
		body, e := read(file)
		if e != nil {
			continue
		}
		if githubstore4datatug.ValidateQuickSearchAsset(d.Kind, r.ObjectID, body) != nil {
			return qs.ErrDenied
		}
		ref := qs.Reference{ObjectID: r.ObjectID}
		id := r.ObjectID
		if d.Kind == "query" {
			ref.Folder = r.Folder
			if ref.Folder == "" {
				ref.Folder = "~"
			}
			if ref.Folder != "~" {
				id = ref.Folder + "/" + r.ObjectID
			}
		}
		if d.Kind == "environment" {
			ref.EnvironmentID = r.ObjectID
		}
		canonical, e := qs.NamedDocumentJSON(d.Kind, id, body, ref)
		if e == nil && qs.EqualMetadata(d, canonical) {
			return nil
		}
	}
	return qs.ErrDenied
}

func currentTagExists(value any, name string) bool {
	switch tags := value.(type) {
	case []any:
		for _, tag := range tags {
			switch t := tag.(type) {
			case string:
				if t == name {
					return true
				}
			case map[string]any:
				if t["name"] == name || t["id"] == name {
					return true
				}
			}
		}
	case map[string]any:
		_, ok := tags[name]
		return ok
	}
	return false
}

func admitGitHubSchema(read func(string) ([]byte, error), d qs.Document) error {
	canonical, e := qs.SchemaDocumentFromSource(read, d)
	if e != nil || !qs.EqualMetadata(d, canonical) {
		return qs.ErrDenied
	}
	return nil
}
func schemaMetadataDocument(body []byte, d qs.Document, _ string) (qs.Document, error) {
	return qs.InlineSchemaDocument(body, d)
}

func (a quickSearchAuthority) gitHubReader(ctx context.Context, actor string, access qs.Access) (func(string) ([]byte, error), error) {
	create := func() (func(string) ([]byte, error), error) {
		scope := access.Scope
		owner, name, folder := access.GitHubOwner, access.GitHubName, scope.Project
		if access.Audience == "public" {
			repo, err := a.public.Resolve(ctx, owner, name, folder, scope.Branch)
			if err != nil || repo.RepositoryID != scope.RepositoryID {
				return nil, qs.ErrDenied
			}
			return func(file string) ([]byte, error) { return a.public.ReadFile(ctx, repo, scope.Branch, folder+"/"+file) }, nil
		}
		selected, client, registered, err := authorizeRegisteredGitHubProject(ctx, a.github, actor, name, owner, folder)
		if err != nil || selected.ID != scope.RepositoryID {
			return nil, qs.ErrDenied
		}
		snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, scope.Branch)
		if err != nil {
			return nil, qs.ErrDenied
		}
		summary, err := snapshot.ProjectSummary(ctx)
		var manifest struct {
			ID string `json:"id"`
		}
		if err != nil || json.Unmarshal(summary, &manifest) != nil || manifest.ID != registered.SharedProjectID {
			return nil, qs.ErrDenied
		}
		return func(file string) ([]byte, error) { return snapshot.ReadFile(ctx, file) }, nil
	}
	if cache, _ := ctx.Value(quickSearchCacheKey{}).(*quickSearchRequestCache); cache != nil {
		return cache.reader(ctx, access.Scope.Key(), create)
	}
	return create()
}

// AdmitBatch opts GitHub into bounded reads; hosted authorities stay sequential.
func (a quickSearchAuthority) AdmitBatch(ctx context.Context, actor string, access qs.Access, docs []qs.Document) []error {
	if access.Scope.Storage != "github.com" {
		out := make([]error, len(docs))
		for i, d := range docs {
			out[i] = a.Admit(ctx, actor, access, d)
		}
		return out
	}
	if cache, _ := ctx.Value(quickSearchCacheKey{}).(*quickSearchRequestCache); cache == nil {
		ctx = context.WithValue(ctx, quickSearchCacheKey{}, &quickSearchRequestCache{})
	}
	return qs.ReadBatch(ctx, len(docs), func(i int) error { return a.Admit(ctx, actor, access, docs[i]) })
}
