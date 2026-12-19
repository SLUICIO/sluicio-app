// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// SyntaxView — Prism-backed read-only viewer for schema content. Maps
// the schema's declared `format` onto a Prism language and renders the
// highlighted markup. When the format does not say, the content does: JSON
// and XML are recognised. Anything else is plain monospace text.

import { useMemo } from "react";

import Prism from "prismjs";
// Languages we actually use across the catalogue. Adding more is one
// import line each.
import "prismjs/components/prism-markup"; // xml / html / svg / xslt-as-xml
import "prismjs/components/prism-json";
import "prismjs/components/prism-yaml";
// Liquid is a template language and needs this one first. Without it, its
// hook throws while highlighting any language, not only Liquid.
import "prismjs/components/prism-markup-templating";
import "prismjs/components/prism-liquid";
import "prismjs/components/prism-protobuf";
import "prismjs/components/prism-bash"; // used by openapi-as-yaml diffs etc.

const FORMAT_TO_LANGUAGE: Record<string, string> = {
  json: "json",
  jsonschema: "json",
  yaml: "yaml",
  yml: "yaml",
  xml: "markup",
  xsd: "markup",
  xslt: "markup",
  html: "markup",
  liquid: "liquid",
  protobuf: "protobuf",
  proto: "protobuf",
  avro: "json", // Avro schemas are JSON in practice
  openapi: "yaml", // most teams write OpenAPI in YAML
  text: "none",
  other: "none",
};

export function formatToLanguage(format: string | undefined | null): string {
  if (!format) return "none";
  return FORMAT_TO_LANGUAGE[format.toLowerCase()] ?? "none";
}

/** The language to highlight in: what the format says, unless the content
 *  says otherwise (OpenAPI is written in both YAML and JSON). */
export function languageOf(format: string | undefined | null, content: string): string {
  const lang = formatToLanguage(format);
  const start = content.trimStart();
  if (lang === "none" && start.startsWith("<")) return "markup";
  if (lang === "none" || lang === "yaml") {
    if (start.startsWith("{") || start.startsWith("[")) {
      try {
        JSON.parse(content);
        return "json";
      } catch {
        /* not JSON after all */
      }
    }
  }
  return lang;
}

interface Props {
  content: string;
  format: string;
  // When set, lines longer than the panel scroll horizontally instead
  // of wrapping. Defaults to true — code wants to keep its shape. Wrapped
  // text has no line numbers: a line there is not one row.
  noWrap?: boolean;
  // Optional max height; defaults to 360px.
  maxHeight?: number;
}

export default function SyntaxView({ content, format, noWrap = true, maxHeight = 360 }: Props) {
  const lang = languageOf(format, content);
  const html = useMemo(() => {
    if (lang === "none" || !Prism.languages[lang]) {
      return escapeHtml(content);
    }
    try {
      return Prism.highlight(content, Prism.languages[lang], lang);
    } catch {
      return escapeHtml(content);
    }
  }, [content, lang]);

  // A last line that only ends the one before it is not a line of its own.
  const lineCount = content.replace(/\r?\n$/, "").split("\n").length;

  return (
    <pre
      className={`syntax language-${lang}`}
      style={{
        margin: 0,
        padding: noWrap ? "12px 12px 12px 0" : 12,
        display: noWrap ? "flex" : undefined,
        fontSize: 12.5,
        lineHeight: 1.5,
        background: "var(--surface-3)",
        border: "1px solid var(--border)",
        borderRadius: 6,
        maxHeight,
        overflow: "auto",
        whiteSpace: noWrap ? "pre" : "pre-wrap",
        wordBreak: noWrap ? "normal" : "break-word",
      }}
    >
      {noWrap && (
        // Beside the code, not in it: a token (an XML comment) may run over
        // several lines, and the numbers are not to be copied along.
        <span className="syntax__lines" aria-hidden="true">
          {Array.from({ length: lineCount }, (_, i) => i + 1).join("\n")}
        </span>
      )}
      <code
        className={`language-${lang}`}
        // Prism's output is safe to inject — it escapes the source before
        // wrapping tokens in spans.
        dangerouslySetInnerHTML={{ __html: html }}
      />
    </pre>
  );
}

function escapeHtml(s: string): string {
  return s
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
}

// SyntaxStatus is a tiny indicator that lets pages confirm Prism loaded
// — useful when a format the user picked isn't actually supported.
export function isSupportedFormat(format: string | undefined | null): boolean {
  const lang = formatToLanguage(format);
  return lang !== "none" && !!Prism.languages[lang];
}

