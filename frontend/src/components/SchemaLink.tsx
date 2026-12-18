// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A schema's name that opens the schema beside the page (see SchemaDrawer).

import type { ReactNode } from "react";
import { useOpenSchema, type SchemaToOpen } from "../lib/schemaViewer";

interface Props {
  schema: SchemaToOpen;
  title?: string;
  className?: string;
  // Also called, for a popover that closes when one is chosen.
  onOpen?: () => void;
  children?: ReactNode;
}

export default function SchemaLink({ schema, title, className = "", onOpen, children }: Props) {
  const open = useOpenSchema();
  return (
    <button
      type="button"
      className={`${className} hover:underline`}
      style={{ background: "transparent", border: 0, padding: 0, font: "inherit", color: "var(--primary)", cursor: "pointer", textAlign: "left", maxWidth: "100%" }}
      title={title}
      onClick={(e) => {
        // The row it stands in opens something else.
        e.stopPropagation();
        open(schema);
        onOpen?.();
      }}
    >
      {children ?? schema.name}
    </button>
  );
}
