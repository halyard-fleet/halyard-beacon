package view_test

import (
	"testing"

	"halyard/beacon/internal/view"
)

func TestService(t *testing.T) {
	for _, c := range []struct {
		name     string
		labels   map[string]string
		want     string
		followed bool
	}{
		{"a Compose service", map[string]string{view.LabelComposeProject: "shop", view.LabelComposeService: "api"}, "shop/api", true},
		{"with one-off said to be false", map[string]string{view.LabelComposeProject: "shop", view.LabelComposeService: "api", view.LabelComposeOneOff: "False"}, "shop/api", true},
		{"started by `docker compose run`", map[string]string{view.LabelComposeProject: "shop", view.LabelComposeService: "api", view.LabelComposeOneOff: "True"}, "", false},
		{"started by `docker run`", nil, "", false},
		{"a project and no service", map[string]string{view.LabelComposeProject: "shop"}, "", false},
	} {
		got, followed := view.Service(c.labels)
		if got != c.want || followed != c.followed {
			t.Errorf("%s: got %q, %v; want %q, %v", c.name, got, followed, c.want, c.followed)
		}
	}
}
