// Command fakeovh runs the simulated OVHcloud for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	standin.Serve(fakeopenstack.New(), map[string]string{"username": fakeopenstack.Username, "password": fakeopenstack.Password,
		"applicationKey": fakeopenstack.ApplicationKey, "applicationSecret": fakeopenstack.ApplicationSecret, "consumerKey": fakeopenstack.ConsumerKey})
}
