import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { JSDOM } from "jsdom";
import { mountSetup, readDraft, writeDraft } from "./dist/setup.js";
import { live, mount } from "./dist/status.js";

const html = readFileSync(new URL("./index.html", import.meta.url), "utf8");
const tick = () => new Promise(resolve => setImmediate(resolve));
function documentValue() {
  return { configuration: '{"schema_version":1,"probes":{"http":{"type":"http","enabled":true,"on_startup_unknown":"wait","on_error":"retain","grace_seconds":60,"interval_ms":5000,"timeout_ms":2000,"url":"http://localhost:8080/","pointer":"/count","operator":"equals","value":9007199254740993.125,"credential_headers":{"Authorization":"opaque-ref"}}},"rules":[{"id":"keep","enabled":true,"when":{"not":{"any":[{"probe":"http"}]}}}],"settings":{"monitoring":true,"battery":{"ac_only":false,"floor_percent":20,"resume_percent":25}}}', comparisons: { http: "9007199254740993.125" }, configuration_revision: "owner:1" };
}
function processDocument(distribution = "Ubuntu") {
  const document = documentValue(), configuration = JSON.parse(document.configuration);
  configuration.probes.application_1 = { type: "process", enabled: true, on_startup_unknown: "wait", on_error: "retain", grace_seconds: 60,
    interval_ms: 5000, timeout_ms: 2000, executable: "/opt/My App/renderer", wsl_distribution: distribution };
  configuration.rules.push({ id: "application_1", enabled: true, when: { probe: "application_1" } });
  document.configuration = JSON.stringify(configuration);
  return document;
}
function processSettings(f) {
  const box = [...f.doc.querySelectorAll("#rules-panel .row")].find(row => row.textContent.includes("ID: application_1"));
  assert.ok(box, "saved process settings");
  return box;
}
function restartLimitation(box) {
  const notice = [...box.querySelectorAll("p")].find(paragraph => paragraph.textContent.includes("running-state preflight"));
  assert.ok(notice, "WSL restart limitation");
  return notice;
}
function fixture(t, handler = async (name, args) => name === "SetupRead" ? documentValue() : name === "SetupApply" ? { State: { Snapshot: { configuration_revision: "owner:2" } } } : {}) {
  const dom = new JSDOM(html, { url: "http://wails.localhost/", pretendToBeVisual: true }), calls = [];
  const fetcher = async (url, init) => {
    const body = JSON.parse(init.body); calls.push({ url, init, name: body.args.methodName.split(".").at(-1), args: body.args.args });
    return new Response(JSON.stringify(await handler(calls.at(-1).name, body.args.args)));
  };
  const downloads = [];
  const ui = mountSetup(dom.window.document, fetcher, dom.window.location.origin, data => downloads.push(data));
  t.after(() => { ui.stop(); dom.window.close(); });
  return { dom, doc: dom.window.document, calls, ui, fetcher, downloads };
}
function input(f, text, value) {
  const label = [...f.doc.querySelectorAll("label")].find(label => label.firstChild?.textContent === text);
  assert.ok(label, text); const control = label.querySelector("input,select");
  if (control.type === "checkbox") control.checked = value; else control.value = value;
  control.dispatchEvent(new f.dom.window.Event(control.tagName === "SELECT" ? "change" : "input", { bubbles: true }));
  return control;
}
function click(f, text) {
  const button = [...f.doc.querySelectorAll("button")].find(button => button.textContent === text);
  assert.ok(button, text); button.click();
}
const t3SessionID = "abcdef0123456789abcdef0123456789";
const t3Ready = { session: t3SessionID, state: "ready", environment: "t3_verified", identity: "local-environment" };
for (const state of ["authorizing", "ready"]) {
  test(`T3 ${state} setup retains its controls until explicit cancellation`, async t => {
    const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : args[0].action === "cancel"
      ? { session: t3SessionID, state: "cancelled" } : { ...t3Ready, state });
    await tick(); input(f, "Rule ID", "retained_draft"); click(f, "Add T3");
    assert.ok(![...f.doc.querySelectorAll("button")].some(button => button.textContent === "Add application"));
    click(f, "Authorize T3"); await tick();
    assert.ok(![...f.doc.querySelectorAll("button")].some(button => button.textContent === "Add application"));
    assert.ok([...f.doc.querySelectorAll("button")].some(button => button.textContent === "Cancel T3 setup"));
    click(f, "Cancel T3 setup"); await tick(); await tick();
    assert.ok([...f.doc.querySelectorAll("input")].some(control => control.value === "retained_draft"));
    assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
    assert.deepEqual(f.calls.filter(call => call.name === "T3Setup").map(call => call.args[0].action), ["authorize", "cancel"]);
    click(f, "Add application"); click(f, "Cancel application selection"); click(f, "Add T3");
    assert.ok([...f.doc.querySelectorAll("button")].some(button => button.textContent === "Authorize T3"));
  });
}
for (const finish of ["cancel", "add"]) {
  test(`application selection excludes T3 setup until ${finish} and retains the draft revision`, async t => {
    const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : name === "SetupApply"
      ? { State: { Snapshot: { configuration_revision: "owner:2" } } }
      : args[0].action === "list" ? { items: ["C:\\Editor.exe"] } : { items: [], observation: { State: "active" } });
    await tick(); input(f, "Rule ID", "retained_draft"); click(f, "Add application");
    assert.ok(![...f.doc.querySelectorAll("button")].some(button => button.textContent === "Add T3"));
    if (finish === "cancel") click(f, "Cancel application selection");
    else {
      click(f, "Refresh applications"); await tick(); click(f, "Test application"); await tick();
      assert.ok(![...f.doc.querySelectorAll("button")].some(button => button.textContent === "Add T3"));
      click(f, "Add application rule");
    }
    assert.equal(f.calls.filter(call => call.name === "T3Setup" || call.name === "SetupApply").length, 0);
    assert.ok([...f.doc.querySelectorAll("input")].some(control => control.value === "retained_draft"));
    click(f, "Add T3"); click(f, "Cancel T3 setup"); await tick();
    f.doc.getElementById("save-configuration").click(); await tick(); await tick();
    const apply = f.calls.find(call => call.name === "SetupApply");
    assert.equal(apply.args[1], "owner:1");
    const cfg = JSON.parse(apply.args[0]);
    assert.equal(cfg.rules[0].id, "retained_draft");
    assert.equal(Boolean(cfg.probes.application_1), finish === "add");
  });
}
test("T3 authorization and observational Test add a verified enabled draft and save with the current revision", async t => {
  const f = fixture(t, async (name, args) => {
    if (name === "SetupRead") return documentValue();
    if (name === "SetupApply") return { State: { Snapshot: { configuration_revision: "owner:2" } } };
    return args[0].action === "cancel" ? { session: t3SessionID, state: "saved" } : args[0].action === "test" ? { ...t3Ready, observation: { State: "active" } } : t3Ready;
  });
  await tick(); click(f, "Add T3");
  input(f, "T3 WSL distribution (empty for Windows)", "Ubuntu");
  input(f, "After a T3 error", "release_after");
  click(f, "Authorize T3"); await tick(); click(f, "Add T3 rule");
  assert.match(f.doc.body.textContent, /Test T3 first/);
  click(f, "Test T3"); await tick();
  assert.match(f.doc.body.textContent, /Test changed no settings or sleep request/);
  click(f, "Add T3 rule");
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
  f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  const apply = f.calls.find(c => c.name === "SetupApply"), cfg = JSON.parse(apply.args[0]);
  assert.equal(apply.args[1], "owner:1"); assert.match(apply.args[0], /9007199254740993\.125/);
  assert.equal(cfg.probes.t3_1.local_environment, "t3_verified"); assert.equal(cfg.probes.t3_1.enabled, true);
  assert.equal(cfg.probes.t3_1.on_error, "release_after");
  assert.deepEqual(cfg.rules.at(-1), { id: "t3_1", enabled: true, when: { probe: "t3_1" } });
  assert.deepEqual(f.calls.filter(c => c.name === "T3Setup").map(c => c.args[0]), [
    { action: "authorize", endpoint: "http://127.0.0.1:3773/mcp", distribution: "Ubuntu" },
    { action: "test", session: t3SessionID }, { action: "cancel", session: t3SessionID }
  ]);
});
test("T3 unknown activity cannot enter the draft; cancellation requests cleanup without applying", async t => {
  const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : args[0].action === "cancel" ? { session: t3SessionID, state: "cancelled" } : args[0].action === "test" ? { ...t3Ready, observation: { State: "unknown" } } : t3Ready);
  await tick(); input(f, "Rule ID", "unsaved"); click(f, "Add T3"); click(f, "Authorize T3"); await tick();
  click(f, "Test T3"); await tick(); assert.match(f.doc.body.textContent, /Activity unknown/);
  click(f, "Add T3 rule"); assert.match(f.doc.body.textContent, /Test T3 first/);
  click(f, "Cancel T3 setup"); await tick();
  assert.ok([...f.doc.querySelectorAll("input")].some(control => control.value === "unsaved"));
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
  assert.equal(f.calls.filter(c => c.name === "T3Setup").at(-1).args[0].action, "cancel");
});
test("T3 late sign-in after cancellation is cleaned and never creates a rule", async t => {
  let finish;
  const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : args[0].action === "authorize" ? new Promise(resolve => { finish = resolve; }) : { session: t3SessionID, state: "cancelled" });
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); click(f, "Cancel T3 setup"); await tick();
  finish(t3Ready); await tick(); await tick();
  assert.equal(f.calls.filter(c => c.name === "T3Setup").at(-1).args[0].action, "cancel");
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
  assert.ok(!f.doc.body.textContent.includes("Verified local environment"));
});
test("T3 stale apply retains the draft, cleans temporary authorization and never retries a save", async t => {
  const f = fixture(t, async (name, args) => {
    if (name === "SetupRead") return documentValue();
    if (name === "SetupApply") throw Error("changed elsewhere");
    return args[0].action === "cancel" ? { session: t3SessionID, state: "cancelled" } : args[0].action === "test" ? { ...t3Ready, observation: { State: "inactive" } } : t3Ready;
  });
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick(); click(f, "Test T3"); await tick(); click(f, "Add T3 rule");
  f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  assert.match(f.doc.getElementById("setup-message").textContent, /draft is retained/);
  assert.ok(f.doc.body.textContent.includes("t3_1"));
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 1);
  assert.equal(f.calls.filter(c => c.name === "T3Setup").at(-1).args[0].action, "cancel");
  assert.equal(f.doc.getElementById("save-configuration").disabled, true);
  click(f, "Add T3"); assert.match(f.doc.getElementById("setup-message").textContent, /Discard changes/);
  f.doc.getElementById("configuration").dispatchEvent(new f.dom.window.Event("submit", { cancelable: true })); await tick();
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 1);
  click(f, "Discard changes"); await tick();
  assert.equal(f.doc.getElementById("configuration-fields").disabled, false);
});
for (const failure of ["read", "cleanup"]) {
  test(`T3 reload ${failure} failure blocks the retained draft until reload succeeds`, async t => {
    let failReload = false, authorizations = 0;
    const replacement = { ...t3Ready, session: "0123456789abcdef0123456789abcdef", environment: "t3_replacement" };
    const f = fixture(t, async (name, args) => {
      if (name === "SetupRead") {
        if (failReload && failure === "read") throw Error("offline");
        return documentValue();
      }
      if (name === "SetupApply") return { State: { Snapshot: { configuration_revision: "owner:2" } } };
      if (args[0].action === "cancel") return { session: args[0].session, state: failReload && failure === "cleanup" ? "cleanup-failed" : "cancelled" };
      if (args[0].action === "authorize") authorizations++;
      const ready = authorizations === 1 ? t3Ready : replacement;
      return args[0].action === "test" ? { ...ready, observation: { State: "inactive" } } : ready;
    });
    await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick();
    click(f, "Test T3"); await tick(); click(f, "Add T3 rule");
    failReload = true; click(f, "Discard changes"); await tick(); await tick();
    assert.match(f.doc.getElementById("setup-message").textContent, /Drafts are retained/);
    assert.ok(f.doc.body.textContent.includes("t3_1"));
    assert.equal(f.calls.filter(c => c.name === "T3Setup").at(-1).args[0].action, "cancel");
    assert.equal(f.doc.getElementById("save-configuration").disabled, true);
    f.doc.getElementById("configuration").dispatchEvent(new f.dom.window.Event("submit", { cancelable: true })); await tick();
    assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
    click(f, "Add T3"); assert.match(f.doc.getElementById("setup-message").textContent, /Discard changes/);
    assert.equal(authorizations, 1);
    assert.ok(![...f.doc.querySelectorAll("button")].some(b => b.textContent === "Authorize T3"));
    failReload = false; click(f, "Discard changes"); await tick(); await tick();
    assert.equal(f.doc.getElementById("configuration-fields").disabled, false);
    assert.ok(!f.doc.body.textContent.includes("t3_1"));
    click(f, "Add T3"); click(f, "Authorize T3"); await tick(); click(f, "Test T3"); await tick();
    click(f, "Add T3 rule"); f.doc.getElementById("save-configuration").click(); await tick(); await tick();
    const apply = f.calls.find(c => c.name === "SetupApply"), cfg = JSON.parse(apply.args[0]);
    assert.equal(authorizations, 2); assert.equal(apply.args[1], "owner:1");
    assert.deepEqual(Object.keys(cfg.probes).sort(), ["http", "t3_1"]);
    assert.equal(cfg.probes.t3_1.local_environment, "t3_replacement");
  });
}
test("T3 cancellation retains its session until the owner confirms a terminal cleanup result", async t => {
  let cancellations = 0;
  const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : args[0].action === "cancel" ? { session: t3SessionID, state: ++cancellations === 1 ? "authorizing" : "cancelled" } : t3Ready);
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick();
  click(f, "Cancel T3 setup"); await tick(); assert.match(f.doc.body.textContent, /Cleanup unavailable/); const shown = () => [f.doc.getElementById("save-controls").hidden, f.doc.getElementById("setup-message").textContent];
  assert.deepEqual(shown(), [false, "T3 cleanup is unconfirmed. Discard changes retries it."]); click(f, "Cancel T3 setup"); await tick(); assert.equal(cancellations, 2); assert.deepEqual(shown(), [true, ""]);
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
});
test("a confirmed T3 save stays confirmed when its later cleanup response is unavailable", async t => {
  const f = fixture(t, async (name, args) => {
    if (name === "SetupRead") return documentValue();
    if (name === "SetupApply") return { State: { Snapshot: { configuration_revision: "owner:2" } } };
    if (args[0].action === "cancel") throw Error("unavailable");
    return args[0].action === "test" ? { ...t3Ready, observation: { State: "active" } } : t3Ready;
  });
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick(); click(f, "Test T3"); await tick(); click(f, "Add T3 rule");
  f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  assert.match(f.doc.getElementById("setup-message").textContent, /^Configuration saved\. T3 cleanup is unconfirmed/);
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 1);
});
test("T3 refused sign-in and failed cleanup remain visible and cleanup is explicitly retryable", async t => {
  let cancellations = 0;
  const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : args[0].action === "cancel" ? { session: t3SessionID, state: ++cancellations === 1 ? "cleanup-failed" : "cancelled" } : { session: t3SessionID, state: "failed" });
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick(); assert.match(f.doc.body.textContent, /refused, failed or expired/);
  click(f, "Cancel T3 setup"); await tick(); assert.match(f.doc.body.textContent, /Cleanup unavailable/); const shown = () => [f.doc.getElementById("save-controls").hidden, f.doc.getElementById("setup-message").textContent];
  assert.deepEqual(shown(), [false, "T3 cleanup is unconfirmed. Discard changes retries it."]); click(f, "Cancel T3 setup"); await tick(); assert.equal(cancellations, 2); assert.deepEqual(shown(), [true, ""]);
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
});
test("application selection and Test add one enabled WSL draft rule without applying or rounding other probes", async t => {
  const f = fixture(t, async (name, args) => {
    if (name === "SetupRead") return documentValue();
    if (name === "SetupApply") return { State: { Snapshot: { configuration_revision: "owner:2" } } };
    const request = args[0];
    return request.action === "sources" ? { items: ["Ubuntu"] } : request.action === "list" ? { items: ["/opt/My App/renderer"] } : { items: [], observation: { State: "active" } };
  });
  await tick(); click(f, "Add application"); click(f, "Refresh WSL sources"); await tick();
  input(f, "Application source", "Ubuntu"); click(f, "Refresh applications"); await tick();
  click(f, "Add application rule");
  const selectionText = f.doc.querySelector(".add fieldset").textContent;
  assert.match(selectionText, /Test application first/);
  assert.match(selectionText, /WSL inspection requires a running local distribution/);
  assert.match(selectionText, /If it stops after preflight, inspection can restart it/);
  click(f, "Test application"); await tick();
  input(f, "After an error", "release_after");
  click(f, "Add application rule");
  const selectedSettings = processSettings(f), selectedNotice = restartLimitation(selectedSettings);
  assert.equal(selectedNotice.hidden, false);
  assert.match(selectedNotice.textContent, /inspection can restart it/);
  assert.match(selectedNotice.textContent, /never automatically terminates a distribution/);
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
  f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  const apply = f.calls.find(call => call.name === "SetupApply"), cfg = JSON.parse(apply.args[0]);
  assert.equal(apply.args[1], "owner:1"); assert.match(apply.args[0], /9007199254740993\.125/);
  assert.equal(cfg.probes.application_1.executable, "/opt/My App/renderer");
  assert.equal(cfg.probes.application_1.wsl_distribution, "Ubuntu");
  assert.equal(cfg.probes.application_1.on_error, "release_after"); assert.equal(cfg.probes.application_1.enabled, true);
  assert.deepEqual(cfg.rules.at(-1), { id: "application_1", enabled: true, when: { probe: "application_1" } });
  assert.deepEqual(f.calls.filter(call => call.name === "ApplicationSetup").map(call => call.args[0]), [
    { action: "sources" }, { action: "list", distribution: "Ubuntu" }, { action: "test", distribution: "Ubuntu", executable: "/opt/My App/renderer" }
  ]);
});
test("saved enabled WSL executable probes retain the restart limitation in settings", async t => {
  const f = fixture(t, async name => name === "SetupRead" ? processDocument() : {});
  await tick();
  const settings = processSettings(f), enabled = settings.querySelector('label input[type="checkbox"]');
  assert.ok(enabled?.checked);
  const executable = [...settings.querySelectorAll("label")].find(label => label.firstChild?.textContent === "Exact executable path");
  assert.equal(executable.querySelector("input")?.value, "/opt/My App/renderer");
  const notice = restartLimitation(settings);
  assert.equal(notice.hidden, false);
  assert.match(notice.textContent, /running-state preflight is best-effort/);
  assert.match(notice.textContent, /if the distribution stops after preflight, inspection can restart it/);
  assert.match(notice.textContent, /SnooZap never automatically terminates a distribution/);
});
test("editing a saved process source keeps the condition-worded WSL limitation visible", async t => {
  const f = fixture(t, async name => name === "SetupRead" ? processDocument("") : {});
  await tick();
  const settings = processSettings(f), notice = restartLimitation(settings);
  assert.equal(notice.hidden, false);
  assert.match(notice.textContent, /^For WSL probes,/);
  input(f, "WSL distribution (empty for Windows)", "Ubuntu");
  assert.equal(notice.hidden, false);
  input(f, "WSL distribution (empty for Windows)", "");
  assert.equal(notice.hidden, false);
});
test("cancel ignores a pending application inventory and retains the existing draft", async t => {
  let resolve;
  const f = fixture(t, async (name) => name === "SetupRead" ? documentValue() : new Promise(done => { resolve = done; }));
  await tick(); input(f, "Rule ID", "my_draft"); click(f, "Add application"); click(f, "Refresh applications");
  assert.equal(f.doc.getElementById("save-configuration").disabled, true);
  click(f, "Cancel application selection"); resolve({ items: ["C:\\Editor.exe"] }); await tick();
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
  assert.ok([...f.doc.querySelectorAll("input")].some(control => control.value === "my_draft"));
  assert.ok(!f.doc.body.textContent.includes("C:\\Editor.exe")); click(f, "Add application");
  assert.match(f.doc.querySelector(".add fieldset").textContent, /never automatically terminates/);
});
test("unknown application activity and unavailable WSL sources preserve the draft and allow native inventory", async t => {
  const f = fixture(t, async (name, args) => {
    if (name === "SetupRead") return documentValue();
    if (args[0].action === "sources") throw Error("private WSL failure");
    return args[0].action === "list" ? { items: ["C:\\Editor.exe"] } : { items: [], observation: { State: "unknown", ErrorCode: "private" } };
  });
  await tick(); click(f, "Add application"); click(f, "Refresh WSL sources"); await tick();
  assert.match(f.doc.querySelector(".add fieldset").textContent, /Windows selection remains available/);
  click(f, "Refresh applications"); await tick(); click(f, "Test application"); await tick(); click(f, "Add application rule");
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
  assert.ok(!f.doc.body.textContent.includes("private"));
  assert.ok(!f.doc.body.textContent.includes("Rule: application_1"));
});
test("a full configuration keeps its existing draft when adding an application", async t => {
  const document = documentValue(), cfg = JSON.parse(document.configuration);
  cfg.rules = Array.from({ length: 256 }, (_, i) => ({ id: `rule_${i}`, enabled: false, when: { probe: "http" } }));
  document.configuration = JSON.stringify(cfg);
  const f = fixture(t, async (name, args) => name === "SetupRead" ? document : args[0].action === "list" ? { items: ["C:\\Editor.exe"] } : { items: [], observation: { State: "inactive" } });
  await tick(); click(f, "Add application"); click(f, "Refresh applications"); await tick(); click(f, "Test application"); await tick(); click(f, "Add application rule");
  assert.match(f.doc.querySelector(".add fieldset").textContent, /maximum number/);
  assert.equal(f.doc.querySelectorAll("#rules-panel legend").length > 256, true);
  assert.ok(!f.doc.body.textContent.includes("Rule: application_1"));
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
});
test("raw comparison decimals and every unrelated config field round-trip exactly", () => {
  const initial = documentValue(), draft = readDraft(initial);
  assert.equal(draft.probes.http.value, "9007199254740993.125");
  const original = draft.rules; draft.settings.monitoring = false;
  const data = writeDraft(draft);
  assert.match(data, /"value":9007199254740993\.125/);
  const parsed = JSON.parse(data); assert.equal(parsed.settings.monitoring, false);
  assert.deepEqual(parsed.rules, original); assert.deepEqual(parsed.probes.http.credential_headers, { Authorization: "opaque-ref" });
  for (const raw of ["1e999", "-0", "null", '"😀"', '"\\ufffd"', "true", "123456789012345678901234567890"]) {
    draft.probes.http.value = raw; assert.ok(writeDraft(draft).includes(`"value":${raw}`));
  }
  for (const raw of ["[]", "{}", "true,false", '"unterminated']) { draft.probes.http.value = raw; assert.throws(() => writeDraft(draft)); }
  assert.throws(() => readDraft({ ...initial, comparisons: {} }), /Missing exact/);
  draft.probes.http.value = "true"; draft.probes.http.url = "x".repeat(1048576); assert.throws(() => writeDraft(draft), /1 MiB/);
});
test("configuration uses exact-origin bounded fixed calls and one explicit full candidate apply", async t => {
  const f = fixture(t); await tick();
  assert.equal(f.calls.length, 1); assert.equal(f.calls[0].name, "SetupRead");
  assert.equal(f.calls[0].url, "/wails/runtime"); assert.equal(f.calls[0].init.method, "POST");
  assert.equal(f.calls[0].init.credentials, "omit"); assert.equal(f.calls[0].init.redirect, "error");
  input(f, "Rule ID", "edited");
  const form = f.doc.getElementById("configuration");
  form.dispatchEvent(new f.dom.window.Event("submit", { cancelable: true }));
  form.dispatchEvent(new f.dom.window.Event("submit", { cancelable: true }));
  await tick(); await tick();
  const mutations = f.calls.filter(call => call.name === "SetupApply"); assert.equal(mutations.length, 1);
  assert.equal(JSON.parse(mutations[0].args[0]).rules[0].id, "edited");
  assert.match(mutations[0].args[0], /9007199254740993\.125/);
  assert.match(f.doc.getElementById("setup-message").textContent, /Configuration saved/);
});
test("a successful save advances the draft revision for the next edit", async t => {
  let revision = 1;
  const f = fixture(t, async (name) => name === "SetupRead" ? documentValue() : name === "SetupApply" ? { State: { Snapshot: { configuration_revision: `owner:${++revision}` } } } : {});
  await tick();
  input(f, "Rule ID", "first"); f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  input(f, "Rule ID", "second"); f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  const mutations = f.calls.filter(call => call.name === "SetupApply");
  assert.equal(mutations.length, 2);
  assert.equal(mutations[0].args[1], "owner:1");
  assert.equal(mutations[1].args[1], "owner:2");
  assert.match(f.doc.getElementById("setup-message").textContent, /Configuration saved/);
});
test("invalid scalar prevents dispatch and failed or uncertain saves retain all drafts without replay", async t => {
  const f = fixture(t, async name => { if (name === "SetupRead") return documentValue(); throw Error("private backend error"); });
  await tick(); input(f, "Expected JSON scalar (for example true, 42 or \"ready\")", "[]");
  f.doc.getElementById("save-configuration").click(); await tick();
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
  input(f, "Expected JSON scalar (for example true, 42 or \"ready\")", "42"); input(f, "Rule ID", "my-draft");
  f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 1);
  assert.equal(f.doc.querySelector('label input[type="text"]').value, "my-draft");
  assert.match(f.doc.getElementById("setup-message").textContent, /Save not confirmed/);
  assert.doesNotMatch(f.doc.body.textContent, /private backend/);
  await tick(); assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 1);
});
test("status polling and history activity preserve configuration DOM, selection and focus", async t => {
  const f = fixture(t, async name => name === "SetupRead" ? documentValue() : name === "Read" ? {
    State: { Connected: true, Pending: false, Snapshot: { sequence: 1, mode: "awake", activity: "active" } },
    Presentation: { Title: "Keeping awake", Reason: "Manual timer", Selected: "1h", Request: "Accepted", Icon: "accepted", Limitations: [] },
  } : { schema_version: 1, records: [] });
  const status = mount(f.doc, f.fetcher, f.dom.window.location.origin); t.after(() => status.stop());
  await tick(); const control = input(f, "Rule ID", "draft-typing"); control.focus(); control.setSelectionRange(2, 5);
  for (let i = 0; i < 4; i++) await status.refresh();
  assert.equal(f.doc.activeElement, control); assert.equal(control.value, "draft-typing");
  assert.deepEqual([control.selectionStart, control.selectionEnd], [2, 5]);
  f.doc.querySelector('[data-view="history"]').click(); await tick();
  f.doc.querySelector('[data-view="rules"]').click();
  assert.equal(f.doc.querySelector('label input[type="text"]'), control);
  assert.equal(control.value, "draft-typing");
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
});
test("explicit reload replaces drafts; a failed reload retains them", async t => {
  let fail = false; const f = fixture(t, async () => { if (fail) throw Error("offline"); return documentValue(); });
  await tick(); input(f, "Rule ID", "draft"); fail = true; await f.ui.load();
  assert.equal(f.doc.querySelector('label input[type="text"]').value, "draft");
  fail = false; await f.ui.load(); assert.equal(f.doc.querySelector('label input[type="text"]').value, "keep");
});
test("maintenance never starts for another origin and stop aborts pending requests", async t => {
  for (const origin of ["null", "file://", "http://localhost", "https://wails.localhost", "http://wails.localhost:80", "https://example.com"]) {
    assert.throws(() => mountSetup({} as Document, () => { throw Error("must not fetch"); }, origin), /Untrusted/);
  }
  let signal; const f = fixture(t, async () => documentValue()); await tick();
  const dom = new JSDOM(html, { url: "http://wails.localhost" });
  const ui = mountSetup(dom.window.document, async (_, init) => { signal = init.signal; throw Error("offline"); }, "http://wails.localhost");
  ui.stop(); assert.equal(signal.aborted, true); dom.window.close();
});
test("the default export creates one local JSON download despite the document navigation guard", async t => {
  const dom = new JSDOM(html, { url: "http://wails.localhost/" }), doc = dom.window.document;
  const blobs = [], revoked = [], timers = []; let download;
  dom.window.URL.createObjectURL = blob => { blobs.push(blob); return "blob:http://wails.localhost/export"; };
  dom.window.URL.revokeObjectURL = url => revoked.push(url);
  dom.window.setTimeout = callback => { timers.push(callback); return 1; };
  doc.addEventListener("click", event => { if (event.target.closest("a")) event.preventDefault(); });
  dom.window.HTMLAnchorElement.prototype.click = function () {
    const event = new dom.window.MouseEvent("click", { bubbles: true, cancelable: true }); this.dispatchEvent(event);
    download = { name: this.download, href: this.href, blocked: event.defaultPrevented };
  };
  const ui = mountSetup(doc, async (_, init) => new Response(JSON.stringify(JSON.parse(init.body).args.methodName.endsWith("SetupRead") ? documentValue() : { schema_version: 1, records: [] })), "http://wails.localhost");
  t.after(() => { ui.stop(); dom.window.close(); }); await tick();
  doc.querySelector('[data-view="history"]').click(); await tick();
  [...doc.querySelectorAll("#history-panel button")].find(button => button.textContent === "Export").click(); await tick();
  assert.deepEqual(download, { name: "snoozap-history.json", href: "blob:http://wails.localhost/export", blocked: false });
  assert.equal(blobs.length, 1); assert.equal(blobs[0].type, "application/json"); assert.equal(doc.querySelector("a"), null);
  timers.forEach(callback => callback()); assert.deepEqual(revoked, ["blob:http://wails.localhost/export"]);
});
test("the Computers tab asks only while it is the shown view and ends with the window", async t => {
  const f = fixture(t, async name => name === "SetupRead" ? documentValue() : name === "Computers" ? { network: "Home", enabled: true, computers: [] } : {}); await f.ui.load(); await tick();
  const asked = () => f.calls.filter(call => call.name === "Computers"), open = view => f.doc.querySelector(`[data-view="${view}"]`).click();
  assert.equal(asked().length, 0); open("computers"); await tick(); await tick();
  assert.deepEqual(asked().map(call => call.args), [[{ action: "list" }]]); assert.match(f.doc.getElementById("computers-panel").textContent, /No computers remembered/); assert.equal(f.doc.getElementById("computers-panel").hidden, false);
  open("settings"); await tick(); assert.equal(f.doc.getElementById("computers-panel").hidden, true); open("computers"); await tick(); await tick(); assert.equal(asked().length, 2);
  f.ui.stop(); f.doc.dispatchEvent(new f.dom.window.Event("visibilitychange")); await tick(); assert.equal(asked().length, 2);
});
test("Save and Discard appear only when there is something to save or repair, and only with the editors", async t => {
  let fail = false; const f = fixture(t, async name => { if (fail) throw Error("down"); return name === "SetupRead" ? documentValue() : name === "SetupApply" ? { State: { Snapshot: { configuration_revision: "owner:2" } } } : { records: [], schema_version: 1 }; });
  await tick(); const controls = f.doc.getElementById("save-controls"), form = f.doc.getElementById("configuration"), message = f.doc.getElementById("setup-message"), view = name => f.doc.querySelector(`[data-view="${name}"]`).click();
  assert.deepEqual([controls.hidden, message.textContent, form.hidden], [true, "", true]);
  assert.equal(f.doc.getElementById("status-panel").hidden, false); for (const [name, hidden] of [["rules", false], ["history", true], ["settings", false], ["computers", true], ["rules", false]] as const) { view(name); assert.equal(form.hidden, hidden, name); assert.deepEqual([...f.doc.querySelectorAll("[data-panel]")].filter(panel => !panel.hidden).map(panel => panel.dataset.panel), [name]); }
  input(f, "Rule ID", "renamed"); assert.equal(controls.hidden, false); click(f, "Save"); await tick(); await tick(); assert.equal(controls.hidden, true); assert.match(message.textContent, /Configuration saved/);
  input(f, "Rule ID", "again"); click(f, "Discard changes"); await tick(); assert.deepEqual([controls.hidden, message.textContent], [true, "Saved configuration loaded."]);
  fail = true; await f.ui.load(); assert.equal(controls.hidden, false, "no way to load again"); fail = false; click(f, "Discard changes"); await tick(); assert.equal(controls.hidden, true);
});
test("the list shows the results of the status poll for the saved rules, and the saved names follow a save", async t => {
  const f = fixture(t); await tick(); const row = () => f.doc.querySelector("#rules-panel .row"), result = id => { live.revision = id === "renamed" ? "owner:2" : documentValue().configuration_revision; live.rules = [{ id, state: "active", retained: false, startup: false }]; live.changed(); };
  assert.equal(live.name("keep", documentValue().configuration_revision), "Not: localhost:8080 /count is 9007199254740993.125"); result("keep"); assert.match(row().className, /live/);
  input(f, "Rule ID", "renamed"); result("renamed"); assert.doesNotMatch(row().className, /live/, "an unsaved name was matched"); result("keep"); assert.match(row().className, /live/);
  click(f, "Save"); await tick(); await tick(); assert.deepEqual([live.name("renamed", "owner:2"), live.name("keep", "owner:2"), live.name("renamed", documentValue().configuration_revision)].map(Boolean), [true, false, false]); result("renamed"); assert.match(row().className, /live/);
  f.ui.stop(); result("other"); assert.match(row().className, /live/, "a closed page still listens"); live.rules = []; live.revision = "";
});
test("a configuration that another program changed is loaded once, but never over the user's work", async t => {
  const f = fixture(t); await tick(); const reads = () => f.calls.filter(call => call.name === "SetupRead").length, poll = async revision => { live.revision = revision; live.changed(); await tick(); };
  t.after(() => { live.revision = ""; }); const loaded = documentValue().configuration_revision;
  await poll(loaded); await poll(""); assert.equal(reads(), 1); await poll("owner:7"); await poll("owner:7"); await poll(""); assert.equal(reads(), 2);
  f.doc.querySelector(".add").open = true; click(f, "Add application"); await poll("owner:8"); assert.equal(reads(), 2, "an open setup was closed"); assert.match(f.doc.getElementById("setup-message").textContent, /^Another program changed the configuration\. Discard changes loads it\.$/); assert.equal(f.doc.getElementById("save-controls").hidden, false); click(f, "Cancel application selection");
  input(f, "Rule ID", "mine"); await poll("owner:8"); assert.equal(reads(), 2, "the draft was replaced"); click(f, "Discard changes"); await tick(); await poll("owner:9"); assert.equal(reads(), 4);
  live.rules = [{ id: "keep", state: "active", retained: false, startup: false }]; const marked = () => f.doc.querySelector("#rules-panel .row").className; await poll(loaded); assert.match(marked(), /live/); await poll("owner:9"); assert.doesNotMatch(marked(), /live/, "a result of another configuration is shown");
  await poll(loaded); input(f, "Rule enabled", true); click(f, "Save"); await tick(); await tick(); await poll(loaded); assert.match(marked(), /live/, "the result left for a moment after a save"); await poll("owner:2"); assert.match(marked(), /live/); live.rules = [];
  await poll(""); assert.equal(reads(), 4, "a lost owner loaded the configuration");
  f.ui.stop(); await poll("owner:10"); assert.equal(reads(), 4);
});
test("an outside change keeps the open rows, the focus and a setup that is only folded", async t => {
  const f = fixture(t); await tick(); f.doc.querySelector('[data-view="rules"]').click(); const poll = async revision => { live.revision = revision; live.changed(); await tick(); }, reads = () => f.calls.filter(call => call.name === "SetupRead").length; t.after(() => { live.revision = ""; });
  const row = () => f.doc.querySelector("#rules-panel .row"), open = () => [...row().querySelectorAll("details")].map(details => details.open), field = () => row().querySelector("input");
  for (const details of [...row().querySelectorAll("details")].slice(0, 2)) { details.open = true; details.dispatchEvent(new f.dom.window.Event("toggle")); } field().focus(); const before = row(), folds = open();
  await poll("other:1"); assert.equal(reads(), 2); assert.notEqual(row(), before); assert.deepEqual(open(), folds); assert.equal(f.doc.activeElement, field()); assert.match(f.doc.getElementById("setup-message").textContent, /Another program changed/);
  f.doc.querySelector('[data-view="settings"]').click(); const limit = () => [...f.doc.querySelectorAll('#settings-panel input[type="number"]')][1]; limit().focus(); const old = limit(); await poll("other:2"); assert.equal(reads(), 3); assert.notEqual(limit(), old); assert.equal(f.doc.activeElement, limit());
  click(f, "Add application"); f.doc.querySelector(".add").open = false; await poll("other:3"); assert.equal(reads(), 3, "a folded setup was lost");
});
test("after a save, an old poll counts only for rules that the save did not change, and History keeps the saved names", async t => {
  const loaded = documentValue().configuration_revision, f = fixture(t, async name => name === "SetupRead" ? processDocument() : name === "SetupApply" ? { State: { Snapshot: { configuration_revision: "owner:2" } } } : { schema_version: 1, records: [{ sequence: 1, time: "x", probe_id: "application_1", operation: "probe", duration_ms: 1, result: "active" }] });
  await tick(); t.after(() => { live.revision = ""; live.rules = []; }); f.doc.querySelector('[data-view="rules"]').click();
  const poll = revision => { live.revision = revision; live.rules = ["keep", "application_1"].map(id => ({ id, state: "active", retained: false, startup: false })); live.changed(); }, state = name => [...f.doc.querySelectorAll("#rules-panel .row")].find(row => row.querySelector(".text").textContent.includes(name)).querySelector("em").textContent;
  poll(loaded); assert.equal(state("Renderer"), "Active"); input(f, "Exact executable path", "/opt/other"); assert.equal(state("Other"), "Not saved");
  f.doc.querySelector('[data-view="history"]').click(); await tick(); assert.match(f.doc.getElementById("history-panel").textContent, /Renderer is running in WSL Ubuntuactive, 1 ms, ID application_1/); assert.deepEqual([f.doc.getElementById("save-controls").hidden, f.doc.getElementById("configuration").hidden], [false, false], "unsaved changes are not visible on another page"); assert.equal(f.doc.getElementById("configuration-fields").hidden, true);
  click(f, "Save"); await tick(); await tick(); poll(loaded); assert.notEqual(state("Other"), "Active", "a result of the former check"); assert.equal(state("localhost"), "Active"); assert.equal(live.name("application_1", loaded), undefined); assert.ok(live.name("keep", loaded));
  const history = async revision => { live.revision = revision; f.doc.querySelector('[data-view="history"]').click(); await tick(); return f.doc.getElementById("history-panel").textContent; };
  assert.match(await history("owner:2"), /Other is running/); assert.match(await history(loaded), /Other is running/); input(f, "Exact executable path", "/opt/third"); assert.match(await history("unknown:9"), /Check application_1active/, "a name of another configuration"); f.doc.querySelector('[data-view="rules"]').click(); input(f, "Exact executable path", "/opt/other");
  poll("owner:2"); assert.equal(state("Other"), "Active"); assert.equal(f.calls.filter(call => call.name === "SetupRead").length, 1);
});
test("the result of a save on another page stays visible until the page changes, and the focus on Add rule survives a load", async t => {
  const f = fixture(t); await tick(); const view = name => f.doc.querySelector(`[data-view="${name}"]`).click(), form = f.doc.getElementById("configuration"), message = f.doc.getElementById("setup-message"); t.after(() => { live.revision = ""; });
  view("rules"); input(f, "Rule ID", "renamed"); view("history"); click(f, "Save"); await tick(); await tick();
  assert.deepEqual([form.hidden, f.doc.getElementById("save-controls").hidden, f.doc.getElementById("configuration-fields").hidden], [false, true, true]); assert.match(message.textContent, /Configuration saved/);
  live.revision = "other:1"; live.changed(); await tick(); assert.equal(message.textContent, "", "a load on another page is announced there"); assert.equal(form.hidden, true);
  view("rules"); const summary = () => f.doc.querySelector(".add > summary"), old = summary(); old.focus(); live.revision = "other:2"; live.changed(); await tick(); assert.notEqual(summary(), old); assert.equal(f.doc.activeElement, summary()); assert.match(message.textContent, /Another program/);
  view("status"); assert.deepEqual([message.textContent, form.hidden], ["", true]);
});
test("a load after an outside change shows the results of the new configuration at once", async t => {
  let revision = documentValue().configuration_revision; const f = fixture(t, async () => ({ ...documentValue(), configuration_revision: revision })); await tick(); t.after(() => { live.revision = ""; live.rules = []; });
  revision = live.revision = "other:1"; live.rules = [{ id: "keep", state: "active", retained: false, startup: false }]; live.changed(); await tick(); assert.equal(f.doc.querySelector("#rules-panel .row em").textContent, "Active");
});
test("a late T3 sign-in with a failed cleanup shows Discard, which retries the cleanup", async t => {
  let answer, cleaned = false; const f = fixture(t, async (name, args) => { if (name !== "T3Setup") return documentValue(); if (args[0].action === "authorize") return new Promise(resolve => { answer = resolve; }); return { session: t3SessionID, state: cleaned ? "cancelled" : "cleanup-failed" }; });
  await tick(); t.after(() => { live.revision = ""; }); const controls = f.doc.getElementById("save-controls"), message = f.doc.getElementById("setup-message"), cancels = () => f.calls.filter(call => call.name === "T3Setup" && call.args[0].action === "cancel").length;
  click(f, "Add T3"); click(f, "Authorize T3"); await tick(); click(f, "Cancel T3 setup"); await tick(); assert.equal(controls.hidden, true);
  answer(t3Ready); await tick(); await tick(); assert.equal(cancels(), 1); assert.equal(controls.hidden, false, "no way to retry the cleanup"); assert.equal(f.doc.getElementById("reload-configuration").disabled, false); assert.match(message.textContent, /cleanup is unconfirmed/);
  click(f, "Discard changes"); await tick(); await tick(); assert.equal(cancels(), 2); assert.equal(controls.hidden, false); cleaned = true; click(f, "Discard changes"); await tick(); await tick(); assert.equal(cancels(), 3); assert.equal(controls.hidden, true);
  const reads = f.calls.filter(call => call.name === "SetupRead").length; live.revision = "other:1"; live.changed(); await tick(); assert.equal(f.calls.filter(call => call.name === "SetupRead").length, reads + 1, "outside changes stay blocked"); click(f, "Add T3"); assert.ok(f.doc.querySelector(".add fieldset"));
});
test("History that was read before the window knew a new configuration gets its names after the load", async t => {
  const document = path => { const value = processDocument(), configuration = JSON.parse(value.configuration); configuration.probes.application_1.executable = path; return { ...value, configuration: JSON.stringify(configuration) }; };
  let current = { ...document("steam"), configuration_revision: "a:1" }; const f = fixture(t, async name => name === "SetupRead" ? current : { schema_version: 1, records: [{ sequence: 1, time: "x", operation: "config", duration_ms: 0, result: "ok" }, { sequence: 2, time: "x", probe_id: "application_1", operation: "probe", duration_ms: 1, result: "active" }] });
  await tick(); t.after(() => { live.revision = ""; }); live.revision = "a:1"; live.changed(); const text = () => f.doc.getElementById("history-panel").textContent; current = { ...document("blender"), configuration_revision: "a:2" };
  f.doc.querySelector('[data-view="history"]').click(); await tick(); assert.match(text(), /Steam is running/); live.revision = "a:2"; live.changed(); await tick(); await tick(); await tick(); assert.match(text(), /Blender is running/); assert.doesNotMatch(text(), /Steam/);
  f.doc.querySelector('[data-view="status"]').click(); const reads = f.calls.filter(call => call.name === "HistoryRead").length; current = { ...current, configuration_revision: "a:3" }; live.revision = "a:3"; live.changed(); await tick(); await tick(); assert.equal(f.calls.filter(call => call.name === "HistoryRead").length, reads, "a hidden History was read");
});
test("a T3 request that reports a failed cleanup shows Discard on every page, and a later cleanup keeps the unsaved text", async t => {
  let state = "cleanup-failed"; const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : { session: t3SessionID, state: args[0].action === "cancel" ? "cancelled" : state }); await tick();
  click(f, "Add T3"); click(f, "Authorize T3"); await tick(); await tick(); f.doc.querySelector('[data-view="status"]').click(); const form = f.doc.getElementById("configuration"), message = f.doc.getElementById("setup-message");
  assert.deepEqual([form.hidden, f.doc.getElementById("save-controls").hidden], [false, false]); assert.match(message.textContent, /cleanup is unconfirmed/); f.doc.querySelector('[data-view="rules"]').click(); input(f, "Rule ID", "mine"); click(f, "Cancel T3 setup"); await tick(); assert.equal(message.textContent, "Unsaved changes."); assert.equal(f.doc.getElementById("save-controls").hidden, false);
});
test("a new owner is not reported as a change by another program", async t => {
  let revision = "a:1"; const f = fixture(t, async () => ({ ...documentValue(), configuration_revision: revision })); await tick(); t.after(() => { live.revision = ""; }); f.doc.querySelector('[data-view="rules"]').click(); const message = f.doc.getElementById("setup-message");
  const change = async next => { revision = live.revision = next; live.changed(); await tick(); return message.textContent; }; assert.equal(await change("a:2"), "Another program changed the configuration. It was loaded again."); assert.equal(await change("b:1"), "The configuration was loaded again.");
});
test("with unsaved changes, History drops a former name when the revision changes", async t => {
  const f = fixture(t, async name => name === "SetupRead" ? { ...processDocument(), configuration_revision: "a:1" } : { schema_version: 1, records: [{ sequence: 1, time: "x", operation: "config", duration_ms: 0, result: "ok" }, { sequence: 2, time: "x", probe_id: "application_1", operation: "probe", duration_ms: 1, result: "active" }] });
  await tick(); t.after(() => { live.revision = ""; }); live.revision = "a:1"; live.changed(); input(f, "Rule ID", "mine"); f.doc.querySelector('[data-view="history"]').click(); await tick(); const text = () => f.doc.getElementById("history-panel").textContent, reads = () => f.calls.filter(call => call.name === "HistoryRead").length; assert.match(text(), /Renderer is running/);
  live.revision = "a:2"; live.changed(); await tick(); assert.match(text(), /Check application_1/); assert.doesNotMatch(text(), /Renderer/); const before = reads(); live.changed(); live.changed(); await tick(); assert.equal(reads(), before, "every poll reads History"); assert.equal(f.calls.filter(call => call.name === "SetupRead").length, 1);
});
test("the sign-in state is read again when Settings or the window is opened", async t => {
  const f = fixture(t); let enabled = true; const reads = []; f.dom.window.wails = { Call: { ByName: async (_, action) => { reads.push(action); return { enabled, registered: true, ...enabled ? {} : { approval: "disabled" } }; } } };
  await tick(); await tick(); const view = name => f.doc.querySelector(`[data-view="${name}"]`).click(), box = () => f.doc.querySelector('#settings-panel input[type="checkbox"]'); assert.equal(box().checked, true); const first = reads.length;
  enabled = false; view("status"); await tick(); assert.equal(reads.length, first); view("settings"); await tick(); assert.equal(box().checked, false, "an old state is shown"); assert.equal(reads.length, first + 1); assert.match(f.doc.getElementById("settings-panel").textContent, /turned off in Windows Startup apps/);
  enabled = true; let hidden = true; Object.defineProperty(f.doc, "hidden", { configurable: true, get: () => hidden }); const change = () => f.doc.dispatchEvent(new f.dom.window.Event("visibilitychange")); change(); await tick(); assert.equal(reads.length, first + 1); hidden = false; change(); await tick(); assert.equal(box().checked, true);
  view("rules"); change(); await tick(); assert.equal(reads.length, first + 2); assert.ok(reads.every(action => action === "read")); view("settings"); await tick(); const last = reads.length; f.ui.stop(); change(); await tick(); assert.equal(reads.length, last);
});
test("an outside load that fails keeps the focus and the names truthful, and a lost owner reads no History", async t => {
  let fail = false; const f = fixture(t, async name => { if (name !== "SetupRead") return { schema_version: 1, records: [{ sequence: 1, time: "x", probe_id: "application_1", operation: "probe", duration_ms: 1, result: "active" }] }; if (fail) throw Error("down"); return { ...processDocument(), configuration_revision: "a:1" }; });
  await tick(); t.after(() => { live.revision = ""; }); live.revision = "a:1"; live.changed(); f.doc.querySelector('[data-view="rules"]').click(); const field = f.doc.querySelector("#rules-panel input"); field.focus(); fail = true; const fields = f.doc.getElementById("configuration-fields"); live.revision = "a:2"; live.changed(); fields.disabled = false; field.blur(); fields.disabled = true; assert.equal(f.doc.activeElement, f.doc.body, "a browser takes the focus from a disabled control"); await tick();
  assert.equal(f.doc.activeElement, field); assert.match(f.doc.getElementById("setup-message").textContent, /Configuration unavailable/); const reads = () => f.calls.filter(call => call.name === "HistoryRead").length;
  f.doc.querySelector('[data-view="history"]').click(); await tick(); const before = reads(); live.revision = ""; live.changed(); await tick(); assert.equal(reads(), before); live.revision = "a:2"; live.changed(); await tick(); assert.equal(reads(), before, "the same revision is read again");
  fail = false; click(f, "Discard changes"); await tick(); await tick(); live.revision = "a:1"; live.changed(); f.doc.querySelector('[data-view="status"]').click(); f.doc.querySelector('[data-view="history"]').click(); await tick(); const text = () => f.doc.getElementById("history-panel").textContent; assert.match(text(), /Renderer is running/); fail = true; live.revision = "a:9"; live.changed(); await tick(); await tick(); assert.match(text(), /Check application_1/, "a failed load kept a former name");
});
test("an outside change that cannot be loaded is told once and stays told, an empty menu does not stop a load, and a save is no outside change", async t => {
  let apply; const f = fixture(t, async name => { if (name === "SetupRead") return { ...documentValue(), configuration_revision: "a:1" }; if (name === "SetupApply") return new Promise(resolve => { apply = resolve; }); return { items: [] }; }); await tick(); t.after(() => { live.revision = ""; });
  const message = f.doc.getElementById("setup-message"), reads = () => f.calls.filter(call => call.name === "SetupRead").length, poll = async revision => { live.revision = revision; live.changed(); await tick(); }; await poll("a:1");
  f.doc.querySelector(".add").open = true; await poll("a:2"); assert.equal(reads(), 2, "an empty menu stopped the load"); input(f, "Rule ID", "mine"); await poll("a:3"); assert.equal(message.textContent, "Unsaved changes. Another program changed the configuration. Discard changes loads it."); input(f, "Rule ID", "other"); assert.match(message.textContent, /Another program/); assert.equal(reads(), 2);
  await poll("b:1"); assert.equal(message.textContent, "Unsaved changes. Another SnooZap process has the configuration now. Discard changes loads it."); click(f, "Discard changes"); await tick(); await poll("a:1"); input(f, "Rule ID", "again"); assert.equal(message.textContent, "Unsaved changes.");
  click(f, "Save"); await poll("a:4"); assert.equal(message.textContent, "Unsaved changes.", "a save that is not answered yet was told as an outside change"); apply({ State: { Snapshot: { configuration_revision: "a:4" } } }); await tick(); await tick(); await poll("a:4"); assert.match(message.textContent, /Configuration saved/);
});
test("the startup state is read after another setup request and not during a sign-in", async t => {
  let answer, state = "authorizing"; const reads = [], f = fixture(t, async (name, args) => { if (name === "SetupRead") return documentValue(); if (name === "T3Setup") return { ...t3Ready, state: args[0].action === "cancel" ? "cancelled" : state }; return new Promise(resolve => { answer = resolve; }); });
  f.dom.window.wails = { Call: { ByName: async (_, action) => { reads.push(action); return { enabled: true, registered: true }; } } }; await tick(); await tick(); const view = name => f.doc.querySelector(`[data-view="${name}"]`).click(), poll = async () => { live.changed(); await tick(); }; let count = reads.length;
  click(f, "Add application"); click(f, "Refresh applications"); view("settings"); await poll(); assert.equal(reads.length, count, "two setup requests at the same time"); answer({ items: [] }); await tick(); await poll(); assert.equal(reads.length, count + 1); await poll(); assert.equal(reads.length, count + 1);
  view("rules"); click(f, "Cancel application selection"); click(f, "Add T3"); click(f, "Authorize T3"); await tick(); view("settings"); await poll(); assert.equal(reads.length, count + 1, "the sign-in was disturbed"); state = "ready"; await new Promise(resolve => setTimeout(resolve, 600)); await poll(); assert.equal(reads.length, count + 2);
});
test("pages say that they load, that nothing could be loaded, and a setup keeps the open lines", async t => {
  let fail = true, release; const f = fixture(t, async name => { if (name !== "SetupRead") return { items: [] }; await new Promise(resolve => { release = resolve; }); if (fail) throw Error("down"); return documentValue(); }); const text = name => f.doc.getElementById(`${name}-panel`).textContent;
  assert.deepEqual([text("rules"), text("settings")], ["Loading…", "Loading…"]); release(); await tick(); assert.deepEqual([text("rules"), text("settings")], ["Configuration unavailable.", "Configuration unavailable."]); fail = false; click(f, "Discard changes"); await tick(); release(); await tick(); assert.match(text("settings"), /It does not need Save\./);
  const row = () => f.doc.querySelector("#rules-panel .row details"); row().open = true; row().dispatchEvent(new f.dom.window.Event("toggle")); click(f, "Add application"); click(f, "Cancel application selection"); assert.equal(row().open, true, "a setup closed the open line");
});
test("the result of a save and a notice about the configuration are both shown, and an unconfirmed save blames no other program", async t => {
  let fail = true; const f = fixture(t, async name => { if (name === "SetupApply" && fail) throw Error("lost"); if (name === "SetupApply") return { State: { Snapshot: { configuration_revision: "a:3" } } }; return { ...documentValue(), configuration_revision: "a:1" }; }); await tick(); t.after(() => { live.revision = ""; });
  const text = () => f.doc.getElementById("setup-message").textContent, save = f.doc.getElementById("save-configuration"), poll = async revision => { live.revision = revision; live.changed(); await tick(); }; await poll("a:1"); assert.equal(save.disabled, true, "Save without a change"); input(f, "Rule ID", "mine"); assert.equal(save.disabled, false);
  click(f, "Save"); await tick(); await tick(); await poll("a:2"); assert.match(text(), /^Save not confirmed\..*Your draft is retained\..* The configuration changed\. Discard changes loads it\.$/); assert.doesNotMatch(text(), /Another program/); assert.equal(save.disabled, false);
  click(f, "Discard changes"); await tick(); await poll("a:1"); input(f, "Rule ID", "mine"); await poll("a:5"); assert.match(text(), /^Unsaved changes\. Another program/); fail = false; click(f, "Discard changes"); await tick(); assert.equal(text(), "Saved configuration loaded."); assert.equal(save.disabled, true);
});
test("an open setup shows a notice without Save, and a notice survives a failed load, a T3 rule and a later cleanup", async t => {
  let down = false, cleaned = false; const f = fixture(t, async (name, args) => { if (name === "SetupRead") { if (down) throw Error("down"); return { ...documentValue(), configuration_revision: "a:1" }; } if (name !== "T3Setup") return { items: [] }; if (args[0].action === "cancel") return { session: t3SessionID, state: cleaned ? "cancelled" : "cleanup-failed" }; return args[0].action === "test" ? { ...t3Ready, observation: { State: "active" } } : t3Ready; });
  await tick(); t.after(() => { live.revision = ""; }); const text = () => f.doc.getElementById("setup-message").textContent, save = f.doc.getElementById("save-configuration"), poll = async revision => { live.revision = revision; live.changed(); await tick(); }, told = / ?Another program changed the configuration\. Discard changes loads it\.$/; await poll("a:1");
  down = true; await poll("a:2"); assert.match(text(), /^Configuration unavailable\./); assert.match(text(), told); input(f, "Rule ID", "mine"); assert.match(text(), told, "the notice was lost by an edit"); down = false; click(f, "Discard changes"); await tick(); await poll("a:1");
  click(f, "Add T3"); click(f, "Authorize T3"); await tick(); await poll("a:3"); assert.match(text(), told); assert.equal(f.doc.getElementById("save-controls").hidden, false); assert.equal(save.disabled, true, "Save with nothing to save"); click(f, "Cancel T3 setup"); await tick(); assert.match(text(), /^T3 cleanup is unconfirmed/); assert.match(text(), told); cleaned = true; click(f, "Cancel T3 setup"); await tick(); await poll("a:3");
  click(f, "Add T3"); click(f, "Authorize T3"); await tick(); await poll("a:4"); click(f, "Test T3"); await tick(); click(f, "Add T3 rule"); assert.match(text(), /^T3 rule added\. Another program/, "a save that will be refused is promised");
});
test("an owner that is lost during a failed load is not told as another process", async t => {
  let down = false; const f = fixture(t, async () => { if (down) { live.revision = ""; throw Error("lost"); } return { ...documentValue(), configuration_revision: "a:1" }; }); await tick(); t.after(() => { live.revision = ""; });
  down = true; live.revision = "a:2"; live.changed(); await tick(); await tick(); const text = f.doc.getElementById("setup-message").textContent; assert.match(text, /Another program changed the configuration\./); assert.doesNotMatch(text, /another SnooZap process/i);
});
