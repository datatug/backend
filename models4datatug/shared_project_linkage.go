// Copyright 2026 Sneat.co
package models4datatug

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

// SharedLinkedProject reuses Linkage's persisted graph at the existing shared
// project key. Legacy private Project/UserIDs remain unchanged; shared access
// never derives from that legacy list.
type SharedLinkedProject struct {
	Project
	contract4linkage.WithRelatedAndIDs
	// ProjectLifecycleEpoch is a server-owned opaque incarnation. It is minted
	// on every supported managed-project creation and advanced only by an
	// actual archive/restore transition. It is never derived from timestamps or
	// caller data, and ordinary metadata edits leave it stable.
	ProjectLifecycleEpoch string `json:"projectLifecycleEpoch,omitempty" firestore:"projectLifecycleEpoch,omitempty"`
}

// InitializeProjectLifecycleEpoch mints the opaque incarnation once. No-op
// callers (reads, repeated archive/restore, unrelated edits) must not call it.
// An existing nonempty value is still canonical-validated, never silently
// accepted as malformed evidence.
func (p *SharedLinkedProject) InitializeProjectLifecycleEpoch() error {
	if p == nil {
		return nil
	}
	if p.ProjectLifecycleEpoch != "" {
		return ValidateProjectLifecycleEpoch(p.ProjectLifecycleEpoch)
	}
	b := make([]byte, 16)
	// crypto/rand.Read is specified to fill the buffer and return a nil error on
	// supported Go; an underlying entropy failure is fatal, not a returned error.
	_, _ = rand.Read(b)
	p.ProjectLifecycleEpoch = hex.EncodeToString(b)
	return nil
}

// RotateProjectLifecycleEpoch advances the opaque incarnation for a genuine
// archive/restore transition. It refuses to overwrite malformed nonempty
// evidence and always mints a value different from the prior epoch.
func (p *SharedLinkedProject) RotateProjectLifecycleEpoch() error {
	if p == nil {
		return fmt.Errorf("invalid project lifecycle epoch")
	}
	previous := p.ProjectLifecycleEpoch
	if previous != "" {
		if err := ValidateProjectLifecycleEpoch(previous); err != nil {
			return err
		}
	}
	for attempt := 0; attempt < 8; attempt++ {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		next := hex.EncodeToString(b)
		if next != previous {
			p.ProjectLifecycleEpoch = next
			return nil
		}
	}
	return fmt.Errorf("could not mint a fresh project lifecycle epoch")
}

// ValidateProjectLifecycleEpoch accepts only the canonical opaque 128-bit
// lowercase epoch minted by supported native project creation/transition. A
// blank value is not valid evidence for admission or readonly authorization.
func ValidateProjectLifecycleEpoch(epoch string) error {
	if len(epoch) != 32 || epoch != strings.ToLower(epoch) {
		return fmt.Errorf("invalid project lifecycle epoch")
	}
	raw, err := hex.DecodeString(epoch)
	if err != nil || len(raw) != 16 {
		return fmt.Errorf("invalid project lifecycle epoch")
	}
	return nil
}

func NewSharedLinkedProjectRecord(space, project string) (record.Record, *SharedLinkedProject) {
	old, _ := NewSharedProjectRecord(space, project)
	value := new(SharedLinkedProject)
	return record.NewRecordWithData(old.Key(), value), value
}

// ProjectOwnerContactProof is immutable paid-create provenance, not another
// membership list. The actual assignment lives only in the Related graph.
// Ownerless historical admissions require a separately reviewed migration.
type ProjectOwnerContactProof struct {
	Version        int                                    `json:"v,omitempty" firestore:"v,omitempty"`
	Contact        contract4linkage.RelationshipEntityRef `json:"contact" firestore:"contact"`
	Role           string                                 `json:"role,omitempty" firestore:"role,omitempty"`
	CatalogVersion string                                 `json:"catalogVersion,omitempty" firestore:"catalogVersion,omitempty"`
}

func (p ProjectOwnerContactProof) Present() bool { return p != (ProjectOwnerContactProof{}) }
func (p ProjectOwnerContactProof) Validate() error {
	if p.Version != 1 || p.Role == "" || p.CatalogVersion == "" || ValidateProjectContactRef(p.Contact) != nil {
		return fmt.Errorf("invalid project owner contact proof")
	}
	return nil
}
func ValidateProjectContactRef(ref contract4linkage.RelationshipEntityRef) error {
	if ValidateSharedProjectIdentifier(string(ref.SpaceID)) != nil || ref.ItemRef.ExtID != "contactus" || ref.ItemRef.Collection != "contacts" || ref.ItemRef.SubPath != "" || ValidateSharedProjectIdentifier(ref.ItemRef.ItemID) != nil || ref.ItemRef.Validate() != nil {
		return fmt.Errorf("invalid resolved project contact reference")
	}
	return nil
}

// NewProjectContactLinkageRecord projects only the existing Contactus linkage
// fields. Mutation callers update those fields only, never contact identity or
// status. Contact authorization is supplied by the current-contact port.
func NewProjectContactLinkageRecord(ref contract4linkage.RelationshipEntityRef) (record.Record, *contract4linkage.WithRelatedAndIDs) {
	graph := new(contract4linkage.WithRelatedAndIDs)
	ext := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", string(ref.SpaceID)), "ext", "contactus")
	key := record.NewKeyWithParentAndID(ext, "contacts", ref.ItemRef.ItemID)
	return record.NewRecordWithData(key, graph), graph
}
