// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {PQAccountFactory} from "../src/PQAccountFactory.sol";
import {DryRunHarness} from "../src/DryRunHarness.sol";
import {Recorder} from "./utils/Mocks.sol";

/// The account with the real SLH-DSA verifier and real signatures (circl,
/// through tools/bin/pqsign): deployment, spending, rotation and the
/// wallet's dry runs (docs/virtual-sphincsplus-spec.md §7, §16.2, §25 item 2).
contract PQAccountRealTest is Base {
    bytes seed = hex"1111111111111111111111111111111111111111111111111111111111111111111111111111111111111111111111aa";
    bytes seed2 = hex"2222222222222222222222222222222222222222222222222222222222222222222222222222222222222222222222bb";
    bytes pk;
    PQAccount acct;
    Recorder rec;

    function setUp() public override {
        super.setUp();
        pk = accountKey(seed);
        acct = PQAccount(payable(factory.deployAndFund{value: 5 ether}(address(slh), pk, ecdsaAddr, 0)));
        rec = new Recorder();
    }

    function sign(PQAccount a, Intent memory it, bytes memory s, uint256 ek)
        internal
        returns (bytes memory, bytes memory)
    {
        bytes32 d = digestOf(address(a), it);
        return (slhSign(s, d), ecdsaSign(ek, d));
    }

    function test_SpendWithRealSignatures() public {
        Intent memory it = intent(oneCall(address(rec), 1 ether, ""), 0);
        it.callsGas = 100_000;
        (bytes memory p, bytes memory e) = sign(acct, it, seed, ecdsaKey);
        bytes memory data = executeData(it, p, e);
        uint256 g = gasleft();
        (bool ok, bytes memory ret) = address(acct).call(data);
        g -= gasleft();
        assertTrue(ok);
        (bool success,) = abi.decode(ret, (bool, uint256));
        assertTrue(success);
        assertEq(address(rec).balance, 1 ether);
        emit log_named_uint("one-call execute, gas used inside", g);
        emit log_named_uint("execute calldata bytes", data.length);
    }

    function test_CancelThenStaleIntentFails() public {
        Intent memory pay = intent(oneCall(address(rec), 1 ether, ""), 0);
        pay.callsGas = 100_000;
        (bytes memory pp, bytes memory pe) = sign(acct, pay, seed, ecdsaKey);
        Intent memory cancel = intent(emptyCalls(), 0);
        (bytes memory cp, bytes memory ce) = sign(acct, cancel, seed, ecdsaKey);
        (bool ok,) = callExecute(acct, cancel, cp, ce);
        assertTrue(ok);
        vm.expectRevert(PQAccount.BadNonce.selector);
        callExecute(acct, pay, pp, pe);
        assertEq(address(rec).balance, 0);
    }

    function test_WrongSlhKeyRefused() public {
        Intent memory it = intent(emptyCalls(), 0);
        (bytes memory p, bytes memory e) = sign(acct, it, seed2, ecdsaKey);
        vm.expectRevert(PQAccount.BadPqSig.selector);
        callExecute(acct, it, p, e);
    }

    /// The account doesn't look at the key's context: an account holding
    /// the bare public key (the empty context) refuses signatures made under
    /// the account's context. The wallet is what insists on its own.
    function test_BareKeyRefusesContextSignature() public {
        PQAccount bare =
            PQAccount(payable(factory.deployAndFund{value: 1 ether}(address(slh), slhPk(seed), ecdsaAddr, 1)));
        Intent memory it = intent(emptyCalls(), 0);
        (bytes memory p, bytes memory e) = sign(bare, it, seed, ecdsaKey);
        vm.expectRevert(PQAccount.BadPqSig.selector);
        callExecute(bare, it, p, e);
    }

    function test_RotateWithRealProof() public {
        bytes memory pk2 = accountKey(seed2);
        uint256 ek2 = 0xD00D;
        bytes32 rd = rotationDigest(address(acct), 0, address(slh), pk2, vm.addr(ek2), 1);
        bytes memory rot = abi.encodeCall(
            PQAccount.rotate, (address(slh), pk2, vm.addr(ek2), 1, slhSign(seed2, rd), ecdsaSign(ek2, rd))
        );
        Intent memory it = intent(oneCall(address(acct), 0, rot), 0);
        it.callsGas = 2_500_000;
        (bytes memory p, bytes memory e) = sign(acct, it, seed, ecdsaKey);
        (bool ok,) = callExecute(acct, it, p, e);
        assertTrue(ok, "rotation failed");
        (, bytes memory k,, uint256 g) = acct.signer();
        assertEq(k, pk2);
        assertEq(g, 1);
        Intent memory next = intent(oneCall(address(rec), 1, ""), 1);
        (p, e) = sign(acct, next, seed2, ek2);
        (ok,) = callExecute(acct, next, p, e);
        assertTrue(ok);
    }

    /// §16.2 step 3: placed by state override, the harness deploys through
    /// the real factory and runs two harmless signed intents: a cancel at
    /// nonce 0 and 0 LAX to the gas key at nonce 1, both paying the gas key.
    function test_PreDeploymentDryRun() public {
        (bool ok0, bool ok1, address account) = _dryRun(address(slh), pk, ecdsaAddr, 9, seed, ecdsaKey);
        assertTrue(ok0 && ok1, "dry run failed");
        // The state override disappears: nothing exists on the real chain.
        assertEq(account.code.length, 0);
    }

    function test_DryRunCatchesWrongKey() public {
        // Signed with keys the account doesn't hold.
        (bool ok0,,) = _dryRun(address(slh), pk, ecdsaAddr, 9, seed2, ecdsaKey);
        assertFalse(ok0);
        (ok0,,) = _dryRun(address(slh), pk, ecdsaAddr, 9, seed, 0xBAD);
        assertFalse(ok0);
    }

    function test_DryRunCatchesWrongChain() public {
        // Intents signed for 2111 don't run on 2110.
        vm.chainId(2111);
        bytes memory deployCall = abi.encodeCall(PQAccountFactory.deployAndFund, (address(slh), pk, ecdsaAddr, 7));
        address account = factory.predict(address(slh), pk, ecdsaAddr, 7);
        Intent memory it = intent(emptyCalls(), 0);
        it.maxRefund = 0.001 ether;
        (bytes memory p, bytes memory e) = sign(PQAccount(payable(account)), it, seed, ecdsaKey);
        vm.chainId(2110);
        bytes[] memory ex = new bytes[](1);
        ex[0] = executeData(it, p, e);
        DryRunHarness h = _placeHarness();
        (,, DryRunHarness.Result[] memory r) = h.run(address(factory), deployCall, 0.01 ether, ex);
        assertFalse(r[0].ok);
        assertEq(bytes4(r[0].ret), PQAccount.BadEcdsaSig.selector);
    }

    /// §16.2 step 4: after deployment, the nonce slot overridden to 2^255
    /// lets real signatures be checked without ever being executable.
    function test_PostDeploymentCheck() public {
        uint256 hugeNonce = 2 ** 255;
        Intent memory it = intent(emptyCalls(), hugeNonce);
        (bytes memory p, bytes memory e) = sign(acct, it, seed, ecdsaKey);
        uint256 snap = vm.snapshotState();
        vm.store(address(acct), bytes32(uint256(3)), bytes32(hugeNonce));
        (bool ok,) = callExecute(acct, it, p, e);
        assertTrue(ok);
        vm.revertToState(snap);
        // On the real state the same intent can never run.
        vm.expectRevert(PQAccount.BadNonce.selector);
        callExecute(acct, it, p, e);
    }

    // ---- helpers ----

    function _placeHarness() internal returns (DryRunHarness h) {
        h = DryRunHarness(makeAddr("unused harness address"));
        vm.etch(address(h), type(DryRunHarness).runtimeCode);
        vm.deal(address(h), 1 ether);
    }

    function _dryRun(
        address verifier,
        bytes memory accountPk,
        address signer,
        uint256 gen,
        bytes memory signSeed,
        uint256 signKey
    ) internal returns (bool, bool, address) {
        uint256 snap = vm.snapshotState();
        address account = factory.predict(verifier, accountPk, signer, gen);
        assertEq(account.code.length, 0, "dry run on an account that exists");
        address gasKey = makeAddr("gas key");
        Intent memory c = intent(emptyCalls(), 0);
        c.deadline = block.timestamp + 15 minutes;
        c.maxRefund = 0.001 ether;
        c.refundReceiver = gasKey;
        Intent memory t = intent(oneCall(gasKey, 0, ""), 1);
        t.deadline = c.deadline;
        t.maxRefund = 0.001 ether;
        t.callsGas = 50_000;
        t.refundReceiver = gasKey;
        bytes[] memory ex = new bytes[](2);
        {
            (bytes memory p, bytes memory e) = sign(PQAccount(payable(account)), c, signSeed, signKey);
            ex[0] = executeData(c, p, e);
            (p, e) = sign(PQAccount(payable(account)), t, signSeed, signKey);
            ex[1] = executeData(t, p, e);
        }
        DryRunHarness h = _placeHarness();
        (address got,, DryRunHarness.Result[] memory r) = h.run(
            address(factory),
            abi.encodeCall(PQAccountFactory.deployAndFund, (verifier, accountPk, signer, gen)),
            0.01 ether,
            ex
        );
        assertEq(got, account);
        bool ok0 = r[0].ok && _success(r[0].ret);
        bool ok1 = r[1].ok && _success(r[1].ret);
        vm.revertToState(snap);
        return (ok0, ok1, account);
    }

    function _success(bytes memory ret) internal pure returns (bool s) {
        (s,) = abi.decode(ret, (bool, uint256));
    }
}
