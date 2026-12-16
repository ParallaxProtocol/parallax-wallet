// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/btcsuite/btcd/btcec/v2"
)

// Payment requests over Nostr (docs/payment-requests-spec.md §8): while
// the wallet is unlocked (the inbox keys are sealed under its key), each
// account whose inbox is open keeps its own connection to each relay, on
// circuits of its own with Tor on (§8.2, §8.3), announces its inbox there
// (§6), and reads what is gift-wrapped to it. What the wallet has to say
// (a request, its cancel; a decline, a paid) waits in the outbox, sealed,
// until it has gone out.

const (
	// payPoll is how often the service checks what should run: inboxes
	// opened or closed, the relays changed, the outbox
	payPoll = 30 * time.Second
	// payRepublish is how often an announcement is published again
	// unchanged, for relays that prune old events (§6.5)
	payRepublish = 30 * 24 * time.Hour
	// payWindow is how far back an inbox reads: a request's longest life
	// and NIP-59's backdating (§8.2)
	payWindow = 9 * 24 * time.Hour
	// payLookupTTL is how long an address's announcement, looked up, is
	// taken as it was
	payLookupTTL = 10 * time.Minute
	// The inbox rules (§11.2)
	maxOpenPerSender = 5
	maxIncoming      = 500
	// maxOutbox bounds the messages waiting to go out
	maxOutbox = 200
)

var (
	ErrPayNoRelays     = errors.New("wallet: add a relay for payment requests in Settings first")
	ErrPayNoPayerInbox = errors.New("wallet: that address has no payment inbox: share the request as a link instead")
	ErrPayOwnInbox     = errors.New("wallet: open this account's payment inbox to send it requests")
)

// PayDeps are what the service needs from the app.
type PayDeps struct {
	// Dial connects to a relay for an account: over Tor while it's on, on
	// circuits of the relay and account's own (§8.3)
	Dial func(account string) payreq.DialFunc
	// LookupDial looks up someone else's announcement for an account,
	// on circuits apart from its inbox's (§8.3)
	LookupDial func(account string) payreq.DialFunc
	// IsContact says whether an address is in the contacts (§11.2)
	IsContact func(address string) bool
	// Changed tells the app the requests changed: one came in, or an
	// answer to one
	Changed func(PayEvent)
}

// PayEvent is what the app is told as requests change.
type PayEvent struct {
	// Kind is "request" (one came in), "paid", "declined", "cancelled" or
	// "changed"
	Kind    string `json:"kind"`
	ID      string `json:"id,omitempty"`
	Account string `json:"account,omitempty"`
	// Contact: from an address in the contacts; only those notify unless
	// Settings says otherwise (§11.2)
	Contact bool `json:"contact,omitempty"`
	// A request fulfilled: the transaction that paid it, from whom, and
	// what it asked, for the notification and the History it opens at
	Tx        string `json:"tx,omitempty"`
	From      string `json:"from,omitempty"`
	AmountWei string `json:"amountWei,omitempty"`
}

// payDefaultRelays are the relays used while Settings names none: public
// Nostr relays, until Parallax runs one (docs/payment-requests-spec.md
// §15 q2). frontend/src/pages/Settings/PayRequests.tsx shows the same.
var payDefaultRelays = []string{"wss://relay.damus.io", "wss://nos.lol", "wss://relay.primal.net"}

// payService is the service's running state.
type payService struct {
	mu      sync.Mutex
	deps    PayDeps
	kick    chan struct{}
	pools   map[string]*inboxPool // by inboxKey
	lookups map[string]payLookup  // by chain:address
	// tried is when each account's inbox was last opened on its own
	tried map[string]time.Time
}

// inboxPool is one account's connections, reading its inbox.
type inboxPool struct {
	account util.Address
	key     *btcec.PrivateKey
	pool    *payreq.Pool
	relays  string // the relay list it was made for
	cancel  context.CancelFunc
}

type payLookup struct {
	inbox string // "" for none
	pow   int
	at    time.Time
}

