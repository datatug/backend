package models4datatug

import "time"

// ShippingComponentDescriptor identifies an immutable definition-only bundle.
// Its source commit is independent of the original Demo admission TemplateCommit.
type ShippingComponentDescriptor struct {
	ComponentID  string `json:"componentId" firestore:"componentId"`
	Version      int    `json:"version" firestore:"version"`
	Digest       string `json:"digest" firestore:"digest"`
	SourceCommit string `json:"sourceCommit" firestore:"sourceCommit"`
}
type ShippingComponentInstallRequest struct {
	SpaceID         string `json:"spaceID"`
	ProjectID       string `json:"projectId"`
	SourceID        string `json:"sourceId"`
	Environment     string `json:"environment"`
	OperationID     string `json:"operationId"`
	ComponentID     string `json:"componentId"`
	Version         int    `json:"version"`
	ComponentDigest string `json:"componentDigest"`
}

// ShippingComponentInstallation is historical installation metadata, not a
// current source grant or a claim that subsequently edited assets are unchanged.
type ShippingComponentInstallation struct {
	ShippingComponentDescriptor
	ActorID     string    `json:"actorId" firestore:"actorId"`
	OperationID string    `json:"operationId" firestore:"operationId"`
	InstalledAt time.Time `json:"installedAt" firestore:"installedAt"`
	QueryIDs    []string  `json:"queryIds" firestore:"queryIds"`
	CheckIDs    []string  `json:"checkIds" firestore:"checkIds"`
	EntityIDs   []string  `json:"entityIds" firestore:"entityIds"`
	BoardIDs    []string  `json:"boardIds" firestore:"boardIds"`
}
type ShippingComponentState struct {
	Available    ShippingComponentDescriptor    `json:"available"`
	Exists       bool                           `json:"exists"`
	Installation *ShippingComponentInstallation `json:"installation,omitempty"`
}
