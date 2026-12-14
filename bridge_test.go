// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend"
)

// Every secret method names a method the bridge serves: a renamed one
// would quietly lose its erasing.
func TestSecretMethodsExist(t *testing.T) {
	b, err := newBridge(&App{}, newHub())
	if err != nil {
		t.Fatal(err)
	}
	for name := range secretMethods {
		if _, ok := b.methods[name]; !ok {
			t.Errorf("secretMethods names %s, which App doesn't have", name)
		}
	}
}

func TestHandleCall(t *testing.T) {
	b, err := newBridge(&App{}, newHub())
	if err != nil {
		t.Fatal(err)
	}
	call := func(body string) (int, string) {
		rec := httptest.NewRecorder()
		b.handleCall(rec, httptest.NewRequest(http.MethodPost, "/call", strings.NewReader(body)))
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}
	if code, out := call(`{"method":"Profile","args":[]}`); code != http.StatusOK || !strings.HasPrefix(out, `{"result":`) {
		t.Errorf("Profile: %d %s", code, out)
	}
	// A secret method isn't served in the clear: it comes sealed (TestSealedCall)
	if code, out := call(`{"method":"WalletSetupPassword","args":["correct horse battery"]}`); code != http.StatusForbidden || !strings.Contains(out, "must be sealed") {
		t.Errorf("WalletSetupPassword in the clear: %d %s", code, out)
	}
	if code, out := call(`{"method":`); code != http.StatusBadRequest {
		t.Errorf("malformed: %d %s", code, out)
	}
	if code, out := call(`{"method":"Nope","args":[]}`); code != http.StatusOK || !strings.Contains(out, "unknown method") {
		t.Errorf("unknown: %d %s", code, out)
	}
}

// TestCallErrorCode: a failure carries its stable code beside its text,
// for the frontend to say it by (B12).
func TestCallErrorCode(t *testing.T) {
	var resp callResponse
	_, out := (&bridge{methods: map[string]reflect.Value{
		"Locked": reflect.ValueOf(func() error { return fmt.Errorf("wrapped: %w", backend.ErrLocked) }),
	}}).respond([]byte(`{"method":"Locked","args":[]}`))
	if err := json.Unmarshal(out, &resp); err != nil || resp.Code != "wallet.err.locked" || resp.Error == "" {
		t.Fatalf("Locked: %s", out)
	}
	_, out = (&bridge{methods: map[string]reflect.Value{
		"Plain": reflect.ValueOf(func() error { return errors.New("no code") }),
	}}).respond([]byte(`{"method":"Plain","args":[]}`))
	if strings.Contains(string(out), `"code"`) {
		t.Fatalf("Plain: %s", out)
	}
	if errorCode(errNoContacts) != "contacts.err.unavailable" {
		t.Fatal("the app's own error has no code")
	}
}
