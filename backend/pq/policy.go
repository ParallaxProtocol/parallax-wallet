// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"errors"
	"math/big"
	"slices"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Fee policy (spec §8.4, D6), finality (§8.7) and the timing constants
// (§15).

const (
	// FeeWindowBlocks is how far back the fee policy looks for prices.
	FeeWindowBlocks = 144
	// FeeMinSamples is how many non-miner transactions it needs before
	// it believes them over eth_gasPrice.
	FeeMinSamples = 20
	// FeePercentile is the percentile of their prices it uses.
	FeePercentile = 25

	// DefaultConfirmations is N unless the user sets another: how deep a
	// block must be before anything in it counts as final. The spec's 12
	// (§8.7) is the owner's choice to make lower; the user sets it in
	// Settings (GUIConfig.Confirmations), from MinConfirmations to
	// MaxConfirmations.
	DefaultConfirmations = 3
	MinConfirmations     = 1
	MaxConfirmations     = 100
	// MTPWindow is how many timestamps the median time past covers, as the
	// consensus rules compute it (kernel/xhash/consensus.go).
	MTPWindow = 11
	// FutureBlockAllowance is how far ahead of a node's clock a block's
	// timestamp may be.
	FutureBlockAllowance = 5 * time.Minute

	// HandoffBlocks: a relayer that hasn't got an intent mined, or its
	// hash seen, in this many blocks is handed off from (§8.5).
	HandoffBlocks = 3
	// P90BlockTime is the 90th-percentile block time used for relayer
	// deadline margins (§8.5 rule 5).
	P90BlockTime = 1588 * time.Second

	// Deadlines (§8.4, §15).
	DeadlinePinned   = 24 * time.Hour   // Route A and a pinned relayer
	DeadlineOpen     = 6 * time.Hour    // an open intent, at least (OpenDeadline)
	DeadlineDryRun   = 15 * time.Minute // pre-deployment dry-run intents
	RelayerFeeCapPct = 25               // of maxRefund (D8)
)

// RelayerDeadlineMargin is how close to its deadline a relayer refuses an
// intent: 3 blocks at the 90th-percentile block time plus the future-
// timestamp allowance (§8.5 rule 5), about 84 minutes.
const RelayerDeadlineMargin = HandoffBlocks*P90BlockTime + FutureBlockAllowance

// OpenDeadline is how long an open intent is signed for (§8.5 strategy
// step 4), with relays relay services to hand it through one at a time:
// each given HandoffBlocks blocks at the 90th-percentile block time before
// the next, and the last still before RelayerDeadlineMargin, when relays
// refuse it. At least DeadlineOpen, at most DeadlinePinned: with 8
// services, about 12 hours.
func OpenDeadline(relays int) time.Duration {
	d := time.Duration(max(relays, 1))*HandoffBlocks*P90BlockTime + RelayerDeadlineMargin
	return min(max(d, DeadlineOpen), DeadlinePinned)
}

var ErrNoBasePrice = errors.New("pq: no base gas price")

// TxSample is one mined transaction's sender and price.
type TxSample struct {
	From     util.Address
	GasPrice *big.Int
}

// BlockSample is one block's miner and transactions, for the fee policy.
type BlockSample struct {
	Miner util.Address
	Txs   []TxSample
}

// PolicyPrice is the price PQ intents are signed for (D6): the node's
// eth_gasPrice, raised to the 25th percentile of what senders other than
// each block's miner paid over the last 144 blocks, when there were at
// least 20 such transactions. Miners' own payouts in their own blocks
// (what eth_estimateSmartFee reflects today) are ignored. blocks is
// oldest first; only the last FeeWindowBlocks count.
func PolicyPrice(base *big.Int, blocks []BlockSample) (*big.Int, error) {
	if base == nil || base.Sign() <= 0 {
		return nil, ErrNoBasePrice
	}
	if len(blocks) > FeeWindowBlocks {
		blocks = blocks[len(blocks)-FeeWindowBlocks:]
	}
	var prices []*big.Int
	for _, b := range blocks {
		for _, tx := range b.Txs {
			if tx.From != b.Miner && tx.GasPrice != nil && tx.GasPrice.Sign() > 0 {
				prices = append(prices, tx.GasPrice)
			}
		}
	}
	price := new(big.Int).Set(base)
	if len(prices) < FeeMinSamples {
		return price, nil
	}
	slices.SortFunc(prices, func(a, b *big.Int) int { return a.Cmp(b) })
	// Nearest rank: the smallest price at or above 25% of the samples.
	rank := (FeePercentile*len(prices) + 99) / 100
	if p := prices[rank-1]; p.Cmp(price) > 0 {
		price.Set(p)
	}
	return price, nil
}

