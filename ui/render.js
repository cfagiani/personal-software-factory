/* Factory view shared frontend layer: safe DOM building, the loading /
   empty / error / stale states, timestamps, status labels, the action
   path (in-place view navigation, host message, copy-prompt fallback) and
   the start() orchestrator that binds a page definition to whichever
   adapter is active.

   Every dynamic string enters the DOM through textContent (h() below), so
   feature titles, blocker messages, event text and repository paths are
   never interpreted as markup. Rendering components stay independent of
   the adapter: the same renderers run in the MCP Apps iframe and in the
   local dashboard. */
"use strict";

const FactoryUI = (() => {
  const STALE_AFTER_SECONDS = 300;
  const POLL_INTERVAL_MS = 5000;
  const POLL_MAX_FAILURES = 3;

  // --- safe DOM building ----------------------------------------------------

  function h(tag, attrs, ...children) {
    const el = document.createElement(tag);
    if (attrs) {
      for (const [name, value] of Object.entries(attrs)) {
        if (value === null || value === undefined || value === false) continue;
        if (name === "class") el.className = value;
        else if (name === "text") el.textContent = String(value);
        else el.setAttribute(name, value === true ? "" : String(value));
      }
    }
    for (const child of children.flat(Infinity)) {
      if (child === null || child === undefined || child === false) continue;
      el.append(child instanceof Node ? child : document.createTextNode(String(child)));
    }
    return el;
  }

  // --- timestamps and labels --------------------------------------------------

  function parseISO(iso) {
    if (!iso) return null;
    const t = new Date(iso);
    return isNaN(t.getTime()) ? null : t;
  }

  function fmtTime(iso) {
    const t = parseISO(iso);
    if (!t) return iso || "—";
    return t.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
  }

  function ageSeconds(iso) {
    const t = parseISO(iso);
    if (!t) return null;
    return Math.max(0, Math.round((Date.now() - t.getTime()) / 1000));
  }

  function fmtAge(iso) {
    const secs = ageSeconds(iso);
    if (secs === null) return "";
    if (secs < 60) return secs + "s ago";
    if (secs < 3600) return Math.floor(secs / 60) + "m ago";
    if (secs < 86400) return Math.floor(secs / 3600) + "h ago";
    return Math.floor(secs / 86400) + "d ago";
  }

  // timestamp() shows the human-readable local time and keeps the
  // machine-readable value in the title attribute.
  function timestamp(iso) {
    if (!iso) return h("span", { class: "faint", text: "—" });
    return h("span", { title: iso, text: fmtTime(iso) + " (" + fmtAge(iso) + ")" });
  }

  const STATUS_LABELS = {
    active: "● active", paused: "⏸ paused / blocked", completed: "✓ completed",
    cancelled: "✕ cancelled",
    draft: "○ draft", "fully-specified": "◉ fully specified",
    revised: "↻ revised", implemented: "✓ implemented",
  };

  function badge(status, extraClass) {
    const label = STATUS_LABELS[status] || status || "?";
    return h("span", { class: "badge " + (extraClass || status || "") , text: label });
  }

  function shortID(id) {
    return id && id.length > 12 ? id.slice(0, 12) + "…" : id || "";
  }

  function monoID(id) {
    return h("span", { class: "mono", title: id, text: shortID(id) });
  }

  // The three view models, keyed by view name: how to fetch each one, how
  // to render it and what to call it. Pages link between views — in place
  // through host-proxied read-only tool calls in MCP Apps mode, by URL in
  // the dashboard — so any open view is a doorway to the others.
  const VIEWS = {
    board: {
      tool: "show_board", payloadKey: "board", render: renderBoard,
      title: "Factory board", url: "/ui/board.html",
    },
    run: {
      tool: "show_run", payloadKey: "run", render: renderRun,
      title: "Factory run", url: "/ui/run.html",
    },
    catalog: {
      tool: "show_catalog", payloadKey: "catalog", render: renderCatalog,
      title: "Factory catalog", url: "/ui/catalog.html",
    },
  };

  // --- states ----------------------------------------------------------------

  function showLoading(container) {
    container.textContent = "";
    container.setAttribute("aria-busy", "true");
    container.append(h("div", { class: "state", text: "Loading…" }));
  }

  // States carry an optional retry action. h() has no event-attribute
  // support (by design), so buttons are wired explicitly.
  function showStateWithRetry(container, kind, message, retry) {
    container.textContent = "";
    container.setAttribute("aria-busy", "false");
    if (kind === "loading") {
      showLoading(container);
      return;
    }
    const banner = h("div", { class: "banner " + (kind === "error" ? "error" : "") },
      h("div", { class: "title", text: kind === "error" ? "View failed" : "Nothing to show" }),
      h("div", { text: message || "" }));
    if (retry) {
      const btn = h("button", { class: "primary", text: "Retry" });
      btn.addEventListener("click", retry);
      banner.append(h("div", { style: "margin-top:8px" }, btn));
    }
    container.append(banner);
  }

  // resultErrorMessage extracts the human-readable message of a failed tool
  // result, preferring the structured error payload the factory tools emit.
  function resultErrorMessage(result) {
    let message = "The tool reported an error.";
    const first = result && result.content && result.content[0];
    if (first && first.type === "text") {
      try {
        const parsed = JSON.parse(first.text);
        if (parsed && parsed.error && parsed.error.message) message = parsed.error.message;
      } catch (_) {
        if (first.text) message = first.text;
      }
    }
    return message;
  }

  // --- toast and prompt dialog ------------------------------------------------

  let toastTimer = 0;
  function toast(message) {
    const el = document.getElementById("toast");
    if (!el) return;
    el.textContent = message;
    el.hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.hidden = true; }, 5000);
  }

  function promptDialog(text) {
    const existing = document.getElementById("prompt-dialog");
    if (existing) existing.remove();
    const area = h("textarea", { readonly: true, "aria-label": "Prompt for the factory agent" });
    area.value = text;
    const copyBtn = h("button", { class: "primary", text: "Copy" });
    copyBtn.addEventListener("click", async () => {
      const ok = await FactoryAdapter.copyPrompt(text);
      toast(ok ? "Copied to clipboard." : "Clipboard unavailable — select the text and copy manually.");
      if (!ok) { area.focus(); area.select(); }
    });
    const closeBtn = h("button", { text: "Close" });
    const panel = h("div", { class: "panel", role: "dialog", "aria-modal": "true",
      "aria-label": "Prompt for the factory agent" },
      h("div", { class: "title", text: "Send this to your factory agent" }),
      h("div", { class: "faint", text:
        "The view never changes factory state itself. Paste this into your factory host; the agent's next tool result decides the outcome." }),
      area,
      h("div", { style: "display:flex;gap:6px;justify-content:flex-end" }, copyBtn, closeBtn));
    const overlay = h("div", { id: "prompt-dialog" }, panel);
    overlay.addEventListener("click", (ev) => { if (ev.target === overlay) overlay.remove(); });
    closeBtn.addEventListener("click", () => overlay.remove());
    document.addEventListener("keydown", function onKey(ev) {
      if (ev.key === "Escape") { overlay.remove(); document.removeEventListener("keydown", onKey); }
    });
    document.body.append(overlay);
    area.focus();
    area.select();
  }

  // --- action path ---------------------------------------------------------------

  // sendAction asks the host conversation to perform a workflow action. It
  // never claims success on its own: the agent's next tool result decides.
  async function sendAction(promptText) {
    if (FactoryAdapter.state.mode === "mcp") {
      try {
        await FactoryAdapter.sendMessage(promptText);
        toast("Request sent to the agent — its next tool result decides the outcome.");
        return;
      } catch (err) {
        // ui/message unavailable or refused: fall back to copy-prompt.
        console.warn("ui/message unavailable:", err && err.message);
      }
    }
    promptDialog(promptText);
  }

  // runPrompt is the agent-facing request to open one run's detail view —
  // the fallback for hosts that cannot proxy tool calls from embedded views.
  function runPrompt(runID) {
    return "Please show the details of factory run " + runID +
      ": call show_run with run_id \"" + runID + "\".";
  }

  // navRun opens one run's detail view. The dashboard navigates by URL; in
  // an MCP Apps host the page opens the view in place when the host can
  // proxy tool calls (serverTools), falling back to asking the agent only
  // when that is unavailable or fails.
  function navRun(runID, ctx) {
    if (FactoryAdapter.state.mode === "dashboard") {
      window.location.href = "/ui/run.html?run=" + encodeURIComponent(runID);
      return;
    }
    const caps = FactoryAdapter.state.hostCapabilities;
    if (ctx && ctx.openView && caps && caps.serverTools) {
      ctx.openView("run", { run_id: runID }).catch((err) => {
        console.warn("in-place run view failed:", err && err.message);
        toast("Could not open the run view in place — asking the agent instead.");
        sendAction(runPrompt(runID));
      });
      return;
    }
    sendAction(runPrompt(runID));
  }

  // --- page orchestrator --------------------------------------------------------

  // start binds one page definition to the active adapter:
  //   page.name, page.title, page.tool (MCP tool), page.endpoint (dashboard),
  //   page.payloadKey (view key inside the structured content),
  //   page.viewName (key into the shared VIEWS registry),
  //   page.nav (sibling view names to link in the nav bar),
  //   page.render(container, view, ctx), page.emptyMessage(view),
  //   page.refreshArgs(ctx) (tool arguments for refresh), page.onArgs(args).
  function start(page) {
    const container = document.getElementById("app");
    const statusBar = document.getElementById("status");
    const topActions = document.getElementById("topactions");
    const ctx = {
      mode: FactoryAdapter.state.mode,
      args: {},
      view: null,
      refresh: () => {},
    };

    // The open-view stack: the last entry is what is displayed. A page opens
    // other views on top of its own (a run from the board's rows, another
    // view from the nav bar); Back pops, and a fresh main-view result resets
    // the stack to that view alone.
    const viewName = page.viewName;
    let stack = [];
    let backBtn = null;
    const navButtons = new Map();

    function current() { return stack[stack.length - 1] || null; }

    function setTitle(text) {
      document.title = text;
      const titleEl = document.getElementById("title");
      if (titleEl) titleEl.textContent = text;
    }
    setTitle(page.title);

    // Nav bar: links to the sibling views. Both modes get them; the dashboard
    // follows the link by URL, MCP Apps hosts open the view in place when
    // they proxy tool calls.
    if (page.nav) {
      for (const name of page.nav) {
        const def = VIEWS[name];
        const label = def.title.replace(/^Factory /, "");
        const btn = h("button", {
          text: label.charAt(0).toUpperCase() + label.slice(1),
          title: "Open " + def.title,
        });
        btn.addEventListener("click", () => navigate(name));
        navButtons.set(name, btn);
        topActions.append(btn);
      }
    }

    let pollTimer = 0;
    let failures = 0;

    function setStatus(text, kind) {
      statusBar.textContent = "";
      statusBar.className = kind || "";
      if (text) statusBar.append(h("span", { text }));
    }

    function staleNote(view) {
      const age = view && view.generated_at ? ageSeconds(view.generated_at) : null;
      if (age !== null && age > STALE_AFTER_SECONDS) {
        return "Data may be stale: generated " + fmtTime(view.generated_at) + " (" + fmtAge(view.generated_at) + ").";
      }
      return null;
    }

    function addRefreshButton(label, onClick) {
      const btn = h("button", { text: label });
      btn.addEventListener("click", onClick);
      topActions.append(btn);
      return btn;
    }

    // fetchView loads one view's payload through the host-proxied
    // tools/call path (read-only). Plugin mode resolves the repo per call,
    // so the selector is carried over from the main tool call's arguments
    // when the host provided one.
    async function fetchView(name, extraArgs) {
      const def = VIEWS[name];
      const args = Object.assign({}, extraArgs || null);
      if (typeof ctx.args.repo === "string" && ctx.args.repo) args.repo = ctx.args.repo;
      const result = await FactoryAdapter.callTool(def.tool, args);
      if (!result) throw new Error("the host returned no result");
      if (result.isError) throw new Error(resultErrorMessage(result));
      const payload = result.structuredContent || result;
      const view = payload && payload[def.payloadKey];
      if (!view) throw new Error("the result carried no " + def.payloadKey + " payload");
      return view;
    }

    function titleFor(entry) {
      return entry.name === viewName ? page.title : VIEWS[entry.name].title;
    }

    // syncNav reflects the stack in the chrome: the nav button of the view
    // currently on top is disabled, a Back button appears once anything is
    // stacked, and the title names the displayed view.
    function syncNav() {
      const top = current();
      for (const [name, btn] of navButtons) btn.disabled = !!top && top.name === name;
      if (stack.length > 1 && !backBtn) {
        backBtn = h("button", { text: "← Back" });
        backBtn.addEventListener("click", () => popView());
        topActions.prepend(backBtn);
      } else if (stack.length <= 1 && backBtn) {
        backBtn.remove();
        backBtn = null;
      }
      if (backBtn) backBtn.title = "Back to " + titleFor(stack[stack.length - 2]);
      setTitle(top ? titleFor(top) : page.title);
    }

    // pushView fetches one view and puts it on top of the stack.
    async function pushView(name, extraArgs) {
      const view = await fetchView(name, extraArgs);
      stack.push({ name, view, runID: extraArgs && extraArgs.run_id });
      syncNav();
      renderViewInto(view, VIEWS[name].render);
    }

    // popView is the Back action: return to the previous stack entry.
    function popView() {
      if (stack.length <= 1) return;
      stack.pop();
      const top = current();
      syncNav();
      renderViewInto(top.view, VIEWS[top.name].render);
    }

    // renderViewInto paints one view payload (main or stacked) into the
    // container and updates the shared chrome: subtitle, stale note, status.
    function renderViewInto(view, renderFn) {
      ctx.view = view;
      container.textContent = "";
      container.setAttribute("aria-busy", "false");
      try {
        renderFn(container, view, ctx);
      } catch (err) {
        console.error("factory view render failed", err);
        showStateWithRetry(container, "error", "Rendering failed: " + (err && err.message), ctx.refresh);
        return;
      }
      const stale = staleNote(view);
      if (stale) {
        container.prepend(h("div", { class: "banner warn" },
          h("div", { class: "title", text: "Stale data" }), h("div", { text: stale })));
      }
      const subtitle = document.getElementById("subtitle");
      if (subtitle) {
        subtitle.textContent = (view.repo ? view.repo + (view.branch ? " · " + view.branch : "") : "") +
          (view.generated_at ? " · generated " + fmtTime(view.generated_at) : "");
      }
      // In embedded mode the status bar would otherwise stay on "waiting for
      // tool result…" forever, which reads as "still loading".
      if (ctx.mode === "mcp") setStatus("Updated " + fmtTime(new Date().toISOString()) + ".");
      FactoryAdapter.reportSize();
    }

    function renderPayload(payload) {
      // A fresh main-view result is the host re-issuing the main tool call:
      // it replaces any open views and resets the stack.
      stack = [];
      const view = payload && payload[page.payloadKey];
      if (!view) {
        syncNav();
        showStateWithRetry(container, "error",
          "The response carried no " + page.payloadKey + " payload.", ctx.refresh);
        return;
      }
      stack = [{ name: viewName, view }];
      syncNav();
      renderViewInto(view, page.render);
    }

    // navigate switches the displayed view: in dashboard mode it follows the
    // view's URL (the page reloads on its own endpoint); in MCP Apps mode it
    // pushes the view onto the stack when the host proxies tool calls, and
    // falls back to asking the agent when it does not.
    function navigate(name) {
      const def = VIEWS[name];
      if (!def) return;
      if (ctx.mode === "dashboard") {
        window.location.href = def.url;
        return;
      }
      const caps = FactoryAdapter.state.hostCapabilities;
      if (!caps || !caps.serverTools) {
        // Without the tool-proxying capability there is no in-view data
        // path: ask the agent to run the view's tool, the host then feeds
        // the result back through the normal tool-result channel.
        sendAction("Please call " + def.tool + " and show the result.");
        return;
      }
      pushView(name).catch((err) => {
        console.warn("in-place view switch failed:", err && err.message);
        toast("Could not open " + def.title + " in place — asking the agent instead.");
        sendAction("Please call " + def.tool + ".");
      });
    }

    function renderToolResult(result) {
      if (!result) {
        showStateWithRetry(container, "error", "The tool returned no result.", ctx.refresh);
        return;
      }
      if (result.isError) {
        showStateWithRetry(container, "error", resultErrorMessage(result), ctx.refresh);
        return;
      }
      failures = 0;
      renderPayload(result.structuredContent || result);
    }

    // -- MCP Apps mode --
    if (ctx.mode === "mcp") {
      showLoading(container);
      setStatus("Connecting to the host…");

      FactoryAdapter.on("ui/notifications/tool-input", (params) => {
        ctx.args = (params && params.arguments) || {};
        if (page.onArgs) page.onArgs(ctx.args);
      });
      FactoryAdapter.on("ui/notifications/tool-result", renderToolResult);
      FactoryAdapter.on("ui/notifications/tool-cancelled", (params) => {
        showStateWithRetry(container, "empty",
          "The tool call was cancelled" + (params && params.reason ? " (" + params.reason + ")" : "") + ".",
          ctx.refresh);
      });
      FactoryAdapter.on("ui/resource-teardown", () => {
        clearInterval(pollTimer);
        setStatus("View closed by the host.");
      });

      ctx.refresh = async () => {
        try {
          if (stack.length > 1) {
            // While a stacked view is open, Refresh re-fetches that view
            // through the same proxied tools/call path.
            const top = current();
            const args = top.runID ? { run_id: top.runID } : null;
            top.view = await fetchView(top.name, args);
            renderViewInto(top.view, VIEWS[top.name].render);
            return;
          }
          renderToolResult(await FactoryAdapter.callTool(page.tool, page.refreshArgs ? page.refreshArgs(ctx) : ctx.args));
        } catch (err) {
          toast("Refresh failed: " + (err && err.message));
        }
      };

      // ctx.openView opens another view in place: the data comes from a
      // read-only tools/call proxied by the host, so navigating needs no
      // conversation round-trip.
      ctx.openView = (name, extraArgs) => pushView(name, extraArgs);

      FactoryAdapter.connectMcp(page.name).then(() => {
        const host = FactoryAdapter.state.hostInfo;
        setStatus("Connected to " + (host && host.name ? host.name : "host") +
          " · waiting for tool result…");
        const refreshBtn = addRefreshButton("Refresh", ctx.refresh);
        if (!FactoryAdapter.state.hostCapabilities || !FactoryAdapter.state.hostCapabilities.serverTools) {
          refreshBtn.disabled = true;
          refreshBtn.title = "This host cannot refresh embedded views; ask the agent to call " + page.tool + " again.";
        }
      }).catch((err) => {
        showStateWithRetry(container, "error",
          "Could not initialize the embedded view: " + (err && err.message) +
          ". The Markdown tool result remains available in the conversation.", null);
        setStatus("Host connection failed.", "error");
      });
      return;
    }

    // -- dashboard mode --
    showLoading(container);
    setStatus("Starting the local dashboard session…");

    if (page.precheck) {
      const problem = page.precheck(ctx);
      if (problem) {
        showStateWithRetry(container, "error", problem, null);
        setStatus("Nothing to show.");
        return;
      }
    }

    ctx.refresh = async () => {
      const path = page.endpoint + (page.endpointArgs ? page.endpointArgs(ctx) : "");
      const payload = await FactoryAdapter.api(path);
      renderPayload(payload);
    };

    function stopPolling() {
      clearInterval(pollTimer);
      pollTimer = 0;
    }

    function startPolling() {
      stopPolling();
      pollTimer = setInterval(async () => {
        if (document.hidden) return; // poll only while the tab is visible
        try {
          await ctx.refresh();
          failures = 0;
        } catch (err) {
          failures++;
          setStatus("Polling failed (" + failures + "/" + POLL_MAX_FAILURES + "): " + (err && err.message), "error");
          if (failures >= POLL_MAX_FAILURES) {
            stopPolling();
            showStateWithRetry(container, "error",
              "Lost the dashboard connection: " + (err && err.message),
              () => { failures = 0; ctx.refresh().then(() => { failures = 0; startPolling(); }).catch(() => {}); });
          }
        }
      }, POLL_INTERVAL_MS);
    }

    document.addEventListener("visibilitychange", () => {
      if (document.hidden) stopPolling();
      else if (pollTimer === 0 && failures < POLL_MAX_FAILURES) {
        ctx.refresh().then(startPolling).catch(startPolling);
      }
    });

    const info = addRefreshButton("Refresh", async () => {
      try { await ctx.refresh(); } catch (err) { toast("Refresh failed: " + (err && err.message)); }
    });
    info.title = "Reload the view data";

    FactoryAdapter.bootstrap().then((boot) => {
      const subtitle = document.getElementById("subtitle");
      if (subtitle && boot.repo) subtitle.textContent = boot.repo + (boot.branch ? " · " + boot.branch : "");
      return ctx.refresh();
    }).then(() => {
      failures = 0;
      startPolling();
      setStatus("Local dashboard · refreshing every " + (POLL_INTERVAL_MS / 1000) + "s while this tab is visible.");
    }).catch((err) => {
      showStateWithRetry(container, "error",
        (err && err.message) + " — start the dashboard with: factory-mcp dashboard --dir <repo>", null);
      setStatus("Dashboard unavailable.", "error");
    });
  }

  // --- view renderers ------------------------------------------------------------

  function actionButtons(buttons) {
    const wrap = h("div", { class: "row-actions" });
    for (const spec of buttons) {
      if (!spec) continue;
      const btn = h("button", { text: spec.label });
      if (spec.primary) btn.className += " primary";
      if (spec.title) btn.title = spec.title;
      btn.addEventListener("click", spec.onClick);
      wrap.append(btn);
    }
    return wrap;
  }

  function promptFor(spec) {
    return () => sendAction(spec);
  }

  function renderBoard(container, board, ctx) {
    const counts = h("div", { class: "counts" },
      h("div", { class: "count blocked" }, h("b", { text: String(board.counts ? board.counts.blocked : 0) }), "blocked"),
      h("div", { class: "count active" }, h("b", { text: String(board.counts ? board.counts.active : 0) }), "active"),
      h("div", { class: "count recent" }, h("b", { text: String(board.counts ? board.counts.recent : 0) }), "recent"));
    container.append(counts);

    // Groups and rows are guarded against missing or null fields: the view
    // contract sends [] for empty groups, but the page must never crash on
    // unexpected JSON shapes.
    const g = board.groups || {};
    const groups = [
      ["Blocked", g.blocked || [], true],
      ["Active", g.active || [], true],
      ["Recent", g.recent || [], false],
    ];
    for (const [title, rows, detailed] of groups) {
      container.append(h("h2", { text: title + " (" + rows.length + ")" }));
      if (rows.length === 0) {
        container.append(h("div", { class: "state", text:
          title === "Blocked" ? "Nothing needs attention." :
          title === "Active" ? "No runs are in flight." : "No recent runs." }));
        continue;
      }
      container.append(boardTable(rows, detailed, ctx));
    }
  }

  function boardTable(rows, detailed, ctx) {
    const table = h("table", { class: "runs" });
    const head = h("tr", {},
      h("th", { scope: "col", text: "Run" }),
      h("th", { scope: "col", text: "Feature" }),
      detailed ? h("th", { scope: "col", text: "Step" }) : null,
      detailed ? h("th", { scope: "col", text: "Notes" }) : h("th", { scope: "col", text: "Outcome" }),
      detailed ? h("th", { scope: "col", text: "Last activity" }) : h("th", { scope: "col", text: "Finished" }),
      h("th", { scope: "col", text: "Actions" }));
    table.append(h("thead", {}, head));
    const body = h("tbody");
    table.append(body);

    for (const row of rows) {
      const features = (row.features || []).map((f) =>
        h("div", {}, f.title ? f.title + " " : "", h("span", { class: "mono faint", text: f.id })));
      const stepCell = detailed
        ? h("td", {},
            row.current_step
              ? h("div", { text: (row.step_title ? row.step_title + " — " : "") + row.current_step })
              : h("span", { class: "faint", text: "—" }),
            row.step_position > 0 && row.step_count > 0
              ? h("div", { class: "faint", text: "step " + row.step_position + "/" + row.step_count })
              : null)
        : null;

      let notes;
      if (detailed) {
        notes = h("td", {});
        if (row.blocker) {
          notes.append(h("div", { class: "blocker" },
            h("b", { text: "[" + row.blocker.kind + "] " }), row.blocker.message,
            row.blocker_count > 1 ? h("span", { class: "faint", text: " (+" + (row.blocker_count - 1) + " more)" }) : null));
        }
        if (row.next_action) {
          notes.append(h("div", { class: "dim", text: "next: " + row.next_action }));
        }
        if (row.worktree) {
          notes.append(h("div", { class: "faint mono", text: row.worktree }));
        }
      } else {
        notes = h("td", {}, badge(row.status));
      }

      const lastCell = h("td", { class: "nowrap" }, timestamp(detailed ? row.last_activity_at : row.last_activity_at));

      const buttons = [];
      buttons.push({
        label: ctx.mode === "dashboard" ? "Open" : "Show run",
        title: "Open the run detail view",
        onClick: () => navRun(row.run_id, ctx),
      });
      if (detailed && (row.status === "active" || row.status === "paused")) {
        buttons.push({
          label: "Continue",
          primary: true,
          title: "Ask the agent to continue this run",
          onClick: promptFor(continueRunPrompt(row)),
        });
      }

      body.append(h("tr", { class: "run-row" },
        h("td", {}, monoID(row.run_id), h("div", { class: "faint", text: row.workflow_key + "@" + row.workflow_version }),
          badge(row.status, row.status === "paused" ? "paused" : row.status)),
        h("td", {}, features.length ? features : h("span", { class: "faint", text: "—" })),
        stepCell, notes, lastCell,
        h("td", {}, actionButtons(buttons))));
    }
    return table;
  }

  function continueRunPrompt(row) {
    let text = "Please continue factory run " + row.run_id + " (" +
      row.workflow_key + "@" + row.workflow_version;
    if (row.current_step && row.step_position > 0 && row.step_count > 0) {
      text += ", step " + row.current_step + " (" + row.step_position + "/" + row.step_count + ")";
    }
    text += ").";
    if (row.blocker) {
      text += " It is blocked by [" + row.blocker.kind + "] " + row.blocker.message +
        " (blocker " + row.blocker.id + "). Resolve or work around the blocker with the factory tools, then advance the run.";
    } else if (row.next_action) {
      text += " Its recorded next action is: " + row.next_action;
    } else {
      text += " Claim the current step and proceed.";
    }
    text += " Use the factory tools; call show_run for " + row.run_id + " first if you need details.";
    return text;
  }

  function renderRun(container, detail, ctx) {
    container.append(h("div", { class: "kv" },
      h("dt", { text: "Run" }), h("dd", {}, monoID(detail.run_id)),
      h("dt", { text: "Status" }), h("dd", {}, badge(detail.status)),
      h("dt", { text: "Workflow" }), h("dd", { class: "mono", text: detail.workflow_key + "@" + detail.workflow_version }),
      detail.current_step
        ? [h("dt", { text: "Step" }), h("dd", {},
            (detail.current_step_title ? detail.current_step_title + " — " : "") + detail.current_step +
            stepPositionNote(detail))]
        : null,
      detail.features && detail.features.length
        ? [h("dt", { text: "Features" }), h("dd", {}, detail.features.map((f) =>
            h("div", {}, f.id + (f.title ? " “" + f.title + "”" : "") +
              " (spec r" + f.spec_revision + (f.status ? ", " + f.status : "") + ")")))]
        : null,
      detail.next_action ? [h("dt", { text: "Next action" }), h("dd", { text: detail.next_action })] : null,
      detail.branch ? [h("dt", { text: "Branch" }), h("dd", { class: "mono", text: detail.branch })] : null,
      detail.worktree ? [h("dt", { text: "Worktree" }), h("dd", { class: "mono", text: detail.worktree })] : null,
      detail.working_sha ? [h("dt", { text: "Working SHA" }), h("dd", { class: "mono", text: detail.working_sha })] : null,
      detail.base_sha ? [h("dt", { text: "Base SHA" }), h("dd", { class: "mono", text: detail.base_sha })] : null,
      [h("dt", { text: "Last activity" }), h("dd", {}, timestamp(detail.updated_at))],
      detail.completed_at ? [h("dt", { text: "Completed" }), h("dd", {}, timestamp(detail.completed_at))] : null));

    const openBlockers = (detail.blockers || []).filter((b) => b.status === "open");
    if (openBlockers.length) {
      container.append(h("h2", { text: "Blockers" }));
      for (const b of openBlockers) {
        container.append(h("div", { class: "blocker" },
          h("b", { text: "[" + b.kind + "] " }), b.message,
          h("div", { class: "faint", text: "opened " + fmtTime(b.created_at) + " · id " + b.id })));
      }
    }
    const resolved = (detail.blockers || []).filter((b) => b.status !== "open");
    if (resolved.length) {
      container.append(h("h2", { text: "Resolved blockers" }));
      for (const b of resolved) {
        container.append(h("div", { class: "blocker", style: "border-left-color:var(--ok)" },
          h("b", { text: "[" + b.kind + "] " }), b.message,
          b.resolution ? h("div", { class: "dim", text: "→ " + b.resolution }) : null));
      }
    }

    if (detail.steps && detail.steps.length) {
      container.append(h("h2", { text: "Steps" }));
      container.append(h("div", { class: "steps" }, detail.steps.map((s, i) => {
        const marker = s.status === "done" ? "✓ " : s.status === "current" ? "▸ " : "";
        return h("span", {
          class: "step-chip " + s.status,
          title: s.step_id + (s.completed_at ? " — completed " + fmtTime(s.completed_at) : "") +
            (s.status === "current" && s.generation ? " — generation " + s.generation : ""),
          text: (i + 1) + ". " + marker + s.step_id,
        });
      })));
      const current = detail.steps.find((s) => s.status === "current");
      if (current) {
        container.append(h("div", { class: "faint", style: "margin-top:4px",
          text: "current: " + current.title + (current.generation ? " (generation " + current.generation + ")" : "") }));
      }
    }

    if (detail.verification && detail.verification.length) {
      container.append(h("h2", { text: "Verification" }));
      container.append(h("ul", { class: "events" }, detail.verification.map((v) =>
        h("li", {}, (v.outcome === "pass" ? "✓ " : v.outcome === "fail" ? "✕ " : "• ") +
          v.criterion + ": " + v.outcome + (v.evidence ? " — " + v.evidence : "")))));
    }

    const pending = (detail.pending_writes || []).filter((w) => w.status === "pending");
    if (pending.length) {
      container.append(h("h2", { text: "Pending writes" }));
      container.append(h("ul", { class: "events" }, pending.map((w) =>
        h("li", {}, h("span", { class: "mono", text: shortID(w.operation_id) }), " ", w.kind,
          w.change_digest ? h("span", { class: "faint mono", text: " digest " + w.change_digest }) : null,
          w.paths && w.paths.length ? h("div", { class: "faint mono", text: w.paths.join(", ") }) : null))));
    }

    if (detail.attempts && detail.attempts.length) {
      container.append(h("h2", { text: "Attempts" }));
      container.append(h("ul", { class: "events" }, detail.attempts.map((a) =>
        h("li", {}, h("span", { class: "mono", text: a.step_id }), " gen " + a.generation + ": ",
          badge(a.state === "live" ? "active" : a.state, a.state),
          a.summary ? h("span", { class: "dim", text: " — " + a.summary }) : null,
          h("div", { class: "faint", text: fmtTime(a.started_at) + (a.ended_at ? " → " + fmtTime(a.ended_at) : " (running)") })))));
    }

    if (detail.events && detail.events.length) {
      container.append(h("h2", { text: "Events (newest first)" }));
      container.append(h("ul", { class: "events" }, detail.events.map((e) =>
        h("li", {}, h("span", { class: "at", text: fmtTime(e.at) }), e.kind,
          e.summary ? h("span", { class: "dim", text: ": " + e.summary }) : null))));
    }

    // Actions for the run page.
    const buttons = [];
    if (detail.status === "active" || detail.status === "paused") {
      buttons.push({
        label: "Continue run", primary: true,
        title: "Ask the agent to continue this run",
        onClick: promptFor(continueRunPrompt(detail)),
      });
    }
    buttons.push({
      label: "Copy run ID",
      title: "Copy the full run ID to the clipboard",
      onClick: async () => {
        const ok = await FactoryAdapter.copyPrompt(detail.run_id);
        toast(ok ? "Run ID copied." : "Clipboard unavailable — the ID is shown at the top of the view.");
      },
    });
    container.prepend(h("div", { style: "margin:8px 0" }, actionButtons(buttons)));
  }

  function stepPositionNote(detail) {
    if (!detail.steps || !detail.steps.length) return "";
    const idx = detail.steps.findIndex((s) => s.step_id === detail.current_step);
    return idx >= 0 ? " (" + (idx + 1) + "/" + detail.steps.length + ")" : "";
  }

  function renderCatalog(container, catalog, ctx) {
    if (catalog.document_errors && catalog.document_errors.length) {
      container.append(h("div", { class: "banner warn" },
        h("div", { class: "title", text: catalog.document_errors.length + " invalid document(s) skipped" }),
        h("ul", { class: "events" }, catalog.document_errors.map((e) => h("li", { text: e })))));
    }

    const counts = h("div", { class: "counts" });
    const statuses = Object.keys(catalog.counts || {}).sort();
    for (const status of statuses) {
      counts.append(h("div", { class: "count" }, h("b", { text: String(catalog.counts[status]) }), status));
    }
    counts.append(h("div", { class: "count active" },
      h("b", { text: String(catalog.buildable_count || 0) }), "buildable now"));
    container.append(counts);

    const buildable = (catalog.features || []).filter((f) => f.buildable);
    if (buildable.length) {
      container.append(h("h2", { text: "Buildable now" }));
      container.append(h("ul", { class: "events" }, buildable.map((f) =>
        h("li", {},
          h("b", { text: f.id }), " “" + f.title + "” — spec r" + f.spec_revision,
          " ", actionButtons([{
            label: "Build", primary: true,
            title: "Ask the agent to start a run for this feature",
            onClick: promptFor("Please start work on feature " + f.id + " (“" + f.title +
              "”): call start_run to begin a feature-implementation run for it."),
          }])))));
    } else if ((catalog.features || []).length) {
      container.append(h("div", { class: "state", text: "Nothing is buildable right now." }));
    }

    if (!(catalog.features || []).length) {
      container.append(h("div", { class: "state", text: "The catalog has no features yet." }));
      return;
    }

    const byStatus = {};
    for (const f of catalog.features) {
      (byStatus[f.status] = byStatus[f.status] || []).push(f);
    }
    for (const status of Object.keys(byStatus).sort()) {
      container.append(h("h2", { text: status + " (" + byStatus[status].length + ")" }));
      const table = h("table", { class: "features" });
      table.append(h("thead", {}, h("tr", {},
        h("th", { scope: "col", text: "Feature" }),
        h("th", { scope: "col", text: "Revisions" }),
        h("th", { scope: "col", text: "Notes" }),
        h("th", { scope: "col", text: "Claim" }))));
      const body = h("tbody");
      table.append(body);
      for (const f of byStatus[status]) {
        let notes = h("td", {});
        if (f.unmet_dependencies && f.unmet_dependencies.length) {
          notes.append(h("div", { class: "dim", text: "unmet deps: " + f.unmet_dependencies.join(", ") }));
        }
        if (f.components && f.components.length) {
          notes.append(h("div", { class: "faint", text: "components: " + f.components.join(", ") }));
        }
        let claimCell = h("td", { class: "faint", text: "—" });
        if (f.claim) {
          claimCell = h("td", {}, badge(f.claim.lease_expired ? "claim" : "claim", "claim"),
            h("div", { class: "faint", text: "run " + shortID(f.claim.run_id) +
              (f.claim.run_status ? " (" + f.claim.run_status + ")" : "") }),
            h("div", { class: "faint", text: f.claim.lease_expired ? "lease expired" : "lease until " + fmtTime(f.claim.lease_expires_at) }));
        }
        body.append(h("tr", {},
          h("td", {}, h("b", { text: f.id }), h("div", { text: f.title }),
            f.buildable ? badge("buildable") : null),
          h("td", { class: "mono", text: "spec r" + f.spec_revision +
            (f.implemented_revision !== null && f.implemented_revision !== undefined ? " · impl r" + f.implemented_revision : "") }),
          notes, claimCell));
      }
      container.append(table);
    }
  }

  return { h, start, toast, sendAction, navRun, promptDialog, fmtTime, fmtAge, badge,
    renderBoard, renderRun, renderCatalog, STALE_AFTER_SECONDS };
})();
