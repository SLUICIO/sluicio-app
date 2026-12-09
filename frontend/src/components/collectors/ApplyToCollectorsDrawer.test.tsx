// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({
  validateCollectorConfig: vi.fn(),
}));
vi.mock("../../api/client", () => ({ api }));
// A plain text box for the editor, so the test can type into it.
vi.mock("../CodeEditor", () => ({
  default: ({
    value,
    onChange,
  }: {
    value: string;
    onChange: (v: string) => void;
  }) => (
    <textarea
      aria-label="editor"
      value={value}
      onChange={(e) => onChange(e.target.value)}
    />
  ),
}));
vi.mock("../../lib/useLicense", () => ({ useFeature: () => true }));
vi.mock("../../lib/useCurrentUser", () => ({
  useCurrentUser: () => ({ otelflowUrl: "" }),
}));

const { default: ApplyToCollectorsDrawer } =
  await import("./ApplyToCollectorsDrawer");

const row = (id: string, host: string) => ({
  collector: {
    id,
    group_id: "g",
    group_name: "Platform",
    instance_uid: id,
    kind: "supervisor",
    capabilities: [],
    description: { "host.name": host },
  },
  changed: ["logs"],
  skipped: [],
  already_dropped: false,
});
const before = "processors:\n  batch: {}\n";
const after =
  "processors:\n  batch: {}\n  filter/sluicio-trim:\n    error_mode: ignore\n";
const renamed =
  "processors:\n  batch: {}\n  filter/drop-noise:\n    error_mode: ignore\n";

describe("reviewing changes to several collectors", () => {
  it("lets one change be edited further, checks it again and sends what was edited", async () => {
    api.validateCollectorConfig.mockResolvedValue({
      checked: true,
      validation: { valid: true, diagnostics: [], checked_version: "0.166.0" },
    });
    const send = vi
      .fn()
      .mockResolvedValue({ deployment: { id: "d" }, delivered: true });
    render(
      <MemoryRouter>
        <ApplyToCollectorsDrawer
          source={{
            title: "Drop logs",
            lead: "",
            key: "k",
            list: () =>
              Promise.resolve([row("c1", "gw-1"), row("c2", "gw-2")] as never),
            preview: () =>
              Promise.resolve({
                before,
                config: after,
                changed: ["logs"],
                skipped: [],
                already_dropped: false,
              }),
            send,
            alwaysProposed: false,
            messagePlaceholder: "",
          }}
          onClose={() => undefined}
        />
      </MemoryRouter>,
    );
    expect(await screen.findByText("gw-1")).toBeInTheDocument();
    for (const box of screen.getAllByRole("checkbox")) fireEvent.click(box);
    fireEvent.click(screen.getByRole("button", { name: "Review 2 changes" }));
    const edits = await screen.findAllByRole("button", { name: "Edit" });

    // Rename the processor on the first collector.
    fireEvent.click(edits[0]);
    const editor = await screen.findByLabelText("editor");
    fireEvent.change(editor, { target: { value: renamed } });
    fireEvent.click(screen.getByRole("button", { name: "Check and keep" }));
    expect(
      await screen.findByRole("button", { name: "Send 2 changes" }),
    ).toBeInTheDocument();
    expect(api.validateCollectorConfig).toHaveBeenLastCalledWith(
      "c1",
      renamed,
      false,
    );

    fireEvent.click(screen.getByRole("button", { name: "Send 2 changes" }));
    expect(await screen.findAllByText("Sent.")).toHaveLength(2);
    expect(send).toHaveBeenCalledWith("c1", renamed, "", false);
    expect(send).toHaveBeenCalledWith("c2", after, "", false);
  });
});
