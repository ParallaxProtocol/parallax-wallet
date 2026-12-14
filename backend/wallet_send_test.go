package backend

import (
	"encoding/hex"
	"errors"
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/kernel/chainparams"
	"github.com/ParallaxProtocol/parallax/v2/kernel/xhash"
	"github.com/ParallaxProtocol/parallax/v2/node"
	protocol "github.com/ParallaxProtocol/parallax/v2/node/fullnode"
	"github.com/ParallaxProtocol/parallax/v2/node/nodeconfig"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
)

// TestWalletSendThroughNode quotes and sends a transfer from a wallet
// account through a real in-process node on a private chain, as the app
// does on mainnet, and checks the node's pool holds exactly what the user
// confirmed, signed by that account for that chain.
func TestWalletSendThroughNode(t *testing.T) {
	w, _ := newTestWallet(t)
	priv, _ := crypto.GenerateKey()
	from := crypto.PubkeyToAddress(priv.PublicKey)
	acc, err := w.ImportPrivateKey("", hex.EncodeToString(crypto.FromECDSA(priv)), testPassword)
	if err != nil {
		t.Fatal(err)
	}

	lax := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	prl, genesis := startTestNode(t, w, validation.GenesisAlloc{
		from: {Balance: new(big.Int).Mul(big.NewInt(10), lax)},
		// The development phrase's third account holds 7 LAX, for the scan below
		util.HexToAddress(devAccounts[2]): {Balance: new(big.Int).Mul(big.NewInt(7), lax)},
	})

	// A scan of a phrase reads each account's balance from the node
	found, err := w.ScanSeed(devPhrase, "", SchemeStandard, 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range found {
		funded := i == 2
		if c.Used != funded || (funded && c.BalanceWei != new(big.Int).Mul(big.NewInt(7), lax).String()) || (!funded && c.BalanceWei != "0") {
			t.Errorf("scan candidate %d = %+v", i, c)
		}
	}

	to := util.HexToAddress("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed")
	value := new(big.Int).Div(lax, big.NewInt(4)) // 0.25 LAX

	q, err := w.Quote(acc.Address, to.Hex(), value.String(), "")
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	price, _ := new(big.Int).SetString(q.GasPriceWei, 10)
	if q.GasLimit != chainparams.TxGas || q.ToContract || q.ToSelf || !q.Sufficient || price.Sign() <= 0 {
		t.Fatalf("Quote = %+v", q)
	}
	wantFee := new(big.Int).Mul(price, big.NewInt(int64(chainparams.TxGas)))
	if q.FeeWei != wantFee.String() || q.ChainID != genesis.Config.ChainID.Uint64() {
		t.Fatalf("Quote fee %s chain %d, want %s and %v", q.FeeWei, q.ChainID, wantFee, genesis.Config.ChainID)
	}

	req := SendRequest{From: q.From, To: q.To, ValueWei: q.ValueWei, GasPriceWei: q.GasPriceWei, GasLimit: q.GasLimit}
	req.Password = "wrong password"
	if _, err := w.Send(req); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("Send(wrong password) = %v", err)
	}
	over := req
	over.Password = testPassword
	over.ValueWei = new(big.Int).Mul(big.NewInt(11), lax).String()
	if _, err := w.Send(over); !errors.Is(err, ErrInsufficientFee) {
		t.Fatalf("Send(more than the balance) = %v", err)
	}
	if prl.TxPool().Nonce(from) != 0 {
		t.Fatal("a refused send reached the pool")
	}

	req.Password = testPassword
	sent, err := w.Send(req)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	tx := prl.TxPool().Get(util.HexToHash(sent.Hash))
	if tx == nil {
		t.Fatal("the sent transaction is not in the pool")
	}
	// Kept for resending, written before it went out (B2)
	var kept []pendingSend
	if _, err := w.ReadSealed(w.pendingPath(), sealedPending, &kept); err != nil || len(kept) != 1 || kept[0].Hash != sent.Hash {
		t.Fatalf("kept sends = %+v, %v; want the one sent", kept, err)
	}
	sender, err := types.Sender(types.LatestSignerForChainID(genesis.Config.ChainID), tx)
	if err != nil || sender != from {
		t.Fatalf("pool transaction from %v (%v), want %v", sender, err, from)
	}
	if *tx.To() != to || tx.Value().Cmp(value) != 0 || tx.GasPrice().Cmp(price) != 0 || tx.Gas() != q.GasLimit || tx.Nonce() != 0 || len(tx.Data()) != 0 {
		t.Fatal("the pool's transaction differs from the one confirmed")
	}
	if !tx.Protected() || tx.ChainId().Cmp(genesis.Config.ChainID) != 0 {
		t.Fatal("the transaction is not replay-protected for the chain")
	}

	// The next send takes the next nonce, and the account's summary shows
	// both as waiting
	second, err := w.Send(req)
	if err != nil || second.Nonce != 1 {
		t.Fatalf("second Send = %+v, %v; want nonce 1", second, err)
	}
	view, err := w.Summary(acc.Address)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if len(view.Pending) != 2 {
		t.Fatalf("Summary lists %d pending, want 2", len(view.Pending))
	}

	// A custom fee may only pay more than the node suggests
	if _, err := w.Quote(acc.Address, to.Hex(), value.String(), new(big.Int).Sub(price, big.NewInt(1)).String()); !errors.Is(err, ErrFeeTooLow) {
		t.Fatalf("Quote(below the suggestion) = %v, want ErrFeeTooLow", err)
	}
	dear, err := w.Quote(acc.Address, to.Hex(), value.String(), new(big.Int).Mul(price, big.NewInt(2)).String())
	if err != nil || dear.SuggestedPriceWei != q.GasPriceWei {
		t.Fatalf("Quote(above the suggestion) = %+v, %v", dear, err)
	}
	// And a send below the pool's floor never reaches it
	prl.TxPool().SetGasPrice(new(big.Int).Mul(price, big.NewInt(3)))
	if _, err := w.Send(req); !errors.Is(err, ErrFeeTooLow) {
		t.Fatalf("Send(below the pool's floor) = %v, want ErrFeeTooLow", err)
	}
}

