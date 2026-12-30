// Command fakegoogle runs the simulated Google Cloud for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakegoogle"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	cloud := fakegoogle.New()
	standin.Serve(cloud, map[string]string{"serviceAccountKey": cloud.Key()})
}
