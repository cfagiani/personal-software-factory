/* Run detail page: binds the run view to whichever adapter is active.
   The run ID arrives through the tool input in MCP Apps mode and through
   the ?run= query parameter in dashboard mode. */
"use strict";

(() => {
  let runID = new URLSearchParams(window.location.search).get("run") || "";

  FactoryUI.start({
    name: "factory-run",
    title: "Factory run",
    tool: "show_run",
    endpoint: "/api/run",
    payloadKey: "run",
    viewName: "run",
    nav: ["board", "catalog"],
    render: FactoryUI.renderRun,
    onArgs: (args) => {
      if (args && typeof args.run_id === "string" && args.run_id) runID = args.run_id;
    },
    endpointArgs: () => "?run=" + encodeURIComponent(runID),
    refreshArgs: () => ({ run_id: runID }),
    precheck: () => {
      if (FactoryAdapter.state.mode === "dashboard" && !runID) {
        return "No run selected. Open the board and choose a run, or pass ?run=<run ID>.";
      }
      return null;
    },
  });
})();
