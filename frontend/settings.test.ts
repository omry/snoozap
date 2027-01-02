import { test } from "node:test";
import assert from "node:assert/strict";
import { JSDOM } from "jsdom";
import { renderSettings } from "./dist/settings.js";

test("monitoring and battery edits retain unrelated configuration and explain manual behavior", t => {
  const dom = new JSDOM('<section id="root"></section>'); t.after(() => dom.window.close());
  const doc = dom.window.document, root = doc.getElementById("root"), draft = { schema_version: 1, probes: {}, rules: [], settings: { monitoring: true, battery: { ac_only: false, floor_percent: 20, resume_percent: 25 } } };
  let changes = 0; const probes = draft.probes, rules = draft.rules; renderSettings(doc, root, draft, () => changes++);
  const controls = [...root.querySelectorAll("input")].slice(1); controls[0].checked = false; controls[1].checked = true; controls[2].value = "35"; controls[3].value = "45";
  controls.forEach(control => control.dispatchEvent(new dom.window.Event("input")));
  assert.deepEqual(draft.settings, { monitoring: false, battery: { ac_only: true, floor_percent: 35, resume_percent: 45 } });
  assert.equal(draft.probes, probes); assert.equal(draft.rules, rules); assert.equal(changes, 4);
  assert.match(root.textContent, /checks no rules\. Stay awake still works/);
  assert.match(root.textContent, /limits also apply to Stay awake\. They do not change the selected mode or its timer/);
  assert.equal(root.querySelector('[type="submit"]'), null);
});

function startupFixture(t, handler) {
  const dom = new JSDOM('<section id="root"></section>', { url: "http://wails.localhost", pretendToBeVisual: true });
  t.after(() => dom.window.close());
  const doc = dom.window.document, root = doc.getElementById("root"), calls = [];
  dom.window.wails = { Call: { ByName: async (method, action) => {
    assert.equal(method, "github.com/omry/snoozap/internal/desktop.StatusBridge.Startup");
    calls.push(action); return handler(action);
  } } };
  const draft = { schema_version: 1, probes: {}, rules: [], settings: { monitoring: true, battery: { ac_only: false, floor_percent: 20, resume_percent: 25 } } };
  const before = JSON.stringify(draft); let changes = 0;
  const draw = () => renderSettings(doc, root, draft, () => changes++);
  draw();
  return { doc, root, calls, draw, unchanged: () => { assert.equal(JSON.stringify(draft), before); assert.equal(changes, 0); },
    click: text => [...root.querySelectorAll("button")].find(button => button.textContent === text).click(),
    disabled: text => [...root.querySelectorAll("button")].find(button => button.textContent === text).disabled };
}
const tick = () => new Promise(resolve => setImmediate(resolve));

test("startup is opt-in and uses the loaded framework client with native observed state", async t => {
  let enabled = false;
  const f = startupFixture(t, action => { if (action !== "read") enabled = action === "enable"; return { enabled, registered: enabled }; });
  await tick(); assert.deepEqual(f.calls, ["read"]); assert.match(f.root.textContent, /Start at sign-in: Off/);
  assert.equal(f.disabled("Disable at sign-in"), true);
  f.click("Enable at sign-in"); f.click("Enable at sign-in");
  await tick(); assert.deepEqual(f.calls, ["read", "enable"]); assert.match(f.root.textContent, /Start at sign-in: On/);
  f.click("Disable at sign-in"); await tick();
  assert.deepEqual(f.calls, ["read", "enable", "disable"]); assert.match(f.root.textContent, /Start at sign-in: Off/); f.unchanged();
});

test("uncertain startup mutation is never replayed and requires an explicit state refresh", async t => {
  let enabled = false;
  const f = startupFixture(t, action => {
    if (action === "enable") { enabled = true; throw Error("private path or registry error"); }
    return { enabled, registered: enabled };
  });
  await tick(); f.click("Enable at sign-in"); await tick();
  assert.match(f.root.textContent, /change not confirmed/); assert.doesNotMatch(f.root.textContent, /private path/);
  assert.equal(f.disabled("Enable at sign-in"), true); assert.equal(f.disabled("Disable at sign-in"), true);
  f.click("Refresh startup"); await tick();
  assert.deepEqual(f.calls, ["read", "enable", "read"]); assert.match(f.root.textContent, /Start at sign-in: On/); f.unchanged();
});

