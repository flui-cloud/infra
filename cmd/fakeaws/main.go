// Command fakeaws runs the simulated AWS for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakeaws"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	standin.Serve(fakeaws.New(), map[string]string{"accessKeyId": fakeaws.KeyID, "secretAccessKey": fakeaws.Secret})
}
