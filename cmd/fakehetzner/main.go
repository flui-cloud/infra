// Command fakehetzner runs the simulated Hetzner project for tests written elsewhere.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/flui-cloud/infra/internal/fakehetzner"
)

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("http://%s\n", l.Addr())
	_ = http.Serve(l, fakehetzner.New())
}
