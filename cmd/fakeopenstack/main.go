// Command fakeopenstack runs the simulated OpenStack for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	standin.Serve(fakeopenstack.New(), nil)
}
