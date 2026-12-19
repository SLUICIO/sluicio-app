// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Highlighting failed without a sound: one language's missing part threw for
// all of them, and the fallback looks like code that has no colours.

import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import SyntaxView, { languageOf } from "./SyntaxView";

const tokens = (format: string, content: string) => {
  const { container, unmount } = render(<SyntaxView format={format} content={content} />);
  const found = { text: container.querySelector("code")?.textContent, kinds: [...container.querySelectorAll(".token")].map((t) => t.className) };
  unmount();
  return found;
};

describe("SyntaxView", () => {
  it("highlights every format it says it knows, and keeps the text", () => {
    for (const [format, content, kind] of [
      ["json", '{ "a": 1 }', "property"],
      ["avro", '{ "type": "record" }', "property"],
      ["yaml", "a: 1", "key"],
      ["xml", "<a b='c'/>", "tag"],
      ["xslt", "<xsl:template/>", "tag"],
      ["protobuf", "message A { string b = 1; }", "keyword"],
      ["liquid", "{{ a | upcase }}", "punctuation"],
    ]) {
      const got = tokens(format, content);
      expect(got.kinds.some((k) => k.includes(kind)), `${format}: ${got.kinds.join(", ")}`).toBe(true);
      expect(got.text).toBe(content);
    }
  });

  it("goes by the content when the format does not say", () => {
    expect(languageOf("", '{ "a": 1 }')).toBe("json");
    expect(languageOf("text", "  <a/>")).toBe("markup");
    expect(languageOf("openapi", '{ "openapi": "3.1.0" }')).toBe("json");
    expect(languageOf("openapi", "openapi: 3.1.0")).toBe("yaml");
    expect(languageOf("other", "{ not json }")).toBe("none");
    expect(tokens("other", "<b>").text).toBe("<b>");
  });

  it("numbers the lines beside the code, so copying the code leaves them out", () => {
    const lines = (content: string) => {
      const { container, unmount } = render(<SyntaxView format="json" content={content} />);
      const got = container.querySelector(".syntax__lines")?.textContent;
      unmount();
      return got;
    };
    expect(lines('{\n  "a": 1\n}')).toBe("1\n2\n3");
    expect(lines('{\n  "a": 1\n}\n')).toBe("1\n2\n3");
    expect(lines("{}")).toBe("1");
    expect(tokens("xml", "<!-- a\nb -->\n<a/>").text).toBe("<!-- a\nb -->\n<a/>");
  });
});
