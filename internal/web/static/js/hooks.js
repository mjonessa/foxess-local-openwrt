// @ts-check
// hooks: runtime callbacks between modules. Page modules register
// renderers and timers here; shared plumbing calls through it, so no
// module imports a page module at evaluation time (no import cycles).
export const hooks = {
  /** @type {() => void} */
  render: () => {},
  renderPending: false,
  /** @type {() => void} */
  renderNow: () => {},
  /** @type {() => string} */
  routeName: () => "dashboard",
  /** @type {(f: any, whole?: boolean) => any} */
  scheduleBody: () => null,
  /** @type {(st: any) => void} */
  paintNow: () => {},
  /** @type {(st: any) => void} */
  paintLimits: () => {},
  /** @type {() => void} */
  paintDeviceBanner: () => {},
  /** @type {() => void} */
  stopHistTimer: () => {},
  /** @type {() => void} */
  stopFreshTimer: () => {},
  /** @type {() => void} */
  stopSocTimer: () => {},
  /** @type {() => void} */
  stopAvgTimer: () => {},
  /** @type {(v: any) => void} */
  checkVersion: () => {},
  /** @type {() => void} */
  checkUITag: () => {},
};
