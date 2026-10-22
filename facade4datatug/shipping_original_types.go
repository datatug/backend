package facade4datatug

import "github.com/datatug/datatug-core/pkg/apicontract"

// ShippingOriginalEvidence is an ephemeral direct read. It is never retained in
// the execution snapshot, and is not a grant to discover another source.
type ShippingOriginalEvidence struct {
	Version   int                              `json:"version"`
	Status    string                           `json:"status"`
	Reason    string                           `json:"reason,omitempty"`
	Selection *apicontract.RowEvidenceSelector `json:"selection,omitempty"`
	Records   []ShippingOriginalRecord         `json:"records,omitempty"`
	Log       *ShippingOriginalLog             `json:"log,omitempty"`
}
type ShippingOriginalRecord struct {
	Collection string                            `json:"collection"`
	Key        apicontract.TypedValue            `json:"key"`
	Fields     map[string]apicontract.TypedValue `json:"fields"`
}
type ShippingOriginalLog struct {
	Artifact       string `json:"artifact"`
	ArtifactSHA256 string `json:"artifactSHA256"`
	ArtifactBytes  int64  `json:"artifactBytes"`
	ByteStart      int64  `json:"byteStart"`
	ByteEnd        int64  `json:"byteEnd"`
	SourceRef      string `json:"sourceRef"`
	Parser         string `json:"parser"`
	ParseStatus    string `json:"parseStatus"`
	RawBase64      string `json:"rawBase64"`
}

func shippingOriginalUnavailable(reason string) *ShippingOriginalEvidence {
	return &ShippingOriginalEvidence{Version: 1, Status: "unavailable", Reason: reason}
}
