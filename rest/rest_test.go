package rest

import (
	"slices"
	"testing"
)

func TestHosts(t *testing.T) {
	got := Hosts("https://API.example.com:8006/v3", "https://api.example.com", "https://10.0.0.4:8006", "https://[2001:db8::1]/", "", "not an address", " https://b.example ")
	if want := []string{"api.example.com", "b.example"}; !slices.Equal(got, want) {
		t.Errorf("got %v instead of %v", got, want)
	}
}
