// Command fakeproxmox runs the simulated Proxmox VE for tests written
// elsewhere. Given the description of its calls as Proxmox publishes it, it
// writes out the part the simulator keeps.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/flui-cloud/infra/internal/fakeproxmox"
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
	l, err := net.Listen("tcp", "127.0.0.1:0")
	stop(err)
	cloud := fakeproxmox.New()
	mux := http.NewServeMux()
	mux.Handle("/", cloud)
	mux.HandleFunc("GET /_things", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(cloud.Things()) })
	mux.HandleFunc("POST /_faults", func(w http.ResponseWriter, r *http.Request) {
		var f fakeproxmox.Faults
		if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cloud.SetFaults(f)
	})
	fmt.Printf("http://%s\n", l.Addr())
	_ = http.Serve(l, mux)
}

func stop(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
