// Package protocol carries requests between Flui and a provider module: one
// JSON message per line, in on standard input and out on standard output.
package protocol

import "encoding/json"

// Version is the contract version this package speaks.
const Version = "0.1"

// MaxLineBytes bounds one message in either direction.
const MaxLineBytes = 8 << 20

// Connection is the account a request acts on. It travels with every request:
// a module keeps no credential of its own.
type Connection struct {
	ID       string            `json:"id,omitempty"`
	Secrets  map[string]string `json:"secrets,omitempty"`
	Settings map[string]string `json:"settings,omitempty"`
	// ObjectStorage is a second credential, where storage needs its own.
	ObjectStorage *Connection `json:"objectStorage,omitempty"`
}

// Operation is where a stepped operation stands. Core stores it between calls.
type Operation struct {
	Key string `json:"key"`
	// Installation is the Flui installation everything created belongs to.
	Installation string          `json:"installation"`
	Step         int             `json:"step"`
	Attempt      int             `json:"attempt"`
	Bookmark     json.RawMessage `json:"bookmark,omitempty"`
	Resources    json.RawMessage `json:"resources,omitempty"`
}

// Request is one call from Flui.
type Request struct {
	ID         string          `json:"id"`
	Method     string          `json:"method"`
	TimeoutMs  int             `json:"timeoutMs,omitempty"`
	Connection *Connection     `json:"connection,omitempty"`
	Params     json.RawMessage `json:"params,omitempty"`
	Operation  *Operation      `json:"operation,omitempty"`
}

type response struct {
	ID     string `json:"id"`
	Result any    `json:"result,omitempty"`
	Error  *Error `json:"error,omitempty"`
}

type helloParams struct {
	Contracts []string `json:"contracts"`
}

// Hello identifies a module.
type Hello struct {
	Provider string `json:"provider"`
	Version  string `json:"version"`
	Contract string `json:"contract"`
}
