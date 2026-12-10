import { button, field, node, type Draft } from "./rules.js";

type StartupRuntime = { Call: { ByName(method: string, action: string): Promise<unknown> } };

function mountStartup(doc: Document, root: HTMLElement) {
  const section = node(doc, "section"), message = node(doc, "p", "Checking startup registration…");
  message.setAttribute("role", "status");
  section.append(node(doc, "h3", "Start at sign-in"), node(doc, "p", "Optional, for your Windows account only. Changes apply immediately and do not change unsaved settings, rules or your manual timer."));
  let busy = false, enabled: boolean | undefined, registered: boolean | undefined;
  let otherLocation = false, ineligible = false, approval: string | undefined;
  const current = () => root.contains(section) && section.isConnected;
  const render = () => {
    const approvalBlocksEnable = approval === "disabled" || approval === "unknown";
    enable.disabled = busy || ineligible || approvalBlocksEnable || enabled !== false && !otherLocation;
    disable.disabled = busy || registered !== true;
    refresh.disabled = busy;
  };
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
  section.append(enable, disable, refresh, message); root.append(section);
  void run("read");
}

export function renderSettings(doc: Document, root: HTMLElement, draft: Draft, changed: () => void) {
  root.replaceChildren(node(doc, "h2", "Settings"));
  const settings = draft.settings, battery = settings.battery;
  field(doc, root, "Monitor rules", settings.monitoring, value => { settings.monitoring = value === "true"; changed(); });
  root.append(node(doc, "p", "Monitoring off stops rule checks. Manual Stay awake still works. Allow sleep releases protection but continues observing rules when monitoring is on."));
  field(doc, root, "Prevent sleep only on AC power", battery.ac_only, value => { battery.ac_only = value === "true"; changed(); });
  field(doc, root, "Battery floor (%)", battery.floor_percent, value => { battery.floor_percent = Number(value); changed(); });
  field(doc, root, "Battery resume (%)", battery.resume_percent, value => { battery.resume_percent = Number(value); changed(); });
  root.append(node(doc, "p", "The floor must be above 0 and below resume. Resume must be at most 100. Battery policy can suppress both automatic and manual protection; selected mode and timer remain unchanged."));
  mountStartup(doc, root);
}
