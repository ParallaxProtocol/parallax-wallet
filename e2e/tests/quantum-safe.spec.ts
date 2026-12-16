import { createHmac, pbkdf2Sync } from "node:crypto";
import type { Locator, Page } from "@playwright/test";
import { test, expect, call, nodeRunning, goTo, FUNDED, OTHER, PASSWORD } from "../fixtures";
import { accountRow, dialog, openSettings, revealedWords, rowAction } from "./helpers/accounts";
import { balance, fillSend, LAX, openSend, sendRaw } from "./helpers/wallet";

// Quantum-safe accounts (docs/virtual-sphincsplus-spec.md): made under a
// new 24-word phrase after checks against the
// development chain's contracts, activated by a payment from another of
// the wallet's accounts, and able to send and receive once that's final.

const PHRASE = "test test test test test test test test test test test junk";

type PQAccount = {
  id: string;
  name: string;
  state: string;
  address: string;
  /** "cancel" for a restored account that must cancel anything pending first, "waiting" until that's final. */
  restore?: string;
};
const accounts = (page: Page) => call<PQAccount[]>(page, "PQAccounts");

/** The account's payment waiting for a block (backend PQIntentView), if any. */
async function waitingPayment(page: Page, id: string) {
  const { intents } = await call<{ intents: { nonce: number; state: string; txHash?: string }[] }>(
    page,
    "PQIntents",
    id,
  );
  return intents.find((i) => i.state === "pending");
}

/** Types back the four words the quantum-safe flow asks for. */
async function answerFour(scope: Locator, words: string[]) {
  const fields = scope.getByLabel(/^Word \d+$/);
  await expect(fields).toHaveCount(4);
  for (const field of await fields.all()) {
    const label = await field.evaluate((el) => document.querySelector(`label[for="${el.id}"]`)?.textContent ?? "");
    await field.fill(words[Number(/\d+/.exec(label)?.[0]) - 1]);
  }
}

/** Seals n blocks on the development chain, which seals one per transaction. */
async function mine(page: Page, n: number) {
  for (let i = 0; i < n; i++) await sendRaw(page, FUNDED.address, OTHER.address, 1n);
}

/**
 * The private key of a quantum-safe account's fee reserve (its gas key),
 * derived from its phrase as another wallet with the phrase could:
 * m/44'/60'/C'/1'/i' (docs/virtual-sphincsplus-spec.md §6.4; backend/pq GasKeyPath), C
 * the chain's ID, i the account's index. BIP-39 and hardened BIP-32 steps
 * need only an HMAC and a sum modulo the curve's order.
 */
function gasKeyOf(phrase: string, chainId: number, index: number): string {
  const order = 0xfffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141n;
  const seed = pbkdf2Sync(phrase.normalize("NFKD"), "mnemonic", 2048, 64, "sha512");
  let i = createHmac("sha512", "Bitcoin seed").update(seed).digest();
  let key = BigInt(`0x${i.subarray(0, 32).toString("hex")}`);
  let chain = i.subarray(32);
  const hardened = 0x80000000;
  for (const step of [44, 60, chainId, 1, index]) {
    const data = Buffer.alloc(37);
    Buffer.from(key.toString(16).padStart(64, "0"), "hex").copy(data, 1);
    data.writeUInt32BE(step + hardened, 33);
    i = createHmac("sha512", chain).update(data).digest();
    key = (BigInt(`0x${i.subarray(0, 32).toString("hex")}`) + key) % order;
    chain = i.subarray(32);
  }
  return `0x${key.toString(16).padStart(64, "0")}`;
}

