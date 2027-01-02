import { renderRules, savedRule, describeProbe, node, button, field, policies, type Draft, type Saved } from "./rules.js";
import { live } from "./status.js";
import { renderSettings } from "./settings.js";
import { mountHistory, type Call } from "./history.js";
import { mountWake } from "./wake.js";

export function readDraft(value: { configuration: string; comparisons: Record<string, string>; configuration_revision: string }): Draft {
  const draft = JSON.parse(value.configuration) as Draft;
  if (draft.schema_version !== 1 || !draft.probes || !Array.isArray(draft.rules)) throw Error("Invalid configuration");
  for (const [id, probe] of Object.entries(draft.probes)) {
    if (probe.type === "http") {
      if (!Object.hasOwn(value.comparisons, id)) throw Error("Missing exact comparison");
      probe.value = value.comparisons[id];
    }
  }
  return draft;
}

export function writeDraft(draft: Draft): string {
  // JSON.parse is used only to check scalar syntax/type. Emit the original
  // literal bytes, never the rounded Number result. Other fields use JSON.stringify.
  const probes = Object.entries(draft.probes).map(([id, probe]) => {
    let encoded = JSON.stringify(probe);
    if (probe.type === "http") {
      const raw = probe.value ?? "true", scalar = JSON.parse(raw);
      if (scalar !== null && typeof scalar === "object") throw Error("Expected a JSON scalar");
      encoded = JSON.stringify({ ...probe, value: undefined }).slice(0, -1) + `,"value":${raw}}`;
    }
    return `${JSON.stringify(id)}:${encoded}`;
  });
  const data = JSON.stringify({ ...draft, probes: undefined }).slice(0, -1) + `,"probes":{${probes.join(",")}}}`;
  if (new TextEncoder().encode(data).length > 1048576) throw Error("Configuration exceeds 1 MiB");
  return data;
}

