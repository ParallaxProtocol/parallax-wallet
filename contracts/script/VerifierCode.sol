// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Vm} from "forge-std/Vm.sol";

/// The verifier is a Yul object (src/SlhDsaSha2_128sVerifier.yul), which
/// Solidity can't `new`, and whose artifact Forge's deployCode can't read
/// (it has no ABI): this deploys its creation code from the build output.
library VerifierCode {
    string internal constant ARTIFACT = "out/SlhDsaSha2_128sVerifier.yul/SlhDsaSha2_128sVerifier.json";

    function creationCode(Vm vm) internal view returns (bytes memory) {
        return vm.parseJsonBytes(vm.readFile(ARTIFACT), ".bytecode.object");
    }

    function deploy(Vm vm) internal returns (address verifier) {
        verifier = deployCreation(creationCode(vm));
    }

    function deployCreation(bytes memory code) internal returns (address deployed) {
        assembly ("memory-safe") {
            deployed := create(0, add(code, 0x20), mload(code))
        }
        require(deployed != address(0), "verifier deployment failed");
    }
}
