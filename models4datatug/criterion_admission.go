package models4datatug

import (
	"fmt"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"math"
	"time"
)

// Private association retains native identity; hosted Incident project hashes
// must never replace the native Check/ResolutionScope project identity.
type IncidentNativeAssociation struct {
	SpaceID     string `json:"spaceID" firestore:"spaceID"`
	ProjectID   string `json:"projectID" firestore:"projectID"`
	IncidentRef string `json:"incidentRef" firestore:"incidentRef"`
}

// Retained at FIRST acceptance, before execution, irrespective of outcome,
// caller label, criterion existence or root version. Never exposed as proof.
type DetectiveRootAcceptance struct {
	Version          int                                        `json:"version" firestore:"version"`
	CheckID          string                                     `json:"checkId" firestore:"checkId"`
	Environment      string                                     `json:"environment" firestore:"environment"`
	Source           *ShippingSourcePin                         `json:"source,omitempty" firestore:"source"`
	Associations     []IncidentNativeAssociation                `json:"associations" firestore:"associations"`
	Inputs           map[string]detective.InputValue            `json:"inputs" firestore:"inputs"`
	ManifestRef      string                                     `json:"manifestRef,omitempty" firestore:"manifestRef"`
	Definition       sessioncontext.DetectiveCheckDefinitionPin `json:"definition" firestore:"definition"`
	DefinitionDigest string                                     `json:"definitionDigest" firestore:"definitionDigest"`
	ServerStartedAt  time.Time                                  `json:"serverStartedAt" firestore:"serverStartedAt"`
	Criterion        *DetectiveAcceptedCriterion                `json:"criterion,omitempty" firestore:"criterion"`
}

// DetectiveAcceptedCriterion preserves the Core criterion wire shape while
// using Firestore's signed integer domain for private retained acceptance.
// Core uses uint64, which the Firestore SDK cannot encode or decode.
// Conversion checks prevent wraparound instead of narrowing trusted identity.
type DetectiveAcceptedCriterion struct {
	FinalizedAt      *time.Time                `json:"finalizedAt,omitempty"`
	Version          int64                     `json:"version"`
	Finalized        bool                      `json:"finalized"`
	Enforcement      string                    `json:"enforcement"`
	Scope            incidents.ResolutionScope `json:"scope"`
	CheckID          string                    `json:"checkID,omitempty"`
	CheckVersion     int64                     `json:"checkVersion,omitempty"`
	DefinitionDigest string                    `json:"definitionDigest,omitempty"`
	MaxAgeSeconds    int64                     `json:"maxAgeSeconds"`
}

func NewDetectiveAcceptedCriterion(c incidents.ResolutionCriterion) (*DetectiveAcceptedCriterion, error) {
	if c.Version == 0 || c.CheckVersion == 0 || c.Version > math.MaxInt64 || c.CheckVersion > math.MaxInt64 {
		return nil, fmt.Errorf("criterion versions exceed the retained signed integer domain")
	}
	return &DetectiveAcceptedCriterion{FinalizedAt: c.FinalizedAt, Version: int64(c.Version), Finalized: c.Finalized, Enforcement: c.Enforcement, Scope: c.Scope, CheckID: c.CheckID, CheckVersion: int64(c.CheckVersion), DefinitionDigest: c.DefinitionDigest, MaxAgeSeconds: c.MaxAgeSeconds}, nil
}

func (c *DetectiveAcceptedCriterion) Core() (incidents.ResolutionCriterion, error) {
	if c == nil || c.Version < 1 || c.CheckVersion < 1 {
		return incidents.ResolutionCriterion{}, fmt.Errorf("invalid retained criterion versions")
	}
	return incidents.ResolutionCriterion{FinalizedAt: c.FinalizedAt, Version: uint64(c.Version), Finalized: c.Finalized, Enforcement: c.Enforcement, Scope: c.Scope, CheckID: c.CheckID, CheckVersion: uint64(c.CheckVersion), DefinitionDigest: c.DefinitionDigest, MaxAgeSeconds: c.MaxAgeSeconds}, nil
}
