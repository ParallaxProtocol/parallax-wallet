// Command pqsign makes SLH-DSA-SHA2-128s keys and signatures for the
// Foundry tests (vm.ffi), with circl and the account's FIPS 205 context.
// It is a test tool, independent of the wallet's own signer, so the
// contracts are checked against a second implementation.
//
//	pqsign pk   <seed: 48 bytes hex>                      → 0x<32-byte public key>
//	pqsign sign <seed> <digest: 32 bytes hex> [<16 bytes>] → 0x<7,856-byte signature>
//	pqsign sign-ctx <seed> <message hex> <context hex> <16 bytes> → 0x<signature>
package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/cloudflare/circl/sign/slhdsa"
)

const context = "parallax-pq-account/v1"

func decode(s string, n int) []byte {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil || (n >= 0 && len(b) != n) {
		fail("bad hex argument %q (want %d bytes)", s, n)
	}
	return b
}

func fail(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "pqsign: "+f+"\n", a...)
	os.Exit(1)
}

func key(seed []byte) (slhdsa.PublicKey, slhdsa.PrivateKey) {
	pub, priv, err := slhdsa.GenerateKey(bytes.NewReader(seed), slhdsa.SHA2_128s)
	if err != nil {
		fail("keygen: %v", err)
	}
	return pub, priv
}

func main() {
	if len(os.Args) < 3 {
		fail("usage: pqsign pk|sign|sign-ctx <seed> ...")
	}
	seed := decode(os.Args[2], 48)
	pub, priv := key(seed)
	switch os.Args[1] {
	case "pk":
		pk, _ := pub.MarshalBinary()
		fmt.Printf("0x%x", pk)
	case "sign":
		if len(os.Args) < 4 {
			fail("sign needs a digest")
		}
		digest := decode(os.Args[3], 32)
		opt := make([]byte, 16)
		if len(os.Args) > 4 {
			opt = decode(os.Args[4], 16)
		}
		sig, err := slhdsa.SignRandomized(&priv, bytes.NewReader(opt), slhdsa.NewMessage(digest), []byte(context))
		if err != nil {
			fail("sign: %v", err)
		}
		fmt.Printf("0x%x", sig)
	case "sign-ctx":
		if len(os.Args) < 6 {
			fail("sign-ctx needs a message, a context and a randomizer")
		}
		sig, err := slhdsa.SignRandomized(&priv, bytes.NewReader(decode(os.Args[5], 16)),
			slhdsa.NewMessage(decode(os.Args[3], -1)), decode(os.Args[4], -1))
		if err != nil {
			fail("sign: %v", err)
		}
		fmt.Printf("0x%x", sig)
	default:
		fail("unknown command %q", os.Args[1])
	}
}