export function mountSetup(doc: Document, fetcher: (url: string, init: RequestInit) => Promise<Response>, trustedOrigin: string,
  download = (data: string) => {
    const win = doc.defaultView!, url = win.URL.createObjectURL(new win.Blob([data], { type: "application/json" }));
    const link = doc.createElement("a"); link.href = url; link.download = "snoozap-history.json";
    // The status document blocks navigation links. This locally-created,
    // fixed-name download must not reach that document navigation handler.
    link.addEventListener("click", event => event.stopPropagation());
    doc.body.append(link); link.click(); link.remove(); win.setTimeout(() => win.URL.revokeObjectURL(url), 1000);
  }) {
  if (trustedOrigin !== "http://wails.localhost") throw Error("Untrusted application origin");
  const element = <T extends HTMLElement>(id: string) => doc.getElementById(id) as T;
  const form = element<HTMLFormElement>("configuration"), fields = element<HTMLFieldSetElement>("configuration-fields");
  const message = element("setup-message"), save = element<HTMLButtonElement>("save-configuration"), reload = element<HTMLButtonElement>("reload-configuration");
	let draft: Draft | undefined, configurationRevision = "", busy = false, stopped = false, id = 0, dirty = false;
  const controls = element("save-controls"), saved: Saved = new Map(), checkNames = new Map<string, string>(); // what the owner has
  let rulesList: ReturnType<typeof renderRules> | undefined, failed = false, uncleaned = false, outdated = "", editing = false, polled = "", seen = "", readStartup = () => {}; // seen: a changed revision is loaded only once
  // One line has two parts: the result of the last action, and a notice that stays until the configuration is loaded.
  let said = "", unsure = false;
  const say = (text: string) => { said = text; message.textContent = [said, outdated].filter(Boolean).join(" "); };
  const notice = (revision: string) => `${unsure ? "The configuration changed." : sameOwner(revision) ? "Another program changed the configuration." : "Another SnooZap process has the configuration now."} Discard changes loads it.`;
  // Save and Discard appear only when there is something to save, discard or repair.
  const showControls = () => { controls.hidden = !dirty && !failed && !uncleaned && !outdated && !t3DraftInvalid; fields.hidden = !editing; form.hidden = !editing && controls.hidden && !message.textContent; save.disabled = busy || !dirty || t3DraftInvalid; };
  // The next poll after a save can still have the replaced configuration. Its results count only for rules that the save did not change.
  const replaced: string[] = [], unchanged = new Set<string>();
  const remember = (revision: string, before?: Saved) => {
    unchanged.clear(); outdated = ""; unsure = false; if (before) replaced.push(configurationRevision); configurationRevision = revision;
    const old = new Map(before); saved.clear(); checkNames.clear();
    for (const rule of draft!.rules) {
      const now = savedRule(draft!, rule), was = old.get(rule); saved.set(rule, now);
      if (was?.id === now.id && was.key === now.key) unchanged.add(now.id);
    }
    for (const [id, probe] of Object.entries(draft!.probes)) checkNames.set(id, describeProbe(probe));
    showResults();
  };
  // A result or a name belongs to one configuration of the owner.
  live.name = (id, revision) => revision === configurationRevision || revision === replaced.at(-1) && unchanged.has(id) ? [...saved.values()].find(rule => rule.id === id)?.text : undefined;
  const sameOwner = (revision: string) => revision.split(":")[0] === configurationRevision.split(":")[0];
  // The owner refuses two setup requests at the same time. The startup state is read when no other one runs.
  let startupLater = false, signingIn = false;
  const readState = () => {
    if (doc.hidden || element("settings-panel").hidden) { startupLater = false; return; }
    startupLater = busy || signingIn; if (!startupLater) readStartup();
  };
  const results = () => live.rules.filter(rule => live.name(rule.id, live.revision) !== undefined), showResults = () => rulesList?.update(results());
  live.changed = () => {
    showResults(); if (busy) return; // for example, a save of this window that is not answered yet
    // Another program changed the configuration. Show it, unless the user has changes or a setup step here.
    if (![configurationRevision, ...replaced, seen, ""].includes(live.revision) && draft && !dirty && !failed && !t3Session && !doc.querySelector(".add fieldset")) { seen = live.revision; void load(false, true); }
    else if (live.revision && live.revision !== polled) showNames();
    // It cannot be loaded over the work in this window, so say it once and offer to load it.
    if (![configurationRevision, ...replaced, seen, polled, ""].includes(live.revision) && draft && !failed) {
      outdated = notice(live.revision); say(said); showControls();
    }
    polled = live.revision || polled;
    if (startupLater) readState();
  };
  let t3Session = "", t3DraftInvalid = false, closeT3: (() => void) | undefined;
  const pending = new Set<AbortController>();
  const call: (method: Parameters<Call>[0] | "ApplicationSetup" | "T3Setup" | "Computers", args?: unknown[]) => Promise<unknown> = async (method, args = []) => {
    if (stopped) throw Error("Closed");
    const controller = new AbortController(); pending.add(controller);
    const timeout = setTimeout(() => controller.abort(), 6000);
    try {
      const response = await fetcher("/wails/runtime", { method: "POST", headers: { "Content-Type": "application/json" },
        cache: "no-store", credentials: "omit", redirect: "error", signal: controller.signal,
        body: JSON.stringify({ object: 0, method: 0, args: { "call-id": `setup-${++id}`, methodName: `github.com/omry/snoozap/internal/desktop.StatusBridge.${method}`, args } }),
      });
      if (!response.ok) throw Error("Request not confirmed");
      return await response.json();
    } finally { clearTimeout(timeout); pending.delete(controller); }
  };
  const changed = () => { dirty = true; say("Unsaved changes."); showControls(); };
  const uncleanedT3 = () => { uncleaned = true; if (!stopped) { say("T3 cleanup is unconfirmed. Discard changes retries it."); showControls(); } };
  async function cancelT3() {
    closeT3?.(); closeT3 = undefined; signingIn = false;
    if (!t3Session) return;
    try {
      const result = await call("T3Setup", [{ action: "cancel", session: t3Session }]) as { state: string };
      if (!["cancelled", "failed", "saved"].includes(result.state)) throw Error("T3 cleanup unconfirmed");
    } catch (error) { uncleanedT3(); throw error; }
    t3Session = ""; if (uncleaned) { uncleaned = false; say(dirty ? "Unsaved changes." : ""); showControls(); }
  }
  function drawRules(memory?: Parameters<typeof renderRules>[7]) {
    const panel = element("rules-panel"), applications = node(doc, "section"), t3 = node(doc, "section"), rules = node(doc, "div");
    const add = node(doc, "details"), choices = node(doc, "div"), more = node(doc, "div"); add.className = "add"; choices.append(applications, t3, more); add.append(node(doc, "summary", "Add rule"), choices);
    panel.replaceChildren(node(doc, "h2", "Keep awake when"), add, rules);
    rulesList = renderRules(doc, rules, draft!, changed, say, saved, results(), memory);
    for (const [label, kind] of [["Add web check", "http"], ["Add power check", "power"], ["Combine checks", "group"]] as const) {
      more.append(button(doc, label, () => { if (!busy && !stopped) { add.open = false; rulesList!.add(kind); } }));
    }
    t3.append(button(doc, "Add T3", () => {
      if (busy || stopped) return;
      if (t3DraftInvalid) { say("The retained T3 draft needs new authorization. Discard changes before starting again."); return; }
      if (t3Session) { say("Save or discard the pending T3 draft before authorizing another environment."); return; }
      applications.replaceChildren(); more.replaceChildren();
      const box = node(doc, "fieldset"), feedback = node(doc, "p");
      box.append(node(doc, "legend", "Add T3"), node(doc, "p", "Choose a local MCP endpoint and its Windows or running WSL source. Sign-in opens in your system browser and expires after two minutes. Test observes activity without changing rules, your timer or sleep prevention. Save applies the completed draft."));
      let endpoint = "http://127.0.0.1:3773/mcp", distribution = "", policy = "retain", startup = "wait", closed = false, working = false, verified = "", tested = false;
      field(doc, box, "Local T3 MCP endpoint", endpoint, value => { endpoint = value; });
      field(doc, box, "T3 WSL distribution (empty for Windows)", distribution, value => { distribution = value; });
      field(doc, box, "After a T3 error", policy, value => { policy = value; }, policies.onError);
      field(doc, box, "Before the first successful T3 check", startup, value => { startup = value; }, policies.onStartup);
      box.append(node(doc, "p", "The delay before release is 60 seconds."));
      let timer: ReturnType<typeof setTimeout> | undefined;
      closeT3 = () => { closed = true; if (timer) clearTimeout(timer); };
      type Result = { session: string; state: string; environment?: string; identity?: string; observation?: { State: string } };
      const operate = async (action: "authorize" | "status" | "test") => {
        if (working || closed || stopped || busy) return;
        working = busy = true; save.disabled = reload.disabled = true;
        try {
          const result = await call("T3Setup", [action === "authorize" ? { action, endpoint, distribution } : { action, session: t3Session }]) as Result;
          if (closed || stopped) {
            if (action === "authorize" && /^[a-f0-9]{32}$/.test(result.session)) {
              t3Session = result.session;
              try { await cancelT3(); } catch { /* shown by cancelT3 */ }
            }
            return;
          }
          if (!/^[a-f0-9]{32}$/.test(result.session) || t3Session && result.session !== t3Session) throw Error("Invalid setup session");
          t3Session = result.session;
          signingIn = result.state === "authorizing";
          if (signingIn) {
            feedback.textContent = "Complete sign-in in the system browser. You can cancel here.";
            timer = setTimeout(() => void operate("status"), 500);
          } else if (result.state === "ready" && typeof result.environment === "string" && /^[a-zA-Z0-9_-]{1,128}$/.test(result.environment) && typeof result.identity === "string" && result.identity.length <= 256) {
            verified = result.environment;
            if (action === "test") tested = result.observation?.State === "active" || result.observation?.State === "inactive";
            feedback.textContent = tested ? `T3 is ${result.observation?.State}. Test changed no settings or sleep request.` : action === "test" ? "Activity unknown. Configuration and timer are unchanged. Test again before adding the rule." : `Verified local environment: ${result.identity}. Test T3 before adding the rule.`;
          } else {
            verified = ""; tested = false; if (result.state === "cleanup-failed") uncleanedT3();
            feedback.textContent = result.state === "cleanup-failed" ? "T3 cleanup failed. Use Cancel T3 setup to retry. Configuration and timer are unchanged." : "Sign-in was refused, failed or expired. Configuration and timer are unchanged. Cancel this setup before trying again.";
          }
        } catch {
          tested = signingIn = false;
          if (!closed && !stopped) feedback.textContent = "T3 result unconfirmed. Configuration and timer are unchanged. Cancel setup before trying again; an unreachable setup expires automatically.";
        } finally { working = busy = false; if (!stopped) { reload.disabled = false; showControls(); } }
      };
      const authorize = button(doc, "Authorize T3", () => {
        if (!working && !t3Session) { for (const field of box.querySelectorAll<HTMLInputElement>("input")) field.disabled = true; void operate("authorize"); }
      });
      box.append(authorize, button(doc, "Test T3", () => { if (verified) void operate("test"); }), button(doc, "Add T3 rule", () => {
        if (working || closed || stopped || !verified || !tested) { feedback.textContent = "Verify sign-in and Test T3 first."; return; }
        if (Object.keys(draft!.probes).length >= 256 || draft!.rules.length >= 256) { feedback.textContent = "The configuration already contains the maximum number of probes or rules."; return; }
        let i = 1; while (Object.hasOwn(draft!.probes, `t3_${i}`) || draft!.rules.some(rule => rule.id === `t3_${i}`)) i++;
        const id = `t3_${i}`;
        draft!.probes[id] = { type: "t3", enabled: true, local_environment: verified, on_error: policy, on_startup_unknown: startup, grace_seconds: 60, interval_ms: 5000, timeout_ms: 2000 };
        draft!.rules.push({ id, enabled: true, when: { probe: id } }); closeT3?.(); closeT3 = undefined; changed(); drawRules(rulesList?.memory());
        say(outdated ? "T3 rule added." : "T3 rule added. Save within two minutes, or discard to remove the temporary authorization.");
      }), button(doc, "Cancel T3 setup", () => {
        void cancelT3().then(() => { if (!stopped) drawRules(rulesList?.memory()); }).catch(() => { feedback.textContent = "Cleanup unavailable. Cancel again to retry. Configuration and timer are unchanged."; });
      }), feedback);
      t3.replaceChildren(box);
    }));
    applications.append(button(doc, "Add application", () => {
      if (busy || stopped) return;
      t3.replaceChildren(); more.replaceChildren();
      const box = node(doc, "fieldset"), feedback = node(doc, "p"), options = node(doc, "select");
      box.append(node(doc, "legend", "Add application"));
      box.append(node(doc, "p", "Choose a known current-user executable. Inaccessible processes are not listed. Test observes activity without changing rules or sleep prevention. Save applies the completed draft."));
      box.append(node(doc, "p", "WSL inspection requires a running local distribution. If it stops after preflight, inspection can restart it. SnooZap never automatically terminates a distribution."));
      const sources = node(doc, "select"), label = node(doc, "label", "Application source");
      const native = node(doc, "option", "Windows"); native.value = ""; sources.append(native); label.append(sources); box.append(label);
      const apps = node(doc, "label", "Executable"); apps.append(options); box.append(apps);
      let tested = "", generation = 0, closed = false, working = false;
      let policy = "retain", startup = "wait";
      field(doc, box, "After an error", policy, value => { policy = value; }, policies.onError);
      field(doc, box, "Before the first successful check", startup, value => { startup = value; }, policies.onStartup);
      box.append(node(doc, "p", "The delay before release is 60 seconds."));
      const controls: HTMLButtonElement[] = [];
      const display = (text: string) => { feedback.textContent = text; };
      const operate = async (action: "sources" | "list" | "test") => {
        if (working || closed || stopped || busy) return;
        working = busy = true; save.disabled = reload.disabled = true;
        sources.disabled = options.disabled = true; controls.forEach(control => { control.disabled = true; });
        const current = ++generation, distribution = sources.value, executable = options.value;
        try {
          const request = action === "sources" ? { action } : action === "list" ? { action, distribution } : { action, distribution, executable };
          const result = await call("ApplicationSetup", [request]) as { items: string[]; observation?: { State: string } };
          if (closed || stopped || current !== generation) return;
          if (!Array.isArray(result.items) || result.items.length > 256 || result.items.some(item => typeof item !== "string" || item.length > 32768)) throw Error("Invalid inventory");
          if (action === "sources") {
            tested = ""; options.replaceChildren();
            sources.replaceChildren(native);
            for (const name of result.items) { const option = node(doc, "option", `WSL: ${name}`); option.value = name; sources.append(option); }
            display("Choose a source, then Refresh applications.");
          } else if (action === "list") {
            tested = ""; options.replaceChildren();
            for (const path of result.items) { const option = node(doc, "option", path); option.value = path; options.append(option); }
            display(result.items.length ? "Select an executable, then Test application." : "No selectable executables found. Refresh after starting the application.");
          } else {
            const state = result.observation?.State;
            if (state !== "active" && state !== "inactive") throw Error("Activity unconfirmed");
            tested = JSON.stringify([distribution, executable]);
            display(state === "active" ? "Application is running. Test changed no settings or sleep request." : "Application is not running. Test changed no settings or sleep request.");
          }
        } catch {
          if (!closed && !stopped) { tested = ""; display(action === "sources" ? "WSL sources unavailable. Windows selection remains available." : "Selection or activity unconfirmed. Your configuration and draft are unchanged. Refresh before trying again."); }
        } finally {
          working = busy = false;
          if (!stopped) { showControls(); reload.disabled = false; sources.disabled = options.disabled = false; controls.forEach(control => { control.disabled = false; }); }
        }
      };
      sources.addEventListener("change", () => { tested = ""; options.replaceChildren(); display("Refresh applications for the selected source."); });
      options.addEventListener("change", () => { tested = ""; });
      controls.push(button(doc, "Refresh WSL sources", () => void operate("sources")), button(doc, "Refresh applications", () => void operate("list")),
        button(doc, "Test application", () => { if (options.value) void operate("test"); }), button(doc, "Add application rule", () => {
          if (working || stopped || !options.value || tested !== JSON.stringify([sources.value, options.value])) { display("Confirm the selected executable with Test application first."); return; }
          if (Object.keys(draft!.probes).length >= 256 || draft!.rules.length >= 256) { display("The configuration already contains the maximum number of probes or rules."); return; }
          let i = 1; while (Object.hasOwn(draft!.probes, `application_${i}`) || draft!.rules.some(rule => rule.id === `application_${i}`)) i++;
          const id = `application_${i}`;
          draft!.probes[id] = { type: "process", enabled: true, executable: options.value, ...(sources.value ? { wsl_distribution: sources.value } : {}),
            on_error: policy, on_startup_unknown: startup, grace_seconds: 60, interval_ms: 5000, timeout_ms: 2000 };
          draft!.rules.push({ id, enabled: true, when: { probe: id } }); closed = true; generation++; changed(); drawRules(rulesList?.memory());
        }));
      box.append(...controls, button(doc, "Cancel application selection", () => { closed = true; generation++; drawRules(rulesList?.memory()); }), feedback);
      applications.replaceChildren(box);
    }));
  }
  // History reads its names from the loaded configuration.
  const showNames = () => { if (!stopped && !element("history-panel").hidden) void history.refresh(true); };
  async function load(asked = false, outside = false) {
    if (busy || stopped) return;
    // A load that the user did not ask for keeps the open rows, the focus and the position.
    const settings = element("settings-panel"), places = () => [...settings.querySelectorAll<HTMLElement>("input, button")];
    const memory = outside ? rulesList?.memory() : undefined, at = outside ? places().indexOf(doc.activeElement as HTMLElement) : -1, top = fields.scrollTop;
    const active = doc.activeElement as HTMLElement | null, onAdd = outside && doc.activeElement === doc.querySelector(".add > summary");
    busy = true; reload.disabled = true; fields.disabled = true; save.disabled = true;
    try {
      if (t3Session) { t3DraftInvalid = true; await cancelT3(); }
      else { closeT3?.(); closeT3 = undefined; }
      const document = await call("SetupRead") as Parameters<typeof readDraft>[0];
      const next = readDraft(document);
      if (stopped) return;
      draft = next;
      t3DraftInvalid = false;
      const same = sameOwner(document.configuration_revision);
      rulesList = undefined; remember(document.configuration_revision); fields.disabled = false; drawRules(memory); if (onAdd) doc.querySelector<HTMLElement>(".add > summary")!.focus();
      readStartup = renderSettings(doc, settings, draft, changed); places()[at]?.focus(); if (outside) fields.scrollTop = top;
      showNames(); dirty = failed = false; say(asked ? "Saved configuration loaded." : outside && editing ? `${same ? "Another program changed the configuration. It" : "The configuration"} was loaded again.` : "");
    } catch {
      failed = true; showNames(); if (outside) outdated = notice(seen); // not live.revision: the owner can be lost by now
      if (!stopped && !draft) for (const panel of ["rules-panel", "settings-panel"]) element(panel).replaceChildren(node(doc, "p", "Configuration unavailable."));
      if (!stopped) say(uncleaned ? "T3 cleanup is unconfirmed. Drafts are retained. Discard changes retries it." : "Configuration unavailable. Drafts are retained. Try Discard changes when the owner is available."); }
    finally { busy = false; if (!stopped) { reload.disabled = false; fields.disabled = !draft; showControls(); if (outside && failed && doc.activeElement === doc.body) active?.focus(); } }
  }
  form.addEventListener("submit", event => {
    event.preventDefault();
    if (busy || stopped || !draft || !dirty || t3DraftInvalid) return;
    void (async () => {
      busy = true; fields.disabled = true; save.disabled = true; reload.disabled = true;
      try {
        const result = await call("SetupApply", [writeDraft(draft!), configurationRevision]) as {
          State?: { Snapshot?: { configuration_revision?: string } };
        };
        const nextRevision = result.State?.Snapshot?.configuration_revision;
        if (typeof nextRevision !== "string" || nextRevision.length === 0) throw Error("Save revision unavailable");
        dirty = failed = false; remember(nextRevision, saved); showNames();
        try {
          await cancelT3();
          if (!stopped) say("Configuration saved. Selected mode and timer are unchanged.");
        } catch {
          if (!stopped) say("Configuration saved. T3 cleanup is unconfirmed. Discard changes retries cleanup.");
        }
      } catch {
        let cleanup = ""; unsure = true; // the owner can have saved it
        if (t3Session) t3DraftInvalid = true;
        try { await cancelT3(); } catch { cleanup = " Temporary T3 cleanup is unconfirmed. Discard changes retries cleanup."; }
        if (!stopped) say("Save not confirmed. Settings changed elsewhere or the candidate was rejected. Your draft is retained. Use Discard changes before trying again." + cleanup);
      }
      finally { busy = false; if (!stopped) { fields.disabled = false; reload.disabled = false; showControls(); } }
    })();
  });
  reload.addEventListener("click", () => void load(true));
  const history = mountHistory(doc, element("history-panel"), call, download,
    id => ["", configurationRevision, ...replaced].includes(live.revision) ? checkNames.get(id) : undefined);
  const computers = mountWake(doc, element("computers-panel"), request => call("Computers", [request]));
  for (const tab of doc.querySelectorAll<HTMLButtonElement>("[data-view]")) {
    tab.addEventListener("click", () => {
      for (const other of doc.querySelectorAll<HTMLButtonElement>("[data-view]")) other.setAttribute("aria-pressed", String(other === tab));
      for (const panel of doc.querySelectorAll<HTMLElement>("[data-panel]")) panel.hidden = panel.dataset.panel !== tab.dataset.view;
      editing = tab.dataset.view === "rules" || tab.dataset.view === "settings";
      if (controls.hidden) say(""); // the result of a save stays until the page changes
      showControls();
      if (tab.dataset.view === "history") void history.refresh();
      if (tab.dataset.view === "settings") readState();
      computers.show(tab.dataset.view === "computers");
    });
  }
  doc.addEventListener("visibilitychange", readState);
  void load();
  return { load, stop: () => { doc.removeEventListener("visibilitychange", readState); closeT3?.(); if (t3Session) void cancelT3().catch(() => {}); stopped = true; live.changed = () => {}; live.name = () => undefined; for (const request of pending) request.abort(); history.stop(); computers.stop(); } };
}

if (typeof document !== "undefined" && location.origin === "http://wails.localhost") {
  const ui = mountSetup(document, fetch, location.origin);
  window.addEventListener("pagehide", () => ui.stop(), { once: true });
}