// payOut is a message waiting to go out: the rumor's content, from the
// account's inbox to another's, and a copy to its own (§8.1).
type payOut struct {
	Account string `json:"account"` // the sender, EIP-55
	To      string `json:"to"`      // the recipient's inbox key
	// ToAccount is the recipient's account, whose announcement says the
	// proof-of-work its inbox asks (§11.1): every wrap meets it, answers too
	ToAccount string   `json:"toAccount"`
	Relays    []string `json:"relays,omitempty"`
	Content   string   `json:"content"`
	Exp       int64    `json:"exp"` // the request's expiry: the wrap's NIP-40 is two days past
	PoW       int      `json:"pow"`
	Tries     int      `json:"tries,omitempty"`
	CreatedAt int64    `json:"createdAt"`
}

// SetPayDeps gives the service what it needs from the app.
func (w *Wallet) SetPayDeps(d PayDeps) {
	w.pay.mu.Lock()
	defer w.pay.mu.Unlock()
	w.pay.deps = d
}

func (w *Wallet) payDeps() PayDeps {
	w.pay.mu.Lock()
	defer w.pay.mu.Unlock()
	return w.pay.deps
}

// kickPay has the service look again now: an inbox opened, a message to send.
func (w *Wallet) kickPay() {
	w.pay.mu.Lock()
	k := w.pay.kick
	w.pay.mu.Unlock()
	if k != nil {
		select {
		case k <- struct{}{}:
		default:
		}
	}
}

func (w *Wallet) payChanged(e PayEvent) {
	if f := w.payDeps().Changed; f != nil {
		f(e)
	}
}

// payRelaysForTests are the relays when the app set none up: the tests'
// own. Nil outside tests.
var payRelaysForTests []string

// payRelays are the relays configured, trimmed.
func (w *Wallet) payRelays() []string {
	if w.node == nil || w.node.cfg == nil {
		return payRelaysForTests
	}
	list := w.node.cfg.Get().PayRelays
	if list == nil {
		list = payDefaultRelays
	}
	var out []string
	for _, r := range list {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// runPay runs the service until ctx ends: it keeps what runs in step with
// the wallet, unlocked or not, and the inboxes open.
func (w *Wallet) runPay(ctx context.Context) {
	kick := make(chan struct{}, 1)
	w.pay.mu.Lock()
	w.pay.kick = kick
	w.pay.mu.Unlock()
	defer w.stopPools()
	t := time.NewTicker(payPoll)
	defer t.Stop()
	for {
		w.payPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

// payPass is one look: the pools the open inboxes need, the
// announcements due, the outbox.
func (w *Wallet) payPass(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("The payment requests' service panicked", "err", r)
		}
	}()
	relays := w.payRelays()
	if !w.Unlocked() || len(relays) == 0 || w.payDeps().Dial == nil {
		w.stopPools()
		return
	}
	w.autoOpenInboxes(ctx)
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		if !errors.Is(err, ErrLocked) {
			logging.Warn("Failed to read the payment requests", "err", err)
		}
		return
	}
	chain := w.payChainID()
	want := map[string]*inboxRecord{}
	for k, r := range f.Inboxes {
		if r.Chain != chain {
			continue
		}
		if s, err := payreq.ParseStatement(r.Statement); err == nil {
			// A closed inbox is announced closed, then read no more
			want[k] = r
			if !s.Open {
				want[k] = nil
				w.announceInbox(ctx, k, r, relays, nil)
			}
		}
	}
	list := strings.Join(relays, "\n")
	w.pay.mu.Lock()
	if w.pay.pools == nil {
		w.pay.pools = map[string]*inboxPool{}
	}
	for k, p := range w.pay.pools {
		if want[k] == nil || p.relays != list {
			p.cancel()
			p.pool.Close()
			delete(w.pay.pools, k)
		}
	}
	w.pay.mu.Unlock()
	for k, r := range want {
		if r == nil {
			continue
		}
		w.pay.mu.Lock()
		p := w.pay.pools[k]
		w.pay.mu.Unlock()
		if p == nil {
			if p, err = w.startPool(ctx, r, relays, list); err != nil {
				logging.Warn("Failed to open a payment inbox's relays", "account", r.Account, "err", err)
				continue
			}
		}
		w.announceInbox(ctx, k, r, relays, p)
	}
	w.flushOutbox(ctx)
	w.followOutgoing()
}

// followOutgoing checks the wallet's open requests against the chain on
// each pass, whatever page shows: a payment in a block marks its request
// fulfilled and tells the app (PayRequests), with no one at Payments.
func (w *Wallet) followOutgoing() {
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return
	}
	now := uint64(time.Now().Unix())
	if !slices.ContainsFunc(f.Outgoing, func(r PayRequest) bool {
		return r.Paid == nil && !r.Cancelled && now < r.Exp+payLateSlack
	}) {
		return
	}
	if _, err := w.PayRequests(""); err != nil && !errors.Is(err, ErrLocked) {
		logging.Debug("Failed to follow the payment requests' payments", "err", err)
	}
}

