// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Test} from "forge-std/Test.sol";
import {Deploy} from "../script/Deploy.s.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {PQAccountFactory} from "../src/PQAccountFactory.sol";

/// The deployment-list entry describes what was deployed, and an account's
/// address can be predicted from it alone, without eth_call (§7.5).
contract DeployTest is Test {
    function test_EntryMatchesChain() public {
        vm.chainId(31337);
        Deploy d = new Deploy();
        (address verifier, address factory) = d.run();
        string memory json = vm.readFile("deployments/31337.json");
        assertEq(vm.parseJsonAddress(json, ".factory"), factory);
        assertEq(vm.parseJsonBytes32(json, ".factoryCodeHash"), factory.codehash);
        assertEq(vm.parseJsonAddress(json, ".verifier"), verifier);
        assertEq(vm.parseJsonBytes32(json, ".verifierCodeHash"), verifier.codehash);
        assertEq(vm.parseJsonUint(json, ".verifyGasBound"), 1_570_000);

        bytes memory pk = abi.encodePacked(keccak256("k"));
        address signer = makeAddr("signer");
        bytes memory creation = vm.parseJsonBytes(json, ".accountCreationCode");
        bytes32 initHash = keccak256(bytes.concat(creation, abi.encode(verifier, pk, signer, uint256(0))));
        address predicted = vm.computeCreate2Address(bytes32(0), initHash, factory);
        address deployed = PQAccountFactory(factory).deploy(verifier, pk, signer, 0);
        assertEq(predicted, deployed);
        assertEq(deployed.codehash, vm.parseJsonBytes32(json, ".accountCodeHash"));
        vm.removeFile("deployments/31337.json");
    }
}
