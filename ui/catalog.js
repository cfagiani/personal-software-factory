/* Catalog page: binds the catalog overview to whichever adapter is active.
   The only action asks the agent to start a run for a buildable feature. */
"use strict";

FactoryUI.start({
  name: "factory-catalog",
  title: "Factory catalog",
  tool: "show_catalog",
  endpoint: "/api/catalog",
  payloadKey: "catalog",
  render: FactoryUI.renderCatalog,
});