// payAutoRetry is how long an inbox that failed to open on its own waits
// before it's tried again.
const payAutoRetry = 10 * time.Minute

// autoOpenInboxes opens the payment inbox of each account that can have
// one opened without asking (the owner's choice, over the spec's §12.2
// default): a quantum-safe account once activated, and a standard one
// whose public key is out already, as it has sent or signed. Its
// announcement then shows nothing new. A standard account that hasn't
// (its announcement would show its key) and a hardware wallet's (its
// device must confirm) wait for the user (InboxesPending). One the user
// closed stays closed.
func (w *Wallet) autoOpenInboxes(ctx context.Context) {
	info := w.Info()
	if info.Locked {
		return
	}
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return
	}
	chain := w.payChainID()
	for _, acc := range info.Accounts {
		addr := util.HexToAddress(acc.Address)
		if f.Inboxes[inboxKey(chain, addr)] != nil || acc.WatchOnly {
			continue
		}
		if acc.PQ != nil {
			if acc.PQ.State != PQDeployed {
				continue
			}
		} else if acc.Hardware != "" || !w.keyShown(ctx, addr) {
			continue
		}
		w.pay.mu.Lock()
		if w.pay.tried == nil {
			w.pay.tried = map[string]time.Time{}
		}
		last, tried := w.pay.tried[acc.ID]
		if tried && time.Since(last) < payAutoRetry {
			w.pay.mu.Unlock()
			continue
		}
		w.pay.tried[acc.ID] = time.Now()
		w.pay.mu.Unlock()
		err := w.withPasswordQuiet(func(password string) error {
			_, err := w.setInbox(acc.ID, password, true)
			return err
		})
		if err != nil {
			logging.Warn("Failed to open a payment inbox", "account", acc.Address, "err", err)
			continue
		}
		logging.Info("Opened a payment inbox", "account", acc.Address)
	}
}

// keyShown is whether a standard account's public key is out already: it
// signed a message here, or sent a transaction (its nonce). Unknown while
// the node can't say: not yet, then.
func (w *Wallet) keyShown(ctx context.Context, addr util.Address) bool {
	if w.signedHere(addr.Hex()) {
		return true
	}
	ec, _, err := w.readyNode()
	if err != nil {
		return false
	}
	nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	n, err := ec.NonceAt(nctx, addr, nil)
	return err == nil && n > 0
}

// InboxesPending are the accounts whose inbox waits for the user to open
// it, which autoOpenInboxes leaves: a standard account whose key isn't
// out yet (Exposes), a hardware wallet's (its device confirms). Payments
// offers them, once, to open.
func (w *Wallet) InboxesPending() ([]InboxView, error) {
	info := w.Info()
	if info.Locked {
		return nil, ErrLocked
	}
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return nil, err
	}
	chain := w.payChainID()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out := []InboxView{}
	for _, acc := range info.Accounts {
		addr := util.HexToAddress(acc.Address)
		if acc.WatchOnly || acc.PQ != nil || f.Inboxes[inboxKey(chain, addr)] != nil {
			continue
		}
		v := InboxView{Account: acc.Address, Kind: InboxKindKeystore, State: "none", PoW: w.payPoW()}
		if acc.Hardware != "" {
			v.Kind = InboxKindHardware
			v.Exposes = !w.keyShown(ctx, addr)
		} else {
			if w.keyShown(ctx, addr) {
				continue // opens on its own
			}
			v.Exposes = true
		}
		out = append(out, v)
	}
	return out, nil
}

