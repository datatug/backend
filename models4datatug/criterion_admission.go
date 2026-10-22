package models4datatug

import (
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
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
	Criterion        *incidents.ResolutionCriterion             `json:"criterion,omitempty" firestore:"criterion"`
}
