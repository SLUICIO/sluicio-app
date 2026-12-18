// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({ admin: false, limits: {} as Record<string, unknown> }));
vi.mock("../lib/useCurrentUser", () => ({ useCurrentUser: () => ({ can: () => state.admin }) }));
vi.mock("../api/client", () => ({ api: { getLimits: () => Promise.resolve(state.limits) } }));

const { DeploymentLimitsBanner } = await import("./DeploymentLimitsBanner");

describe("the deployment limits banner", () => {
  it("tells everyone when a pausing instance refuses telemetry", async () => {
    state.admin = false;
    state.limits = { storage: { limit_bytes: 50e9, used_bytes: 50.2e9, at_limit: true, action: "pause" } };
    render(<DeploymentLimitsBanner />);
    expect((await screen.findByRole("alert")).textContent).toMatch(/Storage limit reached.*50 GB of its 50 GB.*refused/);
  });

  it("tells admins that a full instance is deleting its oldest telemetry", async () => {
    state.limits = { storage: { limit_bytes: 50e9, used_bytes: 50.2e9, at_limit: true, action: "delete_oldest" } };
    state.admin = true;
    const { unmount } = render(<DeploymentLimitsBanner />);
    expect((await screen.findByRole("status")).textContent).toMatch(/oldest telemetry is being deleted/);
    unmount();
    // Telemetry keeps arriving, so nobody else needs to be told.
    state.admin = false;
    render(<DeploymentLimitsBanner />);
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("warns admins, and only admins, from 80%", async () => {
    state.limits = { storage: { limit_bytes: 50e9, used_bytes: 42e9 } };
    state.admin = true;
    const { unmount } = render(<DeploymentLimitsBanner />);
    expect((await screen.findByRole("status")).textContent).toMatch(/Storage at 84%/);
    unmount();
    state.admin = false;
    render(<DeploymentLimitsBanner />);
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("tells admins when no integration or system can be added", async () => {
    state.admin = true;
    state.limits = { monitored_entities: { used: 10, limit: 10 } };
    render(<DeploymentLimitsBanner />);
    expect((await screen.findByRole("status")).textContent).toMatch(/10 of 10 integrations and systems/);
  });

  it("warns admins from 80% of the integrations and systems, with a link to change plan", async () => {
    state.admin = true;
    state.limits = { plan_url: "https://portal.example.com/plan", monitored_entities: { used: 20, limit: 25 } };
    render(<DeploymentLimitsBanner />);
    const status = await screen.findByRole("status");
    expect(status.textContent).toMatch(/Integrations at 80%.*20 of 25/);
    expect(screen.getByRole("link", { name: "Change plan" })).toHaveAttribute("href", "https://portal.example.com/plan");
    // An admin here may have no account there.
    expect(status.textContent).toMatch(/Ask whoever manages your subscription/);
  });

  it("waits until 90% when the limit is above 25", async () => {
    state.admin = true;
    state.limits = { monitored_entities: { used: 40, limit: 50 } };
    const { unmount } = render(<DeploymentLimitsBanner />);
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByRole("status")).toBeNull();
    unmount();
    state.limits = { monitored_entities: { used: 45, limit: 50 } };
    render(<DeploymentLimitsBanner />);
    const status = await screen.findByRole("status");
    expect(status.textContent).toMatch(/Integrations at 90%.*45 of 50/);
    // No link to change plan, so nobody to ask about it either.
    expect(status.textContent).not.toMatch(/subscription/);
  });

  it("shows nothing when the deployment sets no limits", async () => {
    state.admin = true;
    state.limits = {};
    const { container } = render(<DeploymentLimitsBanner />);
    await new Promise((r) => setTimeout(r, 0));
    expect(container.textContent).toBe("");
  });
});
