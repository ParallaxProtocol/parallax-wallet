// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {console} from "forge-std/console.sol";

/// G's batch term (docs/virtual-sphincsplus-spec.md §11.2), measured on the compiled
/// account. What execute's own frame spends as the batch grows (hashing each
/// call, copying the calls into executeBatch's calldata, and the memory that
/// takes) must stay within what G allows for it:
///
///     2,500·n + 4·(7·w + w²/512)
///
/// for n calls whose executeBatch(calls, reserve) arguments are w words. The
/// wallet's TotalGas (backend/pq/gas.go) uses the same figures. The batch's
/// own frame isn't counted: callsGas pays for it. Measured: about 18 gas a
/// word plus w²/128 for large data, and about 2,000 gas a call.
contract MemoryTermTest is Base {
    function test_BatchTermBoundsExecutesFrame() public {
        (uint256 base, uint256 w0) = _outer(1, 0);
        uint256 baseTerm = _term(1, w0);
        uint256[2][14] memory cases = [
            [uint256(1), 100],
            [uint256(1), 1_000],
            [uint256(1), 4_000],
            [uint256(1), 16_000],
            [uint256(1), 64_000],
            [uint256(1), 200_000],
            [uint256(2), 0],
            [uint256(2), 68],
            [uint256(8), 40],
            [uint256(20), 4_000],
            [uint256(32), 40],
            [uint256(100), 40],
            [uint256(300), 0],
            [uint256(300), 200]
        ];
        for (uint256 i; i < cases.length; ++i) {
            _check(cases[i][0], cases[i][1], base, baseTerm);
        }
    }

    /// The term's quadratic part, 4·w²/512 = w²/128, is exactly what the
    /// frame's memory costs (it reaches about 2w words), so only the linear
    /// part leaves a margin: about 28·w allowed against about 18.4·w spent.
    /// These batches, up to about 2 MB of call data, show the margin
    /// still growing with w where the quadratic part dominates. Each runs
    /// in its own test: one alone uses most of a block's gas.
    function test_BatchTermBoundsLargeW_500k() public {
        _checkLarge(1, 500_000);
    }

    function test_BatchTermBoundsLargeW_1M() public {
        _checkLarge(1, 1_000_000);
    }

    function test_BatchTermBoundsLargeW_2M() public {
        _checkLarge(1, 2_000_000);
    }

    function test_BatchTermBoundsLargeW_TwoCalls() public {
        _checkLarge(2, 500_000);
    }

    function test_BatchTermBoundsLargeW_EightCalls() public {
        _checkLarge(8, 125_000);
    }

    function _checkLarge(uint256 n, uint256 len) internal {
        (uint256 base, uint256 w0) = _outer(1, 0);
        uint256 w = _check(n, len, base, _term(1, w0));
        assertGt(w * w / 128, 28 * w, "not a case the quadratic part dominates");
    }

    function _check(uint256 n, uint256 len, uint256 base, uint256 baseTerm) internal returns (uint256 w) {
        uint256 outer;
        (outer, w) = _outer(n, len);
        uint256 measured = outer > base ? outer - base : 0;
        uint256 allowed = _term(n, w) - baseTerm;
        console.log("calls %d of %d bytes: w %d", n, len, w);
        console.log("  measured %d, allowed %d", measured, allowed);
        assertLe(measured, allowed, "execute's frame grows faster than G's batch term");
        // The linear margin, 28·w allowed against about 18.4·w spent, must
        // not shrink as w grows: past a few thousand words it is all the
        // margin there is.
        if (w > 1_000) {
            assertGe(
                allowed - measured,
                9 * w,
                string.concat(
                    "the linear margin shrank: G's batch term is too tight (",
                    vm.toString(measured / w),
                    " gas spent a word, ",
                    vm.toString((allowed - measured) / w),
                    " left a word, at least 9 needed)"
                )
            );
        }
    }

    function _term(uint256 n, uint256 w) internal pure returns (uint256) {
        return 2_500 * n + 4 * (7 * w + w * w / 512);
    }

    /// The gas execute's own frame uses for n calls carrying len bytes of
    /// data each: the whole execute less the batch run on its own from the
    /// same state. Nothing is kept: each measurement starts from the same
    /// state.
    function _outer(uint256 n, uint256 len) internal returns (uint256 outer, uint256 w) {
        uint256 start = vm.snapshotState();
        PQAccount acct = newMockAccount(1 ether);
        bytes memory data = new bytes(len);
        assembly ("memory-safe") {
            let p := add(data, 0x20)
            for { let end := add(p, len) } lt(p, end) { p := add(p, 0x20) } {
                mstore(p, 0x5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a)
            }
        }
        PQAccount.Call[] memory calls = new PQAccount.Call[](n);
        for (uint256 i; i < n; ++i) {
            calls[i] = PQAccount.Call(address(uint160(0xbeef + i)), 0, data);
        }
        Intent memory it = intent(calls, 0);
        it.callsGas = 200_000_000;
        uint256 reserve = it.maxRefund + it.relayerFee;
        bytes memory batch = abi.encodeCall(PQAccount.executeBatch, (calls, reserve));
        w = (batch.length - 4 + 31) / 32;
        (bytes memory p, bytes memory e) = signMock(acct, it);
        bytes memory exec = executeData(it, p, e);

        uint256 snap = vm.snapshotState();
        vm.prank(address(acct));
        uint256 g0 = gasleft();
        (bool ok,) = address(acct).call(batch);
        uint256 inner = g0 - gasleft();
        assertTrue(ok, "the batch alone failed");
        vm.revertToState(snap);

        g0 = gasleft();
        (bool called, bytes memory ret) = address(acct).call(exec);
        uint256 whole = g0 - gasleft();
        assertTrue(called, "execute reverted");
        (bool success,) = abi.decode(ret, (bool, uint256));
        assertTrue(success, "the batch failed inside execute");
        outer = whole - inner;
        vm.revertToState(start);
    }
}
