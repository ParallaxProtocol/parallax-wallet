// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {Vm} from "forge-std/Vm.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {
    MockVerifier,
    BadVerifier,
    NoKeyCheck,
    OddKeyCheck,
    Recorder,
    Reverter,
    GasBurner,
    StipendSender,
    Reenterer,
    FalseToken
} from "./utils/Mocks.sol";

/// execute, rotate and the rest of PQAccount with a fast mock verifier
/// (docs/virtual-sphincsplus-spec.md §7, §25 item 2). PQAccountReal.t.sol repeats the key
/// paths with the real SLH-DSA verifier and real signatures.
contract PQAccountTest is Base {
    PQAccount acct;
    Recorder rec;
    address relayer = makeAddr("relayer");

    event Executed(uint256 indexed nonce, bytes32 digest, bool success, bytes failure);
    event Refunded(address indexed to, uint256 amount, bool ok);
    event Received(address indexed from, uint256 value);

    function setUp() public override {
        super.setUp();
        acct = newMockAccount(10 ether);
        rec = new Recorder();
        vm.deal(relayer, 1 ether);
    }

    // ---- Construction and storage ----

    function test_StorageLayout() public view {
        assertEq(address(uint160(uint256(vm.load(address(acct), bytes32(uint256(0)))))), address(mock), "slot 0");
        // slot 1: a 32-byte `bytes` keeps its length * 2 + 1 there, the data at keccak(1)
        assertEq(uint256(vm.load(address(acct), bytes32(uint256(1)))), 32 * 2 + 1, "slot 1 length");
        assertEq(vm.load(address(acct), keccak256(abi.encode(uint256(1)))), bytes32(mockKey), "slot 1 data");
        assertEq(address(uint160(uint256(vm.load(address(acct), bytes32(uint256(2)))))), ecdsaAddr, "slot 2");
        assertEq(uint256(vm.load(address(acct), bytes32(uint256(3)))), 0, "slot 3 nonce");
        assertEq(uint256(vm.load(address(acct), bytes32(uint256(4)))), 1, "slot 4 lock initialised");
        assertEq(uint256(vm.load(address(acct), bytes32(uint256(5)))), 0, "slot 5 generation");
    }

    function test_ExecuteOnFreshAccount() public {
        (bool ok,) = runMock(acct, intent(oneCall(address(rec), 1 ether, ""), 0));
        assertTrue(ok);
        assertEq(address(rec).balance, 1 ether);
        assertEq(acct.nonce(), 1);
    }

    function test_ConstructorChecks() public {
        vm.expectRevert(PQAccount.BadVerifier.selector);
        new PQAccount(address(0xdead), mockKey, ecdsaAddr, 0);
        address noCheck = address(new NoKeyCheck());
        vm.expectRevert(PQAccount.BadVerifier.selector);
        new PQAccount(noCheck, mockKey, ecdsaAddr, 0);
        address odd = address(new OddKeyCheck());
        vm.expectRevert(PQAccount.BadVerifier.selector);
        new PQAccount(odd, mockKey, ecdsaAddr, 0);
        vm.expectRevert(PQAccount.BadKey.selector);
        new PQAccount(address(mock), abi.encodePacked(bytes31(0)), ecdsaAddr, 0);
        vm.expectRevert(PQAccount.BadKey.selector);
        new PQAccount(address(mock), new bytes(288), ecdsaAddr, 0);
        vm.expectRevert(PQAccount.BadKey.selector);
        new PQAccount(address(mock), mockKey, address(0), 0);
    }

    function test_Views() public view {
        (address v, bytes memory k, address s, uint256 g) = acct.signer();
        assertEq(v, address(mock));
        assertEq(k, mockKey);
        assertEq(s, ecdsaAddr);
        assertEq(g, 0);
        assertEq(acct.domainSeparator(), domainSeparator(address(acct)));
        (bytes1 f, string memory n, string memory ver, uint256 cid, address vc, bytes32 salt, uint256[] memory ext) =
            acct.eip712Domain();
        assertEq(f, bytes1(0x0f));
        assertEq(n, "Parallax PQ Account");
        assertEq(ver, "1");
        assertEq(cid, block.chainid);
        assertEq(vc, address(acct));
        assertEq(salt, bytes32(0));
        assertEq(ext.length, 0);
    }

    function test_DomainFollowsChainId() public {
        bytes32 before = acct.domainSeparator();
        vm.chainId(2111);
        assertTrue(acct.domainSeparator() != before);
        assertEq(acct.domainSeparator(), domainSeparator(address(acct)));
        // An intent signed for one chain fails on another.
        vm.chainId(2110);
        Intent memory it = intent(emptyCalls(), 0);
        (bytes memory p, bytes memory e) = signMock(acct, it);
        vm.chainId(2111);
        vm.expectRevert(PQAccount.BadEcdsaSig.selector);
        callExecute(acct, it, p, e);
    }

    function test_Interfaces() public view {
        assertTrue(acct.supportsInterface(0x01ffc9a7));
        assertTrue(acct.supportsInterface(0x150b7a02));
        assertTrue(acct.supportsInterface(0x4e2312e0));
        assertFalse(acct.supportsInterface(0x1626ba7e), "ERC-1271");
        assertFalse(acct.supportsInterface(0xffffffff));
        assertEq(acct.isValidSignature(bytes32(0), ""), bytes4(0xffffffff));
        assertEq(acct.onERC721Received(address(0), address(0), 0, ""), bytes4(0x150b7a02));
        assertEq(acct.onERC1155Received(address(0), address(0), 0, 0, ""), bytes4(0xf23a6e61));
        assertEq(
            acct.onERC1155BatchReceived(address(0), address(0), new uint256[](0), new uint256[](0), ""),
            bytes4(0xbc197c81)
        );
    }

    // ---- Receiving ----

    function test_ReceiveEmits() public {
        vm.expectEmit(address(acct));
        emit Received(address(this), 1 wei);
        (bool ok,) = address(acct).call{value: 1}("");
        assertTrue(ok);
    }

    function test_ReceiveFitsTransferStipendCold() public {
        StipendSender s = new StipendSender();
        // A fresh account the transaction hasn't touched: cold.
        PQAccount fresh = PQAccount(payable(factory.deploy(address(mock), mockKey, makeAddr("other signer"), 7)));
        vm.cool(address(fresh));
        s.send{value: 1 ether}(payable(address(fresh)));
        assertEq(address(fresh).balance, 1 ether);
    }

    function test_UnknownCallReverts() public {
        (bool ok,) = address(acct).call(abi.encodeWithSignature("nope()"));
        assertFalse(ok);
    }

    // ---- Freshness and bounds (step 3) ----

    function test_BadNonce() public {
        Intent memory it = intent(emptyCalls(), 1);
        (bytes memory p, bytes memory e) = signMock(acct, it);
        vm.expectRevert(PQAccount.BadNonce.selector);
        callExecute(acct, it, p, e);
    }

    function test_Replay() public {
        Intent memory it = intent(oneCall(address(rec), 1, ""), 0);
        (bytes memory p, bytes memory e) = signMock(acct, it);
        callExecute(acct, it, p, e);
        vm.expectRevert(PQAccount.BadNonce.selector);
        callExecute(acct, it, p, e);
    }

    function test_Expired() public {
        Intent memory it = intent(emptyCalls(), 0);
        it.deadline = block.timestamp;
        (bytes memory p, bytes memory e) = signMock(acct, it);
        callExecute(acct, it, p, e); // at the deadline: still valid
        it = intent(emptyCalls(), 1);
        it.deadline = block.timestamp - 1;
        (p, e) = signMock(acct, it);
        vm.expectRevert(PQAccount.Expired.selector);
        callExecute(acct, it, p, e);
    }

    function test_BoundsAtLimitAccepted() public {
        Intent memory it = intent(emptyCalls(), 0);
        it.baseGas = 2 ** 32;
        it.maxGasPrice = 2 ** 64;
        it.maxRefund = 1 ether;
        it.relayerFee = 0;
        (bool ok,) = runMock(acct, it);
        assertTrue(ok);
    }

    function test_BadParams() public {
        uint256 v = 2 ** 32 + 1;
        Intent[6] memory bad;
        for (uint256 i; i < 6; ++i) {
            bad[i] = intent(oneCall(address(rec), 0, ""), 0);
        }
        bad[0].callsGas = v;
        bad[1].baseGas = v;
        bad[2].maxGasPrice = 0;
        bad[3].maxGasPrice = 2 ** 64 + 1;
        bad[4].maxRefund = 2 ** 128 + 1;
        bad[5].relayerFee = 2 ** 128 + 1;
        vm.deal(address(acct), type(uint256).max / 2);
        for (uint256 i; i < 6; ++i) {
            (bytes memory p, bytes memory e) = signMock(acct, bad[i]);
            vm.expectRevert(PQAccount.BadParams.selector);
            callExecute(acct, bad[i], p, e);
        }
    }

    function test_CannotPay() public {
        Intent memory it = intent(emptyCalls(), 0);
        it.maxRefund = 10 ether;
        it.relayerFee = 1;
        (bytes memory p, bytes memory e) = signMock(acct, it);
        vm.expectRevert(PQAccount.CannotPay.selector);
        callExecute(acct, it, p, e);
        // Checked before verification: even garbage signatures get CannotPay.
        vm.expectRevert(PQAccount.CannotPay.selector);
        callExecute(acct, it, "", "");
    }

    // ---- Signatures (steps 6, 7) ----

    function test_EcdsaChecks() public {
        Intent memory it = intent(emptyCalls(), 0);
        bytes32 d = digestOf(address(acct), it);
        bytes memory p = mockSign(mockKey, d);
        bytes memory good = ecdsaSign(ecdsaKey, d);

        bytes[] memory bads = new bytes[](8);
        bads[0] = "";
        bads[1] = bytes.concat(good, hex"00"); // 66 bytes
        bads[2] = ecdsaSign(0xB0B, d); // wrong signer
        bads[3] = _highS(good); // high s twin: same signer, refused
        bads[4] = _setV(good, 29);
        bads[5] = _setV(good, 0);
        bads[6] = new bytes(65); // recovers to zero
        bads[7] = ecdsaSign(ecdsaKey, keccak256("other")); // other digest
        for (uint256 i; i < bads.length; ++i) {
            vm.expectRevert(PQAccount.BadEcdsaSig.selector);
            callExecute(acct, it, p, bads[i]);
        }
        (bool ok,) = callExecute(acct, it, p, good);
        assertTrue(ok);
    }

    function test_PqChecks() public {
        Intent memory it = intent(emptyCalls(), 0);
        bytes32 d = digestOf(address(acct), it);
        bytes memory e = ecdsaSign(ecdsaKey, d);
        vm.expectRevert(PQAccount.BadPqSig.selector);
        callExecute(acct, it, mockSign(mockKey, keccak256("x")), e);
        vm.expectRevert(PQAccount.BadPqSig.selector);
        callExecute(acct, it, "", e);
    }

    function test_EcdsaCheckedFirst() public {
        Intent memory it = intent(emptyCalls(), 0);
        vm.expectRevert(PQAccount.BadEcdsaSig.selector);
        callExecute(acct, it, "", "");
    }

    function test_MisbehavingVerifiers() public {
        BadVerifier.Mode[6] memory modes = [
            BadVerifier.Mode.Revert,
            BadVerifier.Mode.BurnGas,
            BadVerifier.Mode.ReturnShort,
            BadVerifier.Mode.ReturnLong,
            BadVerifier.Mode.WrongWord,
            BadVerifier.Mode.RightAligned
        ];
        for (uint256 i; i < modes.length; ++i) {
            BadVerifier v = new BadVerifier(modes[i], 32);
            PQAccount a = PQAccount(payable(factory.deployAndFund{value: 1 ether}(address(v), mockKey, ecdsaAddr, i)));
            Intent memory it = intent(emptyCalls(), 0);
            (bytes memory p, bytes memory e) = signMock(a, it);
            (bool ok, bytes memory ret) = address(a).call{gas: 5_000_000}(executeData(it, p, e));
            assertFalse(ok);
            assertEq(bytes4(ret), PQAccount.BadPqSig.selector);
            assertEq(a.nonce(), 0);
        }
    }

    // ---- Batches (step 9) ----

    function test_CancelIsEmptyBatch() public {
        Intent memory it = intent(emptyCalls(), 0);
        bytes32 d = digestOf(address(acct), it);
        vm.expectEmit(address(acct));
        emit Executed(0, d, true, "");
        (bool ok, uint256 payout) = runMock(acct, it);
        assertTrue(ok);
        assertGt(payout, 0);
        assertEq(acct.nonce(), 1);
    }

    function test_BatchRunsInOrder() public {
        PQAccount.Call[] memory c = new PQAccount.Call[](3);
        c[0] = PQAccount.Call(address(rec), 1, abi.encodeCall(Recorder.hit, ("a")));
        c[1] = PQAccount.Call(address(rec), 2, abi.encodeCall(Recorder.hit, ("b")));
        c[2] = PQAccount.Call(makeAddr("eoa"), 3, "");
        Intent memory it = intent(c, 0);
        it.callsGas = 300_000;
        (bool ok,) = runMock(acct, it);
        assertTrue(ok);
        assertEq(rec.calls(), 2);
        assertEq(rec.lastData(), bytes("b"));
        assertEq(address(rec).balance, 3);
        assertEq(makeAddr("eoa").balance, 3);
    }

    function test_FailedBatchUndoneNonceUsedPayoutMade() public {
        Reverter r = new Reverter();
        PQAccount.Call[] memory c = new PQAccount.Call[](2);
        c[0] = PQAccount.Call(address(rec), 1 ether, abi.encodeCall(Recorder.hit, ("x")));
        c[1] = PQAccount.Call(address(r), 0, abi.encodeCall(Reverter.fail, (4)));
        Intent memory it = intent(c, 0);
        it.refundReceiver = relayer;
        uint256 before = relayer.balance;
        bytes memory reason = abi.encodePacked(bytes32(uint256(0xdeadbeef)));
        assembly {
            mstore(reason, 4)
        }
        bytes memory failure = abi.encodeWithSelector(PQAccount.CallFailed.selector, 1, reason);
        vm.expectEmit(address(acct));
        emit Executed(0, digestOf(address(acct), it), false, failure);
        (bool ok, uint256 payout) = runMock(acct, it);
        assertFalse(ok);
        assertEq(rec.calls(), 0, "first call undone");
        assertEq(address(rec).balance, 0);
        assertEq(acct.nonce(), 1, "nonce used");
        assertEq(relayer.balance - before, payout, "payout made");
    }

    function test_HugeRevertBounded() public {
        Reverter r = new Reverter();
        Intent memory it = intent(oneCall(address(r), 0, abi.encodeCall(Reverter.fail, (100_000))), 0);
        it.callsGas = 2_000_000;
        vm.recordLogs();
        (bool ok,) = runMock(acct, it);
        assertFalse(ok);
        bytes memory failure = _executedFailure();
        assertLe(failure.length, 256);
        // CallFailed(index, reason) with at most 128 bytes of reason
        (uint256 idx, bytes memory reason) = abi.decode(_slice(failure, 4), (uint256, bytes));
        assertEq(idx, 0);
        assertEq(reason.length, 128);
    }

    function test_ReserveSpent() public {
        // Tries to send everything, leaving less than the payout reserve.
        Intent memory it = intent(oneCall(address(rec), 10 ether - 0.005 ether, ""), 0);
        it.refundReceiver = relayer;
        uint256 before = relayer.balance;
        vm.recordLogs();
        (bool ok, uint256 payout) = runMock(acct, it);
        assertFalse(ok);
        assertEq(bytes4(_executedFailure()), PQAccount.ReserveSpent.selector);
        assertEq(address(rec).balance, 0);
        assertEq(relayer.balance - before, payout);
    }

    function test_SendMaxKeepsReserve() public {
        Intent memory it = intent(emptyCalls(), 0);
        uint256 reserve = it.maxRefund + it.relayerFee;
        it = intent(oneCall(address(rec), 10 ether - reserve, ""), 0);
        (bool ok,) = runMock(acct, it);
        assertTrue(ok);
        assertEq(address(rec).balance, 10 ether - reserve);
    }

    function test_FalseTokenStillSucceeds() public {
        // The account can't know a token said no: history checks logs (§19.2).
        FalseToken t = new FalseToken();
        Intent memory it = intent(oneCall(address(t), 0, abi.encodeCall(FalseToken.transfer, (address(1), 5))), 0);
        (bool ok,) = runMock(acct, it);
        assertTrue(ok);
    }

    function test_ExecuteBatchOnlySelf() public {
        vm.expectRevert(PQAccount.NotSelf.selector);
        acct.executeBatch(oneCall(address(rec), 1, ""), 0);
        vm.expectRevert(PQAccount.NotSelf.selector);
        acct.rotate(address(mock), mockKey, ecdsaAddr, 1, "", "");
    }

    // ---- Gas check (step 9.2) ----

    function test_StarvedBatchKeepsNonce() public {
        Intent memory it = intent(oneCall(address(rec), 1, abi.encodeCall(Recorder.hit, ("x"))), 0);
        it.callsGas = 500_000;
        bytes memory data;
        {
            (bytes memory p, bytes memory e) = signMock(acct, it);
            data = executeData(it, p, e);
        }
        // Too little gas for the batch: InsufficientGas, nothing used.
        (bool ok, bytes memory ret) = address(acct).call{gas: 600_000}(data);
        assertFalse(ok);
        assertEq(bytes4(ret), PQAccount.InsufficientGas.selector);
        assertEq(acct.nonce(), 0);
        // The same intent goes through with enough gas.
        (ok,) = address(acct).call{gas: 2_000_000}(data);
        assertTrue(ok);
        assertEq(acct.nonce(), 1);
    }

    /// Whatever gas a submitter gives, the intent either reverts with its
    /// nonce unused, or runs the batch with the full callsGas.
    function testFuzz_GasGrid(uint32 gasGiven) public {
        uint256 g = bound(gasGiven, 30_000, 1_500_000);
        Intent memory it = intent(oneCall(address(rec), 1, abi.encodeCall(Recorder.hit, ("x"))), 0);
        it.callsGas = 400_000;
        (bytes memory p, bytes memory e) = signMock(acct, it);
        (bool ok, bytes memory ret) = address(acct).call{gas: g}(executeData(it, p, e));
        if (!ok) {
            assertEq(acct.nonce(), 0, "nonce used by a failed submission");
        } else {
            (bool success,) = abi.decode(ret, (bool, uint256));
            assertTrue(success, "batch starved but nonce used");
            assertEq(rec.calls(), 1);
        }
    }

    function test_LargeBatchNear128KB() public {
        // ~120 KB of call data: the copy is paid before the gas check.
        PQAccount.Call[] memory c = new PQAccount.Call[](4);
        for (uint256 i; i < 4; ++i) {
            c[i] = PQAccount.Call(address(rec), 0, abi.encodeCall(Recorder.hit, (new bytes(30_000))));
        }
        Intent memory it = intent(c, 0);
        it.callsGas = 4_000_000;
        (bytes memory p, bytes memory e) = signMock(acct, it);
        bytes memory data = executeData(it, p, e);
        assertGt(data.length, 120_000);
        (bool ok, bytes memory ret) = address(acct).call{gas: 3_000_000}(data);
        assertFalse(ok);
        assertEq(bytes4(ret), PQAccount.InsufficientGas.selector);
        assertEq(acct.nonce(), 0);
        (ok,) = address(acct).call{gas: 30_000_000}(data);
        assertTrue(ok);
        assertEq(rec.calls(), 4);
    }

    // ---- Payout (step 10) ----

    function test_PayoutToOrigin() public {
        Intent memory it = intent(emptyCalls(), 0);
        (bytes memory p, bytes memory e) = signMock(acct, it);
        uint256 before = relayer.balance;
        vm.prank(relayer, relayer);
        (, uint256 payout) = callExecute(acct, it, p, e);
        assertEq(relayer.balance - before, payout);
        assertLe(payout, it.maxRefund);
    }

    function test_PayoutBoundsAndPrice() public {
        Intent memory it = intent(emptyCalls(), 0);
        it.refundReceiver = relayer;
        it.relayerFee = 123;
        it.maxRefund = 0.5 ether;
        it.maxGasPrice = 2 gwei;
        vm.txGasPrice(100 gwei); // above maxGasPrice: charged at maxGasPrice
        (bool ok, uint256 payout) = runMock(acct, it);
        assertTrue(ok);
        assertEq((payout - 123) % 2 gwei, 0, "charged at maxGasPrice");
        assertLe(payout, it.maxRefund + 123);

        it = intent(emptyCalls(), 1);
        it.refundReceiver = relayer;
        it.maxRefund = 1000 gwei; // far below the real cost
        it.relayerFee = 5;
        vm.txGasPrice(1 gwei);
        (ok, payout) = runMock(acct, it);
        assertEq(payout, 1000 gwei + 5, "capped at maxRefund + fee");
    }

    function testFuzz_PayoutNeverExceedsCap(uint64 price, uint128 maxRefund, uint96 fee, uint32 baseGas) public {
        Intent memory it = intent(emptyCalls(), 0);
        it.maxGasPrice = bound(price, 1, 2 ** 64);
        it.maxRefund = bound(maxRefund, 0, 5 ether);
        it.relayerFee = bound(fee, 0, 4 ether);
        it.baseGas = baseGas;
        it.refundReceiver = relayer;
        vm.txGasPrice(bound(price, 0, 2 ** 64) / 2);
        uint256 before = address(acct).balance;
        (, uint256 payout) = runMock(acct, it);
        assertLe(payout, it.maxRefund + it.relayerFee);
        assertEq(before - address(acct).balance, payout, "account paid exactly the payout");
    }

    function test_FailingReceiverKeepsNonce() public {
        Intent memory it = intent(oneCall(address(rec), 1, ""), 0);
        it.refundReceiver = address(new Reverter());
        vm.expectEmit(true, false, false, false, address(acct));
        emit Refunded(it.refundReceiver, 0, false);
        (bool ok,) = runMock(acct, it);
        assertTrue(ok, "batch result stands");
        assertEq(acct.nonce(), 1);
        assertEq(address(rec).balance, 1);
    }

    function test_GasBurningReceiverBounded() public {
        Intent memory it = intent(emptyCalls(), 0);
        it.refundReceiver = address(new GasBurner());
        (bytes memory p, bytes memory e) = signMock(acct, it);
        uint256 g = gasleft();
        callExecute(acct, it, p, e);
        assertLt(g - gasleft(), 300_000, "payout call took more than its 50,000");
        assertEq(acct.nonce(), 1);
    }

    // ---- Reentrancy ----

    function test_ReentryFromBatchRefused() public {
        Reenterer re = new Reenterer();
        Intent memory inner = intent(emptyCalls(), 1);
        (bytes memory p2, bytes memory e2) = signMock(acct, inner);
        re.arm(address(acct), executeData(inner, p2, e2));
        Intent memory it = intent(oneCall(address(re), 0, abi.encodeCall(Reenterer.poke, ())), 0);
        it.callsGas = 1_000_000;
        vm.recordLogs();
        (bool ok,) = runMock(acct, it);
        assertFalse(ok, "reentry should fail the batch");
        assertEq(acct.nonce(), 1);
        assertEq(uint256(vm.load(address(acct), bytes32(uint256(4)))), 1, "lock released");
    }

    function test_ReentryFromPayoutRefused() public {
        Reenterer re = new Reenterer();
        Intent memory inner = intent(emptyCalls(), 1);
        (bytes memory p2, bytes memory e2) = signMock(acct, inner);
        re.arm(address(acct), executeData(inner, p2, e2));
        Intent memory it = intent(emptyCalls(), 0);
        it.refundReceiver = address(re);
        runMock(acct, it);
        assertFalse(re.lastOk());
        assertEq(bytes4(re.lastRet()), PQAccount.Reentrant.selector);
        assertEq(acct.nonce(), 1);
    }

    // ---- rotate ----

    function test_RotateWithProof() public {
        uint256 newEcKey = 0xBEEF;
        address newEc = vm.addr(newEcKey);
        bytes memory newPq = abi.encodePacked(keccak256("new pq key"));
        MockVerifier v2 = new MockVerifier();
        bytes32 rd = rotationDigest(address(acct), 0, address(v2), newPq, newEc, 1);
        bytes memory rot = abi.encodeCall(
            PQAccount.rotate, (address(v2), newPq, newEc, 1, mockSign(newPq, rd), ecdsaSign(newEcKey, rd))
        );
        Intent memory it = intent(oneCall(address(acct), 0, rot), 0);
        it.callsGas = 300_000;
        (bool ok,) = runMock(acct, it);
        assertTrue(ok);
        (address v, bytes memory k, address s, uint256 g) = acct.signer();
        assertEq(v, address(v2));
        assertEq(k, newPq);
        assertEq(s, newEc);
        assertEq(g, 1);
        // The old keys no longer work; the new ones do.
        Intent memory next = intent(emptyCalls(), 1);
        bytes32 d = digestOf(address(acct), next);
        vm.expectRevert(PQAccount.BadEcdsaSig.selector);
        callExecute(acct, next, mockSign(mockKey, d), ecdsaSign(ecdsaKey, d));
        (ok,) = callExecute(acct, next, mockSign(newPq, d), ecdsaSign(newEcKey, d));
        assertTrue(ok);
    }

    function test_RotateRejections() public {
        bytes memory newPq = abi.encodePacked(keccak256("new pq key"));
        address newEc = vm.addr(0xBEEF);
        bytes32 rdGood = rotationDigest(address(acct), 0, address(mock), newPq, newEc, 1);
        bytes32 rdWrongNonce = rotationDigest(address(acct), 1, address(mock), newPq, newEc, 1);
        bytes[] memory rots = new bytes[](6);
        // no proof
        rots[0] = abi.encodeCall(PQAccount.rotate, (address(mock), newPq, newEc, 1, "", ""));
        // proof for the wrong nonce
        rots[1] = abi.encodeCall(
            PQAccount.rotate,
            (address(mock), newPq, newEc, 1, mockSign(newPq, rdWrongNonce), ecdsaSign(0xBEEF, rdWrongNonce))
        );
        // ECDSA proof by someone else
        rots[2] = abi.encodeCall(
            PQAccount.rotate, (address(mock), newPq, newEc, 1, mockSign(newPq, rdGood), ecdsaSign(0xCAFE, rdGood))
        );
        // wrong key length
        rots[3] = abi.encodeCall(PQAccount.rotate, (address(mock), hex"00", newEc, 1, "", ""));
        // not a verifier
        rots[4] = abi.encodeCall(PQAccount.rotate, (makeAddr("eoa"), newPq, newEc, 1, "", ""));
        // a generation other than the one signed
        rots[5] = abi.encodeCall(
            PQAccount.rotate, (address(mock), newPq, newEc, 2, mockSign(newPq, rdGood), ecdsaSign(0xBEEF, rdGood))
        );
        for (uint256 i; i < rots.length; ++i) {
            uint256 snap = vm.snapshotState();
            Intent memory it = intent(oneCall(address(acct), 0, rots[i]), 0);
            it.callsGas = 300_000;
            (bool ok,) = runMock(acct, it);
            assertFalse(ok, string.concat("rotation ", vm.toString(i), " accepted"));
            (, bytes memory k,,) = acct.signer();
            assertEq(k, mockKey, "keys changed");
            assertEq(acct.nonce(), 1, "nonce used even so");
            vm.revertToState(snap);
        }
    }

    function test_RotateEcdsaOffAndSameKeys() public {
        // Same keys: allowed, a no-op apart from the generation.
        bytes32 rd = rotationDigest(address(acct), 0, address(mock), mockKey, ecdsaAddr, 0);
        bytes memory rot = abi.encodeCall(
            PQAccount.rotate, (address(mock), mockKey, ecdsaAddr, 0, mockSign(mockKey, rd), ecdsaSign(ecdsaKey, rd))
        );
        Intent memory it = intent(oneCall(address(acct), 0, rot), 0);
        it.callsGas = 300_000;
        (bool ok,) = runMock(acct, it);
        assertTrue(ok);
        // ECDSA leg off: no ECDSA proof needed, and afterwards none checked.
        rd = rotationDigest(address(acct), 1, address(mock), mockKey, address(0), 1);
        rot = abi.encodeCall(PQAccount.rotate, (address(mock), mockKey, address(0), 1, mockSign(mockKey, rd), ""));
        it = intent(oneCall(address(acct), 0, rot), 1);
        it.callsGas = 300_000;
        (ok,) = runMock(acct, it);
        assertTrue(ok);
        Intent memory next = intent(emptyCalls(), 2);
        (ok,) = callExecute(acct, next, mockSign(mockKey, digestOf(address(acct), next)), "");
        assertTrue(ok);
    }

    // ---- helpers ----

    function _highS(bytes memory sig) internal pure returns (bytes memory out) {
        out = bytes.concat(sig);
        uint256 n = 0xfffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141;
        uint256 s;
        assembly {
            s := mload(add(out, 64))
        }
        s = n - s;
        uint8 v = uint8(out[64]) == 27 ? 28 : 27;
        assembly {
            mstore(add(out, 64), s)
        }
        out[64] = bytes1(v);
    }

    function _setV(bytes memory sig, uint8 v) internal pure returns (bytes memory out) {
        out = bytes.concat(sig);
        out[64] = bytes1(v);
    }

    function _executedFailure() internal view returns (bytes memory) {
        bytes32 topic = keccak256("Executed(uint256,bytes32,bool,bytes)");
        Vm.Log[] memory logs = vm.getRecordedLogs();
        for (uint256 i; i < logs.length; ++i) {
            if (logs[i].topics[0] == topic) {
                (,, bytes memory failure) = abi.decode(logs[i].data, (bytes32, bool, bytes));
                return failure;
            }
        }
        revert("no Executed event");
    }

    function _slice(bytes memory b, uint256 from) internal pure returns (bytes memory out) {
        out = new bytes(b.length - from);
        for (uint256 i; i < out.length; ++i) {
            out[i] = b[i + from];
        }
    }
}
