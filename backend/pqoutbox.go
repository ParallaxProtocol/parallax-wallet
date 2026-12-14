// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Paying exchanges (PQ-ACCOUNT-SPEC.md §8.10, W3): exchanges often don't
// credit LAX a contract account sends them, as they don't watch the
// internal transfer. So a payment to an exchange (on the shipped list, or
// marked so on the Send screen) goes through a one-time plain outbox at
// m/44'/60'/C'/5'/i'/k': the intent pays it the amount and one plain
// transfer's gas, and once that's in a block the outbox pays the exchange
// with a plain transaction. Its key is revealed only by that one
// transaction, and it holds the amount only between the two. It may pay
// only the exchange recorded with it.

// forwardGas is the outbox's one plain transfer to the exchange.
const forwardGas = 21_000

// forwardFee is what an outbox keeps for its transfer's gas: twice the
// price now, for a price that rises before it's sent.
func forwardFee(price *big.Int) *big.Int {
	return new(big.Int).Mul(price, big.NewInt(2*forwardGas))
}

// outboxProbe stands in for an outbox not made yet when a payment through
// one is priced: an empty plain address, as every outbox is.
var outboxProbe = util.HexToAddress("0x00000000000000000000000000000000000b0c5e")

var ErrPQOutboxReceived = errors.New("wallet: payments to an exchange go through an outbox only from the account's own branch")

// newOutbox makes account a's next outbox, for a payment of amount to
// exchange. The caller holds w.pq.mu and saves the store.
func (w *Wallet) newOutbox(a *pqAccount, exchange util.Address, amount *big.Int, password string) (*pqOutbox, error) {
	if pq.Branch(a.Branch) != pq.Own {
		return nil, ErrPQOutboxReceived
	}
	k := uint32(len(a.Outboxes))
	var addr util.Address
	err := w.withSeed(a.SeedID, password, func(seed []byte) error {
		p, err := pq.OutboxPath(a.ChainID, a.Index, k)
		if err != nil {
			return err
		}
		key, err := pq.DeriveECDSA(seed, p)
		if err != nil {
			return err
		}
		addr = crypto.PubkeyToAddress(key.PublicKey)
		zeroPrivateKey(key)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.Outboxes = append(a.Outboxes, pqOutbox{K: k, Address: addr.Hex(), Exchange: exchange.Hex(), Amount: amount.String(), Created: time.Now().Unix()})
	return &a.Outboxes[len(a.Outboxes)-1], nil
}

// forwardOutboxes moves each outbox's LAX on: to its exchange once the
// account's payment is in, or back to the account for one restore found
// with nothing recorded. Each is done once its transaction is in a block.
func (w *Wallet) forwardOutboxes(ctx context.Context, ec *client.Client, chainID, price *big.Int, a *pqAccount, password string) error {
	for i := range a.Outboxes {
		o := &a.Outboxes[i]
		if o.Done {
			continue
		}
		addr := util.HexToAddress(o.Address)
		if o.Forward != "" {
			r, err := ec.TransactionReceipt(ctx, util.HexToHash(o.Forward))
			switch {
			case err == nil && r.Status == types.ReceiptStatusSuccessful:
				o.Done = true
				continue
			case err == nil:
				o.Forward = "" // try again
			case !errors.Is(err, parallax.ErrNotFound):
				return err
			default:
				continue // waiting for its block
			}
		}
		bal, err := ec.BalanceAt(ctx, addr, nil)
		if err != nil {
			return err
		}
		// Paid on already (by the background signer, while locked)
		if sent, err := ec.NonceAt(ctx, addr, nil); err != nil {
			return err
		} else if sent > 0 && (o.Exchange == "" || bal.Cmp(decimalWei(o.Amount)) < 0) {
			o.Done = true
			continue
		}
		to, value, ok := outboxPayment(o, a, bal, price)
		if !ok {
			continue
		}
		nonce, err := ec.PendingNonceAt(ctx, addr)
		if err != nil {
			return err
		}
		tx := types.NewTransaction(nonce, to, value, outboxGas(o), price, nil)
		var signed *types.Transaction
		err = w.withSeed(a.SeedID, password, func(seed []byte) error {
			p, err := pq.OutboxPath(a.ChainID, a.Index, o.K)
			if err != nil {
				return err
			}
			key, err := pq.DeriveECDSA(seed, p)
			if err != nil {
				return err
			}
			defer zeroPrivateKey(key)
			signed, err = signOutbox(o, a, key, tx, chainID)
			return err
		})
		if err != nil {
			return err
		}
		if err := ec.SendTransaction(ctx, signed); err != nil && !strings.Contains(err.Error(), "already known") {
			return fmt.Errorf("wallet: the node refused an outbox's payment: %w", err)
		}
		o.Forward = signed.Hash().Hex()
		logging.Info("An outbox paid its exchange", "k", o.K)
	}
	return nil
}

// outboxPayment is what an outbox holding bal sends now, if anything: the
// recorded amount to its exchange once it holds it (less, if the gas went
// up past what it kept: the exchange still gets all there is); everything
// but the fee back to the account for one with no exchange.
func outboxPayment(o *pqOutbox, a *pqAccount, bal, price *big.Int) (util.Address, *big.Int, bool) {
	fee := new(big.Int).Mul(price, big.NewInt(int64(outboxGas(o))))
	room := new(big.Int).Sub(bal, fee)
	if room.Sign() <= 0 {
		return util.Address{}, nil, false
	}
	if o.Exchange == "" {
		return util.HexToAddress(a.Address), room, true
	}
	amount := decimalWei(o.Amount)
	if bal.Cmp(amount) < 0 {
		return util.Address{}, nil, false // the account's payment isn't in yet
	}
	if room.Cmp(amount) < 0 {
		amount = room
	}
	return util.HexToAddress(o.Exchange), amount, true
}

// outboxGas is an outbox's transfer's gas: a plain transfer to an
// exchange; to the account (a contract whose receive() logs it), more.
func outboxGas(o *pqOutbox) uint64 {
	if o.Exchange == "" {
		return pqReceiveGas
	}
	return forwardGas
}

// signOutbox signs tx with an outbox's key only if it pays the outbox's
// own destination, and nothing else: its exchange, or for one restore
// found, its account (the background signer's rule, §8.10).
func signOutbox(o *pqOutbox, a *pqAccount, key *ecdsa.PrivateKey, tx *types.Transaction, chainID *big.Int) (*types.Transaction, error) {
	want := util.HexToAddress(o.Exchange)
	if o.Exchange == "" {
		want = util.HexToAddress(a.Address)
	}
	if tx.To() == nil || *tx.To() != want || len(tx.Data()) != 0 || tx.Value().Sign() <= 0 {
		return nil, ErrBackgroundRefused
	}
	return types.SignTx(tx, types.LatestSignerForChainID(chainID), key)
}
