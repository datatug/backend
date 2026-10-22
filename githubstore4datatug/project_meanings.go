package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

const meaningsFile = "datatug-meanings.json"

var gitHubMeaningBoardSource = datatug.MeaningBoardSourceFromBoard

func (s *ProjectSnapshot) MeaningDocument(ctx context.Context) (datatug.ProjectMeaningsDocument, error) {
	document := datatug.ProjectMeaningsDocument{Version: 1, Entities: []datatug.MeaningEntity{}}
	body, err := s.ReadFile(ctx, meaningsFile)
	if errors.Is(err, ErrProjectFileMissing) {
		return document, nil
	}
	if err != nil {
		return document, err
	}
	document = datatug.ProjectMeaningsDocument{}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if len(body) > maxProjectAssetBytes || decoder.Decode(&document) != nil || decoder.Decode(new(any)) != io.EOF || document.Validate() != nil {
		return document, ErrInvalidProjectSnapshot
	}
	return document, nil
}

// ProjectMeanings uses one actor-authorized immutable repository snapshot for
// definitions, every nested query, dashboards and declared environment metadata.
func (s *ProjectSnapshot) ProjectMeanings(ctx context.Context, project string, writable bool) (datatug.ProjectMeaningsDocument, datatug.ProjectMeaningsCatalog, error) {
	document, err := s.MeaningDocument(ctx)
	if err != nil {
		return document, datatug.ProjectMeaningsCatalog{}, err
	}
	catalog, err := s.meaningCatalogForDocument(ctx, document, project, writable)
	return document, catalog, err
}
func (s *ProjectSnapshot) meaningCatalogForDocument(ctx context.Context, document datatug.ProjectMeaningsDocument, project string, writable bool) (datatug.ProjectMeaningsCatalog, error) {
	queries, err := s.meaningQueries(ctx)
	if err != nil {
		return datatug.ProjectMeaningsCatalog{}, err
	}
	briefs, err := s.Boards(ctx)
	if err != nil {
		return datatug.ProjectMeaningsCatalog{}, err
	}
	boards := make([]datatug.MeaningBoardSource, 0, len(briefs))
	for _, brief := range briefs {
		board, err := s.Board(ctx, brief.ID)
		if err != nil {
			return datatug.ProjectMeaningsCatalog{}, err
		}
		source, err := gitHubMeaningBoardSource(*board)
		if err != nil {
			return datatug.ProjectMeaningsCatalog{}, err
		}
		boards = append(boards, source)
	}
	return datatug.BuildProjectMeaningsCatalog(document, queries, boards, datatug.MeaningScope{Storage: "github.com", Project: project, Branch: s.Branch}, writable, true)
}

func (s *ProjectSnapshot) meaningQueries(ctx context.Context) ([]datatug.MeaningQuerySource, error) {
	queries := []datatug.MeaningQuerySource{}
	seen := map[string]bool{}
	total := 0
	environments := datatug.Environments{}
	for name := range s.files {
		if strings.HasPrefix(name, "environments/") {
			var err error
			environments, err = s.Environments(ctx)
			if err != nil {
				return nil, err
			}
			break
		}
	}
	for name := range s.files {
		if !strings.HasPrefix(name, "queries/") || (!strings.HasSuffix(name, ".query.json") && !strings.HasSuffix(name, ".sql.json")) {
			continue
		}
		body, err := s.ReadFile(ctx, name)
		if err != nil {
			return nil, err
		}
		total += len(body)
		if total > maxListedQueryBytes {
			return nil, ErrInvalidProjectSnapshot
		}
		var query datatug.QueryDef
		if strings.HasSuffix(name, ".sql.json") {
			// Legacy browser definitions are deliberately not canonical QueryDefs.
			// Project only the owning Meaning reference fields for this read-only
			// catalogue; raw legacy bytes and unsupported-save policy remain intact.
			var metadata struct {
				Title         string                      `json:"title"`
				SemanticModel *datatug.QuerySemanticModel `json:"semanticModel"`
				Targets       []datatug.QueryDefTarget    `json:"targets"`
			}
			if json.Unmarshal(body, &metadata) != nil {
				return nil, ErrInvalidProjectSnapshot
			}
			query.Title, query.SemanticModel, query.Targets = metadata.Title, metadata.SemanticModel, metadata.Targets
		} else if json.Unmarshal(body, &query) != nil {
			return nil, ErrInvalidProjectSnapshot
		}
		id := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, "queries/"), ".query.json"), ".sql.json")
		if id == "" || seen[id] {
			return nil, ErrInvalidProjectSnapshot
		}
		seen[id] = true
		query.ID = path.Base(id)
		queries = append(queries, datatug.MeaningQuerySource{ID: id, Title: query.Title, SemanticModel: query.SemanticModel, Databases: datatug.MeaningDatabasesForQueryTargets(query, environments)})
	}
	return queries, nil
}

