// Package standin lends a simulated provider to tests written elsewhere: it
// serves it on a free port and prints where.
package standin

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
)

type cloud[F any] interface {
	http.Handler
	Things() []string
	SetFaults(F)
}

// Serve never returns. The fields are the ones its module asks for.
func Serve[F any](c cloud[F], fields map[string]string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("http://%s\n", l.Addr())
	_ = http.Serve(l, around(c, fields))
}

func around[F any](c cloud[F], fields map[string]string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", c)
	mux.HandleFunc("GET /_things", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(c.Things()) })
	mux.HandleFunc("GET /_fields", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(fields) })
	mux.HandleFunc("POST /_faults", func(w http.ResponseWriter, r *http.Request) {
		var f F
		if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.SetFaults(f)
	})
	return mux
}
