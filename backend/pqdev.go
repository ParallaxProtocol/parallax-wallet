// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"sync/atomic"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// The end-to-end tests' seams into quantum-safe payments: states the
// development chain doesn't come to in a test's time (a payment that
// expired, one cut off as it went out), made as the engine would leave
// them. Development builds only (DevBuild): a release's backend refuses
// each, and nothing in it sets what they set.

// errDevOnly refuses a development seam outside a development build.
var errDevOnly = errors.New("development builds only")

// devCutOffNext, set by DevPQCutOffNext, cuts the next quantum-safe payment
// off as it goes to the node (submitA): kept, never reaching it, reported
// unsure. The accounts' engine sends it again, as it does any kept payment
// the pool doesn't hold.
var devCutOffNext atomic.Bool

// devCutOff reports whether this send is the one DevPQCutOffNext asked to
// cut off, and takes the ask back.
func devCutOff() bool { return devCutOffNext.CompareAndSwap(true, false) }

// DevPQCutOffNext has the next quantum-safe payment sent from this wallet
// cut off as it goes to the node, for the tests of what the app shows of
// a payment that may have gone out (PQSendResult.Unsure). Development
// builds only.
func (w *Wallet) DevPQCutOffNext() error {
	if !DevBuild() {
		return errDevOnly
	}
	if err := w.requireOpen(); err != nil {
		return err
	}
	devCutOffNext.Store(true)
	return nil
}

// DevPQNotMade keeps, for activated account id, a payment of valueWei to
// to that expired before it went out, at the account's next nonce, and
// tells the app so as the engine does (EventPaymentNotMade): the account's
// Overview lists it as not made, and the nonce stays free for the next
// payment, whose record goes beside it. For the tests of not-made
// payments, which the development chain doesn't let expire in a test's
// time. It returns the nonce. Development builds only.
func (w *Wallet) DevPQNotMade(id, to, valueWei string) (uint64, error) {
	return w.devNotMade(id, to, valueWei, false)
}

// DevPQFailed keeps, for activated account id, a payment of valueWei to
// to whose transaction failed past its deadline, at the account's next
// nonce (intentVariant.Failed), and tells the app so as the engine does:
// the account's Overview lists it as failed, with Send again, which signs
// at its nonce. For the tests of failed payments, which the development
// chain doesn't let lapse in a test's time. It returns the nonce.
// Development builds only.
func (w *Wallet) DevPQFailed(id, to, valueWei string) (uint64, error) {
	return w.devNotMade(id, to, valueWei, true)
}

// devNotMade is DevPQNotMade, or with failed DevPQFailed.
func (w *Wallet) devNotMade(id, to, valueWei string, failed bool) (uint64, error) {
	if !DevBuild() {
		return 0, errDevOnly
	}
	if err := w.requireOpen(); err != nil {
		return 0, err
	}
	value, ok := new(big.Int).SetString(valueWei, 10)
	if !util.IsHexAddress(to) || !ok || value.Sign() <= 0 {
		return 0, fmt.Errorf("dev: not a payment: %q, %q", to, valueWei)
	}
	nonce, ok := w.pqNonceAtHead(id)
	if !ok {
		return 0, ErrPQNotDeployed
	}
	var digest util.Hash
	if _, err := rand.Read(digest[:]); err != nil {
		return 0, err
	}
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	if err != nil {
		w.pq.mu.Unlock()
		return 0, err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		w.pq.mu.Unlock()
		return 0, err
	}
	account := a.Address
	list, err := w.loadIntentsLocked()
	if err == nil {
		r := intentRecord{
			Account: account, Nonce: nonce, State: IntentExpired,
			Variants: []intentVariant{{
				Digest: digest, Route: "A", Signed: time.Now().Unix(),
				Calls: []intentCall{{Target: util.HexToAddress(to).Hex(), Value: value.String()}},
			}},
		}
		if failed {
			// Waiting at its nonce, failed, its deadline ahead of the
			// development chain's time so the engine doesn't expire it
			v := &r.Variants[0]
			r.State, v.Failed, v.TxHash = IntentPending, true, digest.Hex()
			v.Deadline = uint64(time.Now().Add(pq.DeadlinePinned).Unix())
		}
		list = append(list, r)
		err = w.saveIntentsLocked(list)
	}
	w.pq.mu.Unlock()
	if err != nil {
		return 0, err
	}
	reason := NotMadeExpired
	if failed {
		reason = NotMadeFailed
	}
	w.emitBackground(BackgroundEvent{
		Kind: EventPaymentNotMade, Reason: reason, Account: id, Nonce: nonce,
		Calls: []PQCallView{{To: util.HexToAddress(to).Hex(), ValueWei: value.String()}},
	})
	return nonce, nil
}

// devCutOffErr is what a send cut off by DevPQCutOffNext reports: as if
// the operation's time ran out as it went to the node.
var devCutOffErr = fmt.Errorf("%w: %w", ErrPQMayBeOut, context.Canceled)
