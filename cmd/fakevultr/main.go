// Command fakevultr runs the simulated Vultr for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakevultr"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	standin.Serve(fakevultr.New(), map[string]string{"token": fakevultr.Token})
}
