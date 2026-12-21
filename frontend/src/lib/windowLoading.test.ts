// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it } from "vitest";
import { createWindowLoadingStore, FIRST_READ_GRACE_MS, SETTLE_MS } from "./windowLoading";

function setup() {
  let t = 1000;
  const timers: Array<{ at: number; fn: () => void }> = [];
  const store = createWindowLoadingStore(
    () => t,
    (fn, ms) => timers.push({ at: t + ms, fn }),
  );
  const advance = (ms: number) => {
    t += ms;
    for (const x of timers.splice(0)) {
      if (x.at <= t) x.fn();
      else timers.push(x);
    }
  };
  return { store, advance };
}

describe("windowLoading", () => {
  it("is not busy for reads when no window was chosen (the auto-refresh)", () => {
    const { store } = setup();
    const done = store.begin();
    expect(store.busy()).toBe(false);
    done();
    expect(store.busy()).toBe(false);
  });

  it("is busy from the change until the new window's reads settle", () => {
    const { store, advance } = setup();
    store.markChange();
    expect(store.busy()).toBe(true);
    const a = store.begin();
    const b = store.begin();
    a();
    expect(store.busy()).toBe(true);
    b();
    expect(store.busy()).toBe(true);
    advance(SETTLE_MS + 20);
    expect(store.busy()).toBe(false);
  });

  it("stays on between a list and the read that follows it", () => {
    const { store, advance } = setup();
    store.markChange();
    store.begin()();
    advance(SETTLE_MS / 2);
    const numbers = store.begin();
    advance(SETTLE_MS * 3);
    expect(store.busy()).toBe(true);
    numbers();
    advance(SETTLE_MS + 20);
    expect(store.busy()).toBe(false);
  });

  it("ignores a read that started before the change", () => {
    const { store, advance } = setup();
    const before = store.begin();
    store.markChange();
    const after = store.begin();
    after();
    advance(SETTLE_MS + 20);
    expect(store.busy()).toBe(false);
    before();
    expect(store.busy()).toBe(false);
  });

  it("stops after the grace when the page reads nothing for the new window", () => {
    const { store, advance } = setup();
    store.markChange();
    expect(store.busy()).toBe(true);
    advance(FIRST_READ_GRACE_MS + 20);
    expect(store.busy()).toBe(false);
  });

  it("keeps waiting for a slow read past the grace", () => {
    const { store, advance } = setup();
    store.markChange();
    const slow = store.begin();
    advance(FIRST_READ_GRACE_MS * 10);
    expect(store.busy()).toBe(true);
    slow();
    advance(SETTLE_MS + 20);
    expect(store.busy()).toBe(false);
  });

  it("ends when the new window has been read, whatever reads come later", () => {
    const { store, advance } = setup();
    store.markChange();
    store.begin()();
    advance(SETTLE_MS + 20);
    expect(store.busy()).toBe(false);
    const refresh = store.begin();
    expect(store.busy()).toBe(false);
    refresh();
    expect(store.busy()).toBe(false);
  });

  it("tells its listeners only when busy flips", () => {
    const { store, advance } = setup();
    let calls = 0;
    store.subscribe(() => calls++);
    store.markChange();
    const a = store.begin();
    const b = store.begin();
    a();
    b();
    advance(SETTLE_MS + 20);
    expect(calls).toBe(2);
  });
});
