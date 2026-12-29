// Package module turns a descriptor and a set of methods into an executable.
package module

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// DescriptorSchema names the shape of the descriptor.
const DescriptorSchema = "flui.provider/" + protocol.Version

// Module is one provider.
type Module struct {
	Descriptor contract.Descriptor
	Methods    map[string]protocol.Handler
}

// New completes the descriptor with what follows from the code.
func New(d contract.Descriptor, methods map[string]protocol.Handler) Module {
	d.Schema, d.Contract = DescriptorSchema, protocol.Version
	d.Methods = make([]string, 0, len(methods))
	for name := range methods {
		d.Methods = append(d.Methods, name)
	}
	slices.Sort(d.Methods)
	return Module{Descriptor: d, Methods: methods}
}

// Main runs the module as a command.
func (m Module) Main() {
	if err := m.Run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (m Module) Run(ctx context.Context, args []string, in io.Reader, out, logs io.Writer) error {
	command := ""
	if len(args) == 1 {
		command = args[0]
	}
	switch command {
	case "describe":
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(m.Descriptor)
	case "serve":
		s := &protocol.Server{Provider: m.Descriptor.ID, Version: m.Descriptor.Version, Methods: m.Methods}
		return s.Serve(ctx, in, out, logs)
	}
	return fmt.Errorf("usage: flui-provider-%s serve | describe", m.Descriptor.ID)
}

// Answer adapts a typed function to a method.
func Answer[P, R any](f func(ctx context.Context, c *protocol.Connection, params P) (R, error)) protocol.Handler {
	return func(ctx context.Context, req *protocol.Request) (any, error) {
		var params P
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, protocol.Invalid("params", "The parameters could not be read: %v", err)
			}
		}
		c := req.Connection
		if c == nil {
			c = &protocol.Connection{}
		}
		return f(ctx, c, params)
	}
}

// None is a method without parameters.
type None struct{}
