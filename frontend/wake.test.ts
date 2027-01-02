import { test } from "node:test";
import assert from "node:assert/strict";
import { JSDOM } from "jsdom";
import { mountWake } from "./dist/wake.js";

const DESK = "ABCDEFGHIJKLMNOPQRSTUVWXY2", LAPTOP = "ABCDEFGHIJKLMNOPQRSTUVWXY3";
const settle = () => new Promise(resolve => setImmediate(resolve));
function fixture(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const dom = new JSDOM('<section id="root"></section>'), doc = dom.window.document, root = doc.getElementById("root"), asked = [];
  const status = { network: "Home", enabled: true, allowed: false, announced: false, full: false, computers: [
    { id: DESK, name: '<img src=x onerror="bad()">', address: "02-00-5e-10-00-01", state: "not-seen", kept: false }, { id: LAPTOP, name: "LAPTOP", address: "02-00-5e-10-00-02", state: "answers", kept: true }] };
  const f = { dom, doc, root, asked, status, answer: async () => structuredClone(status), hidden: false };
  Object.defineProperty(doc, "hidden", { get: () => f.hidden });
  f.ui = mountWake(doc, root, async request => { asked.push(request); return f.answer(request); });
  f.button = label => root.querySelector(`button[aria-label="${label}"]`);
  f.live = () => root.querySelector('[role="status"]');
  f.message = () => root.querySelector('[role="status"]').textContent;
  f.next = async () => { t.mock.timers.tick(1000); await settle(); };
  f.open = async () => { f.ui.show(true); await settle(); asked.length = 0; };
  t.after(() => { f.ui.stop(); dom.window.close(); });
  return f;
}
test("the page shows the owner's list as text and sends one exact request for each control", async t => {
  const f = fixture(t); f.status.computers[0].other_address = "02-00-5e-10-00-09"; f.status.full = true; f.status.reason = "a reason";
  await f.open();
  assert.equal(f.root.querySelector("img"), null); assert.match(f.root.querySelector("li").textContent, /<img.*Not seen\. It announces another network address/);
  assert.match(f.root.textContent, /Network: Home\. a reason\. The list is full/); assert.match(f.root.textContent, /its name is announced on the network\. Any device on the network can send the same packet/);
  assert.match(f.root.querySelectorAll("li")[1].textContent, /LAPTOPAnswers, kept\./); assert.doesNotMatch(f.root.textContent, /asleep|woke /); assert.deepEqual([...f.root.querySelectorAll("li")].map(item => item.className), ["", "live"]);
  assert.equal(f.root.querySelectorAll('input:not([type="checkbox"])').length, 0); assert.equal(f.button("Keep LAPTOP").hidden, true);
  const [network, allowed] = f.root.querySelectorAll("input"); assert.deepEqual([network.checked, allowed.checked], [true, false]);
  for (const control of [f.button("Wake LAPTOP"), f.button(`Keep <img src=x onerror="bad()">`.replaceAll('"', '\\"')), f.button("Forget LAPTOP"), network, allowed]) { control.click(); assert.deepEqual([network.checked, allowed.checked], [true, false], "a box shows a wish"); control.click(); assert.equal(f.message(), "Change pending."); assert.ok([...f.root.querySelectorAll("button, input")].every(other => other.getAttribute("aria-disabled") === "true")); await settle(); assert.equal(f.root.querySelector('[aria-disabled="true"]'), null); }
  assert.deepEqual(f.asked, [{ action: "send", id: LAPTOP }, { action: "keep", id: DESK }, { action: "forget", id: LAPTOP }, { action: "network-off" }, { action: "allow-on" }]);
  assert.deepEqual([network.checked, allowed.checked], [true, false], "a box shows only the setting of the owner");
  f.status.allowed = true; await f.next(); assert.equal(allowed.checked, true);
});
test("each wake result is distinct, announced once and claims no cause", async t => {
  const f = fixture(t), seen = new Set(); await f.open(); f.button("Wake LAPTOP").click(); await settle();
  for (const result of ["packet_sent", "already_reachable", "target_reachable", "unconfirmed", "send_failed", "wrong_network"]) {
    f.status.computers[1].wake = { result }; await f.next();
    const text = f.message(), spoken = f.live().firstChild; await f.next(); assert.equal(f.live().firstChild, spoken, "the same result is announced again"); assert.match(text, /^LAPTOP: /); assert.doesNotMatch(text, /woke|Unknown/); assert.ok(!seen.has(text)); seen.add(text);
    assert.ok(f.root.querySelectorAll("li")[1].textContent.includes(text.slice(8)));
  }
  f.status.computers[0].wake = { result: "packet_sent" }; f.status.computers[1].wake = { result: "unconfirmed" }; await f.next(); assert.match(f.message(), /^LAPTOP: /, "the result of another computer was announced");
  f.status.failure = "refused"; f.button("Wake LAPTOP").click(); await settle(); assert.equal(f.message(), "refused");
  delete f.status.failure; await f.next(); assert.equal(f.message(), "refused", "the next list keeps the refusal");
  f.button("Keep LAPTOP").click(); await settle(); assert.equal(f.message(), ""); f.status.computers[1].wake = { result: "target_reachable" }; await f.next(); assert.match(f.message(), /^LAPTOP: The computer answered/, "another change ended the announcement");
  f.status.failure = "refused"; f.button("Wake LAPTOP").click(); await settle(); delete f.status.failure; f.status.computers[1].wake = { result: "unconfirmed" }; await f.next(); assert.match(f.message(), /^LAPTOP: The computer did not answer/, "a refusal ended the announcement");
  f.status.failure = "refused"; f.status.computers[1].wake = { result: "target_reachable" }; f.button("Wake LAPTOP").click(); await settle(); assert.equal(f.message(), "refused", "a result hid the refusal");
  delete f.status.failure; await f.next(); assert.match(f.message(), /^LAPTOP: The computer answered/, "the refusal hid the result");
});
test("a computer on two networks is one row with its state on this network", async t => {
  const f = fixture(t), [desk, laptop] = f.status.computers, old = { ...desk, name: "OLD", state: "unavailable" }; f.status.computers = [old, { ...desk, name: "DESK", state: "answers" }, old, laptop]; await f.open();
  assert.deepEqual([...f.root.querySelectorAll("li")].map(item => item.querySelector("strong").textContent + item.querySelector("p").textContent), ["DESKAnswers.", "LAPTOPAnswers, kept."]);
});
test("only the shown page asks, and an old or lost answer changes nothing", async t => {
  const f = fixture(t); await f.next(); assert.equal(f.asked.length, 0);
  const waiting = []; f.answer = () => new Promise(resolve => waiting.push(resolve)); f.ui.show(true); assert.match(f.root.textContent, /Computers loading/); assert.deepEqual([...f.root.querySelectorAll("input")].map(box => box.getAttribute("aria-disabled")), ["true", "true"]);
  await f.next(); assert.equal(f.asked.length, 1, "a slow answer is not asked again");
  for (let i = 0; i < 20; i++) { f.ui.show(false); f.ui.show(true); } assert.equal(f.asked.length, 1, "two lists are on their way");
  waiting[0](f.status); await settle(); assert.equal(f.root.querySelectorAll("li").length, 0, "an old answer was shown"); assert.equal(f.asked.length, 2, "the held list was lost");
  waiting[1](f.status); await settle(); assert.equal(f.root.querySelectorAll("li").length, 2);
  await f.next(); f.root.querySelectorAll("li button")[1].click(); waiting[2](f.status); await settle(); assert.equal(f.asked.length, 4, "a list started during a change"); waiting[3](f.status); await settle(); assert.equal(f.message(), "");
  await f.next(); f.ui.show(false); waiting[4](f.status); await settle(); assert.equal(f.asked.length, 5, "a page that is not shown asked"); f.ui.show(true); waiting[5](f.status); await settle();
  f.answer = async () => { throw Error("secret"); }; f.button("Forget LAPTOP").click(); await settle();
  assert.equal(f.root.querySelectorAll("li").length, 0); assert.match(f.root.textContent, /Computers unavailable\. Trying again\./); assert.match(f.message(), /not confirmed/); assert.doesNotMatch(f.root.textContent, /secret/);
  f.answer = async () => f.status; await f.next(); assert.equal(f.root.querySelectorAll("li").length, 2);
  f.asked.length = 0; t.mock.timers.tick(999); await settle(); assert.equal(f.asked.length, 0); t.mock.timers.tick(1); await settle(); await f.next(); assert.equal(f.asked.length, 2);
  f.button("Keep LAPTOP").click(); f.hidden = true; f.doc.dispatchEvent(new f.dom.window.Event("visibilitychange")); await f.next(); assert.equal(f.asked.length, 3);
  assert.match(f.message(), /not confirmed/); assert.equal(f.root.querySelector('[aria-disabled="true"]'), null); f.asked.pop();
  f.hidden = false; f.doc.dispatchEvent(new f.dom.window.Event("visibilitychange")); await settle(); assert.equal(f.asked.length, 3);
  f.ui.show(false); await f.next(); f.ui.show(true); await settle(); assert.equal(f.asked.length, 4); f.ui.stop(); await f.next(); assert.equal(f.asked.length, 4);
});
test("the focus survives a new list, a lost list and a removed control", async t => {
  const f = fixture(t); f.status.computers[0].name = "DESK"; await f.open();
  const box = f.root.querySelector("input"), answer = f.answer; box.focus(); f.answer = async () => { throw Error("lost"); }; await f.next();
  assert.equal(f.doc.activeElement, box); assert.equal(box.disabled, false, "a browser takes the focus from a disabled control"); assert.equal(box.getAttribute("aria-disabled"), "true"); assert.equal(box.indeterminate, true);
  f.asked.length = 0; box.click(); await settle(); assert.equal(f.asked.length, 0, "a change was sent without a list"); f.answer = answer; await f.next(); assert.deepEqual([box.getAttribute("aria-disabled"), box.indeterminate, box.checked], ["false", false, true]);
  f.button("Keep DESK").focus(); await f.next(); assert.equal(f.doc.activeElement, f.button("Keep DESK"));
  f.status.computers[0].kept = true; await f.next(); assert.equal(f.doc.activeElement, f.button("Wake DESK"));
  f.status.computers.shift(); await f.next(); assert.equal(f.doc.activeElement.textContent, "Computers");
});
