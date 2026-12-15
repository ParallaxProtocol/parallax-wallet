# Proofs of the verifier's word arithmetic

Lean 4 proofs that the bit tricks in `../src/SlhDsaSha2_128sVerifier.yul`
compute what FIPS 205 defines, for every input. Each is proved by
`bv_decide`, which reduces the statement to SAT. The tests sample inputs;
these cover all of them.

```sh
lake build           # needs elan; the toolchain is pinned in lean-toolchain
./check-sync.sh
```

or `make proofs` from `contracts/`. CI runs both.

| File                          | What it proves                                                                                                                                                                                                                                                          |
| ----------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `VerifierProofs/Fips205.lean` | No theorems: FIPS 205's definitions (byte strings, `toInt`, `base_2b`, Algorithm 8's digits and checksum, `ADRS` and `ADRSc`), written from the standard.                                                                                                               |
| `VerifierProofs/Wots.lean`    | The checksum summed without a loop is Algorithm 8's; the 35 chain lengths the chain loop reads are FIPS 205's digits; no node needs more than 510 chain steps a layer; the forced worst case `VERIFY_GAS_BOUND` is measured on is exactly that maximum.                 |
| `VerifierProofs/Digest.lean`  | `md`, `idx_tree` and `idx_leaf` are Algorithm 20's byte fields and reductions; the 14 FORS indices are `base_2b(md, 12, 14)`.                                                                                                                                           |
| `VerifierProofs/Adrs.lean`    | Every compressed address the verifier writes (FORS_TREE, FORS_ROOTS, WOTS_HASH with its hash-address byte, WOTS_PK, TREE) is FIPS 205's `ADRSc` of the address the standard sets there, and leaves `PK.seed`'s padding zero; stepping a tree index up is a shift right. |
| `VerifierProofs/Memory.lean`  | The node and authentication-path node are hashed in the order the index bit sets; `H_msg`'s two inputs are laid out as FIPS 205 defines them; the final comparison covers all 128 bits of `PK.root`; strict decoding's bounds check can't wrap around.                  |

## What they don't cover

- **The transcription.** Each proof restates Yul lines by hand.
  `check-sync.sh` fails unless every line listed in `modelled-lines.txt` is
  still in the source verbatim, so a change can't silently leave a proof
  describing old code. Whether a restatement matches its line is checked by
  review.
- **FIPS 205's definitions** in `Fips205.lean` are written from the standard
  and checked by review and by the tests (NIST's vectors), not proved.
- **The algorithm as a whole**: that the verifier calls these pieces in
  FIPS 205's order, chains and trees included. The test suite covers that:
  NIST's vectors, three independent signers, a reference implementation and
  mutation tests. SHA-256 is the precompile's.
