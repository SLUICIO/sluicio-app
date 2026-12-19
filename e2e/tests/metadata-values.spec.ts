// SPDX-License-Identifier: Apache-2.0
//
// The metadata fields page says which integrations have which value, and
// which have none.
import { test, expect } from "@playwright/test";
import { ADMIN_EMAIL, ADMIN_PASSWORD, logIn } from "./fixtures";

test("a metadata field shows the integrations behind each value", async ({ page, request }) => {
  const run = Date.now().toString(36);
  const label = `Level ${run}`;
  const key = `level_${run}`;
  await request.post("/api/v1/auth/login", { data: { email: ADMIN_EMAIL, password: ADMIN_PASSWORD } });
  const field = await (
    await request.post("/api/v1/metadata-fields", {
      data: { key, label, type: "select", options: ["P1", "P2"], description: "", applies_to_integration: true },
    })
  ).json();
  const ids: string[] = [];
  const integration = async (name: string) => {
    const slug = `${name.toLowerCase()}-${run}`;
    const made = await (
      await request.post("/api/v1/integrations", {
        data: { slug, name: `${name} ${run}`, matchers: [{ operator: "equals", value: slug }] },
      })
    ).json();
    ids.push(made.integration?.id ?? made.id);
    return ids[ids.length - 1];
  };
  try {
    const orders = await integration("Orders");
    await integration("Stock");
    expect((await request.put(`/api/v1/integrations/${orders}/metadata`, { data: { [key]: "P1" } })).ok()).toBe(true);

    await logIn(page);
    await page.goto("/metadata-fields");
    const values = page.getByRole("button", { name: `Values of ${label}` });
    await expect(values).toContainText("P1");
    await values.click();

    const drawer = page.getByRole("dialog");
    await expect(drawer.getByRole("region", { name: "P1" }).getByRole("link", { name: `Orders ${run}` })).toBeVisible();
    await expect(drawer.getByRole("region", { name: "P2" })).toContainText("No integration has this value.");
    await expect(drawer.getByRole("region", { name: "No value" }).getByRole("link", { name: `Stock ${run}` })).toBeVisible();

    await drawer.getByRole("region", { name: "P1" }).getByRole("link", { name: "Show in the list" }).click();
    await expect(page.getByRole("link", { name: `Orders ${run}` })).toBeVisible();
    await expect(page.getByRole("link", { name: `Stock ${run}` })).toHaveCount(0);
  } finally {
    for (const id of ids) await request.delete(`/api/v1/integrations/${id}`);
    if (field.id) await request.delete(`/api/v1/metadata-fields/${field.id}`);
  }
});
