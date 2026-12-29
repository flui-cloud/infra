// Package contract holds the shapes Flui and a provider module exchange. The
// TypeScript side is generated from it: see cmd/contract-ts.
package contract

import (
	"encoding/json"
	"time"
)

// Labels every resource made through a module carries.
const (
	LabelManagedBy    = "managed-by"
	ManagedByFlui     = "flui-cloud"
	LabelInstallation = "flui-installation"
	LabelKey          = "flui-key"
	LabelRole         = "flui-role"
)

// Ref points at something at the provider. Data is what the module chose to
// keep about it and Flui hands back untouched.
type Ref struct {
	ID       string          `json:"id"`
	Location string          `json:"location,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
}

type ResourceType string

const (
	TypeServer     ResourceType = "server"
	TypeVolume     ResourceType = "volume"
	TypeNetwork    ResourceType = "network"
	TypeSubnet     ResourceType = "subnet"
	TypeInterface  ResourceType = "interface"
	TypeGateway    ResourceType = "gateway"
	TypeRouteTable ResourceType = "route_table"
	TypeFirewall   ResourceType = "firewall"
	TypeAddress    ResourceType = "address"
	TypeSSHKey     ResourceType = "ssh_key"
	TypeAccessKey  ResourceType = "access_key"
	TypeIdentity   ResourceType = "identity"
	TypePolicy     ResourceType = "policy"
)

// Resource is one thing an operation created.
type Resource struct {
	Ref
	Type      ResourceType `json:"type"`
	Role      string       `json:"role"`
	Key       string       `json:"key"`
	Name      string       `json:"name,omitempty"`
	CreatedAt time.Time    `json:"createdAt"`
}

type OperationState string

const (
	Running OperationState = "running"
	Done    OperationState = "done"
	Failed  OperationState = "failed"
)

// Failure is why an operation ended without its result.
type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type FindParams struct {
	Installation string `json:"installation"`
	Key          string `json:"key,omitempty"`
	Cursor       string `json:"cursor,omitempty"`
}

type FindResult struct {
	Resources []Resource `json:"resources"`
	Cursor    string     `json:"cursor,omitempty"`
}

type DeleteResourcesParams struct {
	Resources []Resource `json:"resources"`
}
