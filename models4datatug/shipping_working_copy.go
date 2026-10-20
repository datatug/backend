package models4datatug

import "time"

// Shipping working copies are native descendants of the existing Space project.
// Blob bytes require a deployed Firestore field-index exemption; tags alone do
// not configure provider indexes. Direct client access must remain denied.
const (
	ShippingSourceID       = "shipping-working-copy"
	ShippingFixtureCommit  = "38a51dda39d988f2d2bcf23703bd1a969d49f4a3"
	ShippingBaseSHA256     = "73f0d871607ee5b24de68b5398c25806f556a3126a31e1865fee79b2881977e0"
	ShippingBlobCollection = "shippingApplicationBlobs"
	ShippingMaxBytes       = 512 << 10
	ShippingMaxGenerations = 4
	ShippingMaxRevisions   = 16
	ShippingMaxReceipts    = 32
)

type ShippingPointer struct {
	Generation string `json:"generation" firestore:"generation"`
	Revision   int    `json:"revision" firestore:"revision"`
	SHA256     string `json:"sha256" firestore:"sha256"`
}

type ShippingAction struct {
	SpaceID     string           `json:"spaceID"`
	ProjectID   string           `json:"projectId"`
	SourceID    string           `json:"sourceId"`
	OperationID string           `json:"operationId"`
	Action      string           `json:"action"`
	Expected    *ShippingPointer `json:"expected,omitempty"`
	OrderID     int64            `json:"orderId,omitempty"`
}

type ShippingArtifact struct {
	ID     string `json:"id" firestore:"id"`
	SHA256 string `json:"sha256" firestore:"sha256"`
	Bytes  int64  `json:"bytes" firestore:"bytes"`
}

type ShippingRevision struct {
	ShippingPointer
	FixtureCommit string             `json:"fixtureCommit" firestore:"fixtureCommit"`
	FixtureSHA256 string             `json:"fixtureSHA256" firestore:"fixtureSHA256"`
	SchemaSHA256  string             `json:"schemaSHA256" firestore:"schemaSHA256"`
	Configuration int64              `json:"configuration" firestore:"configuration"`
	BusinessClock string             `json:"businessClock" firestore:"businessClock"`
	Bytes         int                `json:"bytes" firestore:"bytes"`
	Artifacts     []ShippingArtifact `json:"artifacts" firestore:"artifacts"`
	ActorID       string             `json:"actorId" firestore:"actorId"`
	AcceptedAt    time.Time          `json:"acceptedAt" firestore:"acceptedAt"`
}

type ShippingReceipt struct {
	OperationID   string           `json:"operationId" firestore:"operationId"`
	ActorID       string           `json:"actorId" firestore:"actorId"`
	RequestSHA256 string           `json:"requestSHA256" firestore:"requestSHA256"`
	Action        string           `json:"action" firestore:"action"`
	Outcome       string           `json:"outcome" firestore:"outcome"`
	Revision      ShippingRevision `json:"revision" firestore:"revision"`
	AcceptedAt    time.Time        `json:"acceptedAt" firestore:"acceptedAt"`
}

type ShippingActionResponse struct {
	Receipt ShippingReceipt `json:"receipt"`
	Current ShippingPointer `json:"current"`
}
