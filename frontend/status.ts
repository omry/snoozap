type Mode = "auto" | "awake" | "allow-sleep";
type Activity = "active" | "inactive" | "unknown";
export type RuleState = { id: string; state: Activity; retained: boolean; startup: boolean };
type View = {
  State: { Connected: boolean; Pending: boolean; Attachment?: number; CanAttach?: boolean; Snapshot: { sequence: number; mode: Mode; activity?: Activity; reason?: string; configuration_revision?: string; deadline?: string | null; hold?: { reasons?: string[] | null }; rules?: RuleState[] | null } };
  Presentation: { Title: string; Reason: string; Selected: string; Request: string; Icon: string; Limitations: string[] };
};
type Fetcher = (input: string, init: RequestInit) => Promise<Response>;

// The Rules page reads the results of the same poll, and gives the saved rules readable names.
// Both modules import this one object. It is not reachable from a global or an event.
export const live = { revision: "", rules: [] as RuleState[], name: (_id: string, _revision: string): string | undefined => undefined, changed: () => {} };

// The native guard is authoritative. This interface uses only two fixed calls;
// it never puts private state in global events, HTML or an executable string.
export function mount(doc: Document, fetcher: Fetcher, trustedOrigin: string) {
  if (trustedOrigin !== "http://wails.localhost") throw new Error("Untrusted application origin");
  const element = <T extends HTMLElement>(id: string) => {
    const node = doc.getElementById(id);
    if (!node) throw new Error(`Missing status element: ${id}`);
    return node as T;
  };
  const modes = element<HTMLFieldSetElement>("modes");
  const confirm = doc.querySelector<HTMLButtonElement>('#custom button[type="submit"]')!;
  const disable = (value: boolean) => { modes.disabled = value; confirm.disabled = value; };
  const duration = element<HTMLInputElement>("duration");
  const error = element("error"), attach = element<HTMLButtonElement>("attach");
  const custom = element<HTMLFormElement>("custom"), customOpen = element<HTMLButtonElement>("custom-open");
  const showCustom = (open: boolean) => { custom.hidden = !open; customOpen.setAttribute("aria-expanded", String(open)); (open ? duration : modes.disabled ? element("title") : customOpen).focus(); };
  let deadline = "", preset = { duration: "", deadline: "" };
  const notAttached = "Not attached. See the reason above.";
  let attachment = 0, sequence = -1, requestID = 0, appliedID = 0, busy = false, stopped = false;
  let pendingRead: AbortController | undefined;
  let pendingCommand: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const text = (id: string, value: string) => {
    const node = element(id);
    if (node.textContent !== value) node.textContent = value;
  };
  const activityText = (activity: Activity | undefined) => {
    switch (activity) {
      case "active": return "Active";
      case "inactive": return "Inactive";
      default: return "Unknown";
    }
  };
  // An automatic hold names its rules. Any reason that is not fully known stays as the owner wrote it.
  const reasonText = ({ State: { Snapshot: s }, Presentation: p }: View) => {
    // The bridge cuts a long reason after 160 characters.
    const whole = s.reason ?? "", shown = p.Reason === whole || p.Reason.length >= 159 && whole.startsWith(p.Reason);
    const ids = s.mode === "auto" && shown ? (s.hold?.reasons ?? []).map(reason => reason.replace(/^rule:/, "")) : [];
    const names = ids.map(id => live.name(id, s.configuration_revision ?? ""));
    if (!ids.length || names.includes(undefined)) return p.Reason;
    const text = [...names.slice(0, 2).join(". ") + (names.length > 2 ? `. And ${names.length - 2} more.` : ".")];
    return text.length > 160 ? `${text.slice(0, 159).join("")}…` : text.join(""); // the complete sentences are on Rules
  };
  const showRules = (rules: RuleState[], revision = "") => { live.rules = rules; live.revision = revision; live.changed(); };
  const connected = (on: boolean) => { element("lost").hidden = on; }; // the other pages show it; Status has the title
  // One region outside the pages, so that a change is spoken on every page. The Status page speaks its own errors.
  const announce = () => text("announcement", [element("title"), element("activity"), element("request"), ...element("status-panel").hidden ? [error] : []].map(node => node.textContent).filter(Boolean).map(value => value!.replace(/\.?$/, ".")).join(" "));
  const render = (view: View, id: number) => {
    if (stopped || id < appliedID) return;
    // Another owner starts its own sequence, and only an explicit attach changes the owner.
    const current = view.State.Attachment ?? 0;
    if (current < attachment) return;
    if (current > attachment) { attachment = current; sequence = -1; }
    if (view.State.Snapshot.sequence < sequence) return;
    appliedID = id;
    sequence = view.State.Snapshot.sequence;
    const p = view.Presentation;
    connected(view.State.Connected); text("title", p.Title); text("reason", reasonText(view));
    text("activity", `Observed activity: ${activityText(view.State.Connected ? view.State.Snapshot.activity : "unknown")}`);
    text("selected", p.Selected); text("request", p.Request); announce();
    deadline = view.State.Snapshot.deadline ?? "";
    for (const button of doc.querySelectorAll<HTMLButtonElement>("button[data-duration]")) {
      button.setAttribute("aria-pressed", String(view.State.Connected && !!deadline && deadline === preset.deadline && button.dataset.duration === preset.duration));
    }
    if (view.State.Connected) showRules(view.State.Snapshot.rules ?? [], view.State.Snapshot.configuration_revision); else showRules([]);
    doc.body.dataset.status = p.Icon;
    disable(busy || !view.State.Connected || view.State.Pending);
    if (!view.State.CanAttach && doc.activeElement === attach) element("title").focus();
    attach.hidden = !view.State.CanAttach;
    if (attach.hidden && error.textContent === notAttached) error.textContent = "";
    for (const button of doc.querySelectorAll<HTMLButtonElement>("button[data-mode]:not([data-duration])")) {
      button.setAttribute("aria-pressed", String(view.State.Connected && button.dataset.mode === view.State.Snapshot.mode));
    }
    const list = element("limitations");
    if (JSON.stringify(p.Limitations) !== JSON.stringify([...list.children].map(node => node.textContent))) {
      list.replaceChildren(...p.Limitations.map(value => {
        const item = doc.createElement("li"); item.textContent = value; return item;
      }));
    }
    // Preserve input, selection and focus while snapshots and timers change.
  };
  async function call(method: "Read" | "Mode" | "Attach", args: string[], signal: AbortSignal) {
    const id = ++requestID;
    const response = await fetcher("/wails/runtime", {
      method: "POST", headers: { "Content-Type": "application/json" },
      credentials: "omit", cache: "no-store", redirect: "error", signal,
      body: JSON.stringify({ object: 0, method: 0, args: {
        "call-id": `status-${id}`, methodName: `github.com/omry/snoozap/internal/desktop.StatusBridge.${method}`, args,
      } }),
    });
    if (!response.ok) throw new Error("Application request was not confirmed");
    render(await response.json() as View, id);
  }
  const unavailable = () => {
    disable(true);
    doc.body.dataset.status = "unknown";
    text("title", "Owner unavailable"); text("reason", "Protection is unconfirmed");
    text("activity", "Observed activity: Unknown");
    text("request", "No current sleep-prevention confirmation");
    text("selected", "Mode unavailable"); announce(); connected(false); showRules([]);
    for (const button of doc.querySelectorAll<HTMLButtonElement>("button[data-mode]")) {
      button.setAttribute("aria-pressed", "false");
    }
  };
  async function refresh() {
    if (stopped || doc.hidden || busy || pendingRead) return;
    const controller = new AbortController(); pendingRead = controller;
    try { await call("Read", [], controller.signal); }
    catch { if (!controller.signal.aborted && !stopped) unavailable(); }
    finally { if (pendingRead === controller) pendingRead = undefined; }
  }
  function schedule() {
    clearTimeout(timer);
    if (stopped || doc.hidden) return;
    timer = setTimeout(async () => { await refresh(); schedule(); }, 1000);
  }
  async function change(mode: string, value = "") {
    if (busy || modes.disabled || stopped || doc.hidden) return;
    busy = true; disable(true); error.textContent = "";
    const opened = !custom.hidden; // a form that the tray opens during the command stays open
    pendingRead?.abort(); pendingRead = undefined;
    const controller = new AbortController(); pendingCommand = controller;
    let failed = false;
    try {
      await call("Mode", [mode, value], controller.signal);
      preset = { duration: value, deadline };
    } catch {
      failed = true;
      if (!stopped) error.textContent = value ? "Duration was not confirmed. Use a positive duration such as 30m or 1h30m. Check current status before trying again." : "Command was not confirmed. Check current status before trying again.";
    } finally {
      busy = false; pendingCommand = undefined;
      // Reconcile once; never repeat a mutation after an uncertain response.
      await refresh();
      if (!stopped && !doc.hidden && !custom.hidden) { if (!failed && opened) showCustom(false); else if (failed && value) duration.focus(); }
    }
  }
  attach.addEventListener("click", async () => {
    if (busy || stopped || doc.hidden) return;
    busy = true; error.textContent = ""; pendingRead?.abort(); pendingRead = undefined;
    const controller = new AbortController(); pendingCommand = controller;
    try { await call("Attach", [], controller.signal); }
    catch { if (!stopped) error.textContent = notAttached; }
    finally { busy = false; pendingCommand = undefined; await refresh(); }
  });
  for (const button of doc.querySelectorAll<HTMLButtonElement>("button[data-mode]")) {
    button.addEventListener("click", () => void change(button.dataset.mode!, button.dataset.duration));
  }
  custom.addEventListener("submit", event => {
    event.preventDefault();
    if (duration.value === "") { error.textContent = "Enter a positive duration, for example 30m."; duration.focus(); return; }
    void change("awake", duration.value);
  });
  element("cancel").addEventListener("click", () => { duration.value = ""; error.textContent = ""; showCustom(false); });
  customOpen.addEventListener("click", () => showCustom(custom.hidden === true));
  // The tray asks for the custom timer with this data-free event.
  const trayCustom = () => { delete doc.body.dataset.custom; doc.querySelector<HTMLButtonElement>('[data-view="status"]')!.click(); showCustom(true); };
  doc.addEventListener("snoozap-custom", trayCustom);
  if (doc.body.dataset.custom !== undefined) trayCustom(); // it asked before this page listened
  // Convenience restrictions only. Native origin checks still protect every
  // request if a navigation or popup bypasses these document handlers.
  const prevent = (event: Event) => event.preventDefault();
  doc.addEventListener("click", event => {
    if ((event.target as Element).closest("a")) event.preventDefault();
  });
  doc.addEventListener("submit", prevent);
  doc.addEventListener("dragover", prevent); doc.addEventListener("drop", prevent);
  function visibility() {
    clearTimeout(timer);
    if (doc.hidden) { pendingRead?.abort(); return; }
    void refresh(); schedule();
  }
  function stop() {
    stopped = true; clearTimeout(timer); pendingRead?.abort(); pendingCommand?.abort(); disable(true);
    doc.removeEventListener("visibilitychange", visibility);
  }
  doc.addEventListener("visibilitychange", visibility);
  doc.defaultView?.addEventListener("pagehide", stop, { once: true });
  void refresh(); schedule();
  return { refresh, stop };
}

if (typeof window !== "undefined") {
  window.open = () => null;
  mount(window.document, window.fetch.bind(window), window.location.origin);
}