func (r *queryRepository) ChangeMeanings(ctx context.Context, folder, project, sharedProject, branch string, request datatug.ProjectMeaningWrite, beforeCommit func() error) (datatug.ProjectMeaningAck, error) {
	var empty datatug.ProjectMeaningAck
	snapshot, err := OpenProjectSnapshot(ctx, r.client, folder, branch)
	if err != nil {
		return empty, err
	}
	summary, err := snapshot.ProjectSummary(ctx)
	if err != nil {
		return empty, err
	}
	var identity struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(summary, &identity) != nil || identity.ID != sharedProject {
		return empty, ErrInvalidProjectSnapshot
	}
	document, catalog, err := snapshot.ProjectMeanings(ctx, project, true)
	if err != nil {
		return empty, err
	}
	originalID := request.OperationID
	request.OperationID = facade4datatug.MeaningActorOperationID(r.Scope().ActorID, request.OperationID, project, branch)
	next, ack, err := datatug.ApplyProjectMeaningChange(document, catalog, request)
	if err != nil {
		if errors.Is(err, datatug.ErrMeaningConflict) || errors.Is(err, datatug.ErrMeaningOperationConflict) || errors.Is(err, datatug.ErrMeaningReferenced) || errors.Is(err, datatug.ErrMeaningIncomplete) || errors.Is(err, datatug.ErrMeaningReadOnly) {
			return empty, err
		}
		return empty, facade4datatug.ErrGitHubQueryInvalid
	}
	// Replay is proven by the digest-bound receipt in the very same Git blob.
	if _, exists := document.Receipts[request.OperationID]; exists {
		ack.Receipt = originalID
		return ack, nil
	}
	ack.Catalog, err = snapshot.meaningCatalogForDocument(ctx, next, project, true)
	if err != nil {
		return empty, err
	}
	content, err := json.Marshal(next)
	if err != nil || len(content)+1 > maxProjectAssetBytes {
		return empty, ErrInvalidProjectSnapshot
	}
	plan := &facade4datatug.GitHubQuerySavePlan{Changes: []facade4datatug.GitHubQueryFileChange{{Path: folder + "/" + meaningsFile, Content: append(content, '\n')}}, ExpectedTree: map[string]facade4datatug.GitHubQueryExpectedFile{}}
	for name, entry := range snapshot.allFiles {
		plan.ExpectedTree[name] = facade4datatug.GitHubQueryExpectedFile{OID: entry.OID, Mode: entry.Mode, Size: entry.Size}
	}
	if err = beforeCommit(); err != nil {
		return empty, err
	}
	_, err = r.CreateQueryCommit(ctx, branch, snapshot.Head, "Update DataTug meanings", plan)
	if err != nil {
		// A lost response may already have committed the receipt. Prove it
		// from the new immutable head; otherwise an advanced head is a CAS conflict.
		recovered, recoveryErr := OpenProjectSnapshot(ctx, r.client, folder, branch)
		if recoveryErr != nil || recovered.Head == snapshot.Head {
			return empty, err
		}
		saved, current, readErr := recovered.ProjectMeanings(ctx, project, true)
		if readErr == nil {
			if _, exists := saved.Receipts[request.OperationID]; exists {
				_, replay, replayErr := datatug.ApplyProjectMeaningChange(saved, current, request)
				if replayErr == nil {
					replay.Receipt = originalID
					return replay, nil
				}
			}
		}
		return empty, datatug.ErrMeaningConflict
	}
	ack.Receipt = originalID
	return ack, nil
}
