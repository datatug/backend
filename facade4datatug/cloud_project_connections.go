package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"sync"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

var (
	// ErrUnsupportedDemoDB refuses any demoDb other than the pinned entries
	// that carry a browserFixture.
	ErrUnsupportedDemoDB = errors.New("unsupported_demo_db")
	// ErrProjectConnectionsUnsupported refuses save_connection on a project
	// that does not serve its own connection catalog.
	ErrProjectConnectionsUnsupported = errors.New("project does not serve its own connection catalog")
)

// pinnedDemoConnectionsPath is the pinned public catalog inside the embedded
// demo project template.
const pinnedDemoConnectionsPath = "datatug/connections/demo-db.json"

// cloudProjectDemoDBs maps the v1 save_connection picks to their pinned
// -sqlite entries, the only two that carry a browserFixture.
var cloudProjectDemoDBs = map[string]string{"chinook": "chinook-sqlite", "northwind": "northwind-sqlite"}

// PinnedDemoConnections is the pinned demo-db.json: its top-level format and
// every connection entry's exact bytes, keyed by entry id.
type PinnedDemoConnections struct {
	Format  json.RawMessage
	Entries map[string]json.RawMessage
}

var (
	pinnedDemoConnectionsOnce sync.Once
	pinnedDemoConnections     PinnedDemoConnections
	pinnedDemoConnectionsErr  error
	demoProjectTemplateFiles  = template4datatug.DemoProjectFiles
	loadPinnedDemoConnections = ReadPinnedDemoConnections
)

// ReadPinnedDemoConnections parses the verified embedded catalog once.
func ReadPinnedDemoConnections() (PinnedDemoConnections, error) {
	pinnedDemoConnectionsOnce.Do(func() {
		pinnedDemoConnections, pinnedDemoConnectionsErr = parsePinnedDemoConnections()
	})
	return pinnedDemoConnections, pinnedDemoConnectionsErr
}

func parsePinnedDemoConnections() (PinnedDemoConnections, error) {
	files, err := demoProjectTemplateFiles("datatug")
	if err != nil {
		return PinnedDemoConnections{}, err
	}
	var catalog struct {
		Format      json.RawMessage   `json:"format"`
		Connections []json.RawMessage `json:"connections"`
	}
	if err := json.Unmarshal(files[pinnedDemoConnectionsPath], &catalog); err != nil || len(catalog.Format) == 0 {
		return PinnedDemoConnections{}, ErrSharedProjectQueryUnavailable
	}
	out := PinnedDemoConnections{Format: catalog.Format, Entries: make(map[string]json.RawMessage, len(catalog.Connections))}
	for _, entry := range catalog.Connections {
		var head struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(entry, &head) != nil || head.ID == "" || out.Entries[head.ID] != nil {
			return PinnedDemoConnections{}, ErrSharedProjectQueryUnavailable
		}
		out.Entries[head.ID] = entry
	}
	for _, id := range cloudProjectDemoDBs {
		var entry struct {
			BrowserFixture json.RawMessage `json:"browserFixture"`
			FixtureSha256  string          `json:"fixtureSha256"`
		}
		if json.Unmarshal(out.Entries[id], &entry) != nil || len(entry.BrowserFixture) == 0 || entry.FixtureSha256 == "" {
			return PinnedDemoConnections{}, ErrSharedProjectQueryUnavailable
		}
	}
	return out, nil
}

// CloudProjectDemoConnectionID returns the pinned entry id of a v1 pick.
func CloudProjectDemoConnectionID(demoDB string) (string, error) {
	id, ok := cloudProjectDemoDBs[demoDB]
	if !ok {
		return "", ErrUnsupportedDemoDB
	}
	return id, nil
}

// ProjectConnectionSaveCommand is save_connection's command.
type ProjectConnectionSaveCommand struct {
	ActorID, SpaceID, ProjectID, OperationID, IfMatch, DemoDB string
}

