// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Claiming a managed instance from its setup page. The token arrives in
// the link's fragment, and the page has to have it however the link was
// opened: pasted into a tab already showing the page (no reload happens)
// included.

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const server = vi.hoisted(() => ({ sent: [] as { token?: string }[], refuse: "" }));
vi.mock("../api/client", () => ({
  api: {
    listSsoProviders: () => Promise.resolve({ providers: [] }),
    installState: () => Promise.resolve({ fresh: true, managed: true }),
    discoverSso: () => Promise.resolve({}),
    bootstrapAdmin: (body: { token?: string }) => {
      server.sent.push(body);
      return server.refuse ? Promise.reject(new Error(server.refuse)) : Promise.resolve();
    },
    login: () => Promise.resolve({}),
  },
}));
vi.mock("../lib/useBranding", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../lib/useBranding")>()),
  useBranding: () => null,
  useLoginBranding: () => null,
  brandingLogoFor: () => null,
  applyBrandingToDocument: () => {},
}));

const { default: Login } = await import("./Login");

const NEEDS_LINK = /Open the setup link you were sent/;

async function claim() {
  fireEvent.change(screen.getByLabelText("Email"), { target: { value: "ada@example.com" } });
  fireEvent.change(screen.getByLabelText("Password"), { target: { value: "correct-horse" } });
  fireEvent.change(screen.getByLabelText("Confirm password"), { target: { value: "correct-horse" } });
  const n = server.sent.length;
  fireEvent.submit(screen.getByLabelText("Email").closest("form")!);
  await waitFor(() => expect(server.sent.length).toBe(n + 1));
  return server.sent[n];
}

describe("the setup page of a managed instance", () => {
  beforeEach(() => {
    server.sent = [];
    server.refuse = "";
    window.sessionStorage.clear();
    window.history.replaceState(null, "", "/");
    vi.stubGlobal("fetch", () => Promise.resolve(new Response(JSON.stringify({ announcements: [] }))));
  });

  it("takes a link pasted into the open tab", async () => {
    render(<Login onSuccess={async () => {}} />);
    await screen.findByText(NEEDS_LINK);

    act(() => {
      window.history.replaceState(null, "", "/#t=abc123");
      window.dispatchEvent(new Event("hashchange"));
    });
    await waitFor(() => expect(screen.queryByText(NEEDS_LINK)).toBeNull());
    expect(window.location.hash).toBe("");
    expect((await claim()).token).toBe("abc123");
  });

  it("still has the token after a reload, and forgets it once claimed", async () => {
    window.history.replaceState(null, "", "/#t=abc123");
    const first = render(<Login onSuccess={async () => {}} />);
    await screen.findByLabelText("Confirm password");
    first.unmount();

    const onSuccess = vi.fn(async () => {});
    render(<Login onSuccess={onSuccess} />);
    await screen.findByLabelText("Confirm password");
    expect(screen.queryByText(NEEDS_LINK)).toBeNull();
    expect((await claim()).token).toBe("abc123");
    await waitFor(() => expect(onSuccess).toHaveBeenCalled());
    expect(window.sessionStorage.length).toBe(0);
  });

  it("does not keep a token the server refused", async () => {
    server.refuse = "403 this instance needs a valid setup link to claim";
    window.history.replaceState(null, "", "/#t=stale");
    render(<Login onSuccess={async () => {}} />);
    await screen.findByLabelText("Confirm password");
    await claim();
    await screen.findByText(/no longer valid/);
    expect(window.sessionStorage.length).toBe(0);
  });
});
