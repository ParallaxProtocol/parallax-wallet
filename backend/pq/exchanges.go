// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Known exchanges' deposit addresses (spec §8.10). Exchanges often don't
// credit LAX a contract account sends them, so a payment to one goes
// through a one-time plain outbox. The list ships with the wallet; the
// user can also say on the Send screen that a recipient is an exchange.

//go:embed exchanges.json
var exchangesJSON []byte

// ExchangeList is exchanges.json.
type ExchangeList struct {
	Version   int `json:"version"`
	Exchanges []struct {
		Name      string         `json:"name"`
		Addresses []util.Address `json:"addresses"`
	} `json:"exchanges"`
}

var (
	exchangesOnce sync.Once
	exchanges     map[util.Address]string
	exchangesErr  error
)

// ParseExchanges reads an exchange list.
func ParseExchanges(data []byte) (map[util.Address]string, error) {
	var l ExchangeList
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("pq: invalid exchange list: %w", err)
	}
	if l.Version != 1 {
		return nil, fmt.Errorf("pq: exchange list version %d", l.Version)
	}
	out := map[util.Address]string{}
	for _, e := range l.Exchanges {
		name := strings.TrimSpace(e.Name)
		if name == "" {
			return nil, fmt.Errorf("pq: an exchange without a name")
		}
		for _, a := range e.Addresses {
			if a == (util.Address{}) {
				return nil, fmt.Errorf("pq: %s lists the zero address", name)
			}
			out[a] = name
		}
	}
	return out, nil
}

// KnownExchange is the name of the exchange whose deposit address addr
// is, "" when it isn't one the list knows.
func KnownExchange(addr util.Address) string {
	exchangesOnce.Do(func() { exchanges, exchangesErr = ParseExchanges(exchangesJSON) })
	if exchangesErr != nil {
		return ""
	}
	return exchanges[addr]
}
