package models4datatug

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// This adapter-only representation is intentionally NOT the public domain DTO.
// JSON-backed DALgo storage must retain the private capsule just as Firestore's
// field mapper does. Never publish this wrapper or a raw record as an API view.
// The embedded pointer keeps native Firestore tags unchanged and hydrates the
// exact same *AccessProtection returned by NewAccessProtectionRecord.
type accessProtectionStorage struct{ *AccessProtection }
type accessProtectionFields AccessProtection

type accessExactStorage struct {
	Version        int     `json:"version"`
	Generation     int64   `json:"generation"`
	CoarseRevision int64   `json:"coarseRevision"`
	WriterRevision int64   `json:"writerRevision"`
	SnapshotJSON   *string `json:"snapshotJSON"`
}
type accessProtectionWire struct {
	*accessProtectionFields
	ExactRead *accessExactStorage `json:"exactRead,omitempty"`
}

func (s accessProtectionStorage) MarshalJSON() ([]byte, error) {
	wire := accessProtectionWire{accessProtectionFields: (*accessProtectionFields)(s.AccessProtection)}
	if p := s.ExactRead; p != nil {
		wire.ExactRead = &accessExactStorage{Version: p.Version, Generation: p.Generation, CoarseRevision: p.CoarseRevision, WriterRevision: p.WriterRevision, SnapshotJSON: p.SnapshotJSON}
	}
	return json.Marshal(wire)
}
func (s *accessProtectionStorage) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("invalid private protection storage")
	}
	wire := accessProtectionWire{accessProtectionFields: (*accessProtectionFields)(s.AccessProtection)}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&wire) != nil {
		return errors.New("invalid private protection storage")
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return errors.New("invalid private protection storage")
	}
	s.ExactRead = nil
	if p := wire.ExactRead; p != nil {
		s.ExactRead = &AccessExactReadPolicy{Version: p.Version, Generation: p.Generation, CoarseRevision: p.CoarseRevision, WriterRevision: p.WriterRevision, SnapshotJSON: p.SnapshotJSON}
	}
	return nil
}
func (accessProtectionStorage) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte("[private protection storage]"))
}
func (accessProtectionStorage) LogValue() slog.Value {
	return slog.StringValue("[private protection storage]")
}
