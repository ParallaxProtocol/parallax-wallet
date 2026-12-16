// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// The messages wallets send each other about a request (spec §7): the
// content of a kind-7110 rumor, gift-wrapped to the other's inbox.

// Message types (§7.2).
const (
	MsgRequest = "request" // from the requester
	MsgCancel  = "cancel"  // from the requester
	MsgDecline = "decline" // from the payer
	MsgPaid    = "paid"    // from the payer
)

// Message lifetime limits (§7.2): a request is open 5 minutes to 7 days.
const (
	MinLifetime = 300
	MaxLifetime = 604800
)

var (
	ErrMessage      = errors.New("payreq: not a payment request message")
	ErrMessageLimit = errors.New("payreq: the message is outside the limits of a request")
)

var (
	reTx      = regexp.MustCompile(`^0x[0-9a-f]{64}$`)
	reDecimal = regexp.MustCompile(`^[1-9][0-9]*$`)
)

// Message is a rumor's content (§7.1, §7.2). Which fields are set depends
// on Type; ParseMessage checks them.
type Message struct {
	V     int    `json:"v"`
	Type  string `json:"type"`
	ID    string `json:"id"`
	Chain uint64 `json:"chain"`

	// request
	To        string   `json:"to,omitempty"`
	Payer     string   `json:"payer,omitempty"`
	AmountWei string   `json:"amountWei,omitempty"`
	Created   uint64   `json:"created,omitempty"`
	Exp       uint64   `json:"exp,omitempty"`
	Memo      string   `json:"memo,omitempty"`
	Relays    []string `json:"relays,omitempty"`

	// paid
	Tx   string `json:"tx,omitempty"`
	From string `json:"from,omitempty"`
}

// ParseMessage reads a rumor's content strictly: version 1, a known type,
// the fields its type has and no others' (§7.2 limits included). Whether
// it is for this wallet, unexpired and from whom it claims (§7.3) is the
// receiver's to check.
func ParseMessage(content string) (*Message, error) {
	if len(content) > 4096 || !utf8.ValidString(content) {
		return nil, ErrMessage
	}
	dec := json.NewDecoder(strings.NewReader(content))
	dec.DisallowUnknownFields()
	var m Message
	if err := dec.Decode(&m); err != nil || dec.More() {
		return nil, ErrMessage
	}
	if m.V != 1 || !reID.MatchString(m.ID) || m.Chain == 0 {
		return nil, ErrMessage
	}
	requestFields := m.To != "" || m.Payer != "" || m.AmountWei != "" || m.Created != 0 || m.Exp != 0 || m.Memo != "" || len(m.Relays) > 0
	paidFields := m.Tx != "" || m.From != ""
	switch m.Type {
	case MsgRequest:
		if paidFields {
			return nil, ErrMessage
		}
		return &m, m.checkRequest()
	case MsgPaid:
		if requestFields || !reTx.MatchString(m.Tx) || !isChecksummed(m.From) {
			return nil, ErrMessage
		}
	case MsgCancel, MsgDecline:
		if requestFields || paidFields {
			return nil, ErrMessage
		}
	default:
		return nil, ErrMessage
	}
	return &m, nil
}

func (m *Message) checkRequest() error {
	if !isChecksummed(m.To) || !isChecksummed(m.Payer) || !reDecimal.MatchString(m.AmountWei) {
		return ErrMessage
	}
	wei, _ := new(big.Int).SetString(m.AmountWei, 10)
	if wei.Cmp(MaxAmountWei) > 0 {
		return ErrMessageLimit
	}
	if m.Exp < m.Created+MinLifetime || m.Exp > m.Created+MaxLifetime {
		return ErrMessageLimit
	}
	if utf8.RuneCountInString(m.Memo) > MaxMemo || len(m.Relays) > MaxRelays {
		return ErrMessageLimit
	}
	for _, r := range m.Relays {
		if !ValidRelay(r) {
			return ErrMessage
		}
	}
	return nil
}

// Content writes the message as a rumor's content.
func (m *Message) Content() (string, error) {
	m.V = 1
	b, err := json.Marshal(m)
	return string(b), err
}

// AmountWeiInt is a request's amount.
func (m *Message) AmountWeiInt() *big.Int {
	v, _ := new(big.Int).SetString(m.AmountWei, 10)
	return v
}

// isChecksummed is whether s is an address in its EIP-55 form, as the
// messages carry them (§7.2), never the zero address.
func isChecksummed(s string) bool {
	if !util.IsHexAddress(s) || !strings.HasPrefix(s, "0x") {
		return false
	}
	a := util.HexToAddress(s)
	return a != (util.Address{}) && a.Hex() == s
}
