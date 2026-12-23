package main

import "testing"

// One Application changes per tick, in turn across the fleet, its Health flipping on each pass: a real Agent reports
// on change (Q526).
func TestChange(t *testing.T) {
	for _, c := range []struct {
		tick, hosts, host int
		health            string
	}{
		{0, 3, 0, "Progressing"},
		{2, 3, 2, "Progressing"},
		{3, 3, 0, "Healthy"},
		{5, 3, 2, "Healthy"},
		{6, 3, 0, "Progressing"},
		{7, 1, 0, "Healthy"},
	} {
		host, health := change(c.tick, c.hosts)
		if host != c.host || string(health) != c.health {
			t.Errorf("tick %d of %d Hosts: %d %s, want %d %s", c.tick, c.hosts, host, health, c.host, c.health)
		}
	}
}
