// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {Vm} from "forge-std/Vm.sol";
import {PQAccount} from "../src/PQAccount.sol";

/// The wallet's own encoding (backend/pq) against the
/// contract: each vector is execute calldata the wallet built and signed
/// over its digest. The account must accept it and log that digest, which
/// proves the contract's EIP-712 digest and ABI equal the wallet's
/// (docs/virtual-sphincsplus-spec.md §10.2, §25 item 2). The rotation vectors do the same for
/// Rotate: an execute whose one call is rotate, with the new keys' proof of
/// possession signed over the wallet's Rotate digest.
contract WalletVectorsTest is Base {
    function test_WalletVectors() public {
        string memory json = vm.readFile("../backend/pq/testdata/eip712-vectors.json");
        uint256 n = vm.parseJsonUint(json, ".count");
        assertGt(n, 0);
        bytes memory runtime = address(newMockAccount(0)).code;
        for (uint256 i; i < n; ++i) {
            string memory p = string.concat(".vectors[", vm.toString(i), "]");
            _run(json, p, runtime);
        }
    }

    function test_WalletRotationVectors() public {
        string memory json = vm.readFile("../backend/pq/testdata/eip712-vectors.json");
        uint256 n = vm.parseJsonUint(json, ".rotationCount");
        assertGt(n, 0);
        bytes memory runtime = address(newMockAccount(0)).code;
        for (uint256 i; i < n; ++i) {
            string memory p = string.concat(".rotations[", vm.toString(i), "]");
            _rotate(json, p, runtime);
        }
    }

    function _rotate(string memory json, string memory p, bytes memory runtime) internal {
        address account = vm.parseJsonAddress(json, string.concat(p, ".account"));
        uint256 nonce_ = vm.parseJsonUint(json, string.concat(p, ".nonce"));
        address newVerifier = vm.parseJsonAddress(json, string.concat(p, ".newVerifier"));
        bytes memory newPqKey = vm.parseJsonBytes(json, string.concat(p, ".newPqKey"));
        address newSigner = vm.parseJsonAddress(json, string.concat(p, ".newEcdsaSigner"));
        uint256 newGen = vm.parseJsonUint(json, string.concat(p, ".newKeyGeneration"));
        vm.chainId(vm.parseJsonUint(json, string.concat(p, ".chainId")));
        // The Rotate digest, built here from the spec, is the wallet's.
        assertEq(
            rotationDigest(account, nonce_, newVerifier, newPqKey, newSigner, newGen),
            vm.parseJsonBytes32(json, string.concat(p, ".rotateDigest")),
            string.concat(p, ": Rotate digest differs from the wallet's")
        );
        _setUpAccount(json, p, runtime, account, nonce_);
        vm.etch(newVerifier, address(mock).code);

        vm.recordLogs();
        (bool ok, bytes memory ret) = account.call(vm.parseJsonBytes(json, string.concat(p, ".calldata")));
        assertTrue(ok, string.concat(p, ": execute reverted"));
        (bool success,) = abi.decode(ret, (bool, uint256));
        // The contract accepted the new keys' signatures over its own Rotate
        // digest, so it is the wallet's.
        assertTrue(success, string.concat(p, ": rotate failed"));
        assertEq(PQAccount(payable(account)).nonce(), nonce_ + 1);
        (address v, bytes memory k, address s, uint256 g) = PQAccount(payable(account)).signer();
        assertEq(v, newVerifier);
        assertEq(k, newPqKey);
        assertEq(s, newSigner);
        assertEq(g, newGen);
        _checkExecuted(json, p, account, vm.getRecordedLogs());
    }

    function _setUpAccount(string memory json, string memory p, bytes memory runtime, address account, uint256 nonce_)
        internal
    {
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
    }

    function _checkExecuted(string memory json, string memory p, address account, Vm.Log[] memory logs) internal pure {
        bytes32 digest = vm.parseJsonBytes32(json, string.concat(p, ".digest"));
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

    function _run(string memory json, string memory p, bytes memory runtime) internal {
        address account = vm.parseJsonAddress(json, string.concat(p, ".account"));
        uint256 nonce_ = vm.parseJsonUint(json, string.concat(p, ".nonce"));
        vm.chainId(vm.parseJsonUint(json, string.concat(p, ".chainId")));
        _setUpAccount(json, p, runtime, account, nonce_);

        vm.recordLogs();
        (bool ok, bytes memory ret) = account.call(vm.parseJsonBytes(json, string.concat(p, ".calldata")));
        assertTrue(ok, string.concat(p, ": execute reverted"));
        (bool success,) = abi.decode(ret, (bool, uint256));
        assertTrue(success, string.concat(p, ": batch failed"));
        assertEq(PQAccount(payable(account)).nonce(), nonce_ + 1);
        _checkExecuted(json, p, account, vm.getRecordedLogs());
    }
}
