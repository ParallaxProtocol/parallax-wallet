// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.30;

/// Fast stand-in for the SLH-DSA verifier: a signature is valid iff it is
/// keccak256(key || hash). The account can't tell the difference.
contract MockVerifier {
    /// The real verifier's: 32 to 287 bytes.
    function validKey(bytes calldata key) external pure returns (bool) {
        return key.length >= 32 && key.length <= 287;
    }

    function verify(bytes calldata key, bytes32 hash, bytes calldata sig) external pure returns (bytes4) {
        if (sig.length == 32 && bytes32(sig) == keccak256(abi.encodePacked(key, hash))) return 0x024ad318;
        return 0xffffffff;
    }
}

/// A verifier with a configurable failure.
contract BadVerifier {
    enum Mode {
        Revert,
        BurnGas,
        ReturnShort,
        ReturnLong,
        WrongWord,
        RightAligned,
        AlwaysMagic
    }

    Mode public immutable mode;
    uint256 public immutable len;

    constructor(Mode m, uint256 keyLen) {
        mode = m;
        len = keyLen;
    }

    function validKey(bytes calldata key) external view returns (bool) {
        return key.length == len;
    }

    function verify(bytes calldata, bytes32, bytes calldata) external view returns (bytes4) {
        Mode m = mode;
        if (m == Mode.Revert) revert("no");
        if (m == Mode.BurnGas) {
            while (true) {}
        }
        if (m == Mode.ReturnShort) {
            assembly {
                mstore(0, shl(224, 0x024ad318))
                return(0, 4)
            }
        }
        if (m == Mode.ReturnLong) {
            assembly {
                mstore(0, shl(224, 0x024ad318))
                mstore(32, 0)
                return(0, 64)
            }
        }
        if (m == Mode.WrongWord) {
            assembly {
                mstore(0, or(shl(224, 0x024ad318), 1))
                return(0, 32)
            }
        }
        if (m == Mode.RightAligned) {
            assembly {
                mstore(0, 0x024ad318)
                return(0, 32)
            }
        }
        return 0x024ad318;
    }
}

/// validKey answers a word that isn't a bool.
contract OddKeyCheck {
    function validKey(bytes calldata) external pure returns (uint256) {
        return 2;
    }

    function verify(bytes calldata, bytes32, bytes calldata) external pure returns (bytes4) {
        return 0x024ad318;
    }
}

contract NoKeyCheck {
    function verify(bytes calldata, bytes32, bytes calldata) external pure returns (bytes4) {
        return 0x024ad318;
    }
}

/// Targets and payees for batches and payouts.
contract Recorder {
    uint256 public calls;
    uint256 public received;
    bytes public lastData;

    function hit(bytes calldata d) external payable {
        calls++;
        received += msg.value;
        lastData = d;
    }

    receive() external payable {
        received += msg.value;
    }
}

contract Reverter {
    function fail(uint256 size) external pure {
        assembly {
            mstore(0, 0xdeadbeef)
            revert(0, size)
        }
    }

    receive() external payable {
        revert("no thanks");
    }
}

contract GasBurner {
    receive() external payable {
        while (true) {}
    }

    function burn() external pure {
        while (true) {}
    }
}

/// Pays the account with Solidity's transfer() (2,300-gas stipend).
contract StipendSender {
    function send(address payable to) external payable {
        to.transfer(msg.value);
    }
}

/// Calls back into the account from a batch or a payout.
contract Reenterer {
    address public target;
    bytes public payload;
    bool public lastOk;
    bytes public lastRet;

    function arm(address t, bytes calldata p) external {
        target = t;
        payload = p;
    }

    function poke() external {
        (lastOk, lastRet) = target.call(payload);
        require(lastOk, "reentry failed");
    }

    receive() external payable {
        if (target != address(0)) (lastOk, lastRet) = target.call(payload);
    }
}

/// An ERC-20 that returns false instead of reverting.
contract FalseToken {
    mapping(address => uint256) public balanceOf;

    function mint(address to, uint256 v) external {
        balanceOf[to] += v;
    }

    function transfer(address, uint256) external pure returns (bool) {
        return false;
    }
}
