package module

import (
	"bytes"
	"encoding/json"

	"github.com/flui-cloud/infra/contract"
)

// Guide reads the guide a module carries with it.
func Guide(raw []byte) *contract.ConnectionGuide {
	var g contract.ConnectionGuide
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		panic("guide.json: " + err.Error())
	}
	return &g
}
