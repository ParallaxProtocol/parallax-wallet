/**
 * FINAL_DEPTH is how deep a block must be before what's in it counts as
 * final: 12 blocks, about two hours. One pool mines most of Parallax's
 * blocks and could replace recent ones (PQ-ACCOUNT-SPEC.md §8.7); the
 * backend keeps sends for resending as long (backend/resubmit.go).
 */
export const FINAL_DEPTH = 12;

/** confirmationsOf is how deep a block is under a head, counting itself; 0 above it. */
export function confirmationsOf(block: number, head: number): number {
  return block <= 0 || head < block ? 0 : head - block + 1;
}
