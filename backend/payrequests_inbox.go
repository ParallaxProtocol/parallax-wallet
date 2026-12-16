// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/wallet"
	"github.com/btcsuite/btcd/btcec/v2"
)

// Payment inboxes (docs/payment-requests-spec.md §5, §6): each account's
// own Nostr key, derived once from what the account's funds answer to (its
// key, its device, its phrase), and the statement the account signs to
// say the key is its inbox. Both are kept sealed (payrequests.sealed), so
// the account's key, device or phrase is needed again only to open or
// close the inbox, never to read or send requests.

// Kinds of account, as far as an inbox goes (§5.1).
const (
	InboxKindKeystore = "keystore"
	InboxKindHardware = "hardware"
	InboxKindPQ       = "pq"
	InboxKindWatch    = "watch" // none: its key is on an offline signer
)

// DefaultInboxPoW is the proof-of-work an inbox asks of the requests sent
// to it, in bits (§11.1, §15 q3).
const DefaultInboxPoW = 20

var (
	ErrInboxWatchOnly = errors.New("wallet: a watch-only account can't have a payment inbox")
	ErrInboxNotActive = errors.New("wallet: activate this account before opening its payment inbox")
	ErrInboxNone      = errors.New("wallet: this account's payment inbox isn't open")
)

// inboxRecord is an account's inbox as kept: its key, and the statement
// and proof that announce it, current until replaced (§6.5).
type inboxRecord struct {
	Account string `json:"account"` // EIP-55
	Chain   uint64 `json:"chain"`
	Kind    string `json:"kind"`
	// Key is the inbox's private key, hex: sealed with the rest
	Key       string          `json:"key"`
	Statement string          `json:"statement"`
	Proof     json.RawMessage `json:"proof"`
	PoW       int             `json:"pow"`
	// Published is when the announcement last went to a relay; 0 until
	// it has (§6.5: republished every 30 days, and to a relay added)
	Published int64 `json:"published,omitempty"`
}

func inboxKey(chain uint64, account util.Address) string {
	return fmt.Sprintf("%d:%s", chain, strings.ToLower(account.Hex()))
}

// InboxView is an account's payment inbox as the app shows it.
type InboxView struct {
	Account string `json:"account"`
	Kind    string `json:"kind"`
	// State is "none" (never opened here), "open" or "closed"
	State string `json:"state"`
	// Inbox is its public key, x-only hex; "" with none
	Inbox string `json:"inbox"`
	// Published is when its announcement last reached a relay; 0 if never
	Published int64 `json:"published"`
	PoW       int   `json:"pow"`
	// Exposes: opening it publishes a signature by the account's own key
	// (§6.2), and so its public key, which it hasn't otherwise shown here.
	// The app warns before (a standard account that has sent anything has
	// shown its key already: the app knows that from its nonce)
	Exposes bool `json:"exposes"`
}

// payPoW is the proof-of-work the inboxes ask of requests (Settings),
// DefaultInboxPoW until set. It is outside the signed statement (§6.3), so
// a change is announced without the account signing again.
func (w *Wallet) payPoW() int {
	if w.node != nil && w.node.cfg != nil {
		if n := w.node.cfg.Get().PayPoW; n != 0 {
			return n
		}
	}
	return DefaultInboxPoW
}

// inboxAccount is what the wallet knows of an account, for its inbox.
type inboxAccount struct {
	addr util.Address
	kind string
	std  wallet.Account // a keystore or hardware account
	pq   *pqAccount     // a quantum-safe one
}

// inboxAccountFor resolves the account id the app knows it by: an address
// for a standard account, its pqID for a quantum-safe one.
func (w *Wallet) inboxAccountFor(id string) (inboxAccount, error) {
	if a, err := w.pqAccountByID(id); err == nil {
		if a.State != PQDeployed {
			return inboxAccount{}, ErrInboxNotActive
		}
		return inboxAccount{addr: util.HexToAddress(a.Address), kind: InboxKindPQ, pq: &a}, nil
	}
	acc, err := w.find(id)
	if err != nil {
		if _, watch, _ := w.known(id); watch {
			return inboxAccount{}, ErrInboxWatchOnly
		}
		return inboxAccount{}, err
	}
	kind := InboxKindKeystore
	if isHardware(acc) {
		kind = InboxKindHardware
	}
	return inboxAccount{addr: acc.Address, kind: kind, std: acc}, nil
}

