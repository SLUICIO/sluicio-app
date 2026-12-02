// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The search shortcut: ⌘K on a Mac, Ctrl+K elsewhere, as in most tools
// with a search box of this kind. Not both everywhere: Ctrl+K in a text
// field on a Mac deletes to the end of the line.

export function isMac(): boolean {
  return /Mac|iPhone|iPad/.test(navigator.platform);
}

export function isSearchShortcut(e: KeyboardEvent, mac = isMac()): boolean {
  if (e.key.toLowerCase() !== "k" || e.altKey || e.shiftKey || e.isComposing) return false;
  return mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
}
