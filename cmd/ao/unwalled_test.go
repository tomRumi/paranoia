package main

import "testing"

// Engine review F2: the product has one launcher, the walled one. A box configured for another (AO_WALLS=0, or anything but 1) is refused at start, not downgraded; an older env file's
// AO_WALLS=1 and a missing variable both mean the walled launcher.
func TestServeRefusesABoxConfiguredForNoWalls(t *testing.T) {
	for v, refused := range map[string]bool{"": false, "1": false, "0": true, "false": true, "off": true} {
		t.Setenv("AO_WALLS", v)
		if err := refuseUnwalled(); (err != nil) != refused {
			t.Errorf("AO_WALLS=%q: refused=%v, want %v (%v)", v, err != nil, refused, err)
		}
	}
}