// startPool connects an account's inbox to the relays and reads what is
// wrapped to it, from as far back as a request can still be open (§8.2).
func (w *Wallet) startPool(ctx context.Context, r *inboxRecord, relays []string, list string) (*inboxPool, error) {
	b, err := hex.DecodeString(r.Key)
	if err != nil {
		return nil, err
	}
	key, _ := btcec.PrivKeyFromBytes(b)
	pool, err := payreq.NewPool(payreq.PoolConfig{Relays: relays, Dial: w.payDeps().Dial(r.Account)})
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithCancel(ctx)
	p := &inboxPool{account: util.HexToAddress(r.Account), key: key, pool: pool, relays: list, cancel: cancel}
	pool.Subscribe(payreq.Filter{
		Kinds: []int{payreq.KindGiftWrap},
		P:     []string{payreq.PublicKeyHex(key)},
		Since: time.Now().Add(-payWindow).Unix(),
	})
	go func() {
		for {
			select {
			case <-pctx.Done():
				return
			case e, ok := <-pool.Events():
				if !ok {
					return
				}
				w.receive(pctx, p, e)
			}
		}
	}()
	w.pay.mu.Lock()
	w.pay.pools[inboxKey(r.Chain, p.account)] = p
	w.pay.mu.Unlock()
	return p, nil
}

func (w *Wallet) stopPools() {
	w.pay.mu.Lock()
	defer w.pay.mu.Unlock()
	for k, p := range w.pay.pools {
		p.cancel()
		p.pool.Close()
		delete(w.pay.pools, k)
	}
}

// announceInbox publishes an inbox's statement where it's due: never yet, a
// month since, or after a change of relays (§6.5). A closed one goes
// out once, over a connection made for it.
func (w *Wallet) announceInbox(ctx context.Context, key string, r *inboxRecord, relays []string, p *inboxPool) {
	if r.Published != 0 && time.Since(time.Unix(r.Published, 0)) < payRepublish {
		return
	}
	s, err := payreq.ParseStatement(r.Statement)
	if err != nil {
		return
	}
	var proof payreq.Proof
	if err := json.Unmarshal(r.Proof, &proof); err != nil {
		return
	}
	b, err := hex.DecodeString(r.Key)
	if err != nil {
		return
	}
	k, _ := btcec.PrivKeyFromBytes(b)
	e, err := payreq.NewAnnouncement(k, s, &proof, r.PoW, time.Now().Unix())
	if err != nil {
		logging.Warn("Failed to make a payment inbox's announcement", "err", err)
		return
	}
	pool := (*payreq.Pool)(nil)
	if p != nil {
		pool = p.pool
	} else {
		if pool, err = payreq.NewPool(payreq.PoolConfig{Relays: relays, Dial: w.payDeps().Dial(r.Account)}); err != nil {
			return
		}
		defer pool.Close()
	}
	pctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := pool.Publish(pctx, e); err != nil {
		logging.Debug("Failed to announce a payment inbox", "account", r.Account, "err", err)
		return
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return
	}
	if cur := f.Inboxes[key]; cur != nil && cur.Statement == r.Statement {
		cur.Published = time.Now().Unix()
		if err := w.savePayRequests(f); err != nil {
			logging.Warn("Failed to note a payment inbox's announcement", "err", err)
		}
	}
}

// payNodeState reads quantum-safe accounts from the node, for their
// announcements' proofs (§6.2).
type payNodeState struct{ w *Wallet }

func (s payNodeState) Code(ctx context.Context, account util.Address) ([]byte, error) {
	ec, _, err := s.w.readyNode()
	if err != nil {
		return nil, err
	}
	return ec.CodeAt(ctx, account, nil)
}

