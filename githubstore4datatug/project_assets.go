package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"sort"
	"strings"

	"github.com/datatug/datatug-core/pkg/datatug"
)

var (
	maxProjectAssets       = 100
	maxProjectAssetBytes   = 256 << 10
	maxProjectAssetListLen = 2 << 20
)

var projectAssetIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func validProjectAssetID(id string) bool {
	return id != "." && id != ".." && projectAssetIDPattern.MatchString(id)
}

func (s *ProjectSnapshot) assetFiles(prefix, suffix, nestedName string) (map[string]string, error) {
	paths := make(map[string]string)
	for name := range s.files {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		relative := strings.TrimPrefix(name, prefix)
		parts := strings.Split(relative, "/")
		var id string
		switch {
		case len(parts) == 1 && strings.HasSuffix(parts[0], suffix):
			id = strings.TrimSuffix(parts[0], suffix)
		case len(parts) == 2 && parts[1] == nestedName:
			id = parts[0]
		default:
			continue
		}
		if !validProjectAssetID(id) {
			return nil, ErrInvalidProjectSnapshot
		}
		if previous, exists := paths[id]; exists && previous != name {
			// Dual layouts are supported only when their decoded models agree;
			// retain both candidates so the caller can reconcile them.
			paths[id] = previous + "\x00" + name
		} else {
			paths[id] = name
		}
	}
	if len(paths) > maxProjectAssets {
		return nil, ErrInvalidProjectSnapshot
	}
	return paths, nil
}

func (s *ProjectSnapshot) readAssetCandidates(ctx context.Context, encodedPaths string) ([][]byte, error) {
	paths := strings.Split(encodedPaths, "\x00")
	contents := make([][]byte, 0, len(paths))
	for _, name := range paths {
		content, err := s.ReadFile(ctx, name)
		if err != nil || len(content) > maxProjectAssetBytes || !json.Valid(content) {
			return nil, ErrInvalidProjectSnapshot
		}
		contents = append(contents, content)
	}
	return contents, nil
}

func (s *ProjectSnapshot) Boards(ctx context.Context) ([]datatug.ProjBoardBrief, error) {
	paths, err := s.assetFiles("boards/", ".board.json", "board.json")
	if err != nil {
		return nil, err
	}
	ids := sortedAssetIDs(paths)
	out := make([]datatug.ProjBoardBrief, 0, len(ids))
	var total int
	for _, id := range ids {
		contents, err := s.readAssetCandidates(ctx, paths[id])
		if err != nil {
			return nil, err
		}
		board, err := decodeBoard(contents[0], id)
		if err != nil {
			return nil, err
		}
		for _, content := range contents[1:] {
			other, err := decodeBoard(content, id)
			if err != nil || !sameJSONModel(board, other) {
				return nil, ErrInvalidProjectSnapshot
			}
		}
		brief := datatug.ProjBoardBrief{ProjItemBrief: board.ProjItemBrief, Parameters: board.Parameters, RequiredParams: board.RequiredParams}
		encoded, _ := json.Marshal(brief)
		total += len(encoded)
		if total > maxProjectAssetListLen {
			return nil, ErrInvalidProjectSnapshot
		}
		out = append(out, brief)
	}
	return out, nil
}

func (s *ProjectSnapshot) Board(ctx context.Context, id string) (*datatug.Board, error) {
	if !validProjectAssetID(id) {
		return nil, ErrInvalidProjectSnapshot
	}
	board, err := readOneAsset(s, ctx, "boards/"+id+".board.json", "boards/"+id+"/board.json", id, decodeBoard)
	if errors.Is(err, errNoProjectAsset) {
		return nil, ErrProjectFileMissing
	}
	return board, err
}

