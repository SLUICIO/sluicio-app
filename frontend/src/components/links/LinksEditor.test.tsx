// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The editor rows inside a form: add, reorder, remove, and the row the
// form's Save refuses is the one that says why.

import { describe, it, expect } from "vitest";
import { useState } from "react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ExternalLink } from "../../api/types";
import { cleanLinks } from "../../lib/externalLinks";
import LinksEditor from "./LinksEditor";

// A stand-in for the edit pages: rows in state, Save runs cleanLinks.
function Form({ onSave }: { onSave: (l: ExternalLink[]) => void }) {
  const [rows, setRows] = useState<ExternalLink[]>([]);
  const [problems, setProblems] = useState<Record<number, string>>({});
  return (
    <>
      <LinksEditor rows={rows} onChange={setRows} problems={problems} />
      <button
        type="button"
        onClick={() => {
          const c = cleanLinks(rows);
          setProblems(c.problems);
          if (Object.keys(c.problems).length === 0) onSave(c.links);
        }}
      >
        Save
      </button>
    </>
  );
}

describe("LinksEditor", () => {
  it("adds, reorders and refuses a row that is not a web address", async () => {
    const saved: ExternalLink[][] = [];
    render(<Form onSave={(l) => saved.push(l)} />);
    await userEvent.click(screen.getByRole("button", { name: "+ Add link" }));
    // A new row's address has focus, ready to paste into.
    expect(screen.getByLabelText("Address of link 1")).toHaveFocus();
    await userEvent.type(screen.getByLabelText("Address of link 1"), "javascript:alert(1)");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(saved).toHaveLength(0);
    expect(screen.getByText("Only http and https addresses")).toBeInTheDocument();

    await userEvent.clear(screen.getByLabelText("Address of link 1"));
    await userEvent.type(screen.getByLabelText("Address of link 1"), "wiki.example.com/orders");
    await userEvent.type(screen.getByLabelText("Label of link 1"), "Runbook");
    await userEvent.click(screen.getByRole("button", { name: "+ Add link" }));
    await userEvent.type(screen.getByLabelText("Address of link 2"), "https://console.example.com");
    await userEvent.click(screen.getAllByRole("button", { name: "Move up" })[1]);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(saved[0]).toEqual([
      { label: "", url: "https://console.example.com" },
      { label: "Runbook", url: "https://wiki.example.com/orders" },
    ]);

    await userEvent.click(screen.getByRole("button", { name: "Remove link 1" }));
    expect(screen.queryByLabelText("Address of link 2")).toBeNull();
  });

  it("offers no way to change a list the reader may not edit", () => {
    render(<LinksEditor rows={[{ label: "Runbook", url: "https://wiki.example.com" }]} onChange={() => {}} disabled />);
    expect(screen.queryByRole("button", { name: "+ Add link" })).toBeNull();
    expect(screen.getByLabelText("Address of link 1")).toBeDisabled();
  });
});
