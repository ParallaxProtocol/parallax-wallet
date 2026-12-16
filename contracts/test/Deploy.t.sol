// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Test} from "forge-std/Test.sol";
import {Deploy} from "../script/Deploy.s.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {PQAccountFactory} from "../src/PQAccountFactory.sol";

/// The deployment list (one entry) describes what was deployed, and an account's
/// address can be predicted from it alone, without eth_call (§17).
contract DeployTest is Test {
    function test_EntryMatchesChain() public {
        vm.chainId(31337);
        Deploy d = new Deploy();
        (address verifier, address factory) = d.run();
        string memory json = vm.readFile("deployments/31337.json");
        assertEq(vm.parseJsonUint(json, ".version"), 1);
        assertEq(vm.parseJsonAddress(json, ".entries[0].factory"), factory);
        assertEq(vm.parseJsonBytes32(json, ".entries[0].factoryCodeHash"), factory.codehash);
        assertEq(vm.parseJsonAddress(json, ".entries[0].verifier"), verifier);
        assertEq(vm.parseJsonBytes32(json, ".entries[0].verifierCodeHash"), verifier.codehash);
        assertEq(vm.parseJsonUint(json, ".entries[0].verifyGasBound"), 950_000);

        bytes memory pk = abi.encodePacked(keccak256("k"));
        address signer = makeAddr("signer");
        bytes memory creation = vm.parseJsonBytes(json, ".entries[0].accountCreationCode");
        bytes32 initHash = keccak256(bytes.concat(creation, abi.encode(verifier, pk, signer, uint256(0))));
        address predicted = vm.computeCreate2Address(bytes32(0), initHash, factory);
        address deployed = PQAccountFactory(factory).deploy(verifier, pk, signer, 0);
        assertEq(predicted, deployed);
        assertEq(deployed.codehash, vm.parseJsonBytes32(json, ".entries[0].accountCodeHash"));
        vm.removeFile("deployments/31337.json");
    }
}
