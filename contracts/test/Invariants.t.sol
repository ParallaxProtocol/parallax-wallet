// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {Recorder, Reverter} from "./utils/Mocks.sol";

/// Drives one account with random valid, invalid and starved intents, and
/// plain deposits, keeping a ledger of what may leave it.
contract Handler is Base {
    PQAccount public acct;
    Recorder public rec;
    Reverter public bad;
    address public relayer = address(0xBEEF00);

    uint256 public accepted; // intents that used a nonce
    uint256 public deposited; // everything sent in
    uint256 public outSigned; // value moved by successful signed batches
    uint256 public paidOut; // payouts
    bool public payoutOverCap;
    bool public nonceWentBack;
    uint256 internal lastNonce;

    constructor(PQAccount a, bytes memory key, uint256 ek, address ea) {
        acct = a;
        mockKey = key;
        ecdsaKey = ek;
        ecdsaAddr = ea;
        rec = new Recorder();
        bad = new Reverter();
    }

    function deposit(uint96 v) external {
        uint256 amount = bound(v, 0, 5 ether);
        vm.deal(address(this), amount);
        (bool ok,) = address(acct).call{value: amount}("");
        require(ok);
        deposited += amount;
    }

    function validIntent(uint96 value, uint64 maxRefund, uint32 fee, bool fail, bool toRelayer, uint32 price)
        external
    {
        uint256 n = acct.nonce();
        PQAccount.Call[] memory c = new PQAccount.Call[](fail ? 2 : 1);
        uint256 v = bound(value, 0, address(acct).balance);
        c[0] = PQAccount.Call(address(rec), v, "");
        if (fail) c[1] = PQAccount.Call(address(bad), 0, abi.encodeCall(Reverter.fail, (32)));
        Intent memory it = intent(c, n);
        it.maxRefund = bound(maxRefund, 0, 0.05 ether);
        it.relayerFee = bound(fee, 0, 0.001 ether);
        it.refundReceiver = toRelayer ? relayer : address(0);
        vm.txGasPrice(bound(price, 0, 5 gwei));
        (bytes memory p, bytes memory e) = signMock(acct, it);
        uint256 before = address(acct).balance;
        try acct.execute{gas: 3_000_000}(
            it.calls,
            it.nonce,
            it.deadline,
            it.callsGas,
            it.baseGas,
            it.maxGasPrice,
            it.maxRefund,
            it.relayerFee,
            it.refundReceiver,
            p,
            e
        ) returns (bool success, uint256 payout) {
            accepted++;
            paidOut += payout;
            if (payout > it.maxRefund + it.relayerFee) payoutOverCap = true;
            if (success) outSigned += v;
            assert(before - address(acct).balance == payout + (success ? v : 0));
        } catch {}
        _checkNonce();
    }

    function forgedIntent(uint96 value, uint8 how) external {
        uint256 n = acct.nonce();
        Intent memory it = intent(oneCall(address(this), bound(value, 0, address(acct).balance), ""), n);
        (bytes memory p, bytes memory e) = signMock(acct, it);
        uint256 h = how % 4;
        if (h == 0) p = mockSign(mockKey, keccak256("other"));
        if (h == 1) e = ecdsaSign(0xBAD, digestOf(address(acct), it));
        if (h == 2) it.calls[0].value += 1; // tampered after signing
        if (h == 3) it.nonce = n + 1;
        try acct.execute(
            it.calls,
            it.nonce,
            it.deadline,
            it.callsGas,
            it.baseGas,
            it.maxGasPrice,
            it.maxRefund,
            it.relayerFee,
            it.refundReceiver,
            p,
            e
        ) {
            accepted++; // must never happen; the invariant catches it
        } catch {}
        _checkNonce();
    }

    function starved(uint32 g) external {
        Intent memory it = intent(oneCall(address(rec), 1, ""), acct.nonce());
        it.callsGas = 1_000_000;
        (bytes memory p, bytes memory e) = signMock(acct, it);
        (bool ok, bytes memory ret) = address(acct).call{gas: bound(g, 21_000, 3_000_000)}(executeData(it, p, e));
        if (ok) {
            (bool success, uint256 payout) = abi.decode(ret, (bool, uint256));
            // Given enough gas to pass the check, the batch must have run.
            assert(success);
            accepted++;
            outSigned += 1;
            paidOut += payout;
        }
        _checkNonce();
    }

    function directBatch(uint96 v) external {
        try acct.executeBatch(oneCall(address(this), bound(v, 0, 1 ether), ""), 0) {
            accepted += 1000; // must never happen
        } catch {}
    }

    function _checkNonce() internal {
        uint256 n = acct.nonce();
        if (n < lastNonce) nonceWentBack = true;
        lastNonce = n;
    }

    receive() external payable {}
}

contract InvariantsTest is Base {
    Handler h;
    PQAccount acct;
    uint256 initial = 20 ether;

    function setUp() public override {
        super.setUp();
        acct = newMockAccount(initial);
        h = new Handler(acct, mockKey, ecdsaKey, ecdsaAddr);
        targetContract(address(h));
        bytes4[] memory sel = new bytes4[](5);
        sel[0] = Handler.deposit.selector;
        sel[1] = Handler.validIntent.selector;
        sel[2] = Handler.forgedIntent.selector;
        sel[3] = Handler.starved.selector;
        sel[4] = Handler.directBatch.selector;
        targetSelector(FuzzSelector(address(h), sel));
        // Transactions come from plain accounts: never the account itself,
        // which would get origin-paid payouts back.
        targetSender(makeAddr("submitter a"));
        targetSender(makeAddr("submitter b"));
        targetSender(h.relayer());
    }

    /// The nonce counts exactly the accepted intents, and never goes back.
    function invariant_NonceCountsAcceptedIntents() public view {
        assertEq(acct.nonce(), h.accepted());
        assertFalse(h.nonceWentBack());
    }

    /// Nothing leaves except what valid signatures moved and the payouts.
    function invariant_NoUnsignedOutflow() public view {
        assertEq(address(acct).balance, initial + h.deposited() - h.outSigned() - h.paidOut());
    }

    function invariant_PayoutWithinCaps() public view {
        assertFalse(h.payoutOverCap());
    }

    function invariant_LockReleased() public view {
        assertEq(uint256(vm.load(address(acct), bytes32(uint256(4)))), 1);
    }
}
