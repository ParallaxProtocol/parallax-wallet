// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {Vm} from "forge-std/Vm.sol";
import {PQAccount} from "../src/PQAccount.sol";

/// The wallet's own encoding (parallax-wallet backend/pq) against the
/// contract: each vector is execute calldata the wallet built and signed
/// over its digest. The account must accept it and log that digest, which
/// proves the contract's EIP-712 digest and ABI equal the wallet's
/// (PQ-ACCOUNT-SPEC.md §8.2, §13.2).
contract WalletVectorsTest is Base {
    function test_WalletVectors() public {
        string memory json = vm.readFile("test/vectors/eip712-vectors.json");
        uint256 n = vm.parseJsonUint(json, ".count");
        assertGt(n, 0);
        bytes memory runtime = address(newMockAccount(0)).code;
        for (uint256 i; i < n; ++i) {
            string memory p = string.concat(".vectors[", vm.toString(i), "]");
            _run(json, p, runtime);
        }
    }

    function _run(string memory json, string memory p, bytes memory runtime) internal {
        address account = vm.parseJsonAddress(json, string.concat(p, ".account"));
        bytes32 digest = vm.parseJsonBytes32(json, string.concat(p, ".digest"));
        uint256 nonce_ = vm.parseJsonUint(json, string.concat(p, ".nonce"));
        vm.chainId(vm.parseJsonUint(json, string.concat(p, ".chainId")));
        // An account at the vector's address, with the vector's keys and nonce.
        vm.etch(account, runtime);
        vm.store(account, bytes32(uint256(0)), bytes32(uint256(uint160(address(mock)))));
        vm.store(account, bytes32(uint256(1)), bytes32(uint256(65)));
        vm.store(account, keccak256(abi.encode(uint256(1))), vm.parseJsonBytes32(json, string.concat(p, ".pqKey")));
        vm.store(
            account,
            bytes32(uint256(2)),
            bytes32(uint256(uint160(vm.parseJsonAddress(json, string.concat(p, ".ecdsaSigner")))))
        );
        vm.store(account, bytes32(uint256(3)), bytes32(nonce_));
        vm.store(account, bytes32(uint256(4)), bytes32(uint256(1)));
        vm.deal(account, 1 ether);

        vm.recordLogs();
        (bool ok, bytes memory ret) = account.call(vm.parseJsonBytes(json, string.concat(p, ".calldata")));
        assertTrue(ok, string.concat(p, ": execute reverted"));
        (bool success,) = abi.decode(ret, (bool, uint256));
        assertTrue(success, string.concat(p, ": batch failed"));
        assertEq(PQAccount(payable(account)).nonce(), nonce_ + 1);
        Vm.Log[] memory logs = vm.getRecordedLogs();
        bool seen;
        for (uint256 j; j < logs.length; ++j) {
            if (logs[j].emitter == account && logs[j].topics[0] == keccak256("Executed(uint256,bytes32,bool,bytes)")) {
                (bytes32 d,,) = abi.decode(logs[j].data, (bytes32, bool, bytes));
                assertEq(d, digest, string.concat(p, ": digest differs from the wallet's"));
                seen = true;
            }
        }
        assertTrue(seen);
    }
}