func (c ProjectConnectionSaveCommand) Validate() error {
	if _, err := CloudProjectDemoConnectionID(c.DemoDB); err != nil {
		return err
	}
	if c.ActorID == "" || len(c.ActorID) > 128 || models4datatug.ValidateSharedProjectIdentifier(c.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(c.ProjectID) != nil || models4datatug.ValidateSharedProjectIdentifier(c.OperationID) != nil {
		return ErrSharedProjectQueryInvalid
	}
	if revision, err := strconv.ParseInt(c.IfMatch, 10, 64); err != nil || revision < 1 || strconv.FormatInt(revision, 10) != c.IfMatch {
		return ErrSharedProjectQueryInvalid
	}
	return nil
}

// SaveProjectConnection copies the pinned <demoDb>-sqlite entry verbatim into
// the project's own connections and increments connectionsRevision (REQ
// project-connections). Nothing is fetched, validated or re-hashed. An entry
// already present changes nothing; an identical retry returns its receipt.
func (s *SharedProjectService) SaveProjectConnection(ctx context.Context, command ProjectConnectionSaveCommand) (models4datatug.ProjectConnectionSaveResult, error) {
	var result models4datatug.ProjectConnectionSaveResult
	if s == nil || sharedProjectPortAbsent(s.db) || s.now == nil || ctx == nil {
		return result, ErrSharedProjectQueryUnavailable
	}
	if err := command.Validate(); err != nil {
		return result, err
	}
	connectionID, _ := CloudProjectDemoConnectionID(command.DemoDB)
	pinned, err := loadPinnedDemoConnections()
	if err != nil {
		return result, err
	}
	entry := pinned.Entries[connectionID]
	digest := models4datatug.ProjectConnectionSaveDigest(command.ActorID, command.SpaceID, command.ProjectID, command.OperationID, command.IfMatch, command.DemoDB)
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.readProjectAccessAdmittingPrivateOwner(txCtx, tx, command.ActorID, command.SpaceID, command.ProjectID, true)
		if err != nil {
			return err
		}
		at := s.now().UTC()
		if err := s.verifyQueryProjectWriteService(txCtx, tx, access, at); err != nil {
			return err
		}
		receiptRecord, receipt := models4datatug.NewProjectConnectionSaveReceiptRecord(command.SpaceID, command.ProjectID, command.ActorID, command.OperationID)
		if err := tx.Get(txCtx, receiptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		if receiptRecord.Exists() {
			if receipt.Version != 1 || receipt.ActorID != command.ActorID || receipt.SpaceID != command.SpaceID || receipt.ProjectID != command.ProjectID || receipt.OperationID != command.OperationID || receipt.RequestDigest != digest {
				return dto.ErrOperationConflict
			}
			result = receipt.Result
			return nil
		}
		projectRecord, project := models4datatug.NewSharedProjectRecord(command.SpaceID, command.ProjectID)
		if err := tx.Get(txCtx, projectRecord); err != nil {
			return err
		}
		if !project.IsCloudProject() {
			return ErrProjectConnectionsUnsupported
		}
		if _, present := project.Connections[connectionID]; present {
			result = models4datatug.ProjectConnectionSaveResult{ConnectionID: connectionID, ConnectionsRevision: project.ConnectionsRevision}
			return nil
		}
		if strconv.FormatInt(project.ConnectionsRevision, 10) != command.IfMatch {
			return ErrSharedProjectQueryConflict
		}
		result = models4datatug.ProjectConnectionSaveResult{ConnectionID: connectionID, ConnectionsRevision: project.ConnectionsRevision + 1}
		*receipt = models4datatug.ProjectConnectionSaveReceipt{
			Version: 1, ActorID: command.ActorID, SpaceID: command.SpaceID, ProjectID: command.ProjectID,
			OperationID: command.OperationID, RequestDigest: digest, Result: result, CreatedAt: at,
		}
		if err := tx.Update(txCtx, projectRecord.Key(), []update.Update{
			update.ByFieldPath([]string{"connections", connectionID}, string(entry)),
			update.ByFieldName("connectionsRevision", result.ConnectionsRevision),
		}); err != nil {
			return err
		}
		return tx.Insert(txCtx, receiptRecord)
	})
	if err != nil {
		return models4datatug.ProjectConnectionSaveResult{}, err
	}
	return result, nil
}

// ProjectConnectionCatalog is a project's own connection catalog. Own is
// false for a legacy Space project, which keeps the pinned demo catalog.
type ProjectConnectionCatalog struct {
	Own      bool
	Revision int64
	Extra    map[string]json.RawMessage
	Format   json.RawMessage
	Entries  []json.RawMessage
}

