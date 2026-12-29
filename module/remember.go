package module

import (
	"sync"
	"time"
)

// Remembered keeps an answer that changes rarely. The process ends on its own
// when nobody uses it, so this never gets old.
type Remembered[T any] struct {
	mu    sync.Mutex
	kept  map[string]T
	until map[string]time.Time
}

func (r *Remembered[T]) Get(key string, life time.Duration, ask func() (T, error)) (T, error) {
	r.mu.Lock()
	value, known := r.kept[key]
	fresh := time.Now().Before(r.until[key])
	r.mu.Unlock()
	if known && fresh {
		return value, nil
	}
	value, err := ask()
	if err != nil {
		return value, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kept == nil {
		r.kept, r.until = map[string]T{}, map[string]time.Time{}
	}
	r.kept[key], r.until[key] = value, time.Now().Add(life)
	return value, nil
}
