/* Catalog page: binds the catalog overview to whichever adapter is active.
   The nav bar links to the board; the only state-changing action asks the
   agent to start a run for a buildable feature. */
"use strict";

FactoryUI.start({
  name: "factory-catalog",
  title: "Factory catalog",
  tool: "show_catalog",
  endpoint: "/api/catalog",
  payloadKey: "catalog",
  viewName: "catalog",
  nav: ["board"],
  render: FactoryUI.renderCatalog,
});