// MarshalJSON writes {format, connections, connectionsRevision} with every
// entry's stored bytes. connectionsRevision repeats the ETag in the body, so a
// cross-origin browser can send it as save_connection's ifMatch.
func (c ProjectConnectionCatalog) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`{"format":`)
	b.Write(c.Format)
	keys := make([]string, 0, len(c.Extra))
	for key := range c.Extra {
		if key != "format" && key != "connections" && key != "connectionsRevision" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		encoded, _ := json.Marshal(key)
		b.WriteByte(',')
		b.Write(encoded)
		b.WriteByte(':')
		b.Write(c.Extra[key])
	}
	b.WriteString(`,"connections":[`)
	for i, entry := range c.Entries {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(entry)
	}
	b.WriteString(`],"connectionsRevision":`)
	b.WriteString(strconv.FormatInt(c.Revision, 10))
	b.WriteString("}")
	return b.Bytes(), nil
}

// ReadProjectConnectionCatalog serves the project's own connections when its
// connectionCatalog is "own" (REQ per-project-connection-catalog). The field,
// never an empty map, tells it apart from a legacy Space project.
func (s *SharedProjectService) ReadProjectConnectionCatalog(ctx context.Context, actorID, spaceID, projectID string) (ProjectConnectionCatalog, error) {
	var catalog ProjectConnectionCatalog
	if s == nil || !validSharedProjectQueryRequest(ctx, actorID, spaceID, projectID) || sharedProjectPortAbsent(s.db) {
		return catalog, ErrSharedProjectQueryInvalid
	}
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.readProjectAccessAdmittingPrivateOwner(txCtx, tx, actorID, spaceID, projectID, false); err != nil {
			return err
		}
		projectRecord, project := models4datatug.NewSharedProjectRecord(spaceID, projectID)
		if err := tx.Get(txCtx, projectRecord); err != nil {
			return err
		}
		if !project.IsCloudProject() {
			return nil
		}
		ids := make([]string, 0, len(project.Connections))
		for id := range project.Connections {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		catalog = ProjectConnectionCatalog{Own: true, Revision: project.ConnectionsRevision, Entries: make([]json.RawMessage, 0, len(ids))}
		if project.CloneSource != nil {
			files, err := copiedProjectFiles(project.CloneFiles)
			if err != nil {
				return err
			}
			var manifest struct {
				ConnectionCatalog string `json:"connectionCatalog"`
			}
			if json.Unmarshal(files["datatug-project.json"], &manifest) != nil {
				return ErrSharedProjectQueryUnavailable
			}
			if manifest.ConnectionCatalog != "" {
				var fields map[string]json.RawMessage
				if json.Unmarshal(files[manifest.ConnectionCatalog], &fields) != nil {
					return ErrSharedProjectQueryUnavailable
				}
				catalog.Format = fields["format"]
				delete(fields, "connections")
				catalog.Extra = fields
			}
		}

		for _, id := range ids {
			if !json.Valid([]byte(project.Connections[id])) {
				return ErrSharedProjectQueryUnavailable
			}
			entry := json.RawMessage(project.Connections[id])
			archived, err := projectObjectArchived(txCtx, tx, spaceID, projectID, datatug.ProjectObjectRef{Kind: "connection", ID: id})
			if err != nil {
				return err
			}
			if archived {
				var fields map[string]json.RawMessage
				if json.Unmarshal(entry, &fields) != nil || fields == nil {
					return ErrSharedProjectQueryUnavailable
				}
				fields["archived"] = json.RawMessage(`true`)
				// Each raw value was validated by the entry's object decode;
				// replacing a top-level boolean adds no nesting or invalid bytes.
				entry, _ = json.Marshal(fields)
			}
			catalog.Entries = append(catalog.Entries, entry)
		}
		return nil
	})
	if err != nil {
		return ProjectConnectionCatalog{}, err
	}
	if catalog.Own && len(catalog.Format) == 0 {
		pinned, err := loadPinnedDemoConnections()
		if err != nil {
			return ProjectConnectionCatalog{}, err
		}
		catalog.Format = pinned.Format
	}
	return catalog, nil
}