// InboxStatus says whether the account's payment inbox is open.
func (w *Wallet) InboxStatus(id string) (InboxView, error) {
	if err := w.requireOpen(); err != nil {
		return InboxView{}, err
	}
	ia, err := w.inboxAccountFor(id)
	if errors.Is(err, ErrInboxWatchOnly) {
		addr, _, _ := w.known(id)
		return InboxView{Account: addr.Hex(), Kind: InboxKindWatch, State: "none"}, nil
	}
	if err != nil {
		return InboxView{}, err
	}
	v := InboxView{Account: ia.addr.Hex(), Kind: ia.kind, State: "none", PoW: w.payPoW()}
	v.Exposes = ia.kind != InboxKindPQ && !w.signedHere(ia.addr.Hex())
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return InboxView{}, err
	}
	if r := f.Inboxes[inboxKey(w.payChainID(), ia.addr)]; r != nil {
		s, err := payreq.ParseStatement(r.Statement)
		if err != nil {
			return InboxView{}, err
		}
		v.State = "closed"
		if s.Open {
			v.State = "open"
			v.Inbox = s.Inbox
		}
		v.Published, v.PoW = r.Published, r.PoW
	}
	return v, nil
}

// OpenInbox opens the account's payment inbox, or opens it again: derives
// its key from the account's key, device or phrase (password for the
// first and last; the device asks for confirmation twice, once for the
// key and once for the statement), and signs the statement that announces
// it (§6.1, §6.2). It is kept, sealed, to be published to the relays.
func (w *Wallet) OpenInbox(id, password string) (InboxView, error) {
	return w.setInbox(id, password, true)
}

// CloseInbox closes it: a later statement saying so, signed as opening
// was (§6.5), which no replay of the open one can override. The key is
// kept, so opening it again gives the same inbox.
func (w *Wallet) CloseInbox(id, password string) (InboxView, error) {
	return w.setInbox(id, password, false)
}

func (w *Wallet) setInbox(id, password string, open bool) (InboxView, error) {
	if err := w.requireOpen(); err != nil {
		return InboxView{}, err
	}
	ia, err := w.inboxAccountFor(id)
	if err != nil {
		return InboxView{}, err
	}
	chain := w.payChainID()
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return InboxView{}, err
	}
	prev := f.Inboxes[inboxKey(chain, ia.addr)]
	if !open && prev == nil {
		return InboxView{}, ErrInboxNone
	}
	// Issued strictly after the statement it replaces (§6.5)
	issued := uint64(time.Now().Unix())
	if prev != nil {
		if s, err := payreq.ParseStatement(prev.Statement); err == nil && s.Issued >= issued {
			issued = s.Issued + 1
		}
	}
	var known *btcec.PrivateKey
	if prev != nil {
		if b, err := hex.DecodeString(prev.Key); err == nil {
			known, _ = btcec.PrivKeyFromBytes(b)
		}
	}
	key, proof, stmt, err := w.signInbox(ia, chain, password, known, open, issued)
	if err != nil {
		return InboxView{}, err
	}
	proofJSON, err := json.Marshal(proof)
	if err != nil {
		return InboxView{}, err
	}
	rec := &inboxRecord{
		Account:   ia.addr.Hex(),
		Chain:     chain,
		Kind:      ia.kind,
		Key:       hex.EncodeToString(key.Serialize()),
		Statement: stmt.String(),
		Proof:     proofJSON,
		PoW:       w.payPoW(),
	}
	w.pendMu.Lock()
	f, err = w.loadPayRequests()
	if err == nil {
		if f.Inboxes == nil {
			f.Inboxes = map[string]*inboxRecord{}
		}
		f.Inboxes[inboxKey(chain, ia.addr)] = rec
		err = w.savePayRequests(f)
	}
	w.pendMu.Unlock()
	if err != nil {
		return InboxView{}, err
	}
	// A signature by the account's own key is public now (§6.2): as a
	// signed message's, its public key is out (pqexposed.go)
	if ia.kind != InboxKindPQ {
		w.NoteExposed(ia.addr)
	}
	logging.Info("Signed a payment inbox statement", "account", ia.addr, "open", open)
	return w.InboxStatus(id)
}

