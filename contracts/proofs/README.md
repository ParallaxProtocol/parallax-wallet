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

| File                          | What it proves                                                                                                                                                                                                                                                                                                                                                                             |
| ----------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `VerifierProofs/Fips205.lean` | No theorems: FIPS 205's definitions (byte strings, `toInt`, `base_2b`, Algorithm 8's digits and checksum, `ADRS` and `ADRSc`), written from the standard.                                                                                                                                                                                                                                  |
| `VerifierProofs/Wots.lean`    | The checksum (its sum taken mod 65535) is Algorithm 8's; each chain's entry offset into its raw bytecode is (16 · d + 19) mod 256 for its FIPS 205 digit d, and chain 32's jump condition is its digit; no node needs more than 510 chain steps a layer; the forced worst case `VERIFY_GAS_BOUND` is measured on is exactly that maximum.                                                  |
| `VerifierProofs/Digest.lean`  | `md`, `idx_tree` and `idx_leaf` are Algorithm 20's byte fields and reductions; the 14 FORS indices are `base_2b(md, 12, 14)`.                                                                                                                                                                                                                                                              |
| `VerifierProofs/Trees.lean`   | The multiplier that walks a FORS tree or an authentication path gives, at every level and for every leaf, FIPS 205's tree index and the bit that sets the node order; each level's writes (index, authentication node, the hash below) leave exactly that index and order in the buffer H hashes.                                                                                          |
| `VerifierProofs/Adrs.lean`    | Every compressed address the verifier writes (FORS_TREE in each height's buffer, FORS_ROOTS, WOTS_HASH with its chain and hash-address bytes, WOTS_PK, TREE over the FORS buffers) is FIPS 205's `ADRSc` of the address the standard sets there, with `PK.seed`'s padding left zero, in the chains' buffer too, which overlaps the leaf buffer; stepping a tree index up is a shift right. |
| `VerifierProofs/Memory.lean`  | `H_msg`'s two inputs are laid out as FIPS 205 defines them; the final comparison covers all 128 bits of `PK.root`; `verify`'s and `verifyInternal`'s strict decoding can't wrap around.                                                                                                                                                                                                    |

## What they don't cover

- **The transcription.** Each proof restates Yul lines by hand.
  `check-sync.sh` fails unless every line listed in `modelled-lines.txt` is
  still in the source verbatim, so a change can't silently leave a proof
  describing old code. Whether a restatement matches its line is checked by
  review.
- **FIPS 205's definitions** in `Fips205.lean` are written from the standard
  and checked by review and by the tests (NIST's vectors), not proved.
- **The raw bytecode of the chains.** It isn't Yul, so it can't be stated
  here. `../script/check_chains.py` holds every byte of it to an
  opcode-level template; the template's layout (offset 16 j + 19 is the step
  with hash address j) is what `Wots.lean`'s entry offsets are proved
  against; the tests run it on every digit.
- **Buffer offsets.** That each level's writes land in the buffer the next
  hash reads (B + 0x52, B + 0x56, B + 0x66 for that level's B), and that the
  buffers don't overlap where it matters, is checked by review and the
  tests, not proved: the proofs take one buffer at a time.
- **The algorithm as a whole**: that the verifier calls these pieces in
  FIPS 205's order, chains and trees included. The test suite covers that:
  NIST's vectors, three independent signers, a reference implementation and
  mutation tests. SHA-256 is the precompile's.
