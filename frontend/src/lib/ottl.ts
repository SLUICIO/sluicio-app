// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Writing values into OTTL conditions. An OTTL string literal is read
// like a Go one, so a backslash has to be doubled as well as a quote
// escaped: "^rabbitmq\." is refused by the collector, "^rabbitmq\\." is
// the regex ^rabbitmq\. that was meant.

// ottlEscape escapes s for the inside of an OTTL string literal.
export function ottlEscape(s: string): string {
  return s.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
}

// regexLiteral escapes regex metacharacters, so s matches only itself.
export function regexLiteral(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}
