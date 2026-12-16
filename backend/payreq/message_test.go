// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"errors"
	"strings"
	"testing"
)

const (
	msgTo    = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	msgPayer = "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359"
)

func validRequest() Message {
	return Message{Type: MsgRequest, ID: specID, Chain: 2110, To: msgTo, Payer: msgPayer,
		AmountWei: "1500000000000000000", Created: 1000, Exp: 1000 + 86400, Memo: "Dinner"}
}

func TestMessageRoundTrip(t *testing.T) {
	for _, m := range []Message{
		validRequest(),
		{Type: MsgCancel, ID: specID, Chain: 2110},
		{Type: MsgDecline, ID: specID, Chain: 2110},
		{Type: MsgPaid, ID: specID, Chain: 2110, Tx: "0x" + strings.Repeat("ab", 32), From: msgPayer},
	} {
		c, err := m.Content()
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseMessage(c)
		if err != nil {
			t.Fatalf("%s: %v (%s)", m.Type, err, c)
		}
		if got.Type != m.Type || got.ID != m.ID || got.AmountWei != m.AmountWei || got.Tx != m.Tx {
			t.Fatalf("%s: %+v", m.Type, got)
		}
	}
}

func TestParseMessageRefuses(t *testing.T) {
	enc := func(m Message) string { c, _ := m.Content(); return c }
	mod := func(f func(*Message)) string { m := validRequest(); f(&m); return enc(m) }
	for name, c := range map[string]struct {
		content string
		err     error
	}{
		"not JSON":           {"nope", ErrMessage},
		"unknown field":      {strings.Replace(enc(validRequest()), `"v":1`, `"v":1,"x":1`, 1), ErrMessage},
		"version 2":          {strings.Replace(enc(validRequest()), `"v":1`, `"v":2`, 1), ErrMessage},
		"unknown type":       {mod(func(m *Message) { m.Type = "refund" }), ErrMessage},
		"bad id":             {mod(func(m *Message) { m.ID = "XYZ" }), ErrMessage},
		"lower-case to":      {mod(func(m *Message) { m.To = strings.ToLower(msgTo) }), ErrMessage},
		"zero amount":        {mod(func(m *Message) { m.AmountWei = "0" }), ErrMessage},
		"leading zero":       {mod(func(m *Message) { m.AmountWei = "01" }), ErrMessage},
		"over supply":        {mod(func(m *Message) { m.AmountWei = "21000000000000000000000001" }), ErrMessageLimit},
		"short life":         {mod(func(m *Message) { m.Exp = m.Created + 299 }), ErrMessageLimit},
		"long life":          {mod(func(m *Message) { m.Exp = m.Created + 604801 }), ErrMessageLimit},
		"long memo":          {mod(func(m *Message) { m.Memo = strings.Repeat("é", 281) }), ErrMessageLimit},
		"four relays":        {mod(func(m *Message) { m.Relays = []string{"wss://a", "wss://b", "wss://c", "wss://d"} }), ErrMessageLimit},
		"plain ws relay":     {mod(func(m *Message) { m.Relays = []string{"ws://a.org"} }), ErrMessage},
		"request with tx":    {mod(func(m *Message) { m.Tx = "0x" + strings.Repeat("ab", 32) }), ErrMessage},
		"cancel with amount": {enc(Message{Type: MsgCancel, ID: specID, Chain: 2110, AmountWei: "1"}), ErrMessage},
		"paid bad tx":        {enc(Message{Type: MsgPaid, ID: specID, Chain: 2110, Tx: "0x12", From: msgPayer}), ErrMessage},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseMessage(c.content); !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
		})
	}
}
