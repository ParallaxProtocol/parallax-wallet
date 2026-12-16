import { useNode } from "./live";
import { openExternal } from "./api";

/** The public block explorer (Blockscout), for mainnet's transactions and blocks. */
const EXPLORER = "https://explorer.parallaxprotocol.org";

/** Mainnet's chain ID: the only chain the explorer shows. */
const MAINNET = 2110;

/**
 * useExplorer opens a transaction or a block in the public explorer, in
 * the system's browser; null on any other chain (the development chain's
 * aren't there).
 */
export function useExplorer() {
  const node = useNode();
  if (node?.chainId !== MAINNET) return null;
  return {
    tx: (hash: string) => openExternal(`${EXPLORER}/tx/${hash}`),
    block: (n: number) => openExternal(`${EXPLORER}/block/${n}`),
  };
}
