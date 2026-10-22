package template4datatug

import (
	"embed"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

// This bundle is separate from the original Demo template and its admission pin.
// It contains definitions only: no SQLite bytes, log rows, grants or live results.
//
//go:embed assets/shipping-component-v1.json
var shippingComponentAssets embed.FS

var shippingComponentReadFile = shippingComponentAssets.ReadFile

type shippingComponentManifest struct {
	ComponentID  string                  `json:"componentId"`
	Version      int                     `json:"version"`
	SourceCommit string                  `json:"sourceCommit"`
	Files        []shippingComponentFile `json:"files"`
}
type shippingComponentFile struct {
	Path    string `json:"path"`
	Size    int    `json:"size"`
	SHA256  string `json:"sha256"`
	Content string `json:"content"`
}

// ShippingComponentFiles returns fresh, hash-verified definition bytes. It never
// changes DemoProjectCommit or admits an execution source.
func ShippingComponentFiles() (map[string][]byte, error) {
	body, err := shippingComponentReadFile("assets/shipping-component-v1.json")
	if err != nil || len(body) > 1<<20 || !hasSHA256(body, ShippingComponentDigest) {
		return nil, ErrInvalidTemplate
	}
	return decodeShippingComponent(body)
}
func decodeShippingComponent(body []byte) (map[string][]byte, error) {
	var manifest shippingComponentManifest
	if apicontract.DecodeStrict(body, &manifest) != nil || manifest.ComponentID != ShippingComponentID || manifest.Version != ShippingComponentVersion || manifest.SourceCommit != ShippingComponentCommit {
		return nil, ErrInvalidTemplate
	}
	expected := map[string]bool{
		"boards/shipping/board.json": true, "checks/shipping-request-received.json": true,
		"entities/Order/Order.entity.json": true, "entities/ShippingRequest/ShippingRequest.entity.json": true,
	}
	for _, id := range []string{"assignment-outcome", "current-route", "events", "events-comparison", "historical-route", "partner-enabled", "readiness", "request-receipt", "timings"} {
		for _, ext := range []string{"json", "sql"} {
			expected["queries/shipping/"+id+".query."+ext] = true
		}
	}
	if len(manifest.Files) != len(expected) {
		return nil, ErrInvalidTemplate
	}
	files := make(map[string][]byte, len(expected))
	for _, file := range manifest.Files {
		if !expected[file.Path] || files[file.Path] != nil || file.Size < 1 || file.Size > 256<<10 || len(file.Content) != file.Size || !hasSHA256([]byte(file.Content), file.SHA256) {
			return nil, ErrInvalidTemplate
		}
		files[file.Path] = []byte(file.Content)
	}
	return files, nil
}
