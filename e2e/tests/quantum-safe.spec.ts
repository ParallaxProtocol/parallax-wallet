import type { Locator, Page } from "@playwright/test";
import { test, expect, call, nodeRunning, goTo, FUNDED, OTHER, PASSWORD } from "../fixtures";
import { accountRow, dialog, openSettings, revealedWords, rowAction } from "./helpers/accounts";
import { balance, fillSend, LAX, openSend, sendRaw } from "./helpers/wallet";

// Quantum-safe accounts (PQ-ACCOUNT-SPEC.md; implementation plan §4.3,
// §4.5): made under a new 24-word phrase after checks against the
// development chain's contracts, activated by a payment from another of
// the wallet's accounts, and able to send and receive once that's final.

type PQAccount = {
  id: string;
  name: string;
  state: string;
  address: string;
};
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

test("makes a quantum-safe account and activates it from another account, Send and Receive greyed out until then", async ({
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
  await expect(page.getByText(/is ready to activate/)).toBeVisible({ timeout: 120_000 });

  // One of the wallet's accounts, the one now shown, with its address from the start
  const info = await call<{ selected: string; accounts: { id: string; kind: string; address: string }[] }>(
    page,
    "WalletInfo",
  );
  const listed = info.accounts.find((a) => a.kind === "pq");
  expect(listed?.address).toMatch(/^0x[0-9a-fA-F]{40}$/);
  expect(info.selected).toBe(listed?.id);

  // On to its activation: how it works, which account pays and how much, a review
  await page.getByRole("button", { name: "Activate it" }).click();
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByRole("button", { pressed: true })).toContainText("Main");
  await expect(page.getByLabel("Amount")).not.toHaveValue("");
  await page.getByRole("button", { name: "Review" }).click();
  await expect(page.getByText("Fee reserve top-up")).toBeVisible();
  await expect(page.getByText("Total", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Activate", exact: true }).click();
  await expect(page.getByText("Paid", { exact: true })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByRole("region", { name: "Settings" }).getByText(/Activating your account/)).toBeVisible();
  await expect.poll(async () => (await accounts(page))[0].state).toBe("deploying");

  // Done, on its Overview: meanwhile its Send and Receive are greyed out, in the sidebar and on its card
  await page.getByRole("button", { name: "Done", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Send", exact: true })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Receive", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Receive", exact: true })).toBeDisabled();

  // Final once deep enough (3 by default; 12 here): it sends and receives as any account
  await mine(page, 12);
  await call(page, "PQRefresh");
  await expect.poll(async () => (await accounts(page))[0].state).toBe("deployed");
  const [done] = await accounts(page);
  await page.reload();
  await expect(page.getByText(/At block #/)).toBeVisible();
  await expect(page.getByText("Not activated")).toHaveCount(0);
  await goTo(page, "Receive");
  await expect(page.getByText(done.address.slice(2, 6)).first()).toBeVisible();
});

/** An activated quantum-safe account, made through the backend for a test's setup. */
async function activatedAccount(page: Page): Promise<PQAccount> {
  await nodeRunning(page);
  const words = await call<string[]>(page, "PQNewWords");
  await call(page, "PQCreate", { words: words.join(" "), confirmed: true, name: "Vault" });
  const [acct] = await accounts(page);
  await call(page, "PQActivateFrom", acct.id, FUNDED.address, (5n * LAX).toString());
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

  // Blocks held: what's sent waits for one. The Send page, as from any
  // account: details, then a review with its fee and when it's final
  await call(page, "DevSetHold", true);
  await openSend(page);
  // Its fee is priced for the review: no fee to choose
  await expect(page.getByRole("radiogroup", { name: "Network fee" })).toHaveCount(0);
  await fillSend(page, OTHER.address, "1");
  await page.getByRole("button", { name: "Review" }).click();
  await expect(page.getByText(/^Up to .* LAX, usually about/)).toBeVisible();
  // A payment as any other: nothing to say of where it goes
  await expect(page.getByRole("switch")).toHaveCount(0);
  // Final at the confirmations set: 3 by default, about 30 minutes
  await expect(page.getByText(/Final in about 30 minutes/)).toBeVisible();
  await page.getByRole("button", { name: "Sign and send" }).click();
  await expect(page.getByRole("heading", { name: "Sent" })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("1 LAX is on its way")).toBeVisible();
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
  await page.getByRole("button", { name: "Done" }).click();
  await expect(page.getByText("Queued", { exact: true }).first()).toBeVisible();
  await page.getByRole("button", { name: "Remove from queue" }).click();
  await expect(page.getByRole("button", { name: "Remove from queue" })).toHaveCount(0);

  // Sped up, then a cancel tried, each confirmed in a dialog: "Keep waiting" is the default
  await page.getByRole("button", { name: "Speed up" }).click();
  const speedUp = page.getByRole("dialog", { name: "Speed up this transaction" });
  await speedUp.getByRole("button", { name: "Speed up" }).click();
  await expect(speedUp).toHaveCount(0);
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

test("shows a quantum-safe account's activity: its activation, LAX received, and a payment with its fee", async ({
  page,
}) => {
  test.setTimeout(240_000);
  const acct = await activatedAccount(page);
  // LAX sent straight to it, and a payment from it (each sealed in a block of its own)
  await sendRaw(page, FUNDED.address, acct.address, 2n);
  await call(page, "PQSend", acct.id, OTHER.address, LAX.toString());
  await call(page, "PQRefresh");
  // On the History page, as any account's
  await call(page, "WalletSelect", acct.id);
  await page.reload();
  await goTo(page, "History");
  // Rows named as history.spec reads them: what it was, then its block and counterparty
  const row = (name: RegExp) => page.getByRole("button", { name });
  await expect(row(/^Activated\s/)).toHaveCount(1);
  await expect(row(/^Received\s/)).toHaveCount(1);
  await expect(page.getByText("+2", { exact: false }).first()).toBeVisible();
  const sent = row(/^Sent\s+Block [\d,]+ · to /);
  await expect(sent).toHaveCount(1);
  await sent.click();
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
  await expect(row(/^Received\s+Block [\d,]+ · from Vault/)).toBeVisible();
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
  await call(page, "PQActivateFrom", acct.id, FUNDED.address, (5n * LAX).toString());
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
  await expect(page.getByText("Restored on this computer.")).toBeVisible();
  await expect(call(page, "PQSend", restored.id, OTHER.address, LAX.toString())).rejects.toThrow(/cancel anything/);
  await page.getByRole("button", { name: "Cancel anything pending" }).click();
  await expect(page.getByText(/Cancelling anything pending from another computer/)).toBeVisible();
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
  // Done: on to the account it moved into, an account as any other (no page of its own)
  await page.getByRole("button", { name: "Done", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
  expect((await call<{ selected: string }>(page, "WalletInfo")).selected).toBe(acct.id);
  await expect(page.getByRole("link", { name: "Quantum-safe", exact: true })).toHaveCount(0);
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

test("removes a quantum-safe account from Settings, not while a payment of its waits for a block", async ({ page }) => {
  test.setTimeout(240_000);
  const acct = await activatedAccount(page);
  // A payment held out of a block: the account can't be removed yet
  await call(page, "DevSetHold", true);
  await call(page, "PQSend", acct.id, OTHER.address, LAX.toString());
  await page.reload();
  await openSettings(page, "Accounts");
  await rowAction(page, "Vault", "Remove account");
  const remove = dialog(page, "Remove account");
  await expect(remove.getByText(/isn't in a block yet/)).toBeVisible();
  await expect(remove.getByLabel("Wallet password")).toHaveCount(0);
  await remove.getByRole("button", { name: "Close" }).last().click();
  await expect(remove).toBeHidden();

  // In a block: it goes, with the password, its fee reserve said to come back with it
  await call(page, "DevSetHold", false);
  await mine(page, 1);
  await rowAction(page, "Vault", "Remove account");
  await expect(remove.getByText(/brings it back/)).toBeVisible();
  await expect(remove.getByText(/fee reserve holds .* LAX/)).toBeVisible();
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
});
