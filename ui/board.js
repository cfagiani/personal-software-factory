/* Board page: binds the board view to whichever adapter is active. The
   board is read-only: "Show run" opens the run detail in place when the
   host proxies tool calls, the nav bar links to the catalog, and the other
   actions ask the agent to continue a run. */
"use strict";

FactoryUI.start({
  name: "factory-board",
  title: "Factory board",
  tool: "show_board",
  endpoint: "/api/board",
  payloadKey: "board",
  viewName: "board",
  nav: ["catalog"],
  render: FactoryUI.renderBoard,
  // In-place navigation for MCP Apps hosts that proxy tool calls
  // (hostCapabilities.serverTools): linked views and the run detail are
  // fetched through the host with read-only tool calls and rendered in the
  // same view, with a back button. Hosts without the capability fall back
  // to asking the agent; the dashboard navigates by URL instead.
});
