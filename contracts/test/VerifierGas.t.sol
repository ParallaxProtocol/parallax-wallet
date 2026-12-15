// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {SlhDsaWorstCase} from "./utils/SlhDsaWorstCase.sol";

/// The production verifier's wrapper, around the worst-case copy of the
/// library: identical apart from every chain running its full length.
contract WorstCaseVerifier {
    bytes internal constant CONTEXT = "parallax-pq-account/v1";

    function verify(bytes calldata key, bytes32 hash, bytes calldata signature) external view returns (bytes4) {
        if (key.length != 32 || signature.length != 7856) return 0xffffffff;
        bytes memory mPrime = abi.encodePacked(uint8(0), uint8(CONTEXT.length), CONTEXT, hash);
        return SlhDsaWorstCase.verifyInternal(SlhDsaWorstCase.sha2_128s(), bytes32(key), mPrime, signature)
            ? bytes4(0x024ad318)
            : bytes4(0xffffffff);
    }
}

/// VERIFY_GAS_BOUND is the true worst case (docs/virtual-sphincsplus-spec.md §8):
/// measured with every chain forced to its full length, cold, as the
/// account calls it.
contract VerifierGasTest is Base {
    bytes seed = hex"030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303";

    function test_VerifyGasBound() public {
        WorstCaseVerifier w = new WorstCaseVerifier();
        bytes memory pk = slhPk(seed);
        bytes32 d = keccak256("worst");
        bytes memory sig = slhSign(seed, d);
        uint256 worst;
        for (uint256 i; i < 3; ++i) {
            vm.cool(address(w));
            uint256 g = gasleft();
            w.verify(pk, d, sig);
            g -= gasleft();
            if (g > worst) worst = g;
        }
        vm.cool(address(slh));
        uint256 real = gasleft();
        slh.verify(pk, d, sig);
        real = gasleft() > real ? 0 : real - gasleft();
        emit log_named_uint("worst-case verify gas (forced full chains)", worst);
        emit log_named_uint("this signature's real gas", real);
        emit log_named_uint("VERIFY_GAS_BOUND", slh.VERIFY_GAS_BOUND());
        assertGe(slh.VERIFY_GAS_BOUND(), worst, "VERIFY_GAS_BOUND below the measured worst case");
        assertLe(slh.VERIFY_GAS_BOUND(), worst * 102 / 100, "VERIFY_GAS_BOUND more than 2% above the worst case");
        assertLt(real, worst, "a real signature cost more than the forced worst case");
    }
}
