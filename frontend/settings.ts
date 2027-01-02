import { button, field, node, type Draft } from "./rules.js";

type StartupRuntime = { Call: { ByName(method: string, action: string): Promise<unknown> } };

function mountStartup(doc: Document, root: HTMLElement) {
  const section = node(doc, "section"), message = node(doc, "p", "Checking startup registration…"), more = node(doc, "div");
  const wrap = node(doc, "label", "Start when I sign in"), box = node(doc, "input"); box.type = "checkbox"; wrap.append(box);
  message.setAttribute("role", "status");
  let busy = false, enabled: boolean | undefined, registered: boolean | undefined;
  let otherLocation = false, ineligible = false, approval: string | undefined;
  const current = () => root.contains(section) && section.isConnected;
  const render = () => {
    const approvalBlocksEnable = approval === "disabled" || approval === "unknown";
    enable.disabled = busy || ineligible || approvalBlocksEnable || enabled !== false && !otherLocation;
    disable.disabled = busy || registered !== true;
    refresh.disabled = busy;
    // The switch covers the ordinary case. Any other state also shows its text and the separate actions.
    const ordinary = enabled !== undefined && !otherLocation && !ineligible && !approvalBlocksEnable;
    box.checked = enabled === true; box.indeterminate = enabled === undefined;
    box.setAttribute("aria-disabled", String((enabled ? disable : enable).disabled));
    more.hidden = ordinary || busy; message.className = ordinary ? "spoken" : "note"; more.className = "note";
  };
  // The switch shows only the confirmed state, never a wish. The browser first restores the box, then the action draws it.
  box.addEventListener("click", event => { event.preventDefault(); queueMicrotask(() => (enabled ? disable : enable).click()); });
  const run = async (action: "read" | "enable" | "disable") => {
    if (busy || !current()) return;
    busy = true; render();
    let timeout: ReturnType<typeof setTimeout> | undefined;
    try {
      const win = doc.defaultView as (Window & { wails?: StartupRuntime }) | null;
      if (win?.location.origin !== "http://wails.localhost" || !win.wails?.Call?.ByName) throw Error("Unavailable");
      // Use the framework client already loaded by index.html; no extra transport.
      const value = await Promise.race([
        win.wails.Call.ByName("github.com/omry/snoozap/internal/desktop.StatusBridge.Startup", action),
        new Promise<never>((_, reject) => { timeout = setTimeout(() => reject(Error("Unconfirmed")), 6000); }),
      ]) as { enabled: boolean; registered: boolean; other_location?: boolean; ineligible?: boolean; approval?: string };
      const registeredValue = value?.registered;
      const approvalValue = value?.approval ?? "absent";
      const approvalBlocksEnable = approvalValue === "disabled" || approvalValue === "unknown";
      if (!value || typeof value.enabled !== "boolean" || typeof registeredValue !== "boolean" || value.other_location !== undefined && typeof value.other_location !== "boolean" || value.ineligible !== undefined && typeof value.ineligible !== "boolean" || !["absent", "enabled", "disabled", "unknown"].includes(approvalValue) || value.other_location && (!registeredValue || action !== "read") || value.enabled && (!registeredValue || approvalBlocksEnable || value.ineligible && !value.other_location)) throw Error("Unconfirmed");
      if (action === "enable" && (value.other_location === true || value.enabled !== !(value.ineligible || approvalBlocksEnable)) || action === "disable" && (value.enabled || registeredValue || value.other_location)) throw Error("Unconfirmed");
      if (!current()) return;
      enabled = value.enabled;
      registered = registeredValue;
      otherLocation = value.other_location === true;
      ineligible = value.ineligible === true;
      approval = approvalValue;
      if (approval === "disabled") {
        message.textContent = registered ? "Start at sign-in is turned off in Windows Startup apps. Disable removes the SnooZap entry without changing that choice." : "Start at sign-in is turned off in Windows Startup apps.";
      } else if (approval === "unknown") {
        message.textContent = registered ? "Windows Startup apps approval is unrecognized. SnooZap cannot confirm startup; Disable removes the SnooZap entry." : "Windows Startup apps approval is unrecognized. SnooZap cannot confirm startup.";
      } else if (otherLocation && ineligible) {
        message.textContent = "Start at sign-in uses another SnooZap location. This copy's file name or location cannot be used for startup. Disable to remove the entry.";
      } else if (otherLocation) {
        message.textContent = "Start at sign-in uses another SnooZap location. Enable to use this copy, or Disable to remove the entry.";
      } else if (ineligible) {
        message.textContent = "This copy's file name or location cannot be used for startup.";
      } else {
        message.textContent = enabled ? "Start at sign-in: On." : "Start at sign-in: Off.";
      }
    } catch {
      if (!current()) return;
      enabled = undefined;
      registered = undefined;
      otherLocation = false;
      ineligible = false;
      approval = undefined;
      message.textContent = action === "read" ? "Startup state unavailable. Use Refresh startup to check again." : "Startup change not confirmed. Use Refresh startup before trying again.";
    } finally {
      clearTimeout(timeout); busy = false;
      if (current()) render();
    }
  };
  const enable = button(doc, "Enable at sign-in", () => void run("enable"));
  const disable = button(doc, "Disable at sign-in", () => void run("disable"));
  const refresh = button(doc, "Refresh startup", () => void run("read"));
  more.append(enable, disable, refresh); section.append(wrap, message, more); root.append(section); render();
  const read = () => void run("read"); read();
  return read;
}

export function renderSettings(doc: Document, root: HTMLElement, draft: Draft, changed: () => void) {
  root.replaceChildren(node(doc, "h2", "Settings"), node(doc, "h3", "General"));
  const settings = draft.settings, battery = settings.battery;
  const note = (text: string) => { const value = node(doc, "p", text); value.className = "note"; root.append(value); };
  const readStartup = mountStartup(doc, root);
  note("This applies immediately. It does not need Save.");
  field(doc, root, "Check rules", settings.monitoring, value => { settings.monitoring = value === "true"; changed(); });
  note("When this is off, SnooZap checks no rules. Stay awake still works.");
  root.append(node(doc, "h3", "Battery"));
  field(doc, root, "Keep awake only when plugged in", battery.ac_only, value => { battery.ac_only = value === "true"; changed(); });
  field(doc, root, "Stop keeping awake at (%)", battery.floor_percent, value => { battery.floor_percent = Number(value); changed(); });
  field(doc, root, "Start again at (%)", battery.resume_percent, value => { battery.resume_percent = Number(value); changed(); });
  note("Use values above 0 and at most 100. The second value must be higher than the first. These limits also apply to Stay awake. They do not change the selected mode or its timer.");
  return readStartup; // Windows can change the startup state at any time
}
