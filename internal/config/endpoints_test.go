package config

import (
	"strings"
	"testing"
)

func TestEndpointValidation(t *testing.T) {
	ok := Endpoint{Name: "ollama-11434", URL: "http://127.0.0.1:11434", Engine: "ollama"}
	if err := validateEndpoints([]Endpoint{ok}); err != nil {
		t.Fatalf("valid endpoint refused: %v", err)
	}
	for _, c := range []struct {
		eps  []Endpoint
		want string
	}{
		{[]Endpoint{ok, ok}, "listed twice"},
		{[]Endpoint{{Name: "x", URL: "http://127.0.0.1:11434/v1"}}, "the server's root"},
		{[]Endpoint{{Name: "x", URL: "ftp://host"}}, "want http(s)"},
		{[]Endpoint{{Name: "x", URL: "http://user:pw@host:1"}}, "without credentials"},
		{[]Endpoint{{Name: "has space", URL: "http://h:1"}}, "must match"},
		{[]Endpoint{{Name: "x", URL: "http://h:1", APIs: []string{"images"}}}, "unknown api"},
	} {
		err := validateEndpoints(c.eps)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: got %v, want an error with %q", c.eps, err, c.want)
		}
	}
	for in, want := range map[string]string{"http://h:1/v1/": "http://h:1", " http://h:1/ ": "http://h:1", "http://h:1/api/v1": "http://h:1/api"} {
		if got := NormalizeEndpointURL(in); got != want {
			t.Errorf("NormalizeEndpointURL(%q) = %q, want %q", in, got, want)
		}
	}
}
