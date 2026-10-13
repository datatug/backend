package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"sort"
	"strconv"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/datatug/datatug-core/pkg/investigation"
)

// aiSnapshotInTx derives the assistant's entire authority from the same
// project-contact proof and bounded private records used by ordinary routes.
// Its revision covers resource additions and removals as well as edits.
func (s *DetectiveService) aiSnapshotInTx(ctx context.Context, tx dal.ReadTransaction, actor, space, project string) (detectiveai.Snapshot, error) {
	var snapshot detectiveai.Snapshot
	access, err := s.detectiveAccess(ctx, tx, actor, space, project, false)
	if err != nil || !access.CanRun {
		return snapshot, ErrDetectiveUnauthorized
	}
	snapshot.Environments = append([]string{}, access.Environments...)
	sort.Strings(snapshot.Environments)
	read := func(collection string, add func([]byte) error) error {
		return listDetectiveDocuments(ctx, tx, space, project, collection, "", detectiveCatalogLimit, add)
	}
	if err = read(models4datatug.DetectiveChecksCollection, func(raw []byte) error {
		var value detective.Check
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		snapshot.Checks = append(snapshot.Checks, detectiveai.Resource{ID: value.ID, Title: value.Title, Revision: strconv.FormatInt(value.Version, 10), Inputs: value.Inputs})
		return nil
	}); err != nil {
		return snapshot, err
	}
	if err = read(models4datatug.DetectiveValidatorsCollection, func(raw []byte) error {
		var value detective.PublishedValidator
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		snapshot.Validators = append(snapshot.Validators, detectiveai.Resource{ID: value.ID, Title: value.ID, Revision: strconv.FormatInt(value.Version, 10)})
		return nil
	}); err != nil {
		return snapshot, err
	}
	if err = read(models4datatug.DetectiveScenariosCollection, func(raw []byte) error {
		var value detective.Scenario
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		snapshot.Scenarios = append(snapshot.Scenarios, detectiveai.Resource{ID: value.ID, Title: value.Title, Revision: strconv.FormatInt(value.Version, 10), Inputs: value.Inputs})
		return nil
	}); err != nil {
		return snapshot, err
	}
	if err = read(models4datatug.DetectiveCasesCollection, func(raw []byte) error {
		var value detective.Case
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		snapshot.Cases = append(snapshot.Cases, detectiveai.Resource{ID: value.ID, Title: value.Title, Revision: strconv.FormatInt(value.Version, 10)})
		return nil
	}); err != nil {
		return snapshot, err
	}
	if err = listDetectiveDocuments(ctx, tx, space, project, models4datatug.DetectiveRunsCollection, "", 50, func(raw []byte) error {
		var value detective.CheckRun
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		snapshot.Runs = append(snapshot.Runs, detectiveai.Resource{ID: value.ID, Title: value.CheckID, Revision: value.ExecutionStatus + ":" + value.StartedAt.UTC().Format("20060102150405.000000000")})
		return nil
	}); err != nil {
		return snapshot, err
	}
	if err = s.aiQueriesInTx(ctx, tx, space, project, &snapshot); err != nil {
		return snapshot, err
	}
	var localValidators []struct {
		QueryID string `json:"queryId"`
		Version int64  `json:"version"`
	}
	if err = read(models4datatug.DetectiveQueryValidatorsCollection, func(raw []byte) error {
		var value detective.QueryValidators
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		localValidators = append(localValidators, struct {
			QueryID string `json:"queryId"`
			Version int64  `json:"version"`
		}{value.QueryID, value.Version})
		return nil
	}); err != nil {
		return snapshot, err
	}
	for _, list := range []*[]detectiveai.Resource{&snapshot.Queries, &snapshot.Checks, &snapshot.Validators, &snapshot.Scenarios, &snapshot.Cases, &snapshot.Runs} {
		sort.Slice(*list, func(i, j int) bool { return (*list)[i].ID < (*list)[j].ID })
	}
	sort.Slice(localValidators, func(i, j int) bool { return localValidators[i].QueryID < localValidators[j].QueryID })
	encoded, err := json.Marshal(struct {
		Snapshot        detectiveai.Snapshot `json:"snapshot"`
		QueryValidators any                  `json:"queryValidators"`
	}{snapshot, localValidators})
	if err != nil {
		return snapshot, ErrDetectiveUnavailable
	}
	digest := sha256.Sum256(encoded)
	snapshot.CatalogRevision = hex.EncodeToString(digest[:])
	return snapshot, nil
}

func (s *DetectiveService) aiQueriesInTx(ctx context.Context, tx dal.ReadTransaction, space, project string, snapshot *detectiveai.Snapshot) error {
	projectRecord, _ := models4datatug.NewSharedProjectRecord(space, project)
	query := dal.From(dal.NewCollectionRef(models4datatug.SharedProjectQueriesCollection, "", projectRecord.Key())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(201).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(models4datatug.SharedProjectQueriesCollection, reflect.String, new(models4datatug.SharedProjectQuery))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	for {
		row, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		value, ok := row.Data().(*models4datatug.SharedProjectQuery)
		if !ok || value.Validate() != nil || value.SpaceID != space || value.ProjectID != project {
			return ErrDetectiveUnavailable
		}
		if len(snapshot.Queries) >= 200 {
			return ErrDetectiveCapacity
		}
		inputs := make([]detective.Input, 0, len(value.Query.Parameters))
		for _, param := range value.Query.Parameters {
			cardinality := "scalar"
			if param.IsMultiValue {
				cardinality = "set"
			}
			inputs = append(inputs, detective.Input{Name: param.ID, Type: investigation.ValueType(param.Type), Cardinality: cardinality, Required: param.IsRequired})
		}
		id := value.Query.ID
		if value.FolderPath != "" {
			id = value.FolderPath + "/" + id
		}
		snapshot.Queries = append(snapshot.Queries, detectiveai.Resource{ID: id, Title: value.Query.Title, Revision: value.Revision, Inputs: inputs})
	}
}
