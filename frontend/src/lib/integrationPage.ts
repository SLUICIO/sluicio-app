// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// What IntegrationLayout hands the tab under it: the integration it read
// once for every tab, and the way to read it again. A tab never fetches
// the integration itself, so switching tabs keeps the header as it was.

import { useOutletContext } from "react-router-dom";
import type { IntegrationDetail } from "../api/types";

export interface IntegrationPageContext {
  id: string;
  // Kept across tab switches. A tab renders only once the first read
  // has landed; the layout shows the loading and failed states.
  detail: IntegrationDetail;
  // Read the integration again. quiet: no loading state, and a failure
  // keeps what is on screen (auto-refresh, after a save).
  reload: (quiet?: boolean) => void;
  // Replace the detail optimistically, ahead of a reload.
  setDetail: (d: IntegrationDetail) => void;
  // Where a tab portals buttons of its own into the header (Messages:
  // saved views, share, save as view), so they take no room on the
  // tabs that have none. null until the header has mounted.
  tabActions: HTMLElement | null;
}

export function useIntegrationPage(): IntegrationPageContext {
  return useOutletContext<IntegrationPageContext>();
}