// Cards lists the briefs of the project's cards. A card stored in both layouts
// is read from the folder form, which wins (spec: project-cards). A stray file
// whose name is no card id, or a card that does not validate, is left out of
// the list (and logged): one bad file must not hide the project's cards.
func (s *ProjectSnapshot) Cards(ctx context.Context) ([]datatug.CardBrief, error) {
	seen := map[string]bool{}
	for name := range s.files {
		rest, ok := strings.CutPrefix(name, "cards/")
		if !ok {
			continue
		}
		parts := strings.Split(rest, "/")
		var id string
		switch {
		case len(parts) == 1 && strings.HasSuffix(parts[0], ".card.json"):
			id = strings.TrimSuffix(parts[0], ".card.json")
		case len(parts) == 2 && parts[1] == "card.json":
			id = parts[0]
		default:
			continue
		}
		if !datatug.CardIDPattern.MatchString(id) {
			log.Printf("githubstore: skipping %s: not a card id", name)
			continue
		}
		seen[id] = true
	}
	if len(seen) > maxProjectAssets {
		return nil, ErrInvalidProjectSnapshot
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]datatug.CardBrief, 0, len(ids))
	var total int
	for _, id := range ids {
		card, err := s.readCard(ctx, id)
		if errors.Is(err, errInvalidCardContent) {
			log.Printf("githubstore: skipping invalid card %q: %v", id, err)
			continue
		}
		if err != nil {
			return nil, err // a read failure is not a bad card: never serve a partial list
		}
		brief := card.Brief()
		encoded, _ := json.Marshal(brief)
		total += len(encoded)
		if total > maxProjectAssetListLen {
			return nil, ErrInvalidProjectSnapshot
		}
		out = append(out, brief)
	}
	return out, nil
}

// Card reads one card by id.
func (s *ProjectSnapshot) Card(ctx context.Context, id string) (*datatug.Card, error) {
	if !validProjectAssetID(id) || !datatug.CardIDPattern.MatchString(id) {
		return nil, ErrInvalidProjectSnapshot
	}
	card, err := s.readCard(ctx, id)
	switch {
	case errors.Is(err, errNoProjectAsset):
		return nil, ErrProjectFileMissing
	case errors.Is(err, errInvalidCardContent):
		return nil, ErrInvalidProjectSnapshot
	}
	return card, err
}

// errInvalidCardContent marks a card file that was read but is not a valid card.
// The list skips such a card; a failure to read the file (network, rate limit,
// cancellation) is never this error and always propagates.
var errInvalidCardContent = errors.New("invalid card content")

// readCard reads the card of an id that already passed CardIDPattern.
func (s *ProjectSnapshot) readCard(ctx context.Context, id string) (*datatug.Card, error) {
	for _, name := range []string{"cards/" + id + "/card.json", "cards/" + id + ".card.json"} {
		if _, exists := s.files[name]; !exists {
			continue
		}
		content, err := s.ReadFile(ctx, name)
		if err != nil {
			return nil, err
		}
		if len(content) > maxProjectAssetBytes || !json.Valid(content) {
			return nil, errInvalidCardContent
		}
		card, err := decodeCard(content, id)
		if err != nil {
			return nil, errInvalidCardContent
		}
		return card, nil
	}
	return nil, errNoProjectAsset
}

func (s *ProjectSnapshot) Entities(ctx context.Context) ([]datatug.ProjEntityBrief, error) {
	paths, err := s.assetFiles("entities/", ".entity.json", "")
	if err != nil {
		return nil, err
	}
	// entity nested files are named <id>.entity.json inside the directory.
	for name := range s.files {
		if !strings.HasPrefix(name, "entities/") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(name, "entities/"), "/")
		if len(parts) == 2 && parts[1] == parts[0]+".entity.json" {
			if !validProjectAssetID(parts[0]) {
				return nil, ErrInvalidProjectSnapshot
			}
			if previous, exists := paths[parts[0]]; exists && previous != name {
				paths[parts[0]] = previous + "\x00" + name
			} else {
				paths[parts[0]] = name
			}
		}
	}
	if len(paths) > maxProjectAssets {
		return nil, ErrInvalidProjectSnapshot
	}
	ids := sortedAssetIDs(paths)
	out := make([]datatug.ProjEntityBrief, 0, len(ids))
	var total int
	for _, id := range ids {
		contents, err := s.readAssetCandidates(ctx, paths[id])
		if err != nil {
			return nil, err
		}
		entity, document, err := decodeEntityDocument(contents[0], id)
		if err != nil {
			return nil, err
		}
		for _, content := range contents[1:] {
			_, otherDocument, err := decodeEntityDocument(content, id)
			if err != nil || string(document) != string(otherDocument) {
				return nil, ErrInvalidProjectSnapshot
			}
		}
		brief := datatug.ProjEntityBrief{ProjItemBrief: entity.ProjItemBrief}
		encoded, _ := json.Marshal(brief)
		total += len(encoded)
		if total > maxProjectAssetListLen {
			return nil, ErrInvalidProjectSnapshot
		}
		out = append(out, brief)
	}
	return out, nil
}

