// Command fakeoracle runs the simulated Oracle Cloud for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakeoracle"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	cloud := fakeoracle.New()
	standin.Serve(cloud, map[string]string{"configuration": cloud.Configuration(), "privateKey": cloud.Key()})
}
