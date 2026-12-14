import type { Locator, Page } from "@playwright/test";
import { test, expect, call, nodeRunning, goTo, FUNDED, OTHER } from "../fixtures";
import { openSettings, revealedWords } from "./helpers/accounts";
import { sendRaw } from "./helpers/wallet";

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
