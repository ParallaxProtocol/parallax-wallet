// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {IERC7913SignatureVerifier, IKeyCheck} from "./interfaces/IERC7913.sol";

/// @title Parallax quantum-safe account
/// @notice One per user and key set. Funds move only when a call carries an
///         SLH-DSA-SHA2-128s signature over the EIP-712 intent digest and,
///         while the ECDSA leg is on, a secp256k1 ECDSA signature over the
///         same digest (docs/virtual-sphincsplus-spec.md §1, §5, §7). The leg is on at
///         creation; only rotate, signed by the current keys, can turn it
///         off, after which the SLH-DSA signature alone authorises.
///         The account refunds whoever submits the intent, from its own
///         balance, up to the signed caps (§11).
/// @dev Immutable, no owner, admin, proxy, delegatecall or selfdestruct.
///      Everything per user lives in storage (no immutables), so every
///      account has the same runtime code hash. Built for Berlin: the
///      reentrancy lock is in storage. Every function is funds-critical.
contract PQAccount {
    struct Call {
        address target;
        uint256 value;
        bytes data;
    }

    // ---- Storage (§7.2; slots are part of the spec) ----

    /// slot 0: ERC-7913 verifier for the post-quantum leg
    address private _verifier;
    /// slot 1: the verifier's key; for SLH-DSA-SHA2-128s PK.seed || PK.root || ctx
    bytes private _pqKey;
    /// slot 2: the ECDSA leg's address; zero means the leg is off
    address private _ecdsaSigner;
    /// slot 3: the next intent's nonce
    uint256 private _nonce;
    /// slot 4: 1 unlocked, 2 locked
    uint256 private _lock;
    /// slot 5: the keys' generation, for restore only, never authorisation
    uint256 private _keyGeneration;

    // ---- Constants (§23) ----

    /// @dev ERC-7913's magic value (verify's selector, 0x024ad318) as the
    ///      whole word a verifier must return: left-aligned, zeros after.
    uint256 private constant ERC7913_MAGIC_WORD = 0x024ad31800000000000000000000000000000000000000000000000000000000;
    uint256 private constant POST_GAS = 140_000;
    uint256 private constant PAYOUT_GAS = 50_000;
    uint256 private constant FAILURE_OUTER = 256;
    uint256 private constant FAILURE_INNER = 128;
    uint256 private constant SECP256K1_HALF_N = 0x7fffffffffffffffffffffffffffffff5d576e7357a4501ddfe92f46681b20a0;

    bytes32 private constant DOMAIN_TYPEHASH =
        keccak256("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)");
    bytes32 private constant NAME_HASH = keccak256("Parallax PQ Account");
    bytes32 private constant VERSION_HASH = keccak256("1");
    bytes32 private constant CALL_TYPEHASH = keccak256("Call(address target,uint256 value,bytes data)");
    bytes32 private constant EXECUTE_TYPEHASH = keccak256(
        "Execute(Call[] calls,uint256 nonce,uint256 deadline,uint256 callsGas,uint256 baseGas,uint256 maxGasPrice,uint256 maxRefund,uint256 relayerFee,address refundReceiver)Call(address target,uint256 value,bytes data)"
    );
    bytes32 private constant ROTATE_TYPEHASH =
        keccak256("Rotate(uint256 nonce,address verifier,bytes32 pqKeyHash,address ecdsaSigner,uint256 keyGeneration)");

    // ---- Events (§7.9) ----

    event Received(address indexed from, uint256 value);
    event Executed(uint256 indexed nonce, bytes32 digest, bool success, bytes failure);
    event Refunded(address indexed to, uint256 amount, bool ok);
    event Rotated(
        bytes32 indexed pqKeyHash, address indexed ecdsaSigner, address verifier, bytes pqKey, uint256 keyGeneration
    );

    // ---- Errors ----

    error Reentrant();
    error BadParams();
    error BadNonce();
    error Expired();
    error CannotPay();
    error BadEcdsaSig();
    error BadPqSig();
    error InsufficientGas();
    error ReserveSpent();
    error NotSelf();
    error BadVerifier();
    error BadKey();
    error BadRotationSig();
    error CallFailed(uint256 index, bytes reason);

    modifier onlySelf() {
        if (msg.sender != address(this)) revert NotSelf();
        _;
    }

    /// @dev No proof of possession here: the wallet's liveness check and dry
    ///      run protect funds before deployment (§16.2). The ECDSA leg must
    ///      be on at creation (§7.3); only rotate can turn it off.
    constructor(address verifier, bytes memory pqKey, address ecdsaSigner, uint256 keyGeneration) {
        _checkKeys(verifier, pqKey);
        if (ecdsaSigner == address(0)) revert BadKey();
        _verifier = verifier;
        _pqKey = pqKey;
        _ecdsaSigner = ecdsaSigner;
        _keyGeneration = keyGeneration;
        // A lock left at 0 would make every execute revert, for good.
        _lock = 1;
    }

    /// @notice Plain LAX transfers. Reads no storage and calls nothing, so it
    ///         fits transfer()'s 2,300-gas stipend with the account cold.
    receive() external payable {
        emit Received(msg.sender, msg.value);
    }

    // ---- execute (§7.5, normative order) ----

    /// @notice Runs a signed intent and pays whoever submitted it.
    /// @return success Whether the batch ran (an empty batch, a cancel, always does).
    /// @return payout What was paid to the submitter.
    function execute(
        Call[] calldata calls,
        uint256 nonce_,
        uint256 deadline,
        uint256 callsGas,
        uint256 baseGas,
        uint256 maxGasPrice,
        uint256 maxRefund,
        uint256 relayerFee,
        address refundReceiver,
        bytes calldata pqSig,
        bytes calldata ecdsaSig
    ) external returns (bool success, uint256 payout) {
        // 1.
        uint256 gasStart = gasleft();
        // 2.
        if (_lock != 1) revert Reentrant();
        _lock = 2;
        // 3. With these bounds nothing below can overflow.
        if (nonce_ != _nonce) revert BadNonce();
        if (block.timestamp > deadline) revert Expired();
        if (
            callsGas > 2 ** 32 || baseGas > 2 ** 32 || maxGasPrice == 0 || maxGasPrice > 2 ** 64 || maxRefund > 2 ** 128
                || relayerFee > 2 ** 128
        ) revert BadParams();
        // 4. Before the expensive verification, so simulations catch it.
        uint256 reserve = maxRefund + relayerFee;
        if (address(this).balance < reserve) revert CannotPay();
        // 5.
        bytes32 digest = _hashTyped(
            keccak256(
                abi.encode(
                    EXECUTE_TYPEHASH,
                    _hashCalls(calls),
                    nonce_,
                    deadline,
                    callsGas,
                    baseGas,
                    maxGasPrice,
                    maxRefund,
                    relayerFee,
                    refundReceiver
                )
            )
        );
        // 6. ECDSA first: 3k gas, so bad submissions fail cheaply.
        address ecdsaSigner_ = _ecdsaSigner;
        if (ecdsaSigner_ != address(0) && !_ecdsaValid(digest, ecdsaSig, ecdsaSigner_)) revert BadEcdsaSig();
        // 7.
        if (!_pqValid(_verifier, _pqKey, digest, pqSig)) revert BadPqSig();
        // 8.
        _nonce = nonce_ + 1;
        // 9.
        bytes memory failure;
        if (calls.length == 0) {
            success = true;
        } else {
            (success, failure) = _runBatch(calls, reserve, callsGas);
        }
        // 10.
        {
            uint256 price = tx.gasprice < maxGasPrice ? tx.gasprice : maxGasPrice;
            uint256 cost = (gasStart - gasleft() + baseGas) * price;
            payout = (cost < maxRefund ? cost : maxRefund) + relayerFee;
        }
        address receiver = refundReceiver != address(0) ? refundReceiver : tx.origin;
        bool ok;
        assembly ("memory-safe") {
            ok := call(PAYOUT_GAS, receiver, payout, 0, 0, 0, 0)
        }
        // 11.
        emit Executed(nonce_, digest, success, failure);
        emit Refunded(receiver, payout, ok);
        _lock = 1;
    }

    /// @dev Step 9: the batch as a self-call with exactly callsGas, after
    ///      the calls are copied (their memory paid for) and right after
    ///      Safe's gas check, so a submitter can't starve the batch and
    ///      still use up the nonce. At most 256 bytes of a failure are kept.
    function _runBatch(Call[] calldata calls, uint256 reserve, uint256 callsGas)
        private
        returns (bool success, bytes memory failure)
    {
        bytes memory data = abi.encodeCall(this.executeBatch, (calls, reserve));
        uint256 scaled = callsGas * 64 / 63;
        uint256 floor = callsGas + 2_500;
        if (gasleft() < (scaled > floor ? scaled : floor) + 500 + POST_GAS) revert InsufficientGas();
        assembly ("memory-safe") {
            success := call(callsGas, address(), 0, add(data, 0x20), mload(data), 0, 0)
        }
        if (!success) {
            assembly ("memory-safe") {
                let n := returndatasize()
                if gt(n, FAILURE_OUTER) { n := FAILURE_OUTER }
                failure := mload(0x40)
                mstore(failure, n)
                returndatacopy(add(failure, 0x20), 0, n)
                mstore(0x40, add(add(failure, 0x20), and(add(n, 31), not(31))))
            }
        }
    }

    /// @notice Runs a batch's calls in order. Only the account itself can
    ///         call it, from execute. Any failing call reverts the whole
    ///         batch with CallFailed(index, first 128 bytes of its error);
    ///         so does a batch that leaves less than the payout reserve.
    function executeBatch(Call[] calldata calls, uint256 reserve) external onlySelf {
        for (uint256 i = 0; i < calls.length; ++i) {
            Call calldata c = calls[i];
            address target = c.target;
            uint256 value = c.value;
            bytes calldata data = c.data;
            bool ok;
            assembly ("memory-safe") {
                let p := mload(0x40)
                calldatacopy(p, data.offset, data.length)
                ok := call(gas(), target, value, p, data.length, 0, 0)
            }
            if (!ok) {
                bytes memory reason;
                assembly ("memory-safe") {
                    let n := returndatasize()
                    if gt(n, FAILURE_INNER) { n := FAILURE_INNER }
                    reason := mload(0x40)
                    mstore(reason, n)
                    returndatacopy(add(reason, 0x20), 0, n)
                    mstore(0x40, add(add(reason, 0x20), and(add(n, 31), not(31))))
                }
                revert CallFailed(i, reason);
            }
        }
        if (address(this).balance < reserve) revert ReserveSpent();
    }

    // ---- Self-only administration ----

    /// @notice Changes the keys and verifier, never the address. The new
    ///         keys must sign Rotate(nonce, ...) for the nonce of the execute
    ///         carrying this call, which execute has already incremented, so
    ///         it is nonce() - 1 here. A zero newEcdsaSigner turns the ECDSA
    ///         leg off.
    function rotate(
        address newVerifier,
        bytes calldata newPqKey,
        address newEcdsaSigner,
        uint256 newKeyGeneration,
        bytes calldata newPqSig,
        bytes calldata newEcdsaSig
    ) external onlySelf {
        _checkKeys(newVerifier, newPqKey);
        bytes32 pqKeyHash = keccak256(newPqKey);
        bytes32 digest = _hashTyped(
            keccak256(abi.encode(ROTATE_TYPEHASH, _nonce - 1, newVerifier, pqKeyHash, newEcdsaSigner, newKeyGeneration))
        );
        if (!_pqValid(newVerifier, newPqKey, digest, newPqSig)) revert BadRotationSig();
        if (newEcdsaSigner != address(0) && !_ecdsaValid(digest, newEcdsaSig, newEcdsaSigner)) {
            revert BadRotationSig();
        }
        _verifier = newVerifier;
        _pqKey = newPqKey;
        _ecdsaSigner = newEcdsaSigner;
        _keyGeneration = newKeyGeneration;
        emit Rotated(pqKeyHash, newEcdsaSigner, newVerifier, newPqKey, newKeyGeneration);
    }

    // ---- Token callbacks and interfaces ----

    function onERC721Received(address, address, uint256, bytes calldata) external pure returns (bytes4) {
        return 0x150b7a02;
    }

    function onERC1155Received(address, address, uint256, uint256, bytes calldata) external pure returns (bytes4) {
        return 0xf23a6e61;
    }

    function onERC1155BatchReceived(address, address, uint256[] calldata, uint256[] calldata, bytes calldata)
        external
        pure
        returns (bytes4)
    {
        return 0xbc197c81;
    }

    /// @notice ERC-165, ERC-721 receiver and ERC-1155 receiver. Not ERC-1271.
    function supportsInterface(bytes4 id) external pure returns (bool) {
        return id == 0x01ffc9a7 || id == 0x150b7a02 || id == 0x4e2312e0;
    }

    /// @notice No ERC-1271 in version 1 (§7.8): a valid one can move tokens
    ///         through permits, and can't be revoked by the nonce.
    function isValidSignature(bytes32, bytes calldata) external pure returns (bytes4) {
        return 0xffffffff;
    }

    // ---- Views ----

    function nonce() external view returns (uint256) {
        return _nonce;
    }

    function signer()
        external
        view
        returns (address verifier, bytes memory pqKey, address ecdsaSigner, uint256 keyGeneration)
    {
        return (_verifier, _pqKey, _ecdsaSigner, _keyGeneration);
    }

    function domainSeparator() public view returns (bytes32) {
        return keccak256(abi.encode(DOMAIN_TYPEHASH, NAME_HASH, VERSION_HASH, block.chainid, address(this)));
    }

    /// @notice EIP-5267.
    function eip712Domain()
        external
        view
        returns (
            bytes1 fields,
            string memory name,
            string memory version,
            uint256 chainId,
            address verifyingContract,
            bytes32 salt,
            uint256[] memory extensions
        )
    {
        return (0x0f, "Parallax PQ Account", "1", block.chainid, address(this), bytes32(0), new uint256[](0));
    }

    // ---- Internals ----

    function _checkKeys(address verifier, bytes memory pqKey) private view {
        if (verifier.code.length == 0) revert BadVerifier();
        (bool ok, bytes memory ret) = verifier.staticcall(abi.encodeCall(IKeyCheck.validKey, (pqKey)));
        if (!ok || ret.length != 32) revert BadVerifier();
        uint256 valid = abi.decode(ret, (uint256));
        if (valid > 1) revert BadVerifier();
        if (valid == 0) revert BadKey();
    }

    /// @dev The domain separator is computed from block.chainid and this
    ///      address on every call, never cached.
    function _hashTyped(bytes32 structHash) private view returns (bytes32) {
        return keccak256(abi.encodePacked(hex"1901", domainSeparator(), structHash));
    }

    function _hashCalls(Call[] calldata calls) private pure returns (bytes32) {
        bytes32[] memory hashes = new bytes32[](calls.length);
        for (uint256 i = 0; i < calls.length; ++i) {
            hashes[i] = keccak256(abi.encode(CALL_TYPEHASH, calls[i].target, calls[i].value, keccak256(calls[i].data)));
        }
        return keccak256(abi.encodePacked(hashes));
    }

    /// @dev 65 bytes r || s || v, v in {27, 28}, s at most n/2, recovering
    ///      to `expected`, never to address(0) (§5.2).
    function _ecdsaValid(bytes32 digest, bytes calldata sig, address expected) private pure returns (bool) {
        if (sig.length != 65) return false;
        bytes32 r = bytes32(sig[0:32]);
        bytes32 s = bytes32(sig[32:64]);
        uint8 v = uint8(sig[64]);
        if (uint256(s) > SECP256K1_HALF_N || (v != 27 && v != 28)) return false;
        address got = ecrecover(digest, v, r, s);
        return got != address(0) && got == expected;
    }

    /// @dev STATICCALL verify(key, digest, sig): it must succeed and return
    ///      exactly one word, the ERC-7913 magic left-aligned. Only that word
    ///      is ever copied, whatever the verifier returns.
    function _pqValid(address verifier, bytes memory key, bytes32 digest, bytes calldata sig)
        private
        view
        returns (bool valid)
    {
        bytes memory data = abi.encodeCall(IERC7913SignatureVerifier.verify, (key, digest, sig));
        assembly ("memory-safe") {
            let ok := staticcall(gas(), verifier, add(data, 0x20), mload(data), 0, 0)
            if and(ok, eq(returndatasize(), 32)) {
                returndatacopy(0, 0, 32)
                valid := eq(mload(0), ERC7913_MAGIC_WORD)
            }
        }
    }
}
