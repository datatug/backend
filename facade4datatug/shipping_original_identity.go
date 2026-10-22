package facade4datatug

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"strconv"
	"strings"

	"github.com/datatug/backend/models4datatug"
)

// A retained revision must admit the exact packaged artifact and event span.
// Merely finding a recovery file in the binary never grants access to it.
func shippingOriginalArtifact(pin models4datatug.ShippingSourcePin, lookup shippingOriginalLookup) (models4datatug.ShippingArtifact, error) {
	return shippingOriginalArtifactFrom(shippingFixture, pin, lookup)
}

// source is server-owned and immutable; no caller supplies it through any API.
func shippingOriginalArtifactFrom(source fs.FS, pin models4datatug.ShippingSourcePin, lookup shippingOriginalLookup) (models4datatug.ShippingArtifact, error) {
	var zero models4datatug.ShippingArtifact
	manifestBytes, err := fs.ReadFile(source, shippingFixturePath+"manifest.json")
	if err != nil {
		return zero, errOriginalMissing
	}
	var manifest shippingManifest
	if shippingHash(manifestBytes) != shippingManifestHash || json.Unmarshal(manifestBytes, &manifest) != nil || len(manifest.Logs) != 3 {
		return zero, errOriginalInvalid
	}
	return selectShippingOriginalArtifact(manifest, pin, lookup)
}

// selectShippingOriginalArtifact validates the resource-owned decoded manifest
// and the retained artifact/span ownership together; it never accepts a browser manifest.
func selectShippingOriginalArtifact(manifest shippingManifest, pin models4datatug.ShippingSourcePin, lookup shippingOriginalLookup) (models4datatug.ShippingArtifact, error) {
	var zero models4datatug.ShippingArtifact
	matches := 0
	var found models4datatug.ShippingArtifact
	for _, log := range manifest.Logs {
		if log.Path != "logs/"+lookup.artifact.ID {
			continue
		}
		entry, ok := log.Entries[lookup.event]
		if !ok || entry.Artifact != lookup.artifact.ID || entry.ArtifactSHA256 != log.SHA256 || entry.ByteStart != lookup.start || entry.ByteEnd != lookup.end || lookup.artifact.SHA256 != log.SHA256 {
			return zero, errOriginalInvalid
		}
		matches++
		found = models4datatug.ShippingArtifact{ID: log.Path, SHA256: log.SHA256, Bytes: log.Bytes}
	}
	if matches != 1 {
		return zero, errOriginalMissing
	}
	if len(found.ID) > 128 || found.Bytes < 1 || found.Bytes > 8<<20 || lookup.start < 0 || lookup.end <= lookup.start || lookup.end > found.Bytes {
		return zero, errOriginalInvalid
	}
	if lookup.end-lookup.start > 16<<10 {
		return zero, errOriginalLimit
	}
	admitted := 0
	for _, artifact := range pin.Revision.Artifacts {
		if artifact.ID == found.ID {
			if artifact != found {
				return zero, errOriginalInvalid
			}
			admitted++
		}
	}
	if admitted == 0 {
		return zero, errOriginalNotObserved
	}
	if admitted != 1 {
		return zero, errOriginalInvalid
	}
	return found, nil
}

// DALGO alone frames and parses the entry. This verifier only cross-checks the
// admitted object identity, preserving exact numbers and refusing duplicate
// names even inside unrelated nested fields. It never normalizes log bytes.
func shippingOriginalIdentity(raw []byte, lookup shippingOriginalLookup) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var scan func() (any, error)
	scan = func() (any, error) {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		delim, isDelim := token.(json.Delim)
		if !isDelim {
			return token, nil
		}
		// At a value position Token can return only opening delimiters;
		// misplaced closing delimiters are errors before this branch.
		if delim == '{' {
			object := map[string]any{}
			for dec.More() {
				name, err := dec.Token()
				if err != nil {
					return nil, err
				}
				// Decoder.Token returns a string in object-key state or an error.
				key := name.(string)
				if _, exists := object[key]; exists {
					return nil, errOriginalInvalid
				}
				value, err := scan()
				if err != nil {
					return nil, err
				}
				object[key] = value
			}
			close, err := dec.Token()
			if err != nil || close != json.Delim('}') {
				return nil, errOriginalInvalid
			}
			return object, nil
		}
		for dec.More() {
			if _, err := scan(); err != nil {
				return nil, err
			}
		}
		close, err := dec.Token()
		if err != nil || close != json.Delim(']') {
			return nil, errOriginalInvalid
		}
		return []any{}, nil
	}
	value, err := scan()
	if err != nil {
		return errOriginalInvalid
	}
	if _, err = dec.Token(); err != io.EOF {
		return errOriginalInvalid
	}
	object, ok := value.(map[string]any)
	if !ok {
		return errOriginalInvalid
	}
	for name, want := range map[string]string{"event_id": lookup.event, "attempt_id": lookup.attempt, "kind": lookup.kind} {
		got, ok := object[name].(string)
		if !ok || got != want {
			return errOriginalInvalid
		}
	}
	order, ok := object["order_id"].(json.Number)
	if !ok {
		return errOriginalInvalid
	}
	n, err := strconv.ParseInt(string(order), 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != lookup.order || strings.ContainsAny(string(order), ".eE") {
		return errOriginalInvalid
	}
	return nil
}
