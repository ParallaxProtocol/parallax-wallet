// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Test} from "forge-std/Test.sol";
import {PQAccount} from "../../src/PQAccount.sol";
import {PQAccountFactory} from "../../src/PQAccountFactory.sol";
import {ISlhDsaSha2_128sVerifier} from "../../src/interfaces/ISlhDsaSha2_128sVerifier.sol";
import {VerifierCode} from "../../script/VerifierCode.sol";
import {MockVerifier} from "./Mocks.sol";

/// Builds and signs intents. The EIP-712 encoding here is written from the
/// spec (§10.1, §10.2), not taken from the contract, and is cross-checked
/// against the wallet's Go encoding (test/vectors/eip712.json).
abstract contract Base is Test {
    struct Intent {
        PQAccount.Call[] calls;
        uint256 nonce;
        uint256 deadline;
        uint256 callsGas;
        uint256 baseGas;
        uint256 maxGasPrice;
        uint256 maxRefund;
        uint256 relayerFee;
        address refundReceiver;
    }

    string internal constant PQSIGN = "tools/bin/pqsign";
    /// The context pqsign signs under, which the account's key carries.
    bytes internal constant ACCOUNT_CONTEXT = "parallax/account/v1";

    PQAccountFactory internal factory;
    MockVerifier internal mock;
    ISlhDsaSha2_128sVerifier internal slh;

    uint256 internal ecdsaKey = 0xA11CE;
    address internal ecdsaAddr;
    bytes internal mockKey = abi.encodePacked(keccak256("mock pq key"));

    function setUp() public virtual {
        factory = new PQAccountFactory();
        mock = new MockVerifier();
        slh = ISlhDsaSha2_128sVerifier(VerifierCode.deploy(vm));
        ecdsaAddr = vm.addr(ecdsaKey);
        vm.txGasPrice(1 gwei);
    }

    // ---- EIP-712, from the spec ----

    function domainSeparator(address account) internal view returns (bytes32) {
        return keccak256(
            abi.encode(
                keccak256("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"),
                keccak256(bytes("Parallax PQ Account")),
                keccak256(bytes("1")),
                block.chainid,
                account
            )
        );
    }

    function hashCalls(PQAccount.Call[] memory calls) internal pure returns (bytes32) {
        bytes memory packed;
        for (uint256 i; i < calls.length; ++i) {
            packed = bytes.concat(
                packed,
                keccak256(
                    abi.encode(
                        keccak256("Call(address target,uint256 value,bytes data)"),
                        calls[i].target,
                        calls[i].value,
                        keccak256(calls[i].data)
                    )
                )
            );
        }
        return keccak256(packed);
    }

    function digestOf(address account, Intent memory it) internal view returns (bytes32) {
        bytes32 sh = keccak256(
            abi.encode(
                keccak256(
                    "Execute(Call[] calls,uint256 nonce,uint256 deadline,uint256 callsGas,uint256 baseGas,uint256 maxGasPrice,uint256 maxRefund,uint256 relayerFee,address refundReceiver)Call(address target,uint256 value,bytes data)"
                ),
                hashCalls(it.calls),
                it.nonce,
                it.deadline,
                it.callsGas,
                it.baseGas,
                it.maxGasPrice,
                it.maxRefund,
                it.relayerFee,
                it.refundReceiver
            )
        );
        return keccak256(abi.encodePacked(hex"1901", domainSeparator(account), sh));
    }

    function rotationDigest(
        address account,
        uint256 nonce_,
        address verifier,
        bytes memory pqKey,
        address signer,
        uint256 gen
    ) internal view returns (bytes32) {
        bytes32 sh = keccak256(
            abi.encode(
                keccak256(
                    "Rotate(uint256 nonce,address verifier,bytes32 pqKeyHash,address ecdsaSigner,uint256 keyGeneration)"
                ),
                nonce_,
                verifier,
                keccak256(pqKey),
                signer,
                gen
            )
        );
        return keccak256(abi.encodePacked(hex"1901", domainSeparator(account), sh));
    }

    // ---- Signatures ----

    function ecdsaSign(uint256 key, bytes32 digest) internal pure returns (bytes memory) {
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(key, digest);
        return abi.encodePacked(r, s, v);
    }

    function mockSign(bytes memory key, bytes32 digest) internal pure returns (bytes memory) {
        return abi.encodePacked(keccak256(abi.encodePacked(key, digest)));
    }

    function slhPk(bytes memory seed) internal returns (bytes memory) {
        string[] memory cmd = new string[](3);
        cmd[0] = PQSIGN;
        cmd[1] = "pk";
        cmd[2] = vm.toString(seed);
        bytes memory out = vm.ffi(cmd);
        require(out.length == 32, "pqsign pk failed: build tools/bin/pqsign (make tools)");
        return out;
    }

    /// The account's key: the SLH-DSA public key, then the context.
    function accountKey(bytes memory seed) internal returns (bytes memory) {
        return bytes.concat(slhPk(seed), ACCOUNT_CONTEXT);
    }

    function slhSign(bytes memory seed, bytes32 digest) internal returns (bytes memory) {
        string[] memory cmd = new string[](4);
        cmd[0] = PQSIGN;
        cmd[1] = "sign";
        cmd[2] = vm.toString(seed);
        cmd[3] = vm.toString(abi.encodePacked(digest));
        bytes memory out = vm.ffi(cmd);
        require(out.length == 7856, "pqsign sign failed: build tools/bin/pqsign (make tools)");
        return out;
    }

    // ---- Intents ----

    function emptyCalls() internal pure returns (PQAccount.Call[] memory) {
        return new PQAccount.Call[](0);
    }

    function oneCall(address to, uint256 value, bytes memory data) internal pure returns (PQAccount.Call[] memory c) {
        c = new PQAccount.Call[](1);
        c[0] = PQAccount.Call(to, value, data);
    }

    function intent(PQAccount.Call[] memory calls, uint256 nonce_) internal view returns (Intent memory it) {
        it.calls = calls;
        it.nonce = nonce_;
        it.deadline = block.timestamp + 1 days;
        it.callsGas = calls.length == 0 ? 0 : 200_000;
        it.baseGas = 200_000;
        it.maxGasPrice = 1.25 gwei;
        it.maxRefund = 0.01 ether;
        it.relayerFee = 0;
        it.refundReceiver = address(0);
    }

    function callExecute(PQAccount acct, Intent memory it, bytes memory pqSig, bytes memory ecSig)
        internal
        returns (bool, uint256)
    {
        return acct.execute(
            it.calls,
            it.nonce,
            it.deadline,
            it.callsGas,
            it.baseGas,
            it.maxGasPrice,
            it.maxRefund,
            it.relayerFee,
            it.refundReceiver,
            pqSig,
            ecSig
        );
    }

    function executeData(Intent memory it, bytes memory pqSig, bytes memory ecSig)
        internal
        pure
        returns (bytes memory)
    {
        return abi.encodeCall(
            PQAccount.execute,
            (
                it.calls,
                it.nonce,
                it.deadline,
                it.callsGas,
                it.baseGas,
                it.maxGasPrice,
                it.maxRefund,
                it.relayerFee,
                it.refundReceiver,
                pqSig,
                ecSig
            )
        );
    }

    /// Signs with the mock verifier's scheme and the default ECDSA key.
    function signMock(PQAccount acct, Intent memory it) internal view returns (bytes memory, bytes memory) {
        bytes32 d = digestOf(address(acct), it);
        return (mockSign(mockKey, d), ecdsaSign(ecdsaKey, d));
    }

    function runMock(PQAccount acct, Intent memory it) internal returns (bool, uint256) {
        (bytes memory p, bytes memory e) = signMock(acct, it);
        return callExecute(acct, it, p, e);
    }

    function newMockAccount(uint256 funds) internal returns (PQAccount acct) {
        acct = PQAccount(payable(factory.deployAndFund{value: funds}(address(mock), mockKey, ecdsaAddr, 0)));
    }
}