// IntentMaxGasPrice is maxGasPrice = 1.25 × price, rounded up, at most the
// user's confirmed ceiling (nil for none) (§8.4 step 4).
func IntentMaxGasPrice(price, ceiling *big.Int) *big.Int {
	m := new(big.Int).Mul(price, big.NewInt(5))
	m.Add(m, big.NewInt(3)).Quo(m, big.NewInt(4))
	if ceiling != nil && ceiling.Sign() > 0 && m.Cmp(ceiling) > 0 {
		m.Set(ceiling)
	}
	return m
}

// RelayerMaxGasPrice is what an intent for a relayer signs as
// maxGasPrice: the relayer's quote, capped at 1.25 × the policy price, or
// false when the quote is above that and the relayer must be skipped
// (§8.5 strategy step 2).
func RelayerMaxGasPrice(quote, policy *big.Int) (*big.Int, bool) {
	limit := IntentMaxGasPrice(policy, nil)
	if quote == nil || quote.Sign() <= 0 || quote.Cmp(limit) > 0 {
		return nil, false
	}
	return new(big.Int).Set(quote), true
}

// RelayerFeeAllowed reports whether a relayer's fee is within the cap of
// 25% of maxRefund (D8). A dearer service is skipped for the next: no fee
// above the cap is put to the user in this release.
func RelayerFeeAllowed(fee, maxRefund *big.Int) bool {
	if fee == nil || fee.Sign() < 0 {
		return false
	}
	limit := new(big.Int).Mul(maxRefund, big.NewInt(RelayerFeeCapPct))
	limit.Quo(limit, big.NewInt(100))
	return fee.Cmp(limit) <= 0
}

// MedianTimePast is the median of up to the last 11 block timestamps
// ending at a block, newest or oldest first, as consensus computes it:
// the timestamps sorted, then the one at len/2.
func MedianTimePast(times []uint64) uint64 {
	if len(times) == 0 {
		return 0
	}
	if len(times) > MTPWindow {
		times = times[:MTPWindow]
	}
	s := slices.Clone(times)
	slices.Sort(s)
	return s[len(s)/2]
}

// Confirmations is how many blocks deep a block is under a head, counting
// itself: 1 when it is the head, 0 when it is above it.
func Confirmations(block, head uint64) uint64 {
	if block > head {
		return 0
	}
	return head - block + 1
}

// IsFinal reports whether a block at height block is final under head:
// depth (N) deep (§8.7).
func IsFinal(block, head, depth uint64) bool {
	return Confirmations(block, head) >= depth
}

// ExpiryCheckHeight is the block whose median time past decides expiry
// under a head: the newest block that is N deep. ok is false while the
// chain is shorter than N.
func ExpiryCheckHeight(head, depth uint64) (height uint64, ok bool) {
	if head+1 < depth {
		return 0, false
	}
	return head + 1 - depth, true
}

// IntentExpired reports whether an intent with this deadline can never run
// again: the median time past at ExpiryCheckHeight is past it. Every later
// block's timestamp must exceed that median, so execute's
// block.timestamp ≤ deadline check fails for good. Timestamps alone can go
// backwards and prove nothing (§8.7).
func IntentExpired(deadline uint64, mtpAtCheckHeight uint64) bool {
	return mtpAtCheckHeight > deadline
}

// RelayerAccepts reports whether a relayer (rule 5) takes an intent with
// this deadline at time now.
func RelayerAccepts(deadline uint64, now time.Time) bool {
	return int64(deadline)-now.Unix() >= int64(RelayerDeadlineMargin/time.Second)
}
