package models4datatug

import "time"

// ShippingSourcePin is an immutable admitted source revision, independent of
// Detective acceptance lease generations. No client may submit this proof.
type ShippingSourcePin struct {
	SpaceID         string           `json:"spaceID" firestore:"spaceID"`
	ProjectID       string           `json:"projectId" firestore:"projectId"`
	SourceID        string           `json:"sourceId" firestore:"sourceId"`
	Environment     string           `json:"environment" firestore:"environment"`
	BindingRevision int64            `json:"bindingRevision" firestore:"bindingRevision"`
	Revision        ShippingRevision `json:"revision" firestore:"revision"`
}
type ShippingPublicationRequest struct {
	SpaceID          string `json:"spaceID"`
	ProjectID        string `json:"projectId"`
	SourceID         string `json:"sourceId"`
	Environment      string `json:"environment"`
	OperationID      string `json:"operationId"`
	ExpectedRevision int64  `json:"expectedRevision"`
	Enabled          bool   `json:"enabled"`
}
type ShippingPublication struct {
	Version       int       `json:"version" firestore:"version"`
	Environment   string    `json:"environment" firestore:"environment"`
	Revision      int64     `json:"revision" firestore:"revision"`
	Enabled       bool      `json:"enabled" firestore:"enabled"`
	FixtureCommit string    `json:"fixtureCommit" firestore:"fixtureCommit"`
	ActorID       string    `json:"actorId" firestore:"actorId"`
	At            time.Time `json:"at" firestore:"at"`
}
type ShippingPublicationReceipt struct {
	RequestSHA256 string              `firestore:"requestSHA256"`
	Publication   ShippingPublication `firestore:"publication"`
}

// ShippingPublicationState reports current authorized metadata, never an old receipt.
type ShippingPublicationState struct {
	Exists      bool                       `json:"exists"`
	Publication *ShippingPublicationStatus `json:"publication,omitempty"`
}
type ShippingPublicationStatus struct {
	Revision int64 `json:"revision"`
	Enabled  bool  `json:"enabled"`
}
