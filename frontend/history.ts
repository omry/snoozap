import { button, node } from "./rules.js";

type Record = { sequence: number; time: string; probe_id?: string; operation: string; duration_ms: number; result: string; status_code?: number };
export type History = { schema_version: number; records: Record[] };
export type Call = (method: "SetupRead" | "SetupApply" | "HistoryRead" | "HistoryClear", args?: unknown[]) => Promise<unknown>;

// Export only the typed diagnostics returned by Service. Never include a config
// draft, endpoint, credential reference, raw error, response header or body.
export function safeHistory(value: History): History {
  if (value.schema_version !== 1 || !Array.isArray(value.records) || value.records.length > 1000) throw Error("Invalid history");
  return { schema_version: 1, records: value.records.map(row => ({ sequence: row.sequence, time: row.time,
    probe_id: row.probe_id, operation: row.operation, duration_ms: row.duration_ms, result: row.result, status_code: row.status_code })) };
}

const operations: { [name: string]: string } = { state: "Activity", hold: "Keep awake", native: "Request to Windows", battery: "Battery protection",
  mode: "Mode", monitor: "Rule checks", config: "Settings change", wake: "Wake of a computer" };
const results: { [name: string]: string } = { awake: "Stay awake", auto: "Auto", "allow-sleep": "Allow sleep", inactive: "not active", unavailable: "not available" };
const word = (value: string) => Object.hasOwn(results, value) ? results[value] : value.replaceAll("_", " ");

export function mountHistory(doc: Document, root: HTMLElement, call: Call, download: (data: string) => void, name: (id: string) => string | undefined = () => undefined) {
  const message = node(doc, "p"); message.setAttribute("role", "status"); message.className = "note";
  const top = node(doc, "div"), changes = node(doc, "ul"), checks = node(doc, "ul"); top.className = "top";
  let busy = false, stopped = false, again = false, command = false;
  // A disabled control would lose the keyboard focus. While a request runs, run() refuses the next one.
  const waiting = (on: boolean) => { busy = on; for (const control of controls) control.setAttribute("aria-disabled", String(on)); };
  const row = (record: Record, named: boolean) => {
    const item = node(doc, "li"), at = new Date(record.time), time = node(doc, "time", record.time), check = record.operation === "probe";
    if (!Number.isNaN(at.valueOf())) {
      const clock = at.toLocaleTimeString("en-GB"), day = at.toDateString() === new Date().toDateString() ? "" : `${at.toLocaleDateString("en-CA")} `;
      time.dateTime = time.title = record.time; time.textContent = day + clock;
    }
    const detail = [word(record.result), `${record.duration_ms} ms`, record.status_code && `HTTP ${record.status_code}`, record.probe_id && `ID ${record.probe_id}`].filter(Boolean).join(", ");
    item.append(time, node(doc, "span", check ? named && name(record.probe_id ?? "") || `Check ${record.probe_id ?? ""}` : `${operations[record.operation] ?? record.operation}: ${word(record.result)}`));
    if (check) item.append(node(doc, "em", detail)); else if (record.probe_id) item.append(node(doc, "em", `ID ${record.probe_id}`));
    return item;
  };
  const run = async (method: "HistoryRead" | "HistoryClear", exportFile = false, keep = false) => {
    if (busy || stopped) return;
    waiting(true); keep &&= command; command = !keep && (exportFile || method === "HistoryClear") || keep; // keep: the result of a command stays
    if (!keep) message.textContent = "";
    try {
      const value = safeHistory(await call(method) as History);
      if (stopped) return;
      if (exportFile) download(JSON.stringify(value, null, 2) + "\n");
      else {
        const newest = [...value.records].reverse(), events = newest.filter(record => record.operation !== "probe");
        // A name belongs to the checks since the last settings change. Without that record, a full list may have dropped it.
        const since = events.find(record => record.operation === "config" && record.result === "ok")?.sequence ?? (events.length < 500 ? 0 : events.at(-1)!.sequence);
        changes.replaceChildren(...events.map(record => row(record, false)));
        checks.replaceChildren(...newest.filter(record => record.operation === "probe").map(record => row(record, record.sequence > since)));
      }
      if (!keep) message.textContent = exportFile ? "Sanitized history exported." : method === "HistoryClear" ? "History cleared." : `${value.records.length} records.`;
    } catch { if (keep) command = false; if (!stopped) message.textContent = method === "HistoryClear" ? "Clear not confirmed. Refresh before trying again." : "History unavailable. Try Refresh."; }
    finally { waiting(false); if (again) { again = false; void run("HistoryRead", false, true); } }
  };
  const controls = [button(doc, "Refresh", () => void run("HistoryRead")), button(doc, "Export", () => void run("HistoryRead", true)), button(doc, "Clear", () => void run("HistoryClear"))];
  const note = node(doc, "p", "SnooZap keeps the last 500 changes and 500 checks until it stops. Addresses, credentials and answers are not recorded."); note.className = "note";
  top.append(node(doc, "h2", "History"), ...controls);
  root.replaceChildren(top, message, node(doc, "h3", "Changes"), changes, node(doc, "h3", "Checks"), checks, note);
  // A refresh during another request waits for it, because that answer can be older than the reason to refresh.
  return { refresh: async (automatic = false) => { if (busy) again = true; else await run("HistoryRead", false, automatic); }, stop: () => { stopped = true; } };
}
