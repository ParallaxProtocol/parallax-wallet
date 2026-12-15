// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

import {Base} from "./utils/Base.sol";
import {PQAccount} from "../src/PQAccount.sol";
import {PQAccountFactory} from "../src/PQAccountFactory.sol";

/// docs/virtual-sphincsplus-spec.md §9.
contract PQAccountFactoryTest is Base {
    event AccountDeployed(address indexed account, address verifier, bytes pqKey, address ecdsaSigner);
    event Received(address indexed from, uint256 value);

    function test_PredictMatchesDeploy() public {
        address p = factory.predict(address(mock), mockKey, ecdsaAddr, 3);
        assertEq(p.code.length, 0);
        vm.expectEmit(address(factory));
        emit AccountDeployed(p, address(mock), mockKey, ecdsaAddr);
        address a = factory.deploy(address(mock), mockKey, ecdsaAddr, 3);
        assertEq(a, p);
        assertGt(a.code.length, 0);
    }

    function test_PredictMatchesCreate2Formula() public view {
        bytes memory init =
            abi.encodePacked(type(PQAccount).creationCode, abi.encode(address(mock), mockKey, ecdsaAddr, uint256(9)));
        address want = vm.computeCreate2Address(bytes32(0), keccak256(init), address(factory));
        assertEq(factory.predict(address(mock), mockKey, ecdsaAddr, 9), want);
    }

    function test_EveryInputChangesTheAddress() public {
        address base = factory.predict(address(mock), mockKey, ecdsaAddr, 0);
        assertTrue(factory.predict(address(slh), mockKey, ecdsaAddr, 0) != base);
        assertTrue(factory.predict(address(mock), abi.encodePacked(keccak256("k2")), ecdsaAddr, 0) != base);
        assertTrue(factory.predict(address(mock), mockKey, makeAddr("e2"), 0) != base);
        assertTrue(factory.predict(address(mock), mockKey, ecdsaAddr, 1) != base);
        assertTrue(new PQAccountFactory().predict(address(mock), mockKey, ecdsaAddr, 0) != base, "factory address");
    }

    function test_DeployIdempotent() public {
        address a = factory.deploy(address(mock), mockKey, ecdsaAddr, 0);
        vm.recordLogs();
        address b = factory.deploy(address(mock), mockKey, ecdsaAddr, 0);
        assertEq(a, b);
        assertEq(vm.getRecordedLogs().length, 0, "no second AccountDeployed");
    }

    function test_DeployAndFund() public {
        address p = factory.predict(address(mock), mockKey, ecdsaAddr, 0);
        vm.expectEmit(p);
        emit Received(address(factory), 2 ether);
        address a = factory.deployAndFund{value: 2 ether}(address(mock), mockKey, ecdsaAddr, 0);
        assertEq(a.balance, 2 ether);
        assertEq(address(factory).balance, 0);
        // Funding an existing account just forwards.
        factory.deployAndFund{value: 1 ether}(address(mock), mockKey, ecdsaAddr, 0);
        assertEq(a.balance, 3 ether);
        // Zero value deploys without a Received event.
        vm.recordLogs();
        address z = factory.deployAndFund(address(mock), mockKey, ecdsaAddr, 5);
        assertEq(z.balance, 0);
        assertEq(vm.getRecordedLogs().length, 1, "AccountDeployed only");
    }

    function test_ConstructorRevertBubbles() public {
        vm.expectRevert(PQAccount.BadVerifier.selector);
        factory.deploy(makeAddr("no code"), mockKey, ecdsaAddr, 0);
        vm.expectRevert(PQAccount.BadKey.selector);
        factory.deployAndFund{value: 1}(address(mock), mockKey, address(0), 0);
        vm.expectRevert(PQAccount.BadKey.selector);
        factory.deploy(address(mock), hex"01", ecdsaAddr, 0);
    }

    function test_SameRuntimeCodeHash() public {
        address a = factory.deploy(address(mock), mockKey, ecdsaAddr, 0);
        address b = factory.deploy(address(slh), abi.encodePacked(keccak256("other")), makeAddr("x"), 42);
        assertEq(a.codehash, b.codehash, "relayers recognise accounts by one code hash");
    }

    function testFuzz_Predict(bytes32 key, address signer, uint256 gen) public {
        vm.assume(signer != address(0));
        bytes memory k = abi.encodePacked(key);
        address p = factory.predict(address(mock), k, signer, gen);
        assertEq(factory.deploy(address(mock), k, signer, gen), p);
    }
}
