// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { isSearchShortcut } from "./shortcut";

const key = (init: KeyboardEventInit) => new KeyboardEvent("keydown", { key: "k", ...init });

describe("isSearchShortcut", () => {
  it("is Ctrl+K on Windows and Linux, ⌘K on a Mac", () => {
    expect(isSearchShortcut(key({ ctrlKey: true }), false)).toBe(true);
    expect(isSearchShortcut(key({ metaKey: true }), true)).toBe(true);
    expect(isSearchShortcut(key({ ctrlKey: true, key: "K" }), false)).toBe(true);
  });

  // Ctrl+K in a text field on a Mac deletes to the end of the line.
  it("leaves the other platform's keys, and other combinations, alone", () => {
    expect(isSearchShortcut(key({ ctrlKey: true }), true)).toBe(false);
    expect(isSearchShortcut(key({ metaKey: true }), false)).toBe(false);
    expect(isSearchShortcut(key({}), false)).toBe(false);
    expect(isSearchShortcut(key({ ctrlKey: true, shiftKey: true }), false)).toBe(false);
    expect(isSearchShortcut(key({ ctrlKey: true, key: "f" }), false)).toBe(false);
  });
});