// signInbox derives the account's inbox key (or takes the one known, to
// close or reopen without deriving it again) and signs the statement
// for it with what the account's funds answer to.
func (w *Wallet) signInbox(ia inboxAccount, chain uint64, password string, known *btcec.PrivateKey, open bool, issued uint64) (*btcec.PrivateKey, *payreq.Proof, *payreq.Statement, error) {
	stmt := func(k *btcec.PrivateKey) *payreq.Statement {
		return &payreq.Statement{Chain: chain, Account: ia.addr, Inbox: payreq.PublicKeyHex(k), Open: open, Issued: issued}
	}
	switch ia.kind {
	case InboxKindKeystore:
		var (
			key   *btcec.PrivateKey
			proof *payreq.Proof
			s     *payreq.Statement
		)
		err := w.underKeyMu(func() error {
			acct, err := w.signingKey(ia.std, password)
			if err != nil {
				return err
			}
			defer zeroPrivateKey(acct)
			if key = known; key == nil {
				if key, err = payreq.InboxKeyFromKey(chain, acct); err != nil {
					return err
				}
			}
			s = stmt(key)
			proof, err = payreq.SignECDSAProof(s, acct)
			return err
		})
		return key, proof, s, err

	case InboxKindHardware:
		key := known
		if key == nil {
			sig, err := w.signTextHardware(ia.std, []byte(payreq.HardwareDerivationText(chain, ia.addr)))
			if err != nil {
				return nil, nil, nil, err
			}
			if key, err = payreq.InboxKeyFromHardware(chain, ia.addr, sig); err != nil {
				return nil, nil, nil, err
			}
		}
		s := stmt(key)
		sig, err := w.signTextHardware(ia.std, []byte(s.String()))
		if err != nil {
			return nil, nil, nil, err
		}
		proof, err := payreq.NewECDSAProof(sig)
		return key, proof, s, err

	case InboxKindPQ:
		a := ia.pq
		var (
			key   *btcec.PrivateKey
			proof *payreq.Proof
			s     *payreq.Statement
		)
		err := w.withSeed(a.SeedID, password, func(seed []byte) error {
			var err error
			if key = known; key == nil {
				if key, err = payreq.InboxKeyFromSeed(chain, ia.addr, seed); err != nil {
					return err
				}
			}
			s = stmt(key)
			// Signed as its funds are: by its current keys (§6.2)
			k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
			if err != nil {
				return err
			}
			defer k.wipe()
			d := s.Digest()
			slhSig, err := k.SLH.Sign(d, nil)
			if err != nil {
				return err
			}
			signer := &pq.Signer{
				Verifier:      util.HexToAddress(a.Verifier),
				PQKey:         a.PQKey,
				ECDSASigner:   util.HexToAddress(a.ECDSASigner),
				KeyGeneration: new(big.Int).SetUint64(uint64(a.Generation)),
			}
			var ecSig []byte
			if signer.ECDSASigner != (util.Address{}) {
				if crypto.PubkeyToAddress(k.Leg.PublicKey) != signer.ECDSASigner {
					return errors.New("wallet: the account's ECDSA key doesn't match its record")
				}
				if ecSig, err = pq.SignECDSA(k.Leg, d); err != nil {
					return err
				}
			}
			proof, err = payreq.NewPQProof(signer, slhSig, ecSig)
			return err
		})
		return key, proof, s, err
	}
	return nil, nil, nil, ErrInboxWatchOnly
}

// inboxFor is an account's inbox key while its inbox is open, for the
// subscription and for sending requests: nil when it isn't.
func (w *Wallet) inboxFor(chain uint64, account util.Address) (*btcec.PrivateKey, *inboxRecord, error) {
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	r := f.Inboxes[inboxKey(chain, account)]
	if r == nil {
		return nil, nil, nil
	}
	if s, err := payreq.ParseStatement(r.Statement); err != nil || !s.Open {
		return nil, r, err
	}
	b, err := hex.DecodeString(r.Key)
	if err != nil {
		return nil, r, err
	}
	k, _ := btcec.PrivKeyFromBytes(b)
	return k, r, nil
}