func (s payNodeState) Signer(ctx context.Context, account util.Address) (*pq.Signer, error) {
	ec, _, err := s.w.readyNode()
	if err != nil {
		return nil, err
	}
	data, err := pq.AccountABI.Pack("signer")
	if err != nil {
		return nil, err
	}
	ret, err := ec.CallContract(ctx, parallax.CallMsg{To: &account, Data: data}, nil)
	if err != nil {
		return nil, err
	}
	return pq.UnpackSigner(ret)
}

// lookupInbox is an address's inbox as announced (§6.4): its key and the
// proof-of-work it asks, "" for none. It's looked up from the account
// own's on circuits apart from its inbox's, and kept a while.
func (w *Wallet) lookupInbox(ctx context.Context, own string, address util.Address) (string, int, error) {
	chain := w.payChainID()
	ck := inboxKey(chain, address)
	w.pay.mu.Lock()
	if l, ok := w.pay.lookups[ck]; ok && time.Since(l.at) < payLookupTTL {
		w.pay.mu.Unlock()
		return l.inbox, l.pow, nil
	}
	w.pay.mu.Unlock()
	relays := w.payRelays()
	dial := w.payDeps().LookupDial
	if len(relays) == 0 || dial == nil {
		return "", 0, ErrPayNoRelays
	}
	pool, err := payreq.NewPool(payreq.PoolConfig{Relays: relays, Dial: dial(own)})
	if err != nil {
		return "", 0, err
	}
	defer pool.Close()
	qctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	events, err := pool.Query(qctx, payreq.Filter{Kinds: []int{payreq.KindAnnouncement}, D: []string{payreq.AnnouncementTag(chain, address)}})
	if err != nil && len(events) == 0 {
		return "", 0, err
	}
	list, _ := w.pqDeployments()
	checker := &payreq.Checker{State: payNodeState{w}}
	if list != nil {
		checker.Deployments = list.Entries
	}
	a, err := checker.Lookup(ctx, chain, address, events)
	if err != nil {
		return "", 0, err
	}
	l := payLookup{at: time.Now()}
	if a != nil {
		l.inbox, l.pow = a.Statement.Inbox, a.PoW
	}
	w.pay.mu.Lock()
	if w.pay.lookups == nil {
		w.pay.lookups = map[string]payLookup{}
	}
	w.pay.lookups[ck] = l
	w.pay.mu.Unlock()
	return l.inbox, l.pow, nil
}

// receive handles what reached an account's inbox: proof-of-work first,
// unread below it (§11.1), then unwrapped and checked (§7.3).
func (w *Wallet) receive(ctx context.Context, p *inboxPool, wrap payreq.Event) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Reading a payment request panicked", "err", r)
		}
	}()
	if err := payreq.CheckPoW(&wrap, w.payPoW()); err != nil {
		return
	}
	rumor, _, err := payreq.Unwrap(wrap, p.key)
	if err != nil || rumor.Kind != payreq.KindRumor {
		return
	}
	m, err := payreq.ParseMessage(rumor.Content)
	if err != nil || m.Chain != w.payChainID() {
		return
	}
	// A copy of the wallet's own (§8.1): another install's, not read here yet
	if rumor.PubKey == payreq.PublicKeyHex(p.key) {
		return
	}
	switch m.Type {
	case payreq.MsgRequest:
		w.receiveRequest(ctx, p, rumor.PubKey, m)
	case payreq.MsgCancel:
		w.answerIncoming(rumor.PubKey, m.ID, func(r *IncomingRequest) bool {
			if r.State != PayInNew {
				return false
			}
			r.State = PayInCancelled
			return true
		}, PayEvent{Kind: "cancelled", ID: m.ID, Account: p.account.Hex()})
	case payreq.MsgDecline, payreq.MsgPaid:
		w.answerOutgoing(rumor.PubKey, m, p.account)
	}
}

