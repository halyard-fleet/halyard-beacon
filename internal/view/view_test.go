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

func TestMark(t *testing.T) {
	if got := view.Mark(nil, nil); got != "" {
		t.Errorf("nothing left out is marked %q, want no mark", got)
	}
	marks := map[string]string{}
	for name, mark := range map[string]string{
		"leave out a project":        view.Mark([]string{"n8n"}, nil),
		"leave out another":          view.Mark([]string{"shop"}, nil),
		"leave out both":             view.Mark([]string{"n8n", "shop"}, nil),
		"leave out a service":        view.Mark([]string{"n8n/shop"}, nil),
		"report only the same name":  view.Mark(nil, []string{"n8n"}),
		"report only the same names": view.Mark(nil, []string{"n8n", "shop"}),
	} {
		if len(mark) != 16 {
			t.Errorf("%s: the mark is %q, want 16 characters", name, mark)
		}
		if other, taken := marks[mark]; taken {
			t.Errorf("%s and %s have the same mark", name, other)
		}
		marks[mark] = name
	}
	if a, b := view.Mark([]string{"n8n", "shop"}, nil), view.Mark([]string{"shop", "n8n"}, nil); a != b {
		t.Errorf("the same names in another order are marked %q and %q", a, b)
	}
	names := []string{"shop", "n8n"}
	view.Mark(names, nil)
	if names[0] != "shop" {
		t.Error("Mark put the caller's names in another order")
	}
}