test("malformed or contradictory startup replies never claim success", async t => {
  for (const reply of [null, {}, { enabled: "true" }, { enabled: false }, { enabled: true, registered: true, other_location: true }, { enabled: true, registered: true, other_location: "yes" }]) {
    const f = startupFixture(t, action => action === "read" ? { enabled: false, registered: false } : reply);
    await tick(); f.click("Enable at sign-in"); await tick();
    assert.match(f.root.textContent, /change not confirmed/); assert.doesNotMatch(f.root.textContent, /Start at sign-in: On/); f.unchanged();
  }
});

test("a late startup reply cannot overwrite a replacement Settings view", async t => {
  let finish;
  const f = startupFixture(t, () => new Promise(resolve => { finish = resolve; }));
  const oldSection = f.root.querySelector("section"), oldFinish = finish;
  f.draw(); finish({ enabled: false, registered: false }); await tick();
  oldFinish({ enabled: true, registered: true }); await tick();
  assert.equal(oldSection.isConnected, false); assert.match(f.root.textContent, /Start at sign-in: Off/); f.unchanged();
});

test("startup timeout leaves state unknown and a late reply cannot claim success", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let finish;
  const f = startupFixture(t, action => action === "read" ? { enabled: false, registered: false } : new Promise(resolve => { finish = resolve; }));
  await tick(); f.click("Enable at sign-in");
  t.mock.timers.tick(6001); await tick();
  assert.match(f.root.textContent, /change not confirmed/);
  finish({ enabled: true, registered: true }); await tick();
  assert.match(f.root.textContent, /change not confirmed/); assert.deepEqual(f.calls, ["read", "enable"]); f.unchanged();
});

test("missing framework client leaves startup unknown and never enables it", async t => {
  const dom = new JSDOM('<section id="root"></section>', { url: "http://wails.localhost" });
  t.after(() => dom.window.close());
  const doc = dom.window.document, root = doc.getElementById("root"), draft = { settings: { monitoring: true, battery: { ac_only: false, floor_percent: 20, resume_percent: 25 } } };
  renderSettings(doc, root, draft, () => assert.fail("startup changed draft")); await tick();
  assert.match(root.textContent, /Startup state unavailable/);
  assert.deepEqual([...root.querySelectorAll("button")].map(button => button.disabled), [true, true, false]);
});

test("startup from another portable location allows explicit update or removal without automatic mutation", async t => {
  for (const action of ["Enable at sign-in", "Disable at sign-in"]) {
    const f = startupFixture(t, command => command === "read" ? { enabled: true, registered: true, other_location: true } : { enabled: command === "enable", registered: command === "enable" });
    await tick();
    assert.deepEqual(f.calls, ["read"]); assert.match(f.root.textContent, /another SnooZap location/);
    assert.equal(f.disabled("Enable at sign-in"), false); assert.equal(f.disabled("Disable at sign-in"), false);
    f.click(action); await tick();
    assert.deepEqual(f.calls, ["read", action === "Enable at sign-in" ? "enable" : "disable"]);
    assert.match(f.root.textContent, action === "Enable at sign-in" ? /Start at sign-in: On/ : /Start at sign-in: Off/); f.unchanged();
  }
});

test("Windows Startup apps disable or unknown approval never renders On and preserves removal", async t => {
  for (const approval of ["disabled", "unknown"]) {
    const f = startupFixture(t, action => action === "read"
      ? { enabled: false, registered: true, approval }
      : { enabled: false, registered: false, approval });
    await tick();
    assert.doesNotMatch(f.root.textContent, /Start at sign-in: On/);
    assert.match(f.root.textContent, approval === "disabled" ? /turned off in Windows Startup apps/ : /approval is unrecognized/);
    assert.equal(f.disabled("Enable at sign-in"), true);
    assert.equal(f.disabled("Disable at sign-in"), false);
    f.click("Disable at sign-in"); await tick();
    assert.deepEqual(f.calls, ["read", "disable"]); assert.equal(f.disabled("Disable at sign-in"), true); f.unchanged();
  }
});

test("Enable registers a disabled approval for Windows to list without claiming On", async t => {
  const f = startupFixture(t, action => {
    if (action === "enable") return { enabled: false, registered: true, approval: "disabled" };
    if (action === "disable") return { enabled: false, registered: false, approval: "disabled" };
    return { enabled: false, registered: false };
  });
  await tick();
  f.click("Enable at sign-in"); await tick();
  assert.deepEqual(f.calls, ["read", "enable"]);
  assert.match(f.root.textContent, /turned off in Windows Startup apps/);
  assert.doesNotMatch(f.root.textContent, /Start at sign-in: On/);
  assert.equal(f.disabled("Enable at sign-in"), true);
  assert.equal(f.disabled("Disable at sign-in"), false);
  f.click("Disable at sign-in"); await tick();
  assert.deepEqual(f.calls, ["read", "enable", "disable"]);
  assert.doesNotMatch(f.root.textContent, /Start at sign-in: On/);
  assert.equal(f.disabled("Disable at sign-in"), true);
  f.unchanged();
});

