// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Opening a schema from wherever its name stands. The drawer is drawn once,
// by SchemaViewerProvider around the pages, and not by the row that was
// clicked: a list that refreshes itself would otherwise close it.

import { createContext, useContext } from "react";

export interface SchemaToOpen {
  id: string;
  name: string;
  version?: string;
}

export const SchemaViewerContext = createContext<(schema: SchemaToOpen) => void>(() => {});

export const useOpenSchema = () => useContext(SchemaViewerContext);
