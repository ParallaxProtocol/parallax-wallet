// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestErrorCodesAreTranslated: each code is a key of the English
// strings, so the frontend can say it; a renamed key or a code mistyped
// fails here rather than show the user a bare key.
func TestErrorCodesAreTranslated(t *testing.T) {
	src, err := os.ReadFile("../frontend/src/i18n/translations.ts")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*"([^"]+)":`).FindAllSubmatch(src, -1) {
		keys[string(m[1])] = true
	}
	seen := map[error]bool{}
	for _, c := range errorCodes {
		if !keys[c.code] {
			t.Errorf("%v: code %q isn't a translation key", c.err, c.code)
		}
		if seen[c.err] {
			t.Errorf("%v listed twice", c.err)
		}
		seen[c.err] = true
	}
}

func TestErrorCode(t *testing.T) {
	if got := ErrorCode(ErrLocked); got != "wallet.err.locked" {
		t.Fatalf("ErrLocked = %q", got)
	}
	// Wrapped, it keeps its code, as the frontend's message map could not
	wrapped := fmt.Errorf("wallet: the send couldn't be kept: %w", ErrLocked)
	if got := ErrorCode(wrapped); got != "wallet.err.locked" {
		t.Fatalf("wrapped ErrLocked = %q", got)
	}
	if got := ErrorCode(ErrRequote); got != "wallet.err.requote" {
		t.Fatalf("ErrRequote = %q", got)
	}
	if ErrorCode(errors.New("something else")) != "" || ErrorCode(nil) != "" {
		t.Fatal("a code for an error without one")
	}
}

// uncodedErrors are the error values that have no code, each with why it
// never reaches the user: what the frontend can't send, what the engine
// keeps to itself, or what a programming error alone gives. Any other
// error value declared in this package or in pq needs a code
// (TestErrorValuesHaveCodes).
var uncodedErrors = map[string]string{
	// The frontend sends only what it got from the backend, or checked
	"backend.errHistoryCursor": "a cursor only the backend makes",
	"backend.errHistoryFilter": "the frontend sends one of its own filters",
	"backend.errHistoryWith":   "the frontend sends only an address it checked (isAddress)",
	"backend.ErrBadReplace":    "the frontend sends ReplaceSpeedUp or ReplaceCancel only",
	// Within the backend: the engine or the relay code handles them
	"backend.errPQUnsettled":       "PQSend queues the payment instead (ErrPQRefusedMayHaveRun when only refused variants are kept there); the engine waits",
	"backend.errRelayUnsure":       "the relay code keeps the payment and tries the next service; it wraps ErrPQMayBeOut, whose code it has",
	"backend.errRelayUnreachable":  "the relay code skips the service",
	"backend.errOnionWithoutTor":   "only a relay service's request gives it, which the relay code takes as the service failing",
	"backend.errNotLoopback":       "only a relay service's request gives it, which the relay code takes as the service failing",
	"backend.errRelayedTxMismatch": "the relay code passes over the service, or hands the payment on",
	"backend.ErrIntentUnknown":     "only settleIntent gives it, which only the tests call",
	"backend.errHistoryClosed":     "only as the app shuts down",
	"backend.errDevOnly":           "only the end-to-end tests' development seams give it (pqdev.go), which only they call",
	"pq.ErrQuoteSignature":         "a relay service's failure: the next one is tried",
	"pq.ErrRelayer":                "a relay service's failure: the next one is tried",
	"pq.ErrRelayerRefused":         "a relay service's failure: the next one is tried",
	"pq.ErrNoRelayerHTTP":          "the wallet always gives a relay client its HTTP client",
	"pq.ErrNotExecute":             "decodes only the wallet's own intents and the chain's",
	"pq.ErrIntentBounds":           "PQSend and PQQuote refuse an amount above 2^128 wei first (ErrPQNoFunds); gas and price are the wallet's",
	"pq.ErrKeyWiped":               "a key is wiped only as the call that derived it returns",
	"pq.ErrBadSignature":           "the wallet's own ECDSA signatures",
	"pq.ErrIndexRange":             "the store refuses indexes of 1000 and more",
	"pq.ErrChainID":                "chain IDs come from the node",
	"pq.ErrSeedLen":                "seeds come from BIP-39",
	"pq.ErrBadMnemonic":            "the wallet checks phrases first (ErrBadMnemonic)",
	"pq.ErrShortRead":              "key material is derived at the length asked for",
	"pq.ErrNilReader":              "key material is derived at the length asked for",
	"pq.ErrMaterialLen":            "SLH-DSA key material comes from SLHSeed, always 48 bytes",
	"pq.ErrUnknownBranch":          "the store refuses other branches",
	// Not the app's user: AI assistants read English
	"backend.errMCPNodeStopped": "goes to an AI assistant over MCP, not to the app",
	// Before quantum-safe accounts, and outside their review: Peers and
	// Tor say these as they are
	"backend.errNodeStopped": "a Peers action while the node is off",
	"backend.errTorOff":      "the node's start with Tor off",
	"backend.errTorNotFound": "the node's start with no Tor found; the Tor status shows it",
	// Declared, never returned
	"backend.ErrMessageNotSigner": "unused",
}

// TestErrorValuesHaveCodes: every error value declared in this package and
// in pq (errors.New or fmt.Errorf at package level) has a code, or is in
// uncodedErrors saying why the user never sees it. A new error that can
// reach the frontend without a code would show its English text in every
// language.
func TestErrorValuesHaveCodes(t *testing.T) {
	coded := map[string]bool{}
	for _, c := range errorCodes {
		coded[c.err.Error()] = true
	}
	found := map[string]bool{}
	for _, dir := range []struct{ path, pkg string }{{".", "backend"}, {"pq", "pq"}} {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, dir.path, func(fi fs.FileInfo) bool {
			return !strings.HasSuffix(fi.Name(), "_test.go")
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pkgs {
			for _, f := range p.Files {
				for _, d := range f.Decls {
					g, ok := d.(*ast.GenDecl)
					if !ok || g.Tok != token.VAR {
						continue
					}
					for _, s := range g.Specs {
						vs := s.(*ast.ValueSpec)
						for i, name := range vs.Names {
							if i >= len(vs.Values) || !regexp.MustCompile(`^[Ee]rr[A-Z]`).MatchString(name.Name) {
								continue
							}
							text, ok := errorText(vs.Values[i])
							if !ok {
								continue
							}
							key := dir.pkg + "." + name.Name
							found[key] = true
							has := false
							for c := range coded {
								if text.MatchString(c) {
									has = true
									break
								}
							}
							_, listed := uncodedErrors[key]
							switch {
							case has && listed:
								t.Errorf("%s has a code: take it out of uncodedErrors", key)
							case !has && !listed:
								t.Errorf("%s has no code (errcodes.go), nor a reason in uncodedErrors why the user never sees it", key)
							}
						}
					}
				}
			}
		}
	}
	for key := range uncodedErrors {
		if !found[key] {
			t.Errorf("uncodedErrors lists %s, which isn't declared any more", key)
		}
	}
}

// errorText is a regexp of the text errors.New or fmt.Errorf makes from
// e, when e is one of them with a literal text.
func errorText(e ast.Expr) (*regexp.Regexp, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || !(pkg.Name == "errors" && sel.Sel.Name == "New" || pkg.Name == "fmt" && sel.Sel.Name == "Errorf") {
		return nil, false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return nil, false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return nil, false
	}
	// A format's verbs match whatever they print
	parts := regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`).Split(s, -1)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + strings.Join(parts, ".*") + "$"), true
}
