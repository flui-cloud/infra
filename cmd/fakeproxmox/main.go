// Command fakeproxmox runs the simulated Proxmox VE for tests written
// elsewhere. Given the description of its calls as Proxmox publishes it, it
// writes out the part the simulator keeps.
package main

import (
	"fmt"
	"os"

	"github.com/flui-cloud/infra/internal/fakeproxmox"
	"github.com/flui-cloud/infra/internal/standin"
)

func main() {
	if len(os.Args) == 2 {
		raw, err := os.ReadFile(os.Args[1])
		if err == nil {
			raw, err = fakeproxmox.Trim(raw)
		}
		stop(err)
		_, _ = os.Stdout.Write(raw)
		return
	}
	standin.Serve(fakeproxmox.New(), map[string]string{"token": fakeproxmox.Secret, "tokenId": fakeproxmox.TokenID,
		"addresses": "192.168.1.50-192.168.1.80/24", "gateway": "192.168.1.1"})
}

func stop(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