test("ineligible copy can inspect and remove an old entry but cannot enable or suggest refresh", async t => {
  const f = startupFixture(t, action => action === "read"
    ? { enabled: true, registered: true, other_location: true, ineligible: true, approval: "absent" }
    : { enabled: false, registered: false, ineligible: true });
  await tick();
  assert.match(f.root.textContent, /another SnooZap location/);
  assert.match(f.root.textContent, /file name or location cannot be used/);
  assert.doesNotMatch(f.root.textContent, /Refresh startup to check again/);
  assert.equal(f.disabled("Enable at sign-in"), true);
  assert.equal(f.disabled("Disable at sign-in"), false);
  f.click("Disable at sign-in"); await tick();
  assert.deepEqual(f.calls, ["read", "disable"]);
  assert.match(f.root.textContent, /file name or location cannot be used/);
  assert.doesNotMatch(f.root.textContent, /Start at sign-in: On/);
  assert.equal(f.disabled("Disable at sign-in"), true); f.unchanged();
});

test("ineligible Enable after another-location read is unconfirmed until explicit refresh", async t => {
  let reads = 0;
  const f = startupFixture(t, action => {
    if (action === "enable") throw Error("current executable became ineligible");
    if (action === "read") {
      reads++;
      return reads === 1
        ? { enabled: true, registered: true, other_location: true, approval: "absent" }
        : { enabled: true, registered: true, other_location: true, ineligible: true, approval: "absent" };
    }
    return { enabled: false, registered: false, approval: "absent" };
  });
  await tick();
  assert.match(f.root.textContent, /another SnooZap location/);
  assert.equal(f.disabled("Enable at sign-in"), false);
  assert.equal(f.disabled("Disable at sign-in"), false);

  f.click("Enable at sign-in"); await tick();
  assert.deepEqual(f.calls, ["read", "enable"]);
  assert.match(f.root.textContent, /change not confirmed/);
  assert.doesNotMatch(f.root.textContent, /Start at sign-in: On/);
  assert.equal(f.disabled("Enable at sign-in"), true);
  assert.equal(f.disabled("Disable at sign-in"), true);
  assert.equal(f.disabled("Refresh startup"), false);

  f.click("Refresh startup"); await tick();
  assert.deepEqual(f.calls, ["read", "enable", "read"]);
  assert.match(f.root.textContent, /another SnooZap location/);
  assert.match(f.root.textContent, /file name or location cannot be used/);
  assert.doesNotMatch(f.root.textContent, /Start at sign-in: On/);
  assert.equal(f.disabled("Enable at sign-in"), true);
  assert.equal(f.disabled("Disable at sign-in"), false);
  f.unchanged();
});
test("the sign-in switch shows only the confirmed state, and an unusual state shows its text and actions", async t => {
  let state: any = { enabled: false, registered: false }, answer: (() => void) | undefined;
  const f = startupFixture(t, async action => { if (action !== "read") { await new Promise<void>(resolve => { answer = resolve; }); const on = action === "enable"; state = { enabled: on, registered: on }; } return state; });
  const box = f.root.querySelector("input"), message = f.root.querySelector('[role="status"]'), more = [...f.root.querySelectorAll("button")].find(button => button.textContent === "Refresh startup").parentElement;
  const shown = () => [box.checked, box.indeterminate, box.getAttribute("aria-disabled"), more.hidden, message.className];
  assert.deepEqual(shown(), [false, true, "true", true, "note"]); await tick(); assert.deepEqual(shown(), [false, false, "false", true, "spoken"]);
  box.focus(); box.click(); box.click(); await tick(); assert.deepEqual(shown(), [false, false, "true", true, "spoken"], "the switch shows a wish"); assert.equal(f.doc.activeElement, box);
  answer!(); await tick(); assert.deepEqual(shown(), [true, false, "false", true, "spoken"]);
  box.click(); await tick(); answer!(); await tick(); assert.deepEqual(f.calls, ["read", "enable", "disable"]); assert.equal(box.checked, false);
  state = { enabled: false, registered: true, approval: "disabled" }; f.click("Refresh startup"); await tick(); assert.deepEqual(shown(), [false, false, "true", false, "note"]);
  box.click(); await tick(); assert.equal(box.checked, false, "a refused click changed the switch"); assert.equal(f.calls.length, 4, "the switch ignored the choice in Windows"); f.unchanged();
});
