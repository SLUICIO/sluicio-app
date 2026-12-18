// SPDX-License-Identifier: Apache-2.0
//
// A schema registry (issue #44): an admin connects one, its schemas appear
// in the catalogue read-only, a version it no longer has stays until it is
// deleted, and deleting the connection takes what nothing uses with it. The
// registry is an uploaded document, so the cell needs to reach nothing.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";

const registry = (run: string, versions: string[]) =>
  Buffer.from(
    JSON.stringify({
      specversion: "1.0-rc4",
      registryid: "e2e",
      schemagroups: {
        [`shop.${run}`]: {
          schemas: {
            [`Order.${run}`]: {
              meta: { defaultversionid: versions[versions.length - 1] },
              versions: Object.fromEntries(
                versions.map((v) => [v, { versionid: v, format: "JsonSchema/draft-07", schema: { title: `order ${v}`, type: "object" } }]),
              ),
            },
          },
        },
      },
    }),
  );

test("a registry's schemas are kept in the catalogue", async ({ page }) => {
  const run = Date.now().toString(36);
  const name = `e2e registry ${run}`;
  const order = `Order.${run}`;
  await logIn(page);
  const api = page.request;
  const ours = async () =>
    ((await (await api.get("/api/v1/settings/schema-registries")).json()).registries as { id: string; name: string }[]).find((r) => r.name === name);

  try {
    await page.goto("/settings?tab=system&sub=schema-registries");
    const settings = page.getByTestId("schema-registry-settings");
    await settings.getByRole("button", { name: "Connect a registry" }).click();

    // What is missing is marked where it is missing.
    await page.getByRole("button", { name: "Connect and sync" }).click();
    await expect(page.getByLabel("Name", { exact: true })).toHaveAttribute("aria-invalid", "true");
    await expect(page.getByRole("textbox", { name: "Address" })).toHaveAttribute("aria-invalid", "true");

    await page.getByLabel("Name", { exact: true }).fill(name);
    await page.getByLabel("Read from").selectOption("upload");
    await page.getByLabel("Registry document").setInputFiles({ name: "registry.json", mimeType: "application/json", buffer: registry(run, ["1", "2"]) });
    await page.getByRole("button", { name: "Test and list groups" }).click();
    await expect(page.getByText("The registry answers: 1 group, 1 schemas.")).toBeVisible();
    await page.getByRole("button", { name: "Connect and sync" }).click();
    const card = settings.getByTestId("schema-registry").filter({ hasText: name });
    await expect(card.getByText(/2 added/)).toBeVisible({ timeout: 20_000 });

    await card.getByRole("link", { name: "2 schema versions" }).click();
    const rows = page.getByRole("row").filter({ hasText: order });
    await expect(rows).toHaveCount(2);
    await expect(rows.getByRole("button", { name: "Edit" })).toHaveCount(0);
    await expect(rows.getByRole("button", { name: "Delete" })).toHaveCount(0);
    await rows.last().getByRole("button", { name: order }).click();
    await expect(page.getByText("order 2")).toBeVisible();

    // A document without version 1: it is marked, and can now be deleted.
    await page.goto("/settings?tab=system&sub=schema-registries");
    await card.getByRole("button", { name: `Edit ${name}` }).click();
    await page.getByLabel("Registry document").setInputFiles({ name: "registry.json", mimeType: "application/json", buffer: registry(run, ["2"]) });
    await page.getByRole("button", { name: "Save and sync" }).click();
    await expect(card.getByText(/1 removed/)).toBeVisible({ timeout: 20_000 });
    await card.getByRole("link", { name: "1 no longer in the registry" }).click();
    await expect(rows).toHaveCount(1);
    page.once("dialog", (d) => d.accept());
    await rows.getByRole("button", { name: "Delete" }).click();
    await expect(rows).toHaveCount(0);

    await page.goto("/settings?tab=system&sub=schema-registries");
    page.once("dialog", (d) => d.accept());
    await card.getByRole("button", { name: `Delete ${name}` }).click();
    await expect(card).toHaveCount(0);
    expect((await (await api.get(`/api/v1/schemas?q=${order}`)).json()).schemas).toHaveLength(0);
  } finally {
    const left = await ours();
    if (left) await api.delete(`/api/v1/settings/schema-registries/${left.id}`);
  }
});
