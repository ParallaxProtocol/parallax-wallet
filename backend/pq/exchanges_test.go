// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

func TestExchangeList(t *testing.T) {
	if _, err := ParseExchanges(exchangesJSON); err != nil {
		t.Fatalf("the shipped list: %v", err)
	}
	l, err := ParseExchanges([]byte(`{"version":1,"exchanges":[{"name":"Ex","addresses":["0x00000000000000000000000000000000000000e1"]}]}`))
	if err != nil || l[util.Address{19: 0xe1}] != "Ex" {
		t.Fatalf("%v %v", l, err)
	}
	for _, bad := range []string{
		`{"version":2,"exchanges":[]}`,
		`{"version":1,"exchanges":[{"name":" ","addresses":[]}]}`,
		`{"version":1,"exchanges":[{"name":"Ex","addresses":["0x0000000000000000000000000000000000000000"]}]}`,
		`[`,
	} {
		if _, err := ParseExchanges([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if KnownExchange(util.Address{1}) != "" {
		t.Fatal("an unknown address read as an exchange")
	}
}
