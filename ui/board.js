/* Board page: binds the board view to whichever adapter is active. The
   board is read-only: "Show run" opens the run detail in place when the
   host proxies tool calls, and the other actions ask the agent to continue
   a run. */
"use strict";

FactoryUI.start({
  name: "factory-board",
  title: "Factory board",
  tool: "show_board",
  endpoint: "/api/board",
  payloadKey: "board",
  render: FactoryUI.renderBoard,
  // In-place drill-down for MCP Apps hosts that proxy tool calls
  // (hostCapabilities.serverTools): the run detail is fetched through the
  // host with a read-only show_run call and rendered in the same view,
  // with a back button. Hosts without the capability fall back to asking
  // the agent; the dashboard navigates by URL instead.
  detail: {
    tool: "show_run",
    payloadKey: "run",
    render: FactoryUI.renderRun,
    title: "Factory run",
  },
});
