import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { JSDOM } from "jsdom";
import { mountSetup, readDraft, writeDraft } from "./dist/setup.js";
import { mount } from "./dist/status.js";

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
  const box = [...f.doc.querySelectorAll("#rules-panel fieldset")].find(box => box.querySelector("legend")?.textContent === "application_1 · process");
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
      click(f, "Add application rule to draft");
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
  click(f, "Authorize T3"); await tick(); click(f, "Add T3 rule to draft");
  assert.match(f.doc.body.textContent, /Test T3 first/);
  click(f, "Test T3"); await tick();
  assert.match(f.doc.body.textContent, /Test changed no settings or sleep request/);
  click(f, "Add T3 rule to draft");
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
  click(f, "Add T3 rule to draft"); assert.match(f.doc.body.textContent, /Test T3 first/);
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
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick(); click(f, "Test T3"); await tick(); click(f, "Add T3 rule to draft");
  f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  assert.match(f.doc.getElementById("setup-message").textContent, /draft is retained/);
  assert.ok(f.doc.body.textContent.includes("t3_1"));
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 1);
  assert.equal(f.calls.filter(c => c.name === "T3Setup").at(-1).args[0].action, "cancel");
  assert.equal(f.doc.getElementById("save-configuration").disabled, true);
  click(f, "Add T3"); assert.match(f.doc.getElementById("setup-message").textContent, /Discard drafts and reload/);
  f.doc.getElementById("configuration").dispatchEvent(new f.dom.window.Event("submit", { cancelable: true })); await tick();
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 1);
  click(f, "Discard drafts and reload"); await tick();
  assert.equal(f.doc.getElementById("save-configuration").disabled, false);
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
    click(f, "Test T3"); await tick(); click(f, "Add T3 rule to draft");
    failReload = true; click(f, "Discard drafts and reload"); await tick(); await tick();
    assert.match(f.doc.getElementById("setup-message").textContent, /Drafts are retained/);
    assert.ok(f.doc.body.textContent.includes("t3_1"));
    assert.equal(f.calls.filter(c => c.name === "T3Setup").at(-1).args[0].action, "cancel");
    assert.equal(f.doc.getElementById("save-configuration").disabled, true);
    f.doc.getElementById("configuration").dispatchEvent(new f.dom.window.Event("submit", { cancelable: true })); await tick();
    assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
    click(f, "Add T3"); assert.match(f.doc.getElementById("setup-message").textContent, /Discard drafts and reload/);
    assert.equal(authorizations, 1);
    assert.ok(![...f.doc.querySelectorAll("button")].some(b => b.textContent === "Authorize T3"));
    failReload = false; click(f, "Discard drafts and reload"); await tick(); await tick();
    assert.equal(f.doc.getElementById("save-configuration").disabled, false);
    assert.ok(!f.doc.body.textContent.includes("t3_1"));
    click(f, "Add T3"); click(f, "Authorize T3"); await tick(); click(f, "Test T3"); await tick();
    click(f, "Add T3 rule to draft"); f.doc.getElementById("save-configuration").click(); await tick(); await tick();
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
  click(f, "Cancel T3 setup"); await tick(); assert.match(f.doc.body.textContent, /Cleanup unavailable/);
  click(f, "Cancel T3 setup"); await tick(); assert.equal(cancellations, 2);
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 0);
});
test("a confirmed T3 save stays confirmed when its later cleanup response is unavailable", async t => {
  const f = fixture(t, async (name, args) => {
    if (name === "SetupRead") return documentValue();
    if (name === "SetupApply") return { State: { Snapshot: { configuration_revision: "owner:2" } } };
    if (args[0].action === "cancel") throw Error("unavailable");
    return args[0].action === "test" ? { ...t3Ready, observation: { State: "active" } } : t3Ready;
  });
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick(); click(f, "Test T3"); await tick(); click(f, "Add T3 rule to draft");
  f.doc.getElementById("save-configuration").click(); await tick(); await tick();
  assert.match(f.doc.getElementById("setup-message").textContent, /^Configuration saved\. T3 cleanup is unconfirmed/);
  assert.equal(f.calls.filter(c => c.name === "SetupApply").length, 1);
});
test("T3 refused sign-in and failed cleanup remain visible and cleanup is explicitly retryable", async t => {
  let cancellations = 0;
  const f = fixture(t, async (name, args) => name === "SetupRead" ? documentValue() : args[0].action === "cancel" ? { session: t3SessionID, state: ++cancellations === 1 ? "cleanup-failed" : "cancelled" } : { session: t3SessionID, state: "failed" });
  await tick(); click(f, "Add T3"); click(f, "Authorize T3"); await tick(); assert.match(f.doc.body.textContent, /refused, failed or expired/);
  click(f, "Cancel T3 setup"); await tick(); assert.match(f.doc.body.textContent, /Cleanup unavailable/);
  click(f, "Cancel T3 setup"); await tick(); assert.equal(cancellations, 2);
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
  click(f, "Add application rule to draft");
  const selectionText = f.doc.querySelector("section fieldset").textContent;
  assert.match(selectionText, /Test application first/);
  assert.match(selectionText, /WSL inspection requires a running local distribution/);
  assert.match(selectionText, /If it stops after preflight, inspection can restart it/);
  click(f, "Test application"); await tick();
  input(f, "After an error", "release_after");
  click(f, "Add application rule to draft");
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
  assert.match(f.doc.querySelector("section fieldset").textContent, /never automatically terminates/);
});
test("unknown application activity and unavailable WSL sources preserve the draft and allow native inventory", async t => {
  const f = fixture(t, async (name, args) => {
    if (name === "SetupRead") return documentValue();
    if (args[0].action === "sources") throw Error("private WSL failure");
    return args[0].action === "list" ? { items: ["C:\\Editor.exe"] } : { items: [], observation: { State: "unknown", ErrorCode: "private" } };
  });
  await tick(); click(f, "Add application"); click(f, "Refresh WSL sources"); await tick();
  assert.match(f.doc.querySelector("section fieldset").textContent, /Windows selection remains available/);
  click(f, "Refresh applications"); await tick(); click(f, "Test application"); await tick(); click(f, "Add application rule to draft");
  assert.equal(f.calls.filter(call => call.name === "SetupApply").length, 0);
  assert.ok(!f.doc.body.textContent.includes("private"));
  assert.ok(!f.doc.body.textContent.includes("Rule: application_1"));
});
test("a full configuration keeps its existing draft when adding an application", async t => {
  const document = documentValue(), cfg = JSON.parse(document.configuration);
  cfg.rules = Array.from({ length: 256 }, (_, i) => ({ id: `rule_${i}`, enabled: false, when: { probe: "http" } }));
  document.configuration = JSON.stringify(cfg);
  const f = fixture(t, async (name, args) => name === "SetupRead" ? document : args[0].action === "list" ? { items: ["C:\\Editor.exe"] } : { items: [], observation: { State: "inactive" } });
  await tick(); click(f, "Add application"); click(f, "Refresh applications"); await tick(); click(f, "Test application"); await tick(); click(f, "Add application rule to draft");
  assert.match(f.doc.querySelector("section fieldset").textContent, /maximum number/);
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
  [...doc.querySelectorAll("#history-panel button")].find(button => button.textContent === "Export history").click(); await tick();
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
