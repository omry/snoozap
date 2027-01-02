import { button, node } from "./rules.js";

type Computer = { id: string; name: string; address: string; other_address?: string; state: string; kept: boolean; wake?: { result: string } };
type Status = { network: string; reason?: string; enabled: boolean; allowed: boolean; full: boolean; failure?: string; computers: Computer[] };
export type Ask = (request: { action: string; id?: string }) => Promise<unknown>;

// No text says that a packet woke a computer.
const results: Record<string, string> = {
  packet_sent: "Packets sent. Waiting up to 60 seconds for an answer.",
  already_reachable: "The computer already answered.",
  target_reachable: "The computer answered within 60 seconds.",
  unconfirmed: "The computer did not answer within 60 seconds.",
  send_failed: "The packets could not be sent.",
  wrong_network: "Wake is not in use on the network of this computer.",
};
const states: Record<string, string> = { answers: "Answers", "not-seen": "Not seen" };
const unconfirmed = "Change not confirmed. Check the list before trying again.";

export function mountWake(doc: Document, root: HTMLElement, ask: Ask) {
  const message = node(doc, "p"), reason = node(doc, "p"), list = node(doc, "ul"), title = node(doc, "h2", "Computers");
  const note = node(doc, "p", "SnooZap wakes another sleeping computer only when you ask. If you allow other computers to wake this one, its name is announced on the network. Any device on the network can send the same packet.");
  message.setAttribute("role", "status"); message.className = reason.className = note.className = "note"; title.tabIndex = -1; list.className = "computers";
  const rows = new Map<string, { item: HTMLElement; name: HTMLElement; detail: HTMLElement; controls: HTMLButtonElement[] }>();
  let status: Status | undefined, shown = false, stopped = false, changing = false, asking = false, turn = 0, watched = "", announced = "";
  let timer: ReturnType<typeof setTimeout> | undefined;
  const text = (element: HTMLElement, value: string) => { if (element.textContent !== value) element.textContent = value; };
  const active = () => shown && !stopped && !doc.hidden;

  // A newer request makes every earlier answer old. One request repeats, and only while the page is shown.
  // No second list starts while one is on its way: its old answer starts the new one.
  async function request(action: string, id?: string) {
    if (!active() || action !== "list" && (changing || !status)) return;
    const current = ++turn; clearTimeout(timer);
    if (action === "list") { if (asking) return; asking = true; }
    else { message.textContent = "Change pending."; pending(true); }
    let value: Status | undefined;
    try { value = await ask(id ? { action, id } : { action }) as Status; } catch { /* shown below */ }
    if (action === "list") asking = false;
    if (current !== turn || !active()) { if (action === "list" && !changing) void request("list"); return; }
    status = value; draw(); pending(false);
    if (action !== "list") message.textContent = value ? value.failure ?? "" : unconfirmed;
    if (action === "send" && value && !value.failure) { watched = id!; announced = ""; }
    // A refusal stays until the computer of the last accepted wake has a new result.
    const target = value?.failure ? undefined : value?.computers.find(computer => computer.id === watched), result = target?.wake && resultText(target);
    if (result && result !== announced) { announced = result; message.textContent = `${rows.get(target.id)!.name.textContent}: ${result}`; }
    timer = setTimeout(() => void request("list"), 1000);
  }
  const resultText = (computer: Computer) => computer.wake ? results[computer.wake.result] ?? "Unknown result." : "";
  // While a change waits or the list is unknown, the controls say so and keep the focus.
  function pending(on: boolean) {
    changing = on;
    for (const control of [network.input, allowed.input, ...[...rows.values()].flatMap(row => row.controls)]) control.setAttribute("aria-disabled", String(on || !status));
  }
  function toggle(label: string, action: (on: boolean) => string) {
    const wrap = node(doc, "label", label), input = node(doc, "input"); input.type = "checkbox";
    // The box shows only the setting of the owner, never a wish.
    input.addEventListener("click", event => { event.preventDefault(); void request(action(!current(input))); });
    wrap.append(input); return { wrap, input };
  }
  const network = toggle("Wake computers on this network", on => on ? "network-on" : "network-off");
  const allowed = toggle("Allow other computers to wake this computer", on => on ? "allow-on" : "allow-off");
  const current = (input: HTMLInputElement) => input === network.input ? !!status?.enabled : !!status?.allowed;

  function row(computer: Computer) {
    const item = node(doc, "li"), name = node(doc, "strong"), detail = node(doc, "p"), buttons = node(doc, "div"); buttons.className = "buttons";
    const controls = [["Wake", "send"], ["Keep", "keep"], ["Forget", "forget"]].map(([label, action]) => button(doc, label, () => void request(action, computer.id)));
    buttons.append(...controls); item.append(name, detail, buttons); return { item, name, detail, controls };
  }
  function draw() {
    for (const { input } of [network, allowed]) { input.checked = current(input); input.indeterminate = !status; }
    text(reason, !status ? "Computers unavailable. Trying again." : [`Network: ${status.network || "none"}.`, status.reason && `${status.reason}.`, status.full && "The list is full. Forget a computer to remember another one.", !status.computers.length && "No computers remembered."].filter(Boolean).join(" "));
    // A computer remembered on two networks is one row, with the state on this network.
    const byID = new Map<string, Computer>(), focused = doc.activeElement;
    for (const computer of status?.computers ?? []) if ((byID.get(computer.id)?.state ?? "unavailable") === "unavailable") byID.set(computer.id, computer);
    const computers = [...byID.values()];
    for (const [id, old] of rows) if (!computers.some(computer => computer.id === id)) {
      if (old.item.contains(focused)) title.focus();
      old.item.remove(); rows.delete(id);
    }
    for (const computer of computers) {
      let shownRow = rows.get(computer.id);
      if (!shownRow) { shownRow = row(computer); rows.set(computer.id, shownRow); list.append(shownRow.item); }
      const result = resultText(computer);
      shownRow.item.className = computer.state === "answers" ? "live" : "";
      text(shownRow.name, computer.name);
      text(shownRow.detail, [`${states[computer.state] ?? "Unavailable now"}${computer.kept ? ", kept" : ""}.`, result && `Last wake: ${result}`, computer.other_address && "It announces another network address. Forget it to accept the new one."].filter(Boolean).join(" "));
      shownRow.controls.forEach(control => control.setAttribute("aria-label", `${control.textContent} ${computer.name}`));
      if (computer.kept && focused === shownRow.controls[1]) shownRow.controls[0].focus();
      shownRow.controls[1].hidden = computer.kept;
    }
  }
  const visibility = () => { turn++; clearTimeout(timer); if (changing) { message.textContent = unconfirmed; pending(false); } if (active()) void request("list"); };
  doc.addEventListener("visibilitychange", visibility);
  root.replaceChildren(title, reason, message, list, node(doc, "h3", "This computer"), network.wrap, allowed.wrap, note);
  return {
    show: (on: boolean) => { if (on !== shown) { shown = on; status = undefined; draw(); pending(changing); if (on) text(reason, "Computers loading."); visibility(); message.textContent = watched = ""; } },
    stop: () => { stopped = true; turn++; clearTimeout(timer); doc.removeEventListener("visibilitychange", visibility); },
  };
}
