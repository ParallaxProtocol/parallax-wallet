// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Script} from "forge-std/Script.sol";
import {VmSafe} from "forge-std/Vm.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {PQAccountFactory} from "../src/PQAccountFactory.sol";
import {ISlhDsaSha2_128sVerifier} from "../src/interfaces/ISlhDsaSha2_128sVerifier.sol";
import {VerifierCode} from "./VerifierCode.sol";

/// Deploys the verifier and the factory, and writes the chain's deployment
/// list (docs/virtual-sphincsplus-spec.md §17) to deployments/<chainId>.json:
/// what the wallet and relayers pin, and check against the chain before use.
/// The file is the list format itself, {"version":1,"entries":[…]}. A dry
/// run (no --broadcast) writes nothing: its addresses are only predictions.
///
///   forge script script/Deploy.s.sol --rpc-url <url> --account <keystore> \
///     --sender <address> --legacy --slow --broadcast
contract Deploy is Script {
    function run() external returns (address verifier, address factory) {
        bytes memory verifierCode = VerifierCode.creationCode(vm);
        vm.startBroadcast();
        verifier = VerifierCode.deployCreation(verifierCode);
        factory = address(new PQAccountFactory());
        vm.stopBroadcast();
        if (!vm.isContext(VmSafe.ForgeContext.ScriptDryRun)) writeList(verifier, factory);
    }

    function writeList(address verifier, address factory) public {
        string memory k = "entry";
        vm.serializeUint(k, "chainId", block.chainid);
        vm.serializeAddress(k, "factory", factory);
        vm.serializeBytes32(k, "factoryCodeHash", factory.codehash);
        vm.serializeAddress(k, "verifier", verifier);
        vm.serializeBytes32(k, "verifierCodeHash", verifier.codehash);
        vm.serializeAddress(k, "helpers", new address[](0));
        vm.serializeBytes32(k, "accountCodeHash", keccak256(type(PQAccount).runtimeCode));
        vm.serializeBytes(k, "accountCreationCode", type(PQAccount).creationCode);
        vm.serializeString(k, "keyType", "SLH-DSA-SHA2-128s");
        vm.serializeUint(k, "verifyGasBound", ISlhDsaSha2_128sVerifier(verifier).VERIFY_GAS_BOUND());
        string memory entry = vm.serializeString(k, "deprecated", "");
        vm.writeFile(
            string.concat("deployments/", vm.toString(block.chainid), ".json"),
            string.concat('{"version":1,"entries":[', entry, "]}\n")
        );
    }
}
