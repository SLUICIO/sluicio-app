// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { cleanLinks, linkText, linksChanged, linkUrlProblem, move, withScheme } from "./externalLinks";

describe("linkText", () => {
  it("shows the label when there is one", () => {
    expect(linkText({ label: " Runbook ", url: "https://wiki.example.com/x" })).toBe("Runbook");
  });
  it("falls back to the host without www", () => {
    expect(linkText({ label: "", url: "https://www.example.com/a/b" })).toBe("example.com");
    expect(linkText({ label: "", url: "http://console.example.com:8080/x" })).toBe("console.example.com:8080");
  });
});

describe("linkUrlProblem", () => {
  it("accepts http and https", () => {
    expect(linkUrlProblem("https://example.com")).toBeNull();
    expect(linkUrlProblem(" http://example.com/a?b=1 ")).toBeNull();
  });
  it("refuses what is not a web address", () => {
    for (const u of ["", "https://", "javascript:alert(1)", "JavaScript:alert(1)", "mailto:a@example.com", "data:text/html,x", "ftp://example.com", "file:///etc/passwd"]) {
      expect(linkUrlProblem(u), u).not.toBeNull();
    }
  });
});

describe("cleanLinks", () => {
  it("drops empty rows, trims and keeps order", () => {
    const r = cleanLinks([
      { label: " A ", url: " https://a.example.com " },
      { label: "", url: "" },
      { label: "", url: "https://b.example.com" },
    ]);
    expect(r.problems).toEqual({});
    expect(r.links).toEqual([
      { label: "A", url: "https://a.example.com" },
      { label: "", url: "https://b.example.com" },
    ]);
  });
  it("points at the rows that are wrong, by their index in the editor", () => {
    const r = cleanLinks([
      { label: "", url: "https://a.example.com" },
      { label: "Runbook", url: "" },
      { label: "", url: "javascript:alert(1)" },
    ]);
    expect(Object.keys(r.problems)).toEqual(["1", "2"]);
  });
});

describe("move", () => {
  it("swaps with the neighbour and stays inside the list", () => {
    expect(move(["a", "b", "c"], 0, 1)).toEqual(["b", "a", "c"]);
    expect(move(["a", "b", "c"], 2, -1)).toEqual(["a", "c", "b"]);
    const rows = ["a", "b"];
    expect(move(rows, 0, -1)).toBe(rows);
    expect(move(rows, 1, 1)).toBe(rows);
  });
});

describe("withScheme", () => {
  it("adds https to an address typed without a scheme", () => {
    expect(withScheme(" wiki.example.com/pim ")).toBe("https://wiki.example.com/pim");
    expect(withScheme("//example.com/x")).toBe("https://example.com/x");
    expect(linkUrlProblem("example.com")).toBeNull();
  });
  it("leaves a named scheme alone, so a script is still refused", () => {
    expect(withScheme("javascript:alert(1)")).toBe("javascript:alert(1)");
    expect(withScheme("http://example.com")).toBe("http://example.com");
  });
  it("saves the address with the scheme added", () => {
    expect(cleanLinks([{ label: "", url: "wiki.example.com" }]).links).toEqual([{ label: "", url: "https://wiki.example.com" }]);
  });
});

describe("linksChanged", () => {
  const saved = [{ label: "Runbook", url: "https://wiki.example.com" }];
  it("ignores empty rows and surrounding space", () => {
    expect(linksChanged([{ label: " Runbook ", url: "https://wiki.example.com " }, { label: "", url: "" }], saved)).toBe(false);
  });
  it("counts an invalid row, so Save can show what is wrong with it", () => {
    expect(linksChanged([...saved, { label: "", url: "javascript:x" }], saved)).toBe(true);
  });
  it("counts a new order", () => {
    const two = [...saved, { label: "", url: "https://b.example.com" }];
    expect(linksChanged([two[1], two[0]], two)).toBe(true);
  });
});
