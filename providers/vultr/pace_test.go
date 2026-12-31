package vultr

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadsKeepToTheRateVultrAccepts(t *testing.T) {
	var asked atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	defer s.Close()
	c := &http.Client{Transport: &paced{next: http.DefaultTransport}}
	began := time.Now()
	var all sync.WaitGroup
	for range 26 {
		all.Go(func() {
			if res, err := c.Get(s.URL); err == nil {
				_ = res.Body.Close()
			}
		})
	}
	all.Wait()
	if asked.Load() != 26 || time.Since(began) < 25*spacing {
		t.Fatalf("%d calls in %s", asked.Load(), time.Since(began))
	}
}

func TestOnlyARefusedReadIsSentAgain(t *testing.T) {
	for _, c := range []struct {
		method, after string
		refusals      int32
		calls         int32
		status        int
	}{
		{"GET", "", 1, 2, 200},
		{"GET", "", 9, 3, 429},
		{"GET", "60", 9, 1, 429},
		{"POST", "", 1, 1, 429},
	} {
		var asked atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if asked.Add(1) <= c.refusals {
				w.Header().Set("Retry-After", c.after)
				w.WriteHeader(http.StatusTooManyRequests)
			}
		}))
		r, _ := http.NewRequest(c.method, s.URL, nil)
		res, err := (&http.Client{Transport: &paced{next: http.DefaultTransport}}).Do(r)
		if err != nil || res.StatusCode != c.status || asked.Load() != c.calls {
			t.Errorf("%+v: %d calls, %v %v", c, asked.Load(), res, err)
		}
		s.Close()
	}
}
