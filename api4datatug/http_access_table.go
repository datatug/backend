package api4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func serveAccessTableRead(w http.ResponseWriter, r *http.Request, actor facade4datatug.AccessActor, port AccessTableReaderPort, agent bool) {
	var command facade4datatug.AccessTableReadCommand
	if err := accessControlBody(r, &command); err != nil {
		accessControlError(w, err)
		return
	}
	operation := command.Operation
	// These are closed transport bounds, not permission decisions. Core repeats
	// operation validation and constructs its own immutable query before native I/O.
	scope := dataaccess.GrantScope{Connection: command.ConnectionID, Objects: []dataaccess.ObjectRef{operation.Object}, Requires: []string{dataaccess.ObjectsExact}}
	if models4datatug.ValidateSharedProjectIdentifier(command.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(command.ProjectID) != nil ||
		models4datatug.ValidateSharedProjectIdentifier(command.ConnectionID) != nil ||
		models4datatug.ValidateSharedProjectIdentifier(operation.Object.Namespace) != nil || models4datatug.ValidateSharedProjectIdentifier(operation.Object.Name) != nil ||
		operation.MaxRows == 0 || operation.MaxRows > 100 || operation.MaxBytes == 0 || operation.MaxBytes > 262144 || scope.ValidateMVP([]dataaccess.Permission{dataaccess.DataRead}) != nil {
		accessControlError(w, facade4datatug.ErrAccessControlInvalid)
		return
	}
	nonces := r.Header.Values("X-DataTug-Result-Nonce")
	if len(nonces) != 1 || len(nonces[0]) != 32 || strings.Trim(nonces[0], "0123456789abcdef") != "" {
		accessControlError(w, facade4datatug.ErrAccessControlInvalid)
		return
	}
	// The fixed string/integer DTO has no marshal hooks or fallible fields. The
	// server hashes the complete normalized scope and operation, never caller hash.
	canonical, _ := json.Marshal(command)
	digest := sha256.Sum256(canonical)
	request := dataaccess.ResultRequest{Nonce: nonces[0], RequestSHA256: hex.EncodeToString(digest[:])}
	result, err := port.ReadAccessTable(r.Context(), actor, command, request)
	if result != nil {
		defer result.Close()
	}
	if err != nil {
		accessControlError(w, err)
		return
	}
	if result == nil {
		accessControlError(w, facade4datatug.ErrAccessControlUnavailable)
		return
	}
	subject := actor.Subject
	if agent {
		subject.Kind = dataaccess.Agent
	}
	w.Header().Set("Content-Type", "application/json")
	output := &accessResultWriter{ResponseWriter: w}
	checked := &accessTableResultWriter{output: output, command: command, request: request, subject: subject}
	if err := result.WriteEnvelope(r.Context(), checked); err != nil && !output.started {
		accessControlError(w, err)
	}
}

// This format-only writer runs within Core's authorized single handoff. It
// neither replays/buffers the result nor evaluates grants. A miswired trusted
// port cannot send a v1 or differently bound result on a table-preview route.
type accessTableResultWriter struct {
	output  *accessResultWriter
	command facade4datatug.AccessTableReadCommand
	request dataaccess.ResultRequest
	subject dataaccess.Subject
}

func (w *accessTableResultWriter) Write(data []byte) (int, error) {
	envelope, err := dataaccess.DecodeTableResultEnvelope(data)
	defer clear(envelope.Payload)
	if err != nil || envelope.Lease.Operation != w.command.Operation || envelope.Lease.Nonce != w.request.Nonce ||
		envelope.Lease.RequestSHA256 != w.request.RequestSHA256 || envelope.Lease.Subject != w.subject ||
		envelope.Lease.Connection.Space != w.command.SpaceID || envelope.Lease.Connection.ID != models4datatug.AccessProtectionID(w.command.ProjectID, w.command.ConnectionID) {
		return 0, facade4datatug.ErrAccessControlUnavailable
	}
	return w.output.Write(data)
}
