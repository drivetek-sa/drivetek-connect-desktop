package dns

import (
	"reflect"
	"testing"
)

func TestRoutingDomainsFromMatch(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
		ok   bool
	}{
		{nil, nil, false},
		{[]string{}, nil, false},
		{[]string{"*.internal"}, []string{"internal"}, true},
		{[]string{" *.Internal. ", "*.internal"}, []string{"internal"}, true},
		{[]string{"*.internal", "*.corp.example", "db.example"}, []string{"internal", "corp.example", "db.example"}, true},
		{[]string{"*"}, nil, false},
		{[]string{"*.internal", "*.host-0?.autoco.internal"}, nil, false},
		{[]string{"a.*.example"}, nil, false},
		{[]string{"*."}, nil, false},
		{[]string{"*..internal"}, nil, false},
		{[]string{"", "  "}, nil, false},
	}
	for _, c := range cases {
		got, ok := RoutingDomainsFromMatch(c.in)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("RoutingDomainsFromMatch(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
