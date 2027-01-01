// Command fakeopenstack runs the simulated OpenStack for tests written elsewhere.
package main

import (
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/internal/standin"
)

const credentials = `clouds:
  openstack:
    auth:
      auth_url: {address}/identity
      application_credential_id: "` + fakeopenstack.AppID + `"
      application_credential_secret: "` + fakeopenstack.AppSecret + `"
    auth_type: "v3applicationcredential"
`

func main() {
	standin.Serve(fakeopenstack.Generic(fakeopenstack.Options{}), map[string]string{"credentials": credentials})
}
