package conformance

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// bench is an account of its own with a module that works on it.
type bench[C interface{ Things() []string }] struct {
	Subject
	t     *testing.T
	cloud C
	p     *Process
	n     int
}

func (c *bench[C]) must(method string, params, out any) *Outcome {
	c.t.Helper()
	c.n++
	o := c.finish(c.t, c.p, NewRecord(method, home, fmt.Sprintf("key-%d", c.n), params))
	if o.State != contract.Done {
		c.t.Fatalf("%s: %v", method, o.Error)
	}
	if out != nil {
		if err := json.Unmarshal(o.Value, out); err != nil {
			c.t.Fatalf("%v: %s", err, o.Value)
		}
	}
	return o
}

func (c *bench[C]) refused(code protocol.Code, says, method string, params any) {
	c.t.Helper()
	c.n++
	before := len(c.cloud.Things())
	o := c.finish(c.t, c.p, NewRecord(method, home, fmt.Sprintf("key-%d", c.n), params))
	if o.State != contract.Failed || o.Error == nil || o.Error.Code != code || !strings.Contains(o.Error.Message, says) {
		c.t.Fatalf("%s: %s %v", method, o.State, o.Error)
	}
	if len(c.cloud.Things()) != before {
		c.t.Fatalf("%s left something behind: %v", method, c.cloud.Things())
	}
}

func (c *bench[C]) ask(method string, params, out any) error {
	raw, err := c.p.Call(method, c.connection, params, nil, 20*time.Second)
	if err == nil && out != nil {
		err = json.Unmarshal(raw, out)
	}
	return err
}

func (c *bench[C]) told(method string, params, out any) {
	c.t.Helper()
	if err := c.ask(method, params, out); err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
}
