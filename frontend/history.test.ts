import { test } from "node:test";
import assert from "node:assert/strict";
import { JSDOM } from "jsdom";
import { mountHistory, safeHistory } from "./dist/history.js";

const value = () => ({ schema_version: 1, records: [{ sequence: 1, time: "2026-11-13T00:00:00Z", probe_id: "local", operation: "probe", duration_ms: 4, result: "active", status_code: 200 }] });
test("history export is bounded and strips every untyped field", () => {
  const data = value(); Object.assign(data, { configuration: "secret" }); Object.assign(data.records[0], { url: "http://private/", headers: "secret", body: "private", error: "secret" });
  assert.deepEqual(safeHistory(data), value());
  assert.throws(() => safeHistory({ schema_version: 2, records: [] }));
  assert.throws(() => safeHistory({ schema_version: 1, records: Array(1001).fill(data.records[0]) }));
  assert.equal(safeHistory({ schema_version: 1, records: Array(1000).fill(data.records[0]) }).records.length, 1000);
});
test("read/export are observational, clear is explicit once and text rendering is safe", async t => {
  const dom = new JSDOM('<section id="root"></section>'), root = dom.window.document.getElementById("root"), calls = [], exports = [];
  t.after(() => dom.window.close());
  let data = value(); data.records[0].probe_id = '<img src=x onerror="bad()">';
  const ui = mountHistory(dom.window.document, root, async method => { calls.push(method); if (method === "HistoryClear") data = { schema_version: 1, records: [] }; return data; }, data => exports.push(data));
  await ui.refresh(); assert.equal(root.querySelector("img"), null); assert.match(root.querySelectorAll("ul")[1].textContent, /Check <img.*active, 4 ms, HTTP 200, ID <img/);
  const click = text => [...root.querySelectorAll("button")].find(button => button.textContent === text).click();
  click("Export"); await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(calls, ["HistoryRead", "HistoryRead"]); assert.equal(JSON.parse(exports[0]).records.length, 1);
  click("Clear"); click("Clear"); await new Promise(resolve => setImmediate(resolve));
  assert.equal(calls.filter(method => method === "HistoryClear").length, 1); assert.equal(root.querySelectorAll("li").length, 0);
  ui.stop(); await ui.refresh(); assert.equal(calls.length, 3);
});
test("an uncertain clear is never replayed and retains the displayed records", async t => {
  const dom = new JSDOM('<section id="root"></section>'), root = dom.window.document.getElementById("root"); t.after(() => dom.window.close());
  let clears = 0; const ui = mountHistory(dom.window.document, root, async method => { if (method === "HistoryClear") { clears++; throw Error("secret"); } return value(); }, () => {});
  await ui.refresh(); [...root.querySelectorAll("button")].find(button => button.textContent === "Clear").click();
  await new Promise(resolve => setImmediate(resolve)); assert.equal(clears, 1); assert.equal(root.querySelectorAll("li").length, 1);
  assert.match(root.querySelector('[role="status"]').textContent, /not confirmed/); assert.doesNotMatch(root.textContent, /secret/); ui.stop();
});
test("changes and checks are separate, newest first, with local times and readable names", async t => {
  const dom = new JSDOM('<section id="root"></section>'), root = dom.window.document.getElementById("root"); t.after(() => dom.window.close());
  const now = new Date(), row = (sequence, operation, result, extra = {}) => ({ sequence, time: now.toISOString(), operation, duration_ms: 0, result, ...extra });
  const records = [row(1, "mode", "allow-sleep"), row(2, "probe", "inactive", { probe_id: "app" }), row(3, "hold", "released"), row(4, "wake", "target_reachable", { probe_id: "ABC", time: "2026-11-13T00:00:00Z" }), row(5, "probe", "unavailable", { probe_id: "gone", time: "no time" })];
  const ui = mountHistory(dom.window.document, root, async () => ({ schema_version: 1, records }), () => {}, id => id === "app" ? "Blender is running" : undefined);
  await ui.refresh(); const [changes, checks] = [...root.querySelectorAll("ul")].map(list => [...list.children].map(item => [...item.children].map(part => part.textContent)));
  const clock = now.toLocaleTimeString("en-GB"), old = new Date("2026-11-13T00:00:00Z");
  assert.deepEqual(changes, [[`${old.toLocaleDateString("en-CA")} ${old.toLocaleTimeString("en-GB")}`, "Wake of a computer: target reachable", "ID ABC"], [clock, "Keep awake: released"], [clock, "Mode: Allow sleep"]]);
  assert.deepEqual(checks, [["no time", "Check gone", "not available, 0 ms, ID gone"], [clock, "Blender is running", "not active, 0 ms, ID app"]]); ui.stop();
});
test("a check has its name only after the last settings change that is known", async t => {
  const dom = new JSDOM('<section id="root"></section>'), root = dom.window.document.getElementById("root"); t.after(() => dom.window.close()); let records = [], known = true;
  const row = (sequence, operation, result, probe_id) => ({ sequence, time: "x", operation, duration_ms: 1, result, probe_id }), ui = mountHistory(dom.window.document, root, async () => ({ schema_version: 1, records }), () => {}, () => known ? "Steam is running" : undefined);
  const names = async () => { await ui.refresh(); return [...root.querySelectorAll("ul")[1].querySelectorAll("span")].map(name => name.textContent); };
  records = [row(1, "probe", "active", "app"), row(2, "config", "ok"), row(3, "probe", "active", "app"), row(4, "config", "rejected"), row(5, "probe", "active", "app")];
  assert.deepEqual(await names(), ["Steam is running", "Steam is running", "Check app"]); known = false; assert.deepEqual(await names(), ["Check app", "Check app", "Check app"]); known = true;
  records = [row(1, "probe", "active", "app"), ...Array.from({ length: 499 }, (_, i) => row(i + 2, "mode", "auto")), row(900, "probe", "active", "app")]; assert.deepEqual(await names(), ["Steam is running", "Steam is running"]);
  records.splice(1, 0, row(1.5, "mode", "auto")); assert.deepEqual(await names(), ["Steam is running", "Check app"], "a dropped settings change was ignored"); ui.stop();
});
test("a refresh keeps the focus, refuses a second request and follows a request that is still running", async t => {
  const dom = new JSDOM('<section id="root"></section>', { pretendToBeVisual: true }), root = dom.window.document.getElementById("root"), answers = [], calls = []; t.after(() => dom.window.close());
  const ui = mountHistory(dom.window.document, root, method => { calls.push(method); return new Promise(resolve => answers.push(resolve)); }, () => {}), settle = () => new Promise(resolve => setImmediate(resolve)), buttons = [...root.querySelectorAll("button")], [refresh, exporting, clear] = buttons;
  exporting.focus(); void ui.refresh(); assert.equal(dom.window.document.activeElement, exporting); assert.ok(buttons.every(button => !button.disabled && button.getAttribute("aria-disabled") === "true"), "a browser takes the focus from a disabled control");
  clear.click(); refresh.click(); assert.deepEqual(calls, ["HistoryRead"]); void ui.refresh(); void ui.refresh(); assert.equal(calls.length, 1);
  const list = result => { const data = value(); data.records[0].result = result; return data; }; answers[0](list("active")); await settle(); assert.equal(calls.length, 2, "the newer refresh was lost"); answers[1](list("inactive")); await settle();
  assert.match(root.textContent, /not active, 4 ms/); assert.equal(calls.length, 2); assert.ok(buttons.every(button => button.getAttribute("aria-disabled") === "false")); void ui.refresh(); void ui.refresh(); ui.stop(); answers[2](value()); await settle(); assert.equal(calls.length, 3, "a closed page asked again");
});
test("the result of Clear or Export stays after an automatic refresh, and a page change shows the count", async t => {
  const dom = new JSDOM('<section id="root"></section>'), root = dom.window.document.getElementById("root"); t.after(() => dom.window.close()); let clear; const ui = mountHistory(dom.window.document, root, async method => { if (method === "HistoryClear") await new Promise((_, reject) => { clear = reject; }); return value(); }, () => {});
  const message = () => root.querySelector('[role="status"]').textContent, click = text => [...root.querySelectorAll("button")].find(button => button.textContent === text).click(), settle = () => new Promise(resolve => setImmediate(resolve)); await ui.refresh(); assert.equal(message(), "1 records.");
  click("Clear"); void ui.refresh(true); clear(Error("lost")); await settle(); await settle(); assert.match(message(), /Clear not confirmed/); await ui.refresh(true); assert.match(message(), /Clear not confirmed/); await ui.refresh(); assert.equal(message(), "1 records."); await ui.refresh(true); assert.equal(message(), "1 records.");
  click("Export"); await settle(); await ui.refresh(true); assert.equal(message(), "Sanitized history exported."); ui.stop();
});
test("an error of an automatic refresh goes away with the next one, and a cleared list makes no claim about its later length", async t => {
  const dom = new JSDOM('<section id="root"></section>'), root = dom.window.document.getElementById("root"); t.after(() => dom.window.close()); let fail = false; const ui = mountHistory(dom.window.document, root, async () => { if (fail) throw Error("down"); return value(); }, () => {});
  const message = () => root.querySelector('[role="status"]').textContent, click = text => [...root.querySelectorAll("button")].find(button => button.textContent === text).click(), settle = () => new Promise(resolve => setImmediate(resolve));
  click("Export"); await settle(); fail = true; await ui.refresh(true); assert.match(message(), /unavailable/); fail = false; await ui.refresh(true); assert.equal(message(), "1 records."); click("Clear"); await settle(); assert.equal(message(), "History cleared."); await ui.refresh(true); assert.equal(message(), "History cleared."); ui.stop();
});
