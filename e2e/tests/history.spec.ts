import fs from "node:fs";
import path from "node:path";
import type { Page } from "@playwright/test";
import { test, expect, call, goTo, answerDialogs, FUNDED, OTHER } from "../fixtures";
import { sendRaw } from "./helpers/wallet";

/**
 * Main and Savings with a transfer each way: Main sends Savings 5 LAX,
 * Savings sends 2 back. Main is selected, its History open. Returns the
 * two transactions' hashes.
 */
async function twoWays(page: Page) {
  await call(page, "WalletImportPrivateKey", OTHER.name, OTHER.key);
  const out = await sendRaw(page, FUNDED.address, OTHER.address, 5n);
  const back = await sendRaw(page, OTHER.address, FUNDED.address, 2n);
  await call(page, "WalletSelect", FUNDED.address);
  await page.reload();
  await goTo(page, "History");
  return { out, back };
}

// A row is named as it reads: with whom, then what it was, when, and its block
const row = (page: Page, name: RegExp) => page.getByRole("button", { name });
// The filters are cards, the list's tabs, each named by its kind and what it holds
const tab = (page: Page, kind: string) => page.getByRole("tab", { name: new RegExp(`^${kind}`) });

test("lists what was sent and received, each named by its counterparty", async ({ page }) => {
  await twoWays(page);
  await expect(row(page, /^Savings\s+Sent\b.*Block \d+/)).toBeVisible();
  await expect(row(page, /^Savings\s+Received\b.*Block \d+/)).toBeVisible();
  // The rows' amounts (the cards above say what the filters hold alike)
  await expect(page.locator("div").filter({ hasText: /^−5 LAX$/ })).toBeVisible();
  await expect(page.locator("div").filter({ hasText: /^\+2 LAX$/ })).toBeVisible();

  // The other side's history, from Savings
  await page.getByRole("button", { name: "Main", exact: true }).click();
  await page
    .getByRole("listbox", { name: "Accounts" })
    .getByRole("option", { name: /^Savings/ })
    .click();
  await expect(row(page, /^Main\s+Received\b.*Block \d+/)).toBeVisible();
  await expect(row(page, /^Main\s+Sent\b.*Block \d+/)).toBeVisible();
});

test("filters by what was received or sent", async ({ page }) => {
  await twoWays(page);
  const sent = row(page, /^Savings\s+Sent\b/);
  const received = row(page, /^Savings\s+Received\b/);

  await tab(page, "Sent").click();
  await expect(tab(page, "Sent")).toHaveAttribute("aria-selected", "true");
  await expect(sent).toBeVisible();
  await expect(received).toBeHidden();

  await tab(page, "Received").click();
  await expect(received).toBeVisible();
  await expect(sent).toBeHidden();

  // Nothing mined by this account: the list says so, and Clear brings everything back
  await tab(page, "Mined").click();
  await expect(page.getByText("Nothing in this account's history matches.")).toBeVisible();
  await tab(page, "All").click();
  await expect(sent).toBeVisible();
  await expect(received).toBeVisible();
});

test("searches by a counterparty's name, by block, and by transaction", async ({ page }) => {
  const { out } = await twoWays(page);
  const search = page.getByRole("combobox", { name: "Search by contact, address, transaction or block" });

  // A name: the suggestion narrows the history to what went with it
  await search.fill("Sav");
  await page.getByRole("option", { name: /Savings/ }).click();
  await expect(page.getByText("With Savings")).toBeVisible();
  await expect(row(page, /^Savings\s+Sent\b/)).toBeVisible();
  await page.getByRole("button", { name: "Clear" }).last().click();
  await expect(page.getByText("With Savings")).toBeHidden();

  // A name nobody has
  await search.fill("nobody");
  await search.press("Enter");
  await expect(page.getByText("No contact or account by that name.", { exact: false })).toBeVisible();
  await page.getByRole("button", { name: "Close" }).click();

  // A transaction's hash: the history starts from it, opened in the inspector
  await search.fill(out);
  await search.press("Enter");
  await expect(page.getByText(/^From transaction 0x/)).toBeVisible();
  await expect(row(page, /^Savings\s+Sent\b/)).toHaveAttribute("aria-expanded", "true");
  const inspector = page.getByRole("dialog", { name: "Sent" });
  await expect(inspector.getByText("Value5 LAX")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(inspector).toBeHidden();
  await page.getByRole("button", { name: "Clear" }).last().click();

  // A block number: the history starts from that block, older items only
  const name = await row(page, /^Savings\s+Received\b/).getAttribute("aria-labelledby");
  const label = await page.locator(`[id="${name}"]`).textContent();
  const block = Number(label!.match(/Block (\d+)/)![1]);
  await search.fill(`#${block - 1}`);
  await search.press("Enter");
  await expect(page.getByText(`From block ${block - 1}`)).toBeVisible();
  await expect(row(page, /^Savings\s+Sent\b/)).toBeVisible();
  await expect(row(page, /^Savings\s+Received\b/)).toBeHidden();
});

test("opens a transaction's details", async ({ page }) => {
  const { out } = await twoWays(page);
  const sent = row(page, /^Savings\s+Sent\b/);
  await sent.click();
  await expect(sent).toHaveAttribute("aria-expanded", "true");

  // In the inspector, over the list: named by what it was
  const details = page.getByRole("dialog", { name: "Sent" });
  await expect(details.getByText(/^\d+ confirmations?$/)).toBeVisible();
  await expect(details).toContainText("Value5 LAX");
  await expect(details).toContainText("Nonce0");
  await expect(details).toContainText(out.slice(0, 10));
  await expect(details.getByText("to Savings")).toBeVisible();

  await details.getByRole("button", { name: "Close" }).click();
  await expect(details).toBeHidden();
  await expect(sent).toHaveAttribute("aria-expanded", "false");
});

test("exports what's shown as a CSV file", async ({ app, page, home }) => {
  const { out, back } = await twoWays(page);
  const file = path.join(home, "activity.csv");
  await answerDialogs(app, file);

  const exportButton = page.getByRole("button", { name: "Export" });
  // Once the history is indexed
  await expect(exportButton).toBeEnabled({ timeout: 60_000 });
  await exportButton.click();
  await expect(page.getByText("Exported 2 rows.")).toBeVisible();

  const lines = fs.readFileSync(file, "utf8").trim().split(/\r?\n/);
  expect(lines[0]).toContain("Date (UTC),Block,Type,Status,From,To,Counterparty,Amount (LAX)");
  expect(lines).toHaveLength(3);
  const csv = lines.join("\n");
  expect(csv).toContain(out);
  expect(csv).toContain(back);
  expect(csv).toContain("Savings");
});

test("an export cancelled at the dialog writes nothing", async ({ app, page, home }) => {
  await twoWays(page);
  await answerDialogs(app, null);
  const exportButton = page.getByRole("button", { name: "Export" });
  await expect(exportButton).toBeEnabled({ timeout: 60_000 });
  await exportButton.click();
  await expect(page.getByText(/^Exported/)).toBeHidden();
  expect(fs.readdirSync(home).filter((f) => f.endsWith(".csv"))).toEqual([]);
});