// receiveRequest keeps a request to the account if it is what it says
// (§7.3) and the inbox's rules let it in (§11.2).
func (w *Wallet) receiveRequest(ctx context.Context, p *inboxPool, sender string, m *payreq.Message) {
	now := uint64(time.Now().Unix())
	if m.Payer != p.account.Hex() || now >= m.Exp || m.Created > now+600 {
		return
	}
	to := util.HexToAddress(m.To)
	deps := w.payDeps()
	contact := deps.IsContact != nil && deps.IsContact(to.Hex())
	if !contact && w.node != nil && w.node.cfg != nil && w.node.cfg.Get().PayOnlyContacts {
		return
	}
	// From the inbox the account it asks to be paid to announced: the
	// only thing that makes it that account's request (§7.3 rule 2)
	inbox, _, err := w.lookupInbox(ctx, p.account.Hex(), to)
	if err != nil || inbox != sender {
		if err != nil {
			logging.Debug("Couldn't check a payment request's sender", "err", err)
		}
		return
	}
	in := IncomingRequest{
		ID: m.ID, Chain: m.Chain, To: to.Hex(), Payer: p.account.Hex(), AmountWei: m.AmountWei,
		Created: m.Created, Exp: m.Exp, Memo: payreq.SafeMemo(m.Memo), Relays: m.Relays,
		Sender: sender, Received: time.Now().Unix(), State: PayInNew,
	}
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	if err != nil {
		w.pendMu.Unlock()
		return
	}
	open := 0
	for _, r := range f.Incoming {
		// Seen from this sender already (§7.3 rule 4)
		if r.ID == m.ID && r.Sender == sender {
			w.pendMu.Unlock()
			return
		}
		if r.To == in.To && r.Payer == in.Payer && r.State == PayInNew && now < r.Exp {
			open++
		}
	}
	if open >= maxOpenPerSender || slices.Contains(f.Muted[in.Payer], in.To) {
		w.pendMu.Unlock()
		return
	}
	f.Incoming = append(f.Incoming, in)
	// Past the most kept, the oldest go, strangers' first (§11.2)
	for len(f.Incoming) > maxIncoming {
		drop := 0
		for i, r := range f.Incoming {
			if deps.IsContact == nil || !deps.IsContact(r.To) {
				drop = i
				break
			}
		}
		f.Incoming = append(f.Incoming[:drop], f.Incoming[drop+1:]...)
	}
	err = w.savePayRequests(f)
	w.pendMu.Unlock()
	if err != nil {
		logging.Warn("Failed to keep a payment request", "err", err)
		return
	}
	logging.Info("Received a payment request", "account", p.account, "from", to)
	w.payChanged(PayEvent{Kind: "request", ID: m.ID, Account: p.account.Hex(), Contact: contact})
}

// answerIncoming changes the request id from sender, if fn says so.
func (w *Wallet) answerIncoming(sender, id string, fn func(r *IncomingRequest) bool, e PayEvent) {
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	changed := false
	if err == nil {
		for i := range f.Incoming {
			if f.Incoming[i].ID == id && f.Incoming[i].Sender == sender {
				changed = fn(&f.Incoming[i])
				break
			}
		}
		if changed {
			err = w.savePayRequests(f)
		}
	}
	w.pendMu.Unlock()
	if changed && err == nil {
		w.payChanged(e)
	}
}

// answerOutgoing takes a payer's answer to a request the wallet sent it:
// only from the inbox it was sent to (§7.3). A paid message is a claim:
// the chain decides (§9.2).
func (w *Wallet) answerOutgoing(sender string, m *payreq.Message, account util.Address) {
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	changed := false
	if err == nil {
		for i := range f.Outgoing {
			r := &f.Outgoing[i]
			if r.ID != m.ID || r.PayerInbox != sender || r.Paid != nil || r.Cancelled {
				continue
			}
			switch m.Type {
			case payreq.MsgDecline:
				r.Declined, changed = true, true
			case payreq.MsgPaid:
				r.Claimed, changed = &PayClaim{Tx: m.Tx, From: m.From}, true
			}
			break
		}
		if changed {
			err = w.savePayRequests(f)
		}
	}
	w.pendMu.Unlock()
	if changed && err == nil {
		kind := "declined"
		if m.Type == payreq.MsgPaid {
			kind = "paid"
		}
		w.payChanged(PayEvent{Kind: kind, ID: m.ID, Account: account.Hex()})
	}
}

