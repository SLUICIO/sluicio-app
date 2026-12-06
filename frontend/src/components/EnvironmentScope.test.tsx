// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The pages under EnvironmentScope read with the environment it holds.
// main.tsx renders in StrictMode, which on a full page load mounts every
// component, runs its effect cleanups and mounts it again; the scope used
// to clear the environment in that cleanup, so the pages' second run of
// their effects read every environment (the Metrics tab's catalog, the
// Overview's traffic count), while in-app navigation, which mounts no
// scope, was fine.

import { act, render } from "@testing-library/react";
import { StrictMode, useEffect } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { describe, expect, it } from "vitest";
import { getActiveEnvironments } from "../lib/activeEnvironment";
import EnvironmentScope from "./EnvironmentScope";

function Probe({ seen }: { seen: Array<string[] | null> }) {
  useEffect(() => {
    seen.push(getActiveEnvironments());
  }, [seen]);
  return null;
}

describe("EnvironmentScope", () => {
  it("keeps the environment for the pages' effects through StrictMode's remount", async () => {
    const seen: Array<string[] | null> = [];
    const view = render(
      <StrictMode>
        <MemoryRouter initialEntries={["/integrations/i1/metrics?env=prod"]}>
          <Routes>
            <Route element={<EnvironmentScope />}>
              <Route path="/integrations/:id/metrics" element={<Probe seen={seen} />} />
            </Route>
          </Routes>
        </MemoryRouter>
      </StrictMode>,
    );
    await act(async () => {});
    expect(seen.length).toBeGreaterThan(0);
    for (const envs of seen) expect(envs).toEqual(["prod"]);
    expect(getActiveEnvironments()).toEqual(["prod"]);

    // Leaving the scoped pages clears it.
    view.unmount();
    await act(async () => {});
    expect(getActiveEnvironments()).toBeNull();
  });
});
