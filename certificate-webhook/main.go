// Command certificate-webhook answers the DNS challenges of cert-manager with
// the provider modules of Flui. It runs inside the cluster that needs the
// certificate and never calls Flui.
package main

import (
	"fmt"
	"os"

	"github.com/cert-manager/cert-manager/pkg/acme/webhook/cmd"

	"github.com/flui-cloud/infra/certificate-webhook/host"
	"github.com/flui-cloud/infra/certificate-webhook/solver"
)

const modules = "/modules"

func main() {
	library, err := host.Open(modules)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	namespace := os.Getenv("POD_NAMESPACE")
	if namespace == "" {
		fmt.Fprintln(os.Stderr, "POD_NAMESPACE has to name the namespace of cert-manager.")
		os.Exit(1)
	}
	cmd.RunWebhookServer(solver.Group, solver.New(library, namespace))
}