// queueMessage puts a message in the outbox, from account's inbox to the
// inbox to (and on relays, besides the wallet's own), and has the service
// send it now.
func (w *Wallet) queueMessage(f *payRequestsFile, account util.Address, to string, toAccount util.Address, relays []string, m *payreq.Message, exp int64, pow int) error {
	content, err := m.Content()
	if err != nil {
		return err
	}
	if len(f.Outbox) >= maxOutbox {
		f.Outbox = f.Outbox[1:]
	}
	f.Outbox = append(f.Outbox, payOut{
		Account: account.Hex(), To: to, ToAccount: toAccount.Hex(), Relays: relays, Content: content,
		Exp: exp, PoW: pow, CreatedAt: time.Now().Unix(),
	})
	return nil
}

// flushOutbox sends what waits: each wrapped (and its proof of work
// mined) for its recipient, and a copy for the sender's own inbox (§8.1),
// published to the recipient's relays and the wallet's (§8.2). What the
// relays didn't take is tried again on the next pass, until it expires.
func (w *Wallet) flushOutbox(ctx context.Context) {
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil || len(f.Outbox) == 0 {
		return
	}
	chain := w.payChainID()
	var sent []payOut
	for _, o := range f.Outbox {
		if time.Now().Unix() >= o.Exp {
			sent = append(sent, o) // too late to matter: dropped
			continue
		}
		if err := w.sendOne(ctx, chain, o); err != nil {
			logging.Debug("Failed to send a payment request message", "err", err)
			continue
		}
		sent = append(sent, o)
	}
	if len(sent) == 0 {
		return
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	if f, err = w.loadPayRequests(); err != nil {
		return
	}
	keep := f.Outbox[:0]
	for _, o := range f.Outbox {
		if !slices.ContainsFunc(sent, func(s payOut) bool { return s.CreatedAt == o.CreatedAt && s.Content == o.Content && s.To == o.To }) {
			keep = append(keep, o)
		}
	}
	f.Outbox = keep
	if err := w.savePayRequests(f); err != nil {
		logging.Warn("Failed to update the payment requests' outbox", "err", err)
	}
}

func (w *Wallet) sendOne(ctx context.Context, chain uint64, o payOut) error {
	account := util.HexToAddress(o.Account)
	key, _, err := w.inboxFor(chain, account)
	if err != nil {
		return err
	}
	if key == nil {
		return ErrInboxNone
	}
	toKey, err := payreq.ParsePublicKey(o.To)
	if err != nil {
		return err
	}
	// At least what the recipient's inbox asks now (§11.1)
	pow := o.PoW
	if o.ToAccount != "" {
		inbox, asked, err := w.lookupInbox(ctx, o.Account, util.HexToAddress(o.ToAccount))
		if err != nil {
			return err
		}
		if inbox != o.To {
			// Closed or replaced since: nothing there reads it any more
			logging.Info("A payment request message's recipient inbox changed: dropped", "to", o.ToAccount)
			return nil
		}
		pow = max(pow, asked)
	}
	rumor := payreq.NewRumor(payreq.PublicKeyHex(key), time.Now().Unix(), nil, o.Content)
	mctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	wrap, err := payreq.Wrap(mctx, rumor, key, toKey, o.Exp+172800, pow, nil)
	if err != nil {
		return err
	}
	self, err := payreq.Wrap(mctx, rumor, key, key.PubKey(), o.Exp+172800, 0, nil)
	if err != nil {
		return err
	}
	relays := append([]string{}, o.Relays...)
	for _, r := range w.payRelays() {
		if !slices.Contains(relays, r) {
			relays = append(relays, r)
		}
	}
	pool, err := payreq.NewPool(payreq.PoolConfig{Relays: relays, Dial: w.payDeps().Dial(o.Account)})
	if err != nil {
		return err
	}
	defer pool.Close()
	pctx, pcancel := context.WithTimeout(ctx, time.Minute)
	defer pcancel()
	if _, err := pool.Publish(pctx, wrap); err != nil {
		return err
	}
	// The copy is best effort: another install's view, not the message
	if _, err := pool.Publish(pctx, self); err != nil {
		logging.Debug("Failed to keep a copy of a payment request message", "err", err)
	}
	return nil
}
