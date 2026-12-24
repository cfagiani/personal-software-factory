/* Factory view adapter: the single boundary between page rendering and the
   two presentation contexts.

   - MCP Apps mode (the page runs inside a host iframe): a hand-written
     implementation of the SEP-1865 (2026-01-26) wire subset the views need,
     matched against @modelcontextprotocol/ext-apps 2.2.0:
       ui/initialize request -> result, then ui/notifications/initialized;
       host notifications ui/notifications/tool-input, tool-result,
       tool-cancelled, host-context-changed; host request ping and
       ui/resource-teardown (answered with an empty result); the view
       reports ui/notifications/size-changed and may call tools/call and
       ui/message through the host.
     Messages are JSON-RPC 2.0 over window.postMessage; only messages whose
     source is window.parent are accepted.
   - Dashboard mode (the page runs top-level against factory-mcp
     dashboard): the access token is fetched from /bootstrap once and sent
     as the X-Factory-Token header on GET-only /api/* endpoints; the page
     polls while its tab is visible.

   The adapter never mutates factory state: its only outbound operations are
   read-only tool calls and conversation messages. */
"use strict";

const FactoryAdapter = (() => {
  const PROTOCOL_VERSION = "2026-01-26";
  const REQUEST_TIMEOUT_MS = 15000;

  // --- shared state --------------------------------------------------------

  const state = {
    mode: window.parent && window.parent !== window ? "mcp" : "dashboard",
    hostInfo: null,
    hostCapabilities: null,
    hostContext: null,
    token: null,
    booted: false,
  };

  // --- MCP Apps transport ---------------------------------------------------

  let nextId = 1;
  const pending = new Map(); // id -> {resolve, reject, timer}
  const listeners = new Map(); // method -> Set<fn>
  let teardownDone = false;

  function on(method, fn) {
    if (!listeners.has(method)) listeners.set(method, new Set());
    listeners.get(method).add(fn);
  }

  function emit(method, params) {
    const set = listeners.get(method);
    if (set) for (const fn of set) {
      try { fn(params); } catch (err) { console.error("factory view listener failed", err); }
    }
  }

  function post(message) {
    try {
      window.parent.postMessage(message, "*");
    } catch (err) {
      console.error("factory view postMessage failed", err);
    }
  }

  function request(method, params) {
    return new Promise((resolve, reject) => {
      const id = nextId++;
      const timer = setTimeout(() => {
        pending.delete(id);
        reject(new Error("timed out waiting for " + method));
      }, REQUEST_TIMEOUT_MS);
      pending.set(id, { resolve, reject, timer });
      post({ jsonrpc: "2.0", id, method, params });
    });
  }

  function notify(method, params) {
    post({ jsonrpc: "2.0", method, params: params || {} });
  }

  function respond(id, result) {
    post({ jsonrpc: "2.0", id, result: result || {} });
  }

  function onMessage(event) {
    // Security: accept only messages that come from the parent window.
    if (state.mode === "mcp" && event.source !== window.parent) return;
    const data = event.data;
    if (!data || data.jsonrpc !== "2.0") return;

    if (data.id !== undefined && (data.result !== undefined || data.error !== undefined)) {
      const entry = pending.get(data.id);
      if (!entry) return;
      pending.delete(data.id);
      clearTimeout(entry.timer);
      if (data.error) {
        const err = new Error((data.error && data.error.message) || "host error");
        err.code = data.error && data.error.code;
        entry.reject(err);
      } else {
        entry.resolve(data.result);
      }
      return;
    }

    if (data.id !== undefined && data.method) {
      // Request from the host: answer it, then report.
      handleHostRequest(data);
      return;
    }

    if (data.method) emit(data.method, data.params || {});
  }

  function handleHostRequest(req) {
    switch (req.method) {
      case "ping":
        respond(req.id, {});
        break;
      case "ui/resource-teardown":
        // The host waits for our answer before unmounting; we hold no state.
        teardownDone = true;
        respond(req.id, {});
        emit("ui/resource-teardown", req.params || {});
        break;
      default:
        post({
          jsonrpc: "2.0", id: req.id,
          error: { code: -32601, message: "unsupported method: " + req.method },
        });
    }
  }

  // Host theming: the host's light/dark choice overrides the system setting,
  // and its CSS variables (--color-*, --font-*) feed styles.css. Later
  // updates are partial, so absent fields are left as they are.
  function applyHostContext(context) {
    const root = document.documentElement;
    if (context.theme === "light" || context.theme === "dark") {
      root.style.colorScheme = context.theme;
    }
    const variables = (context.styles && context.styles.variables) || {};
    for (const [name, value] of Object.entries(variables)) {
      if (name.startsWith("--") && value) root.style.setProperty(name, value);
    }
  }

  // Size reporting: the host sizes its container from these notifications.
  let resizeFrame = 0;
  function reportSize() {
    if (teardownDone) return;
    cancelAnimationFrame(resizeFrame);
    resizeFrame = requestAnimationFrame(() => {
      const doc = document.documentElement;
      notify("ui/notifications/size-changed", {
        width: Math.ceil(doc.scrollWidth || doc.offsetWidth || 0),
        height: Math.ceil(doc.scrollHeight || doc.offsetHeight || 0),
      });
    });
  }

  async function connectMcp(appName) {
    window.addEventListener("message", onMessage);
    on("ui/notifications/host-context-changed", applyHostContext);
    // The handshake first; the host must not send anything before it sees
    // ui/notifications/initialized, and tool-input/tool-result may arrive
    // right after it.
    const result = await request("ui/initialize", {
      appInfo: { name: appName, version: "1.0.0" },
      appCapabilities: {},
      protocolVersion: PROTOCOL_VERSION,
    });
    state.hostInfo = result.hostInfo || null;
    state.hostCapabilities = result.hostCapabilities || {};
    state.hostContext = result.hostContext || {};
    applyHostContext(state.hostContext);
    notify("ui/notifications/initialized");

    if (typeof ResizeObserver !== "undefined") {
      const observer = new ResizeObserver(reportSize);
      observer.observe(document.documentElement);
      observer.observe(document.body);
      // pagehide, not unload: browsers deprecate unload listeners and some
      // hosts block them via permissions policy.
      window.addEventListener("pagehide", () => observer.disconnect());
    }
    emit("connected", { hostInfo: state.hostInfo, hostContext: state.hostContext });
    reportSize();
  }

  async function callTool(name, args) {
    if (!state.hostCapabilities || !state.hostCapabilities.serverTools) {
      throw new Error("this host cannot call tools from embedded views");
    }
    return request("tools/call", { name, arguments: args || {} });
  }

  async function sendMessage(text) {
    if (!state.hostCapabilities || !state.hostCapabilities.message) {
      throw new Error("this host does not accept view messages");
    }
    const result = await request("ui/message", {
      role: "user",
      content: [{ type: "text", text }],
    });
    if (result && result.isError) throw new Error("the host rejected the message");
    return true;
  }

  // --- dashboard transport --------------------------------------------------

  async function bootstrap() {
    const res = await fetch("/bootstrap", { credentials: "omit", cache: "no-store" });
    if (!res.ok) throw new Error("dashboard bootstrap failed (HTTP " + res.status + ")");
    const data = await res.json();
    if (!data || typeof data.token !== "string") throw new Error("dashboard bootstrap returned no token");
    state.token = data.token;
    state.booted = true;
    return data;
  }

  async function api(path) {
    if (!state.token) await bootstrap();
    const res = await fetch(path, {
      credentials: "omit",
      cache: "no-store",
      headers: { "X-Factory-Token": state.token },
    });
    if (res.status === 401) {
      state.token = null; // the process restarted; re-bootstraps on the next call
      throw new Error("dashboard authorization failed; reload the page");
    }
    if (!res.ok) throw new Error("dashboard request failed (HTTP " + res.status + ")");
    return res.json();
  }

  // --- actions shared by both modes -----------------------------------------

  // copyPrompt copies text to the clipboard, returning false when the
  // environment refuses (sandboxed iframe without permission).
  async function copyPrompt(text) {
    try {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(text);
        return true;
      }
    } catch (_) { /* fall through to the manual path */ }
    return false;
  }

  return {
    state,
    on,
    emit,
    // MCP Apps
    connectMcp,
    callTool,
    sendMessage,
    // dashboard
    bootstrap,
    api,
    // both
    copyPrompt,
    reportSize,
    isTornDown: () => teardownDone,
  };
})();
