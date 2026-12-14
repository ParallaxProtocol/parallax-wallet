// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// TestEmbeddedArtifactsPinned: the contracts the wallet embeds are the
// ones its tests pin from the contracts repository.
func TestEmbeddedArtifactsPinned(t *testing.T) {
	for _, name := range []string{"PQAccount", "PQAccountFactory", "SlhDsaSha2_128sVerifier", "DryRunHarness"} {
		a, err := LoadArtifact(name)
		if err != nil {
			t.Fatal(err)
		}
		pinned := loadArtifact(t, name)
		if !bytes.Equal(a.Runtime, pinned.Runtime) || a.Commit != pinned.Commit {
			t.Errorf("%s: embedded and pinned differ", name)
		}
		if name == "PQAccount" && !bytes.Equal(a.Creation, pinned.Creation) {
			t.Error("PQAccount's creation code differs")
		}
	}
	if _, err := LoadArtifact("Nope"); err == nil {
		t.Fatal("a missing artifact loaded")
	}
}

func TestDevDeployments(t *testing.T) {
	l, err := DevDeployments(1337)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(l)
	if _, err := ParseDeployments(b); err != nil {
		t.Fatalf("the dev list doesn't validate: %v", err)
	}
	e, err := l.Newest(1337)
	if err != nil || e.Factory != DevFactory || e.Verifier != DevVerifier {
		t.Fatalf("Newest = %+v, %v", e, err)
	}
	code, _ := DevGenesis()
	if err := e.CheckCode(func(a util.Address) ([]byte, error) { return code[a], nil }); err != nil {
		t.Fatal(err)
	}
}
