// Command fakeoracle runs the simulated Oracle Cloud for tests written elsewhere.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/flui-cloud/infra/internal/fakeoracle"
)

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cloud := fakeoracle.New()
	mux := http.NewServeMux()
	mux.Handle("/", cloud)
	mux.HandleFunc("GET /_things", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(cloud.Things()) })
	mux.HandleFunc("POST /_faults", func(w http.ResponseWriter, r *http.Request) {
		var f fakeoracle.Faults
		if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cloud.SetFaults(f)
	})
	fmt.Printf("http://%s\n", l.Addr())
	_ = http.Serve(l, mux)
}