test("makes a quantum-safe account and activates it from another account, Send and Receive greyed out until then", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await nodeRunning(page);
  // An account with nothing in it, not to be offered to pay the activation
  await call(page, "WalletCreate", "Empty");
  await page.reload();
  await openSettings(page, "Accounts");
  await page.getByRole("button", { name: "Create accounts" }).click();
  // Recommended from launch
  const choice = page.getByRole("button", { name: /^Quantum-safe account/ });
  await expect(choice).toContainText("Recommended");
  await choice.click();
  await expect(page.getByText("Signing messages isn't supported yet")).toBeVisible();
  await page.getByRole("button", { name: "Continue" }).click();

  // 24 words, and no way to put the backup off
  const words = await revealedWords(page.locator("body"));
  expect(words).toHaveLength(24);
  await expect(page.getByRole("button", { name: /later/i })).toHaveCount(0);
  await page.getByRole("button", { name: "I've written it down" }).click();
  await answerFour(page.locator("body"), words);
  await page.getByRole("button", { name: "Create and check" }).click();
  await expect(page.getByText(/is ready to activate/)).toBeVisible({ timeout: 120_000 });

  // One of the wallet's accounts, the one now shown, with its address from the start
  const info = await call<{ selected: string; accounts: { id: string; kind: string; address: string }[] }>(
    page,
    "WalletInfo",
  );
  const listed = info.accounts.find((a) => a.kind === "pq");
  expect(listed?.address).toMatch(/^0x[0-9a-fA-F]{40}$/);
  expect(info.selected).toBe(listed?.id);

  // On to its activation, on its Overview: the card dormant, the activation folded open in it
  await page.getByRole("button", { name: "Activate it" }).click();
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
  await expect(page.getByText("Not activated yet")).toBeVisible();
  // Its address shows from the start, with who can't pay it (21,000-gas senders)
  await expect(page.getByText("Some exchanges and mining pools can't pay this account")).toBeVisible();
  // Messages aren't signed with it: the sidebar greys signing out while it's shown, no link; verifying is no account's
  await expect(page.getByRole("link", { name: "Sign message" })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Verify message" })).toBeVisible();
  await expect(page.getByText(/^[\d.]+ LAX required to activate$/)).toBeVisible();
  await expect(page.getByRole("button", { pressed: true })).toContainText("Main");
  await expect(page.getByRole("button", { name: /Empty/ })).toHaveCount(0);
  await page.getByRole("button", { name: "Review" }).click();
  await expect(page.getByText("Moves into the account")).toBeVisible();
  await expect(page.getByText("Fee reserve top-up")).toBeVisible();
  await expect(page.getByText("Total", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Activate", exact: true }).click();
  // Activating: the card says so until it's final
  await expect(page.getByText(/Activating your account/)).toBeVisible({ timeout: 60_000 });
  await expect.poll(async () => (await accounts(page))[0].state).toBe("deploying");
  // Meanwhile its Send and Receive aren't offered, in the sidebar or on its card
  await expect(page.getByRole("link", { name: "Send", exact: true })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Receive", exact: true })).toHaveCount(0);

  // Final once deep enough (3 by default; 12 here): it sends and receives as any account
  await mine(page, 12);
  await call(page, "PQRefresh");
  await expect.poll(async () => (await accounts(page))[0].state).toBe("deployed");
  const [done] = await accounts(page);
  await page.reload();
  await expect(page.getByText(/At block #/)).toBeVisible();
  await expect(page.getByText("Not activated yet")).toHaveCount(0);
  await goTo(page, "Receive");
  await expect(page.getByText(done.address.slice(2, 6)).first()).toBeVisible();
  await expect(page.getByText("Some exchanges and mining pools can't pay this account")).toBeVisible();
});

test("with no account to pay its activation, offers to make a standard one from its phrase and opens its Receive", async ({
  page,
}) => {
  // PQCreate's checks sign with SLH-DSA, minutes beside the other workers' doing the same, as every test making one allows
  test.setTimeout(240_000);
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [acct] = await accounts(page);
  // The wallet's only standard account gone: nothing here can pay
  await call(page, "WalletRemove", FUNDED.address, PASSWORD);
  await call(page, "WalletSelect", acct.id);
  await page.reload();
  await page.getByRole("button", { name: "Activate account" }).click();
  await expect(page.getByText(/Activation is paid from a standard account/)).toBeVisible();
  await page.getByRole("button", { name: "Create a standard account" }).click();
  // Made from the same phrase, shown, on its Receive
  await expect(page.getByLabel("Your address")).toBeVisible({ timeout: 30_000 });
  const info = await call<{ selected: string; accounts: { id: string; kind: string; seedId: string }[] }>(
    page,
    "WalletInfo",
  );
  const made = info.accounts.find((a) => a.kind === "standard");
  expect(made?.seedId).toBe((await call<{ seedId: string }[]>(page, "PQAccounts"))[0].seedId);
  expect(info.selected).toBe(made?.id);
});

test("adds a Virtual SPHINCS+ account to a phrase in place from its group, and Create accounts makes one only with a new phrase", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await nodeRunning(page);
  await call(page, "WalletCreateSeedWords", "Daily", PHRASE, "", true);
  const seedId = (await call<{ seeds: { id: string }[] }>(page, "WalletInfo")).seeds[0].id;
  await page.reload();

  // Create accounts: a new phrase, with no phrase of the wallet's to pick
  await openSettings(page, "Accounts");
  await page.getByRole("button", { name: "Create accounts" }).click();
  await page.getByRole("button", { name: /^Quantum-safe account/ }).click();
  await expect(page.getByText("Signing messages isn't supported yet")).toBeVisible();
  await expect(page.getByRole("button", { name: /^Use / })).toHaveCount(0);
  // Back to the section: another, then Accounts again
  const nav = page.getByRole("region", { name: "Settings" }).getByRole("navigation", { name: "Settings" });
  await nav.getByRole("button", { name: "General" }).click();
  await nav.getByRole("button", { name: "Accounts" }).click();

  // The phrase's own "New account from this phrase", folded open to its two kinds:
  // made in place, a row in the group while its checks run, then the account's own
  await page.getByRole("button", { name: "New account from this phrase" }).click();
  await page.getByRole("button", { name: /^Quantum-safe account/ }).click();
  // First, once for the phrase: the account is only as safe as every copy of it
  const weak = dialog(page, "Only as safe as this phrase");
  await expect(weak.getByText(/only as safe as every copy of it/)).toBeVisible();
  // A warning: staying as it is is the default
  await expect(weak.getByRole("button", { name: "Cancel" })).toBeFocused();
  await weak.getByRole("button", { name: "Create from this phrase" }).click();
  await expect(page.getByRole("status").filter({ hasText: "Virtual SPHINCS+" })).toBeVisible();
  await expect
    .poll(async () => (await call<{ seedId: string }[]>(page, "PQAccounts")).length, { timeout: 120_000 })
    .toBe(1);
  const [made] = await call<{ id: string; seedId: string; name: string }[]>(page, "PQAccounts");
  expect(made.seedId).toBe(seedId);
  await expect(accountRow(page, made.name)).toContainText("Virtual SPHINCS+");
  await expect(page.getByRole("status").filter({ hasText: "Virtual SPHINCS+" })).toHaveCount(0);
  // Nowhere else: Settings stays at Accounts
  await expect(page.getByRole("heading", { name: "Accounts", level: 2 })).toBeVisible();
});

/** An activated quantum-safe account, made through the backend for a test's setup. */
async function activatedAccount(page: Page): Promise<PQAccount> {
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [acct] = await accounts(page);
  await call(page, "PQActivateFrom", acct.id, FUNDED.address, (5n * LAX).toString(), "");
  await mine(page, 11);
  await call(page, "PQRefresh");
  const [done] = await accounts(page);
  expect(done.state).toBe("deployed");
  return done;
}

test("pays from a quantum-safe account, queues while one waits, and cancels", async ({ page }) => {
  test.setTimeout(240_000);
  const acct = await activatedAccount(page);
  await call(page, "WalletSelect", acct.id);
  await page.reload();
  // Its fee reserve was funded with the activation: nothing to fund
  await expect(page.getByText(/^Fee reserve: [\d.]+ LAX/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Fund fee reserve" })).toHaveCount(0);
  expect(((await accounts(page))[0] as PQAccount & { reserveUnfunded?: boolean }).reserveUnfunded).toBeFalsy();
  await expect(call(page, "PQFundReserveQuote", acct.id, FUNDED.address)).rejects.toThrow(/holds enough/);

  // Blocks held: what's sent waits for one. The Send page, exactly as from
  // any account: details with the fee to choose, then a review with the
  // fee, the total and how the fee is worked out
  await call(page, "DevSetHold", true);
  await openSend(page);
  await expect(page.getByRole("radiogroup", { name: "Network fee" })).toBeVisible();
  await fillSend(page, OTHER.address, "1");
  await page.getByRole("button", { name: "Review" }).click();
  // What it costs is the most it can: the intent reserves its gas bound
  await expect(page.getByText("Total, at most", { exact: true })).toBeVisible();
  // The review's fee row (the form's summary, gone with it, had one too)
  await expect(page.getByRole("term").filter({ hasText: "Network fee" })).toBeVisible();
  await page.getByRole("button", { name: "Technical details" }).click();
  await expect(page.getByText(/ gas at /)).toBeVisible();
  // A payment as any other: nothing to say of where it goes, nor of when it's final
  await expect(page.getByRole("switch")).toHaveCount(0);
  await expect(page.getByText(/Final in about/)).toHaveCount(0);
  await page.getByRole("button", { name: "Sign and send" }).click();
  await expect(page.getByRole("heading", { name: "Sent" })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("1 LAX is on its way")).toBeVisible();
  await expect(page.getByText(/Your node is relaying it/)).toBeVisible();
  await page.getByRole("button", { name: "Done" }).click();
  // On its Overview, in the Pending section as any account's waiting send
  await expect(page.getByRole("heading", { name: "Pending" })).toBeVisible();
  await expect(page.getByText("Waiting for a block")).toBeVisible();

  // Another, while that one waits: queued, unsigned, removable
  await openSend(page);
  await fillSend(page, OTHER.address, "2");
  await page.getByRole("button", { name: "Review" }).click();
  await expect(page.getByText(/already waiting for a block/)).toBeVisible();
  await page.getByRole("button", { name: "Add to queue" }).click();
  await expect(page.getByRole("heading", { name: "Queued" })).toBeVisible();
  // It goes out after that one: when it's final counts from then
  await expect(page.getByText(/after it goes out/)).toBeVisible();
  await page.getByRole("button", { name: "Done" }).click();
  await expect(page.getByText("Queued", { exact: true }).first()).toBeVisible();
  // Clicked twice in a row: taken off once, the second click waiting on the first, no error.
  // It's the queued row's: shown as the row is pointed at
  await page
    .getByRole("button", { name: /Queued/ })
    .last()
    .hover();
  await page.getByRole("button", { name: "Remove from queue" }).dblclick();
  await expect(page.getByRole("button", { name: "Remove from queue" })).toHaveCount(0);
  await expect(page.getByText("No such queued payment.")).toHaveCount(0);

  // Sped up, then a cancel tried, each confirmed in a dialog: "Keep waiting" is the default
  const slow = await waitingPayment(page, acct.id);
  expect(slow?.txHash).toMatch(/^0x[0-9a-fA-F]{64}$/);
  // The waiting row's actions, shown as it's pointed at
  const waitingRow = page.getByRole("button", { name: /Waiting for a block$/ }).last();
  await waitingRow.hover();
  await page.getByRole("button", { name: "Speed up" }).click();
  const speedUp = page.getByRole("dialog", { name: "Speed up this transaction" });
  await speedUp.getByRole("button", { name: "Speed up" }).click();
  await expect(speedUp).toHaveCount(0);
  // Sent again at a higher fee: the same payment, its nonce, in another transaction
  await expect.poll(async () => (await waitingPayment(page, acct.id))?.txHash).not.toBe(slow?.txHash);
  expect((await waitingPayment(page, acct.id))?.nonce).toBe(slow?.nonce);
  await waitingRow.hover();
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await expect(page.getByRole("dialog", { name: "Try to cancel this payment?" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Keep waiting" })).toBeFocused();
  await page.getByRole("button", { name: "Try to cancel" }).click();
  await expect(page.getByText("Canceling", { exact: true })).toBeVisible();

  // Let go: the cancel is sealed, nothing reaches the recipient
  const before = await balance(page, OTHER.address);
  // balance() selected the account it watched: back to the quantum-safe one
  await call(page, "WalletSelect", acct.id);
  await page.reload();
  await call(page, "DevSetHold", false);
  await call(page, "PQRefresh");
  await mine(page, 1); // a new head: the list reads again
  // In its activity as a standard account's cancel
  await expect(page.getByText("Canceled", { exact: true })).toBeVisible();
  // Only the 1 LAX mine() itself paid: the cancelled payment never arrived
  expect(await balance(page, OTHER.address)).toBe(before + LAX);
});

test("shows a payment whose transaction failed past its deadline as not made, and sends it again at its nonce", async ({
  page,
}) => {
  test.setTimeout(240_000);
  const acct = await activatedAccount(page);
  await call(page, "WalletSelect", acct.id);
  await page.reload();
  // A payment whose transaction failed past its deadline (the development
  // chain lets none lapse in a test's time: the dev seam keeps one, as the
  // engine does, and tells the app so)
  const nonce = await call<number>(page, "DevPQFailed", acct.id, OTHER.address, LAX.toString());
  const bell = page.getByRole("button", { name: "Notifications" });
  await bell.click();
  await expect(page.getByRole("dialog", { name: "Notifications" }).getByText(/^Payment failed: 1 LAX/)).toBeVisible();
  await bell.click();
  // Not waiting for a block: on the card as not made, with Send again
  await expect(page.getByText("A payment of 1 LAX wasn't made")).toBeVisible();
  await expect(page.getByText(/ran out of time before a block took it/)).toBeVisible();
  await expect(page.getByText("Waiting for a block")).toHaveCount(0);
  await page.getByRole("button", { name: "Send again" }).click();
  await expect(page.getByLabel("Amount")).toHaveValue(/^1(\.0*)?$/);
  await page.getByRole("button", { name: "Review" }).click();
  // Nothing waits: it goes out now, not into the queue
  await expect(page.getByText(/already waiting for a block/)).toHaveCount(0);
  await page.getByRole("button", { name: "Sign and send" }).click();
  await expect(page.getByRole("heading", { name: "Sent" })).toBeVisible({ timeout: 60_000 });
  // Signed at the failed one's nonce, so only one of the two can ever run
  const { intents } = await call<{ intents: { nonce: number; state: string; txHash?: string }[] }>(
    page,
    "PQIntents",
    acct.id,
  );
  const at = intents.filter((i) => i.nonce === nonce);
  expect(at).toHaveLength(1);
  expect(at[0].state).not.toBe("failed");
  expect(at[0].txHash).toMatch(/^0x[0-9a-fA-F]{64}$/);
  await page.getByRole("button", { name: "Done" }).click();
  await expect(page.getByText("A payment of 1 LAX wasn't made")).toHaveCount(0);
});

test("shows a payment that wasn't made by its own record, tells of it, and puts it away once it's sent again", async ({
  page,
}) => {
  test.setTimeout(240_000);
  const acct = await activatedAccount(page);
  await call(page, "WalletSelect", acct.id);
  await page.reload();
  // A payment that expired before it went out (the development chain lets
  // none expire in a test's time: the dev seam keeps one, as the engine
  // does, and tells the app so)
  const nonce = await call<number>(page, "DevPQNotMade", acct.id, OTHER.address, LAX.toString());
  const bell = page.getByRole("button", { name: "Notifications" });
  await bell.click();
  await expect(page.getByRole("dialog", { name: "Notifications" }).getByText(/^Payment not made: 1 LAX/)).toBeVisible();
  await bell.click();
  const first = page.getByText("A payment of 1 LAX wasn't made");
  await expect(first).toBeVisible();
  await expect(page.getByText(/expired before it went out/)).toBeVisible();
  // Put away with Done
  await page.getByRole("button", { name: "Done", exact: true }).click();
  await expect(first).toHaveCount(0);

  // Another, at the same nonce, by a record of its own: Done on the first doesn't hide it
  expect(await call<number>(page, "DevPQNotMade", acct.id, OTHER.address, (2n * LAX).toString())).toBe(nonce);
  await page.reload();
  const second = page.getByText("A payment of 2 LAX wasn't made");
  await expect(second).toBeVisible();
  await expect(first).toHaveCount(0);

  // Sent again from its row: the Send page prefilled; cut off as it goes to
  // the node (the dev seam), it says it may have gone out, not to send it again
  await page.getByRole("button", { name: "Send again" }).click();
  await expect(page.getByLabel("Amount")).toHaveValue(/^2(\.0*)?$/);
  await call(page, "DevPQCutOffNext");
  await page.getByRole("button", { name: "Review" }).click();
  await page.getByRole("button", { name: "Sign and send" }).click();
  await expect(page.getByRole("heading", { name: "It may have gone out" })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText(/don't send it again/)).toBeVisible();
  await page.getByRole("button", { name: "Done" }).click();
  // Its row put away with it; the payment kept, which the engine sends again
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
  await expect(second).toHaveCount(0);
  await expect(first).toHaveCount(0);

  // The engine sends it again: in a block at that nonce, beside the two expired records
  await call(page, "PQRefresh");
  await expect
    .poll(async () => {
      await call(page, "PQRefresh");
      return (await waitingPayment(page, acct.id)) === undefined;
    })
    .toBe(true);
  const { intents } = await call<{ intents: { nonce: number; state: string; record: string }[] }>(
    page,
    "PQIntents",
    acct.id,
  );
  const at = intents.filter((i) => i.nonce === nonce);
  expect(at).toHaveLength(3);
  expect(new Set(at.map((i) => i.record)).size).toBe(3);
  // Only the two expired records have payments not made: the one sent again was made
  const notMade = await call<{
    intents: { nonce: number; state: string; record: string; notMade?: { id?: string }[] }[];
  }>(page, "PQIntents", acct.id);
  const unmade = notMade.intents.filter((i) => i.nonce === nonce && (i.notMade?.length ?? 0) > 0);
  expect(unmade.map((i) => i.state)).toEqual(["expired", "expired"]);
  // Each named by an ID of its own, which is what it's put away by
  expect(unmade.every((i) => i.notMade!.every((c) => /^[0-9a-f]{16}$/.test(c.id ?? "")))).toBe(true);
  // Each put away by that ID, the first by Done and the second as it was sent again: what keeps
  // them off the card whenever the rows are read
  const keys = unmade.flatMap((i) => i.notMade!.map((c) => `pq.notMade.${acct.id}.${i.record}.${c.id}`));
  expect(keys).toHaveLength(2);
  expect(await page.evaluate((ks) => ks.map((k) => localStorage.getItem(k)), keys)).toEqual(["1", "1"]);
  // A new block, read on the card (its balance's block), and the rows read again with it: none
  // back, looked at over a while, as the read may land after the block shows
  await mine(page, 1);
  const { currentBlock } = await call<{ currentBlock: number }>(page, "NodeStatus");
  await expect(page.getByText(`At block #${currentBlock.toLocaleString("en-US")}`)).toBeVisible();
  for (let i = 0; i < 6; i++) {
    await expect(page.getByText(/wasn't made$/)).toHaveCount(0);
    await expect(first).toHaveCount(0);
    await expect(second).toHaveCount(0);
    await page.waitForTimeout(500);
  }
});

test("funds a fee reserve the activation didn't, shown on its way until it's in a block", async ({ page }) => {
  test.setTimeout(240_000);
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [made] = await call<(PQAccount & { gasKey: string })[]>(page, "PQAccounts");
  // Activated with blocks held, its fee-reserve transfer cancelled from the paying account
  await call(page, "DevSetHold", true);
  await call(page, "PQActivateFrom", made.id, FUNDED.address, (5n * LAX).toString(), "");
  const pool = await call<{ txs: { hash: string; to: string }[] }>(page, "Mempool", made.gasKey, 10);
  const float = pool.txs.find((tx) => tx.to.toLowerCase() === made.gasKey.toLowerCase());
  expect(float).toBeDefined();
  const q = await call<{ gasPriceWei: string }>(page, "WalletQuoteReplace", FUNDED.address, float!.hash, "cancel");
  await call(page, "WalletReplace", {
    from: FUNDED.address,
    hash: float!.hash,
    kind: "cancel",
    gasPriceWei: q.gasPriceWei,
  });
  await call(page, "DevSetHold", false);
  await mine(page, 12);
  type Reserve = PQAccount & { reserveUnfunded?: boolean; reserveFunding?: boolean; reserveCancelling?: boolean };
  await expect
    .poll(async () => {
      await call(page, "PQRefresh");
      const [a] = await call<Reserve[]>(page, "PQAccounts");
      return a.state === "deployed" && !!a.reserveUnfunded;
    })
    .toBe(true);
  await call(page, "WalletSelect", made.id);
  await page.reload();
  await expect(page.getByText("Its fee reserve wasn't funded")).toBeVisible();

  // A payment nothing can send: the review offers to fund the reserve, in its dialog
  await openSend(page);
  await fillSend(page, OTHER.address, "1");
  await page.getByRole("button", { name: "Review" }).click();
  await expect(page.getByText("Can't be sent now")).toBeVisible();
  await expect(page.getByText(/Fund the fee reserve from a standard account/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Sign and send" })).toBeDisabled();
  await page.getByRole("button", { name: "Fund fee reserve" }).click();
  const fund = page.getByRole("dialog", { name: "Fund the fee reserve" });
  await expect(fund.getByText("Total", { exact: true })).toBeVisible();
  await expect(fund.getByRole("button", { name: "Back" })).toBeVisible();
  // Blocks held. A transfer to the reserve goes out meanwhile (another window, say): Fund is
  // then refused, and the dialog says why with only Close, nothing more to try
  await call(page, "DevSetHold", true);
  const meanwhile = await call<{ totalWei: string }>(page, "PQFundReserveQuote", made.id, FUNDED.address);
  await call(page, "PQFundReserve", made.id, FUNDED.address, meanwhile.totalWei);
  await fund.getByRole("button", { name: "Fund", exact: true }).click();
  await expect(fund.getByText(/already holds enough, or a transfer to it may still arrive/)).toBeVisible();
  await expect(fund.getByRole("button", { name: "Fund", exact: true })).toHaveCount(0);
  await expect(fund.getByRole("button", { name: "Back" })).toHaveCount(0);
  // Closed, the account is read again at once, no block needed: the review says it's on its way
  await fund.getByRole("button", { name: "Close" }).last().click();
  await expect(fund).toBeHidden();
  await expect(page.getByText("Its fee reserve is being funded")).toBeVisible();
  await expect(page.getByRole("button", { name: "Fund fee reserve" })).toHaveCount(0);
  const [funding] = await call<Reserve[]>(page, "PQAccounts");
  expect(funding.reserveFunding).toBe(true);
  // Funding again is refused meanwhile
  await expect(call(page, "PQFundReserveQuote", made.id, FUNDED.address)).rejects.toThrow(/on its way/);

  // Cancelled from the paying account before it's in a block: no longer said to be on its way,
  // yet not funded again until the cancel is final. The review says so, offering relay services
  // only, and funding is still refused
  const held = await call<{ txs: { hash: string; to: string }[] }>(page, "Mempool", made.gasKey, 10);
  const transfer = held.txs.find((tx) => tx.to.toLowerCase() === made.gasKey.toLowerCase());
  expect(transfer).toBeDefined();
  const cq = await call<{ gasPriceWei: string }>(page, "WalletQuoteReplace", FUNDED.address, transfer!.hash, "cancel");
  await call(page, "WalletReplace", {
    from: FUNDED.address,
    hash: transfer!.hash,
    kind: "cancel",
    gasPriceWei: cq.gasPriceWei,
  });
  await call(page, "DevSetHold", false);
  await mine(page, 1);
  await expect(page.getByText(/was cancelled\. The reserve can be funded again once the cancel is final/)).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByText("Its fee reserve is being funded")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Relay services" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Fund fee reserve" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Sign and send" })).toBeDisabled();
  const [cancelling] = await call<Reserve[]>(page, "PQAccounts");
  expect(cancelling.reserveFunding).toBe(true);
  expect(cancelling.reserveCancelling).toBe(true);
  await expect(call(page, "PQFundReserveQuote", made.id, FUNDED.address)).rejects.toThrow(/on its way/);

  // The cancel final: the reserve is funded again from the review, said on its way
  await expect
    .poll(
      async () => {
        await mine(page, 1);
        await call(page, "PQRefresh");
        const [a] = await call<Reserve[]>(page, "PQAccounts");
        return !a.reserveFunding && !a.reserveCancelling;
      },
      { timeout: 60_000 },
    )
    .toBe(true);
  await page.getByRole("button", { name: "Fund fee reserve" }).click({ timeout: 30_000 });
  await expect(fund.getByText("Total", { exact: true })).toBeVisible();
  await call(page, "DevSetHold", true);
  await fund.getByRole("button", { name: "Fund", exact: true }).click();
  await expect(fund).toBeHidden();
  await expect(page.getByText("Its fee reserve is being funded")).toBeVisible();

  // In a block: priced again with it, the payment can go
  await call(page, "DevSetHold", false);
  await mine(page, 1);
  await expect(page.getByRole("button", { name: "Sign and send" })).toBeEnabled({ timeout: 30_000 });
  await expect(page.getByText("Its fee reserve is being funded")).toHaveCount(0);
});

test("sets a fee reserve aside when its key sends what the wallet can't account for, offering no funding while it is", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  type Reserve = PQAccount & { gasKey: string; index: number; drained?: boolean; drainReason?: string };
  const [made] = await call<Reserve[]>(page, "PQAccounts");
  await call(page, "PQActivateFrom", made.id, FUNDED.address, (5n * LAX).toString(), "");
  await mine(page, 11);
  await call(page, "PQRefresh");
  // A payment through its fee reserve: the wallet knows what the reserve's key has sent
  await call(page, "PQSend", made.id, OTHER.address, LAX.toString(), "", "", null);
  await mine(page, 1);
  await call(page, "PQRefresh");

  // The reserve's key, from the phrase (as another wallet with it could), sends what this one didn't sign
  const { chainId } = await call<{ chainId: number }>(page, "NodeStatus");
  const key = await call<{ address: string }>(
    page,
    "WalletImportPrivateKey",
    "Elsewhere",
    gasKeyOf(words.join(" "), chainId, made.index),
  );
  expect(key.address.toLowerCase()).toBe(made.gasKey.toLowerCase());
  const q = await call<{ gasPriceWei: string; gasLimit: number }>(
    page,
    "WalletQuote",
    key.address,
    OTHER.address,
    "1",
    "",
  );
  await call(page, "WalletSend", {
    from: key.address,
    to: OTHER.address,
    valueWei: "1",
    gasPriceWei: q.gasPriceWei,
    gasLimit: q.gasLimit,
  });
  await expect
    .poll(async () => {
      await call(page, "PQRefresh");
      return (await call<Reserve[]>(page, "PQAccounts")).find((a) => a.id === made.id)?.drained;
    })
    .toBe(true);

  // Its Overview says why, and how to trust it again; funding it isn't offered
  await call(page, "WalletSelect", made.id);
  await page.reload();
  await expect(page.getByText("Its fee reserve is set aside")).toBeVisible();
  await expect(page.getByText(/sent transactions this wallet can't account for/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Trust it again" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Fund fee reserve" })).toHaveCount(0);

  // A payment: with no relay service set up nothing can send it, and the review says so in
  // the reserve's terms, offering relay services and not funding it
  await openSend(page);
  await fillSend(page, OTHER.address, "1");
  await page.getByRole("button", { name: "Review" }).click();
  await expect(page.getByText("Can't be sent now")).toBeVisible();
  await expect(page.getByText(/fee reserve is set aside, and no relay service is set up/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Relay services" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Fund fee reserve" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Sign and send" })).toBeDisabled();

  // Trusted again from its Overview: set aside no more
  await page.getByRole("button", { name: "Back" }).click();
  await goTo(page, "Overview");
  await page.getByRole("button", { name: "Trust it again" }).click();
  await expect(page.getByText("Its fee reserve is set aside")).toHaveCount(0);
  expect((await call<Reserve[]>(page, "PQAccounts")).find((a) => a.id === made.id)?.drained).toBeFalsy();
});

test("shows a quantum-safe account's activity: its activation, LAX received, and a payment with its fee", async ({
  page,
}) => {
  test.setTimeout(240_000);
  const acct = await activatedAccount(page);
  // LAX sent straight to it, and a payment from it (each sealed in a block of its own)
  await sendRaw(page, FUNDED.address, acct.address, 2n);
  await call(page, "PQSend", acct.id, OTHER.address, LAX.toString(), "", "", null);
  await call(page, "PQRefresh");
  // On the History page, as any account's
  await call(page, "WalletSelect", acct.id);
  await page.reload();
  await goTo(page, "History");
  // Rows named as history.spec reads them: with whom, then what it was, when, and its block
  const row = (name: RegExp) => page.getByRole("button", { name });
  await expect(row(/\sActivated\s·/)).toHaveCount(1);
  await expect(row(/\sReceived\s·/)).toHaveCount(1);
  await expect(page.getByText("+2", { exact: false }).first()).toBeVisible();
  const sent = row(/\sSent\s·.*Block [\d,]+$/);
  await expect(sent).toHaveCount(1);
  // Opened in the inspector
  await sent.click();
  await expect(page.getByRole("dialog", { name: "Sent" })).toBeVisible();
  // What the account paid for it, and who submitted it, under Technical details
  await expect(page.getByText("Fee paid", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Technical details" }).click();
  await expect(page.getByText("Sent to the network by")).toBeVisible();
  // Nothing came without an event
  await expect(page.getByText("Other incoming")).toHaveCount(0);

  // The payee's own history has it, as received from the account, though it
  // came from inside the account's call (balance() follows the payee, and shows it)
  await balance(page, OTHER.address);
  await page.reload();
  await goTo(page, "History");
  await expect(row(/^Vault\s+Received\s·.*Block [\d,]+$/)).toBeVisible();
});

test("restores a quantum-safe account with its phrase, from Find accounts and from Import, cancelling anything pending first", async ({
  page,
}) => {
  test.setTimeout(360_000);
  await nodeRunning(page);
  // An account activated here, then forgotten: the wallet as a second computer starts out
  const seedsBefore = (await call<{ seeds: { id: string }[] }>(page, "WalletInfo")).seeds.map((s) => s.id);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [acct] = await accounts(page);
  await call(page, "PQActivateFrom", acct.id, FUNDED.address, (5n * LAX).toString(), "");
  await mine(page, 11);
  await call(page, "PQRefresh");
  const [done] = await accounts(page);
  expect(done.state).toBe("deployed");
  const seedId = (await call<{ seeds: { id: string }[] }>(page, "WalletInfo")).seeds.find(
    (s) => !seedsBefore.includes(s.id),
  )!.id;
  await call(page, "DevForgetPQ");
  expect(await accounts(page)).toHaveLength(0);

  // Its phrase still in the wallet: Find accounts brings it back with the phrase's others
  await page.reload();
  await openSettings(page, "Accounts");
  await page.getByRole("button", { name: "Find accounts" }).last().click();
  await expect(page.getByText(/This phrase made these/)).toBeVisible({ timeout: 120_000 });
  await expect(page.getByText(/^[0-9a-f]{8}$/)).toBeVisible();
  await page.getByRole("button", { name: "Add accounts" }).click();
  await expect.poll(async () => (await accounts(page)).length, { timeout: 120_000 }).toBe(1);
  // Named as a new account is, and shown as its phrase's: no backup of its own asked for
  const [found] = await accounts(page);
  expect(found.name).toMatch(/^Account \d+$/);
  const foundRow = page
    .getByText(found.name, { exact: true })
    .locator("xpath=ancestor::div[contains(concat(' ', @class, ' '), ' group ')][1]");
  // No number of its own: the badge tells it from the phrase's standard accounts
  await expect(foundRow).not.toContainText("#");
  await expect(foundRow).not.toContainText("No backup");
  await expect(foundRow.getByRole("button", { name: "Save backup" })).toHaveCount(0);

  // Its phrase can't be removed while it holds the account: said before any password is asked
  const phraseName = (await call<{ seeds: { id: string; name: string }[] }>(page, "WalletInfo")).seeds.find(
    (x) => x.id === seedId,
  )!.name;
  await page.getByText(phraseName, { exact: true }).hover();
  await page.getByRole("button", { name: "Remove recovery phrase" }).last().click();
  const removing = page.getByRole("dialog", { name: "Remove recovery phrase" });
  await expect(removing.getByText(/owns quantum-safe accounts/)).toBeVisible();
  await expect(removing.getByLabel("Wallet password")).toHaveCount(0);
  await removing.getByRole("button", { name: "Close" }).last().click();
  await expect(removing).toBeHidden();

  // A second computer: no account, no phrase. Import a recovery phrase finds it too
  await call(page, "DevForgetPQ");
  await call(page, "WalletRemoveSeed", seedId, PASSWORD);
  await page.reload();
  await openSettings(page, "Accounts");
  await page.getByRole("button", { name: "Import accounts" }).click();
  await page.getByRole("button", { name: /^Import a recovery phrase/ }).click();
  await page.getByLabel("Recovery phrase", { exact: true }).fill(words.join(" "));
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText(/This phrase made these/)).toBeVisible({ timeout: 120_000 });
  // Only the quantum-safe account: the standard one offered is left out
  await page.getByRole("checkbox").first().uncheck();
  await page.getByRole("button", { name: "Import", exact: true }).click();
  await expect.poll(async () => (await accounts(page)).length, { timeout: 120_000 }).toBe(1);

  // It can't send before it cancels anything another computer signed: its Overview says so
  const [restored] = await accounts(page);
  expect(restored.address).toBe(done.address);
  await call(page, "WalletSelect", restored.id);
  await page.reload();
  await expect(page.getByText("Restored on this computer", { exact: true })).toBeVisible();
  // Its Send isn't offered meanwhile, in the sidebar or on its card
  await expect(page.getByRole("link", { name: "Send", exact: true })).toHaveCount(0);
  await expect(call(page, "PQSend", restored.id, OTHER.address, LAX.toString(), "", "", null)).rejects.toThrow(
    /cancel anything/,
  );
  await page.getByRole("button", { name: "Cancel anything pending" }).click();
  await expect(page.getByText(/Canceling anything pending from another computer/)).toBeVisible();
  await expect.poll(async () => (await accounts(page))[0].restore).toBe("waiting");

  // Once the cancel is final, it sends as any account
  await mine(page, 12);
  await expect
    .poll(
      async () => {
        await call(page, "PQRefresh");
        return (await accounts(page))[0].restore ?? "";
      },
      { timeout: 60_000 },
    )
    .toBe("");
  const sent = await call<{ queued: boolean; hash?: string }>(
    page,
    "PQSend",
    restored.id,
    OTHER.address,
    LAX.toString(),
    "",
    "",
    null,
  );
  expect(sent.queued).toBe(false);
  expect(sent.hash).toMatch(/^0x[0-9a-fA-F]{64}$/);
});

test("tells a plain account whether it's exposed, with no upgrade flow to go to", async ({ page }) => {
  await nodeRunning(page);
  // Savings, in the wallet too, has never sent: its key isn't public yet
  await call(page, "WalletImportPrivateKey", OTHER.name, OTHER.key);
  await sendRaw(page, FUNDED.address, OTHER.address, 2n);
  await call(page, "WalletSelect", OTHER.address);
  await page.reload();
  await expect(page.getByText("No rush to move its funds")).toBeVisible();
  await expect(page.getByRole("button", { name: "Upgrade", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Not now" })).toBeVisible();
  // Nor in Settings' Accounts
  await openSettings(page, "Accounts");
  await expect(page.getByRole("button", { name: /Upgrade to quantum-safe/ })).toHaveCount(0);
});

test("removes a quantum-safe account from Settings, not while it's activating or a payment of its waits for a block", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [made] = await accounts(page);
  // Its activation held out of a block: it can't be removed yet, and says why
  await call(page, "DevSetHold", true);
  await call(page, "PQActivateFrom", made.id, FUNDED.address, (5n * LAX).toString(), "");
  await page.reload();
  await openSettings(page, "Accounts");
  await rowAction(page, "Vault", "Remove account");
  const remove = dialog(page, "Remove account");
  await expect(remove.getByText(/activation isn't final yet/)).toBeVisible();
  await expect(remove.getByLabel("Wallet password")).toHaveCount(0);
  await remove.getByRole("button", { name: "Close" }).last().click();
  await expect(remove).toBeHidden();
  await call(page, "DevSetHold", false);
  await mine(page, 11);
  await call(page, "PQRefresh");
  const [acct] = await accounts(page);
  expect(acct.state).toBe("deployed");

  // A payment held out of a block: the account can't be removed yet
  await call(page, "DevSetHold", true);
  await call(page, "PQSend", acct.id, OTHER.address, LAX.toString(), "", "", null);
  await page.reload();
  await openSettings(page, "Accounts");
  await rowAction(page, "Vault", "Remove account");
  await expect(remove.getByText(/isn't in a block yet/)).toBeVisible();
  await expect(remove.getByLabel("Wallet password")).toHaveCount(0);
  await remove.getByRole("button", { name: "Close" }).last().click();
  await expect(remove).toBeHidden();

  // In a block. With the node stopped, what it holds can't be read: the dialog says so. The
  // wallet sees the payment in its block first: once stopped, the node can't tell it so, and
  // the dialog would still (rightly) say it isn't in one
  await call(page, "DevSetHold", false);
  await mine(page, 1);
  await expect
    .poll(async () => {
      await call(page, "PQRefresh");
      return waitingPayment(page, acct.id);
    })
    .toBeUndefined();
  await call(page, "StopNode");
  await expect.poll(async () => (await call<{ running: boolean }>(page, "NodeStatus")).running).toBe(false);
  await rowAction(page, "Vault", "Remove account");
  await expect(remove.getByText(/couldn't read what this account holds/)).toBeVisible();
  await expect(remove.getByText(/^This account holds [\d.]+ LAX/)).toHaveCount(0);
  await remove.getByRole("button", { name: "Cancel" }).click();
  await expect(remove).toBeHidden();
  await call(page, "StartNode");
  await nodeRunning(page);

  // It goes, with the password, its fee reserve said to come back with it
  await rowAction(page, "Vault", "Remove account");
  await expect(remove.getByText(/brings it back/)).toBeVisible();
  await expect(remove.getByText(/fee reserve holds .* LAX/)).toBeVisible();
  // What its address holds, said too: it isn't lost, but out of reach until it's brought back
  await expect(remove.getByText(/^This account holds [\d.]+ LAX/)).toBeVisible();
  await expect(remove.getByText(/couldn't read what this account holds/)).toHaveCount(0);
  await remove.getByLabel("Wallet password").fill(PASSWORD);
  await remove.getByRole("button", { name: "Remove from this computer" }).click();
  await expect(remove).toBeHidden();
  await expect(accountRow(page, "Vault")).toHaveCount(0);
  expect(await accounts(page)).toHaveLength(0);
});

test("keeps a list of relay services, refusing an address that isn't https or an onion service", async ({ page }) => {
  // A setting of the app's, under Quantum-safe accounts, one address to a line
  await openSettings(page, "General");
  const field = page.getByPlaceholder("https://");

  await field.fill("http://relay.example.com");
  await expect(page.getByText(/needs an https address/)).toBeVisible();

  // Refused as the backend refuses it: a host ending in a dot, a query, a user part, more than 8
  // Forms the window's parser takes but reads otherwise than the backend: the
  // scheme without "//", a short or hex IPv4 address, an escape in the host
  for (const bad of [
    "https://relay.example.com./",
    "https://relay.example.com/?k=1",
    "https://me@relay.example.com",
    "https:relay.example.com",
    "http://127.1:9000",
    "http://0x7f000001",
    "https://rel%61y.example.com",
    // Port 0, which the backend refuses: said here, not left to the save
    "https://relay.example.com:0",
  ]) {
    await field.fill(bad);
    await expect(page.getByText(/needs an https address/)).toBeVisible();
  }
  // Each said under the field, none left to a save the backend refuses: past the typing pause
  // nothing was tried (a refused save would say so in an alert)
  await page.waitForTimeout(1_500);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await field.fill(Array.from({ length: 9 }, (_, i) => `https://relay${i}.example.com`).join("\n"));
  await expect(page.getByText("At most 8 relay services can be set.")).toBeVisible();
  expect((await call<{ pqRelayers: string[] | null }>(page, "GetConfig")).pqRelayers ?? []).toEqual([]);

  await field.fill("https://relay.example.com\nhttp://abcdefghijklmnop.onion");
  await expect(page.getByText(/needs an https address/)).toHaveCount(0);
  await expect
    .poll(async () => (await call<{ pqRelayers: string[] | null }>(page, "GetConfig")).pqRelayers)
    .toEqual(["https://relay.example.com", "http://abcdefghijklmnop.onion"]);

  // Kept across a restart of the window; one taken off
  await page.reload();
  await openSettings(page, "General");
  await expect(field).toHaveValue("https://relay.example.com\nhttp://abcdefghijklmnop.onion");
  await field.fill("http://abcdefghijklmnop.onion");
  await expect
    .poll(async () => (await call<{ pqRelayers: string[] | null }>(page, "GetConfig")).pqRelayers)
    .toEqual(["http://abcdefghijklmnop.onion"]);

  // One the window's parser takes and the backend refuses on save: a control character in the
  // path, which the parser escapes and Go's refuses. Nothing typed has one, so the app doesn't
  // check for it: the save's refusal is said in the window's words, and nothing is saved
  await field.fill("https://relay.example.com/a\u0001b");
  await expect(page.getByRole("alert").filter({ hasText: /needs an https address/ })).toBeVisible();
  expect((await call<{ pqRelayers: string[] | null }>(page, "GetConfig")).pqRelayers).toEqual([
    "http://abcdefghijklmnop.onion",
  ]);
});
