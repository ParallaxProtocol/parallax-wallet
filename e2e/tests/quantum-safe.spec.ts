import type { Locator, Page } from "@playwright/test";
import { test, expect, call, nodeRunning, goTo, FUNDED, OTHER } from "../fixtures";
import { openSettings, revealedWords } from "./helpers/accounts";
import { balance, LAX, sendRaw } from "./helpers/wallet";

// Quantum-safe accounts (PQ-ACCOUNT-SPEC.md; implementation plan §4.3,
// §4.5): made under a new 24-word phrase after checks against the
// development chain's contracts, received at a one-time address, activated
// by that address's first deposit, and shown by its own address only once
// the activation is 12 blocks deep.

type PQAccount = { id: string; state: string; address: string; deposits: { address: string; kind: string }[] };
const accounts = (page: Page) => call<PQAccount[]>(page, "PQAccounts");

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

test("makes a quantum-safe account, activates it with a first deposit, and shows its address once final", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await nodeRunning(page);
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
  await expect(page.getByText(/is ready to receive/)).toBeVisible({ timeout: 120_000 });
  await page.getByRole("button", { name: "Go to Receive" }).click();

  // Not activated: no address of its own, an exchange address instead
  await expect(page.getByRole("heading", { name: "Quantum-safe accounts" })).toBeVisible();
  await expect(page.getByText("Not activated")).toBeVisible();
  await page
    .getByRole("radio", { name: "A wallet" })
    .or(page.getByRole("button", { name: "A wallet" }))
    .first()
    .click();
  await expect(page.getByText(/own address appears once it's activated/)).toBeVisible();
  await page
    .getByRole("radio", { name: "An exchange" })
    .or(page.getByRole("button", { name: "An exchange" }))
    .first()
    .click();
  await page.getByRole("button", { name: "Get an address" }).click();
  await expect(page.getByText("Use this address for one deposit.", { exact: false })).toBeVisible();
  await expect(page.getByText(/Your first deposit needs at least/)).toBeVisible();

  const [acct] = await accounts(page);
  expect(acct.state).toBe("created");
  expect(acct.address).toBe("");
  const deposit = acct.deposits[0].address;

  // The first deposit activates it: deployed with it, in one broadcast
  await sendRaw(page, FUNDED.address, deposit, 1n);
  await call(page, "PQRefresh");
  await expect.poll(async () => (await accounts(page))[0].state).toBe("deploying");
  // Sealed at once on this chain; 12 deep after 11 more blocks
  await mine(page, 11);
  await call(page, "PQRefresh");
  const [done] = await accounts(page);
  expect(done.state).toBe("deployed");
  expect(done.address).toMatch(/^0x[0-9a-fA-F]{40}$/);

  await page.reload();
  await goTo(page, "Quantum-safe");
  await expect(page.getByText("Quantum-safe account").first()).toBeVisible();
  await page
    .getByRole("radio", { name: "A wallet" })
    .or(page.getByRole("button", { name: "A wallet" }))
    .first()
    .click();
  await expect(page.getByText(/Some can't pay quantum-safe accounts/)).toBeVisible();
});

/** An activated quantum-safe account, made through the backend for a test's setup. */
async function activatedAccount(page: Page): Promise<PQAccount> {
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [acct] = await accounts(page);
  const dep = await call<{ address: string }>(page, "PQDepositAddress", acct.id, "onetime", "");
  await sendRaw(page, FUNDED.address, dep.address, 5n);
  await call(page, "PQRefresh");
  await mine(page, 11);
  await call(page, "PQRefresh");
  const [done] = await accounts(page);
  expect(done.state).toBe("deployed");
  return done;
}

test("pays from a quantum-safe account, queues while one waits, and cancels", async ({ page }) => {
  test.setTimeout(240_000);
  await activatedAccount(page);
  await page.reload();
  await goTo(page, "Quantum-safe");
  await page
    .getByRole("radio", { name: "Send" })
    .or(page.getByRole("button", { name: "Send", exact: true }))
    .first()
    .click();

  // Blocks held: what's sent waits for one
  await call(page, "DevSetHold", true);
  await page.getByLabel("Send to").fill(OTHER.address);
  await page.getByLabel("Amount").fill("1");
  await expect(page.getByText(/Network fee: up to .* LAX \(usually about/)).toBeVisible();
  await expect(page.getByText(/Final after 12 blocks/)).toBeVisible();
  await page.getByRole("button", { name: "Send", exact: true }).last().click();
  await expect(page.getByText(/On its way/)).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("Waiting for a block")).toBeVisible();

  // Another, while that one waits: queued, unsigned, removable
  await page.getByRole("button", { name: "Send another" }).click();
  await page.getByLabel("Send to").fill(OTHER.address);
  await page.getByLabel("Amount").fill("2");
  await expect(page.getByText(/already waiting for a block/)).toBeVisible();
  await page.getByRole("button", { name: "Add to queue" }).click();
  await expect(page.getByText("Queued", { exact: true }).first()).toBeVisible();
  await page.getByRole("button", { name: "Remove from queue" }).click();
  await expect(page.getByRole("button", { name: "Remove from queue" })).toHaveCount(0);

  // Sped up, then a cancel tried: "Keep waiting" is the default
  await page.getByRole("button", { name: "Speed up" }).click();
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  await expect(page.getByRole("alertdialog", { name: "Try to cancel this payment?" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Keep waiting" })).toBeFocused();
  await page.getByRole("button", { name: "Try to cancel" }).click();
  await expect(page.getByText("Cancelling")).toBeVisible();

  // Let go: the cancel is sealed, nothing reaches the recipient
  const before = await balance(page, OTHER.address);
  await call(page, "DevSetHold", false);
  await call(page, "PQRefresh");
  await mine(page, 1); // a new head: the list reads again
  await expect(page.getByText("Cancelled payment")).toBeVisible();
  // Only the 1 LAX mine() itself paid: the cancelled payment never arrived
  expect(await balance(page, OTHER.address)).toBe(before + LAX);
});

test("shows a quantum-safe account's activity: its activation, LAX received, and a payment with its fee", async ({
  page,
}) => {
  test.setTimeout(240_000);
  const acct = await activatedAccount(page);
  // LAX sent straight to it, and a payment from it (each sealed in a block of its own)
  await sendRaw(page, FUNDED.address, acct.address, 2n);
  await call(page, "PQSend", acct.id, OTHER.address, LAX.toString());
  await call(page, "PQRefresh");
  await page.reload();
  await goTo(page, "Quantum-safe");
  await page
    .getByRole("radio", { name: "Activity" })
    .or(page.getByRole("button", { name: "Activity", exact: true }))
    .first()
    .click();

  const rows = page.getByRole("button", { expanded: false }).filter({ hasText: /Block \d/ });
  await expect(rows.filter({ hasText: "Activated" })).toHaveCount(1);
  await expect(rows.filter({ hasText: /^Received/ }).filter({ hasText: "+2 LAX" })).toHaveCount(1);
  const sent = rows.filter({ hasText: /^Sent/ }).filter({ hasText: "−1 LAX" });
  await expect(sent).toHaveCount(1);
  await sent.click();
  await expect(page.getByText(/Network fee: 0\.\d+ LAX/)).toBeVisible();
  // Nothing came without an event
  await expect(page.getByText("Other incoming")).toHaveCount(0);
});

test("restores a quantum-safe account from its words, and cancels anything pending before it sends", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await nodeRunning(page);
  // An account activated here, then forgotten: the wallet as a second computer starts out
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [acct] = await accounts(page);
  const dep = await call<{ address: string }>(page, "PQDepositAddress", acct.id, "onetime", "");
  await sendRaw(page, FUNDED.address, dep.address, 5n);
  await call(page, "PQRefresh");
  await mine(page, 11);
  await call(page, "PQRefresh");
  const [done] = await accounts(page);
  expect(done.state).toBe("deployed");
  await call(page, "DevForgetPQ");
  expect(await accounts(page)).toHaveLength(0);

  await page.reload();
  await goTo(page, "Quantum-safe");
  await page.getByRole("link", { name: "Restore", exact: true }).click();
  await page.getByRole("button", { name: /Type a recovery phrase/ }).click();
  await page.getByLabel("Recovery phrase", { exact: true }).fill(words.join(" "));
  await page.getByRole("button", { name: "Search", exact: true }).click();
  await expect(page.getByText("Quantum-safe accounts found: 1")).toBeVisible({ timeout: 120_000 });
  await expect(page.getByText(/^[0-9a-f]{8}$/)).toBeVisible();
  await page.getByRole("button", { name: "Go to quantum-safe accounts" }).click();

  // It can't send before it cancels anything another computer signed
  await expect(page.getByText("Restored on this computer.")).toBeVisible();
  const [restored] = await accounts(page);
  expect(restored.address).toBe(done.address);
  await expect(call(page, "PQSend", restored.id, OTHER.address, LAX.toString())).rejects.toThrow(/cancel anything/);
  await page.getByRole("button", { name: "Cancel anything pending" }).click();
  await expect(page.getByText(/Cancelling anything pending from another computer/)).toBeVisible();
});

test("a pool address moves deposits while locked and keeps the app running in the background", async ({ page }) => {
  test.setTimeout(240_000);
  await activatedAccount(page);
  expect((await call<{ keepRunning?: boolean | null }>(page, "GetConfig")).keepRunning ?? null).toBeNull();
  await page.reload();
  await goTo(page, "Quantum-safe");
  const moving = page.getByRole("switch", { name: "Move deposits while locked" });
  await expect(moving).toHaveCount(0); // no deposit address yet

  await page.getByRole("radio", { name: "A mining pool" }).click();
  await page.getByLabel("Pool name").fill("Main pool");
  await page.getByRole("button", { name: "Add pool address" }).click();
  await expect(moving).toBeChecked();
  expect((await call<{ keepRunning?: boolean }>(page, "GetConfig")).keepRunning).toBe(true);
  await expect(page.getByText(/a deposit waits about one block/)).toBeVisible();

  // Off: deposits wait for an unlock
  await moving.click();
  await expect(moving).not.toBeChecked();
  await expect(page.getByText("Deposits wait until you next unlock the wallet.")).toBeVisible();
});

test("upgrades a plain account into a quantum-safe one, and retires it", async ({ page }) => {
  test.setTimeout(300_000);
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  // Savings, in the wallet too, has never sent: its key isn't public yet
  await call(page, "WalletImportPrivateKey", OTHER.name, OTHER.key);
  await sendRaw(page, FUNDED.address, OTHER.address, 20n);
  const elsewhere = "0x000000000000000000000000000000000000dEaD";
  const seal = async (n: number) => {
    for (let i = 0; i < n; i++) await sendRaw(page, FUNDED.address, elsewhere, 1n);
  };

  await call(page, "WalletSelect", OTHER.address);
  await page.reload();
  await expect(page.getByText("No rush to upgrade")).toBeVisible();
  await page.getByRole("button", { name: "Upgrade", exact: true }).click();

  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: /Vault/ }).click();
  await expect(page.getByText("Accounts to move")).toBeVisible();
  // Every account with LAX is picked: Main stays here, it pays the blocks
  await expect(page.getByRole("checkbox", { checked: true })).toHaveCount(2);
  await page.getByRole("checkbox", { name: /^Main/ }).uncheck();
  await expect(page.getByRole("checkbox", { checked: true })).toHaveCount(1);
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText(/A mining pool paying an old address/)).toBeVisible();
  const go = page.getByRole("button", { name: "Continue" });
  await expect(go).toBeDisabled();
  await page.getByText("I understand these stay with the old addresses").click();
  await go.click();
  await expect(page.getByText(/You'll move .* LAX from 1 accounts/)).toBeVisible();
  await page.getByRole("button", { name: "Move", exact: true }).click();
  await expect(page.getByRole("list", { name: "Progress" })).toBeVisible();

  // The chain goes on: activated, moved, final
  for (let round = 0; round < 6; round++) {
    await seal(12);
    await call(page, "PQRefresh");
    const st = await call<{ stage: string }>(page, "PQMoveStatus");
    if (st.stage === "done") break;
  }
  expect((await call<{ stage: string }>(page, "PQMoveStatus")).stage).toBe("done");
  const [acct] = await accounts(page);
  expect(acct.state).toBe("deployed");
  expect(await balance(page, acct.address)).toBeGreaterThan(19n * LAX);
  expect(await balance(page, OTHER.address)).toBeLessThan(LAX / 100n);

  // Retired, and what reaches it later is offered to move
  await sendRaw(page, FUNDED.address, OTHER.address, 2n);
  await call(page, "WalletSelect", OTHER.address); // balance() selected the account it watched
  await page.reload();
  await expect(page.getByText("Retired").first()).toBeVisible();
  await expect(page.getByText(/arrived at this retired account/)).toBeVisible();
  await page.getByRole("button", { name: "Move it" }).click();
  await seal(1);
  await expect.poll(() => balance(page, acct.address), { timeout: 30_000 }).toBeGreaterThan(21n * LAX);
});

test("pays an exchange through a one-time address that forwards with a plain transaction", async ({ page }) => {
  test.setTimeout(240_000);
  await activatedAccount(page);
  const exchange = "0x00000000000000000000000000000000000Ec4A9";
  await page.reload();
  await goTo(page, "Quantum-safe");
  await page
    .getByRole("radio", { name: "Send" })
    .or(page.getByRole("button", { name: "Send", exact: true }))
    .first()
    .click();
  await page.getByLabel("Send to").fill(exchange);
  await page.getByLabel("Amount").fill("1");
  await page.getByText("Sending to an exchange").click();
  await expect(page.getByText(/One-time address's fee: up to/)).toBeVisible();
  await page.getByRole("button", { name: "Send", exact: true }).last().click();
  await expect(page.getByText(/On its way|Final after/).first()).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("To an exchange, through a one-time address")).toBeVisible();

  // The account's payment is in (a block per transaction here): the outbox forwards
  for (let i = 0; i < 4 && (await balance(page, exchange)) === 0n; i++) {
    await call(page, "PQRefresh");
    await mine(page, 1);
  }
  expect(await balance(page, exchange)).toBe(LAX);
  await call(page, "PQRefresh");
  await page.reload();
  await goTo(page, "Quantum-safe");
  await expect(page.getByText("Paid to the exchange")).toBeVisible();
});

test("keeps a list of relay services, refusing an address that isn't https or an onion service", async ({ page }) => {
  await goTo(page, "Quantum-safe");
  await expect(page.getByText("No relay service set up.")).toBeVisible();
  const field = page.getByLabel("Relay service address");
  const add = page.getByRole("button", { name: "Add", exact: true });

  await field.fill("http://relay.example.com");
  await expect(page.getByText(/needs an https address/)).toBeVisible();
  await expect(add).toBeDisabled();

  await field.fill("https://relay.example.com");
  await add.click();
  await field.fill("http://abcdefghijklmnop.onion");
  await add.click();
  await expect(field).toHaveValue("");
  expect((await call<{ pqRelayers: string[] }>(page, "GetConfig")).pqRelayers).toEqual([
    "https://relay.example.com",
    "http://abcdefghijklmnop.onion",
  ]);

  // Kept across a restart of the window, removed one at a time
  await page.reload();
  await goTo(page, "Quantum-safe");
  await page.getByRole("button", { name: "Remove https://relay.example.com" }).click();
  await expect(page.getByRole("button", { name: "Remove https://relay.example.com" })).toHaveCount(0);
  expect((await call<{ pqRelayers: string[] }>(page, "GetConfig")).pqRelayers).toEqual([
    "http://abcdefghijklmnop.onion",
  ]);
});