func (s *ProjectSnapshot) Entity(ctx context.Context, id string) (json.RawMessage, error) {
	if !validProjectAssetID(id) {
		return nil, ErrInvalidProjectSnapshot
	}
	flat := "entities/" + id + ".entity.json"
	nested := "entities/" + id + "/" + id + ".entity.json"
	contents, err := readAssetPair(ctx, s, flat, nested)
	if errors.Is(err, errNoProjectAsset) {
		return nil, ErrProjectFileMissing
	}
	if err != nil {
		return nil, err
	}
	_, document, err := decodeEntityDocument(contents[0], id)
	if err != nil {
		return nil, err
	}
	for _, content := range contents[1:] {
		_, otherDocument, err := decodeEntityDocument(content, id)
		if err != nil || string(document) != string(otherDocument) {
			return nil, ErrInvalidProjectSnapshot
		}
	}
	return document, nil
}

type EnvironmentPresentation struct {
	Label string `json:"label,omitempty"`
	Icon  string `json:"icon,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

type SafeEnvironment struct {
	ID           string                   `json:"id"`
	Title        string                   `json:"title,omitempty"`
	Presentation *EnvironmentPresentation `json:"presentation,omitempty"`
}

func (s *ProjectSnapshot) SafeEnvironments(ctx context.Context) ([]SafeEnvironment, error) {
	paths := make(map[string]string)
	for name := range s.files {
		parts := strings.Split(name, "/")
		if len(parts) < 3 || parts[0] != "environments" {
			continue
		}
		id := parts[1]
		if !validProjectAssetID(id) {
			return nil, ErrInvalidProjectSnapshot
		}
		if len(parts) == 3 && parts[2] == id+".env.json" {
			paths[id] = name
		} else if len(parts) == 3 && parts[2] == "environment-summary.json" {
			if paths[id] == "" {
				paths[id] = name
			}
		} else if paths[id] == "" {
			// Directory identity is authoritative even when the project keeps
			// only catalogs or other nested files under this environment.
			paths[id] = ""
		}
	}
	if len(paths) > maxProjectAssets {
		return nil, ErrInvalidProjectSnapshot
	}
	ids := sortedAssetIDs(paths)
	out := make([]SafeEnvironment, 0, len(ids))
	var total int
	for _, id := range ids {
		selected := SafeEnvironment{ID: id, Title: id}
		if paths[id] != "" {
			contents, err := s.readAssetCandidates(ctx, paths[id])
			if err != nil {
				return nil, err
			}
			content := contents[0]
			var env datatug.Environment
			if json.Unmarshal(content, &env) != nil || (env.ID != "" && env.ID != id) {
				return nil, ErrInvalidProjectSnapshot
			}
			env.SetID(id)
			if env.Validate() != nil {
				return nil, ErrInvalidProjectSnapshot
			}
			presentation := safeEnvironmentPresentation(content)
			selected.Title = env.Title
			if selected.Title == "" {
				selected.Title = id
			}
			selected.Presentation = presentation
		}
		encoded, _ := json.Marshal(selected)
		total += len(encoded)
		if total > maxProjectAssetListLen {
			return nil, ErrInvalidProjectSnapshot
		}
		out = append(out, selected)
	}
	return out, nil
}

var errNoProjectAsset = errors.New("project asset missing")

type assetDecoder[T any] func([]byte, string) (*T, error)

func readOneAsset[T any](s *ProjectSnapshot, ctx context.Context, flat, nested, id string, decode assetDecoder[T]) (*T, error) {
	contents, err := readAssetPair(ctx, s, flat, nested)
	if err != nil {
		return nil, err
	}
	value, err := decode(contents[0], id)
	if err != nil {
		return nil, err
	}
	for _, content := range contents[1:] {
		other, err := decode(content, id)
		if err != nil || !sameJSONModel(value, other) {
			return nil, ErrInvalidProjectSnapshot
		}
	}
	return value, nil
}

func readAssetPair(ctx context.Context, s *ProjectSnapshot, flat, nested string) ([][]byte, error) {
	var names []string
	for _, name := range []string{flat, nested} {
		if _, exists := s.files[name]; exists {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, errNoProjectAsset
	}
	return s.readAssetCandidates(ctx, strings.Join(names, "\x00"))
}

func safeEnvironmentPresentation(content []byte) *EnvironmentPresentation {
	var source struct {
		Presentation struct {
			Label string `json:"label"`
			Icon  string `json:"icon"`
			Tone  string `json:"tone"`
		} `json:"presentation"`
	}
	if json.Unmarshal(content, &source) != nil {
		return nil
	}
	p := &EnvironmentPresentation{}
	if label := strings.TrimSpace(source.Presentation.Label); len(label) > 0 && len(label) <= 100 && !strings.ContainsAny(label, "\r\n\x00") {
		p.Label = label
	}
	switch source.Presentation.Icon {
	case "globe-outline", "desktop-outline", "flask-outline", "cloud-outline", "shield-checkmark-outline", "warning-outline":
		p.Icon = source.Presentation.Icon
	}
	switch source.Presentation.Tone {
	case "neutral", "primary", "success", "warning", "danger":
		p.Tone = source.Presentation.Tone
	}
	if p.Label == "" && p.Icon == "" && p.Tone == "" {
		return nil
	}
	return p
}

func decodeBoard(content []byte, id string) (*datatug.Board, error) {
	var value datatug.Board
	if json.Unmarshal(content, &value) != nil || (value.ID != "" && value.ID != id) {
		return nil, ErrInvalidProjectSnapshot
	}
	value.SetID(id)
	if value.Validate() != nil {
		return nil, ErrInvalidProjectSnapshot
	}
	return &value, nil
}

func decodeCard(content []byte, id string) (*datatug.Card, error) {
	var stored struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(content, &stored) != nil || (stored.ID != "" && stored.ID != id) {
		return nil, ErrInvalidProjectSnapshot
	}
	var value datatug.Card
	if json.Unmarshal(content, &value) != nil {
		return nil, ErrInvalidProjectSnapshot
	}
	value.SetID(id)
	if value.Validate() != nil {
		return nil, ErrInvalidProjectSnapshot
	}
	return &value, nil
}

func decodeEntityDocument(content []byte, id string) (*datatug.Entity, json.RawMessage, error) {
	var document map[string]json.RawMessage
	if json.Unmarshal(content, &document) != nil || document == nil {
		return nil, nil, ErrInvalidProjectSnapshot
	}
	if rawID, exists := document["id"]; exists {
		var decoded string
		if json.Unmarshal(rawID, &decoded) != nil || decoded != id {
			return nil, nil, ErrInvalidProjectSnapshot
		}
	} else {
		encodedID, _ := json.Marshal(id)
		document["id"] = encodedID
	}
	var value datatug.Entity
	if json.Unmarshal(content, &value) != nil {
		return nil, nil, ErrInvalidProjectSnapshot
	}
	value.SetID(id)
	if value.Validate() != nil || validateWebEntityMetadata(document) != nil {
		return nil, nil, ErrInvalidProjectSnapshot
	}
	normalized, _ := json.Marshal(document)
	canonical, _ := canonicalJSON(normalized)
	return &value, canonical, nil
}

func canonicalJSON(content []byte) (json.RawMessage, error) {
	decoder := json.NewDecoder(strings.NewReader(string(content)))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return nil, ErrInvalidProjectSnapshot
	}
	canonical, _ := json.Marshal(value)
	return canonical, nil
}

func validateWebEntityMetadata(document map[string]json.RawMessage) error {
	if raw, exists := document["extends"]; exists {
		var value struct {
			Def string `json:"def"`
		}
		if json.Unmarshal(raw, &value) != nil || boundedText(value.Def, 2048) != nil {
			return ErrInvalidProjectSnapshot
		}
	}
	if raw, exists := document["sourceOfRecord"]; exists {
		var value struct {
			DB      string `json:"db"`
			ObjType string `json:"objType"`
			ObjName string `json:"objName"`
		}
		if json.Unmarshal(raw, &value) != nil || boundedText(value.DB, 200) != nil || value.ObjType != "table" || boundedText(value.ObjName, 500) != nil {
			return ErrInvalidProjectSnapshot
		}
	}
	if raw, exists := document["options"]; exists {
		var value struct {
			Sources []struct {
				ContentType string            `json:"contentType"`
				URL         string            `json:"url"`
				Source      string            `json:"source"`
				Mapping     map[string]string `json:"mapping"`
			} `json:"sources"`
		}
		if json.Unmarshal(raw, &value) != nil || len(value.Sources) > maxProjectAssets {
			return ErrInvalidProjectSnapshot
		}
		for _, source := range value.Sources {
			if (source.ContentType != "json" && source.ContentType != "csv" && source.ContentType != "xml") || boundedText(source.URL, 2048) != nil || boundedText(source.Source, 200) != nil || len(source.Mapping) > 1000 {
				return ErrInvalidProjectSnapshot
			}
			for key, item := range source.Mapping {
				if boundedText(key, 500) != nil || boundedText(item, 500) != nil {
					return ErrInvalidProjectSnapshot
				}
			}
		}
	}
	if raw, exists := document["fields"]; exists {
		var fields []map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || len(fields) > 1000 {
			return ErrInvalidProjectSnapshot
		}
		for _, field := range fields {
			if field == nil {
				return ErrInvalidProjectSnapshot
			}
			if rawChecks, ok := field["checks"]; ok {
				var checks []struct {
					Type  string          `json:"type"`
					Value json.RawMessage `json:"value"`
					Title string          `json:"title"`
				}
				if json.Unmarshal(rawChecks, &checks) != nil || len(checks) > 100 {
					return ErrInvalidProjectSnapshot
				}
				for _, check := range checks {
					if (check.Title != "" && boundedText(check.Title, 200) != nil) || !validFieldCheckValue(check.Type, check.Value) {
						return ErrInvalidProjectSnapshot
					}
				}
			}
			if rawPattern, ok := field["namePattern"]; ok {
				var pattern map[string]string
				if json.Unmarshal(rawPattern, &pattern) != nil || len(pattern) != 1 {
					return ErrInvalidProjectSnapshot
				}
				if value, ok := pattern["regexp"]; ok {
					if boundedText(value, 500) != nil {
						return ErrInvalidProjectSnapshot
					}
				} else if value, ok := pattern["wildcard"]; !ok || boundedText(value, 500) != nil {
					return ErrInvalidProjectSnapshot
				}
			}
		}
	}
	return nil
}

func validFieldCheckValue(kind string, raw json.RawMessage) bool {
	switch kind {
	case "regexp", "ref":
		var value string
		return json.Unmarshal(raw, &value) == nil && boundedText(value, 2048) == nil
	case "enum":
		var values []any
		return json.Unmarshal(raw, &values) == nil && len(values) <= 1000
	default:
		return false
	}
}

func boundedText(value string, max int) error {
	if strings.TrimSpace(value) == "" || len(value) > max || strings.ContainsAny(value, "\r\n\x00") {
		return ErrInvalidProjectSnapshot
	}
	return nil
}

func sortedAssetIDs(paths map[string]string) []string {
	ids := make([]string, 0, len(paths))
	for id := range paths {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func sameJSONModel(a, b any) bool {
	aa, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(aa) == string(bb)
}
