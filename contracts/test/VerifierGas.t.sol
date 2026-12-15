// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {ISlhDsaSha2_128sVerifier} from "../src/interfaces/ISlhDsaSha2_128sVerifier.sol";
import {VerifierCode} from "../script/VerifierCode.sol";

/// VERIFY_GAS_BOUND is the true worst case (docs/virtual-sphincsplus-spec.md §8):
/// measured on the verifier's copy with every chain forced to its full
/// length (test/utils/VerifierCopies.json, script/gen-test-copies.sh),
/// cold, as a contract calls it.
contract VerifierGasTest is Base {
    bytes seed = hex"030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303";

    function test_VerifyGasBound() public {
        ISlhDsaSha2_128sVerifier w = ISlhDsaSha2_128sVerifier(
            VerifierCode.deployCreation(vm.parseJsonBytes(vm.readFile("test/utils/VerifierCopies.json"), ".worstCase"))
        );
        bytes memory pk = slhPk(seed);
        uint256 worst;
        uint256 real;
        for (uint256 i; i < 4; ++i) {
            bytes32 d = keccak256(abi.encode("worst", i));
            bytes memory sig = slhSign(seed, d);
            vm.cool(address(w));
            uint256 g = gasleft();
            w.verify(pk, d, sig);
            g -= gasleft();
            if (g > worst) worst = g;
            vm.cool(address(slh));
            uint256 r = gasleft();
            assertEq(slh.verify(pk, d, sig), bytes4(0x024ad318));
            r -= gasleft();
            if (r > real) real = r;
        }
        emit log_named_uint("worst-case verify gas (forced full chains)", worst);
        emit log_named_uint("most a real signature here cost", real);
        emit log_named_uint("VERIFY_GAS_BOUND", slh.VERIFY_GAS_BOUND());
        assertGe(slh.VERIFY_GAS_BOUND(), worst, "VERIFY_GAS_BOUND below the measured worst case");
        assertLe(slh.VERIFY_GAS_BOUND(), worst * 102 / 100, "VERIFY_GAS_BOUND more than 2% above the worst case");
        assertLt(real, worst, "a real signature cost more than the forced worst case");
    }
}