// TestSendRechecksRecipientCode: a send quoted for a plain account whose
// recipient has code by the time it's sent is refused before signing,
// rather than run out of gas and cost its fee (B4). A contract that
// accepts a plain transfer's gas (code that starts with STOP) is fine.
func TestSendRechecksRecipientCode(t *testing.T) {
	w, _ := newTestWallet(t)
	priv, _ := crypto.GenerateKey()
	from := crypto.PubkeyToAddress(priv.PublicKey)
	acc, err := w.ImportPrivateKey("", hex.EncodeToString(crypto.FromECDSA(priv)), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	lax := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	logs := util.HexToAddress("0x1000000000000000000000000000000000000001")
	stop := util.HexToAddress("0x1000000000000000000000000000000000000002")
	prl, _ := startTestNode(t, w, validation.GenesisAlloc{
		from: {Balance: lax},
		logs: {Balance: new(big.Int), Code: []byte{0x60, 0x00, 0x60, 0x00, 0xa0, 0x00}}, // LOG0, then STOP
		stop: {Balance: new(big.Int), Code: []byte{0x00}},
	})
	q, err := w.Quote(acc.Address, util.Address{0x99}.Hex(), "1", "")
	if err != nil || q.GasLimit != chainparams.TxGas {
		t.Fatalf("plain quote = %+v, %v", q, err)
	}
	// The quote's 21,000 gas, sent to what is now a contract
	req := SendRequest{From: q.From, To: logs.Hex(), ValueWei: "1", GasPriceWei: q.GasPriceWei, GasLimit: chainparams.TxGas, Password: testPassword}
	if _, err := w.Send(req); !errors.Is(err, ErrRequote) {
		t.Fatalf("Send to a contract with 21,000 gas = %v, want ErrRequote", err)
	}
	if prl.TxPool().Nonce(from) != 0 {
		t.Fatal("the refused send reached the pool")
	}
	// Quoted again, it goes
	q2, err := w.Quote(acc.Address, logs.Hex(), "1", "")
	if err != nil || q2.GasLimit <= chainparams.TxGas || !q2.ToContract {
		t.Fatalf("contract quote = %+v, %v", q2, err)
	}
	req.GasLimit = q2.GasLimit
	if _, err := w.Send(req); err != nil {
		t.Fatalf("Send with the contract's quote: %v", err)
	}
	req.To, req.GasLimit = stop.Hex(), chainparams.TxGas
	if _, err := w.Send(req); err != nil {
		t.Fatalf("Send to a STOP contract with 21,000 gas: %v", err)
	}
}

// startTestNode starts an in-process node on a private chain whose genesis
// holds alloc, and points w at it. It does not mine: what is sent waits
// in the pool.
func startTestNode(t *testing.T, w *Wallet, alloc validation.GenesisAlloc) (*protocol.Parallax, *validation.Genesis) {
	t.Helper()
	genesis := &validation.Genesis{
		Config:   chainparams.AllXHashProtocolChanges,
		Alloc:    alloc,
		GasLimit: 8_000_000,
		BaseFee:  big.NewInt(chainparams.InitialBaseFee),
	}
	// A private node: any free port, no discovery, so it never collides
	// with a node already running on this machine
	p2p := node.DefaultConfig.P2P
	p2p.ListenAddr = "127.0.0.1:0"
	p2p.NoDiscovery = true
	p2p.DNSSeeds = nil
	p2p.MaxPeers = 0
	stack, err := node.New(&node.Config{DataDir: t.TempDir(), P2P: p2p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stack.Close() })
	cfg := nodeconfig.Defaults
	cfg.Genesis = genesis
	cfg.XHash.PowMode = xhash.ModeFake
	prl, err := protocol.New(stack, &cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := stack.Start(); err != nil {
		t.Fatal(err)
	}
	w.node = &NodeController{cfg: &ConfigStore{cfg: defaultGUIConfig()}, stack: stack, parallax: prl}
	w.ready = func() error { return nil } // a private chain has no peers
	return prl, genesis
}
