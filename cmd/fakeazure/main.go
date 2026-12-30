// Command fakeazure runs the simulated Azure for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakeazure"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	standin.Serve(fakeazure.New(), map[string]string{"tenant": fakeazure.Tenant, "client": fakeazure.Client, "clientSecret": fakeazure.Secret, "subscription": fakeazure.Subscription})
}
