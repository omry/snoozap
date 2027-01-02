import { test } from "node:test";
import assert from "node:assert/strict";
import { JSDOM } from "jsdom";
import { describe, renderRules, savedRule } from "./dist/rules.js";

function fixture(t) {
  const dom = new JSDOM('<section id="rules"></section>'); t.after(() => dom.window.close());
  const doc = dom.window.document, root = doc.getElementById("rules"), draft = { schema_version: 1, probes: {
    proc: { type: "process", name: "Editor.exe", enabled: false, on_startup_unknown: "hold", on_error: "release_after", grace_seconds: 30, interval_ms: 1000, timeout_ms: 200 },
    t3: { type: "t3", local_environment: "local-existing", enabled: true, on_startup_unknown: "wait", on_error: "retain", grace_seconds: 60, interval_ms: 5000, timeout_ms: 2000 },
  }, rules: [{ id: "nested", enabled: false, when: { all: [{ probe: "proc" }, { not: { any: [{ probe: "t3" }] } }] } }], settings: { monitoring: true, battery: { ac_only: false, floor_percent: 20, resume_percent: 25 } } };
  let changes = 0, message = ""; const saved = new Map(draft.rules.map(rule => [rule, savedRule(draft, rule)])), list = renderRules(doc, root, draft, () => changes++, value => { message = value; }, saved);
  const click = text => { const value = [...root.querySelectorAll("button")].find(node => node.textContent === text); assert.ok(value, text); value.click(); };
  const edit = (text, value, index = 0) => {
    const labels = [...root.querySelectorAll("label")].filter(node => node.firstChild?.textContent === text), control = labels[index].querySelector("input,select");
    if (control.type === "checkbox") control.checked = value; else control.value = value;
    control.dispatchEvent(new dom.window.Event(control.tagName === "SELECT" ? "change" : "input"));
    return control;
  };
  return { doc, root, draft, edit, click, list, saved, dom, get changes() { return changes; }, get message() { return message; } };
}
test("structured editor preserves exact nested ALL/ANY/NOT and existing disabled policies", t => {
  const f = fixture(t), before = JSON.stringify(f.draft); assert.equal(JSON.stringify(f.draft), before);
  assert.deepEqual([...f.root.querySelectorAll("select")].filter(n => n.closest(".expression") && n.parentElement.firstChild.textContent === "Match").map(n => n.value), ["ALL", "Probe", "NOT", "ANY", "Probe"]);
  f.edit("Rule ID", "changed"); f.edit("Rule enabled", true); f.edit("After an error", "retain"); f.edit("Before the first successful check", "wait");
  f.edit("Process name", "Other.exe"); f.edit("Existing local T3 environment", "another");
  assert.equal(f.draft.rules[0].enabled, true); assert.equal(f.draft.probes.proc.on_error, "retain");
  assert.equal(f.draft.probes.proc.on_startup_unknown, "wait"); assert.equal(f.draft.probes.proc.name, "Other.exe");
  assert.deepEqual(f.draft.rules[0].when, { all: [{ probe: "proc" }, { not: { any: [{ probe: "t3" }] } }] });
  assert.ok(f.changes >= 6);
});
test("expression operators and child edits change only the selected subtree", t => {
  const f = fixture(t); f.edit("Match", "ANY", 1); f.edit("Check", "t3", 0);
  assert.deepEqual(f.draft.rules[0].when, { all: [{ any: [{ probe: "t3" }] }, { not: { any: [{ probe: "t3" }] } }] });
  f.click("Add condition"); assert.ok(JSON.stringify(f.draft.rules[0].when).includes('"probe"'));
  f.click("Remove condition"); assert.ok(f.changes >= 4);
});
test("a new web or power rule brings its own check, and both are deleted together", t => {
  const f = fixture(t); Object.defineProperty(f.draft.probes, "http_1", { value: { type: "power", source: "ac", enabled: true }, enumerable: true, configurable: true });
  f.list.add("http"); assert.deepEqual(f.draft.rules.at(-1), { id: "http_2", enabled: true, when: { probe: "http_2" } }); assert.equal(f.draft.probes.http_2.value, "true");
  const row = f.doc.activeElement.closest(".row"); assert.equal(f.doc.activeElement.value, "http_2"); assert.match(row.textContent, /^127\.0\.0\.1:8080 is trueNot saved/); assert.ok([...row.querySelectorAll(".row > details, .body > details")].every(details => details.open));
  [...row.querySelectorAll("button")].find(button => button.textContent === "Delete rule").click(); assert.equal(f.draft.rules.length, 1); assert.equal(Object.hasOwn(f.draft.probes, "http_2"), false); assert.equal(f.doc.activeElement, f.root);
  f.list.add("power"); assert.equal(f.draft.probes.power_1.source, "ac"); f.list.add("group"); assert.deepEqual(f.draft.rules.at(-1), { id: "rule_1", enabled: true, when: { any: [{ probe: "proc" }] } });
  f.draft.rules.push(...Array.from({ length: 256 - f.draft.rules.length }, (_, i) => ({ id: `r${i}`, enabled: true, when: { probe: "t3" } }))); f.list.add("http"); assert.equal(f.draft.rules.length, 256); assert.match(f.message, /maximum number/);
});
test("a rule keeps a check that another rule also uses", t => {
  const f = fixture(t); f.draft.rules.push({ id: "simple", enabled: true, when: { probe: "proc" } }); f.list.add("power");
  const row = [...f.root.querySelectorAll(".row")].find(item => item.textContent.includes("ID: simple")); assert.match(row.textContent, /Uses the checks that are listed below/);
  [...row.querySelectorAll("button")].find(button => button.textContent === "Delete rule").click(); assert.ok(f.draft.probes.proc); assert.deepEqual(f.draft.rules.map(rule => rule.id), ["nested", "power_1"]);
});
test("rules read as sentences, as text only", t => {
  const { draft } = fixture(t), p = draft.probes, say = when => describe(draft, when);
  Object.assign(p, { app: { type: "process", executable: "C:\\Apps\\my tool.EXE" }, wsl: { type: "process", name: "docker", executable: "", wsl_distribution: "Ubuntu" }, ac: { type: "power", source: "ac" }, dc: { type: "power", source: "battery" },
    web: { type: "http", url: "http://localhost:81/a", pointer: "/n", operator: "greater_or_equal", value: "3" }, has: { type: "http", url: "http://[", pointer: "", operator: "exists", value: "true" } });
  assert.deepEqual(["proc", "t3", "app", "wsl", "ac", "dc", "web", "has", "gone", "__proto__"].map(probe => say({ probe })), ["Editor is running", "T3 has running or waiting chats", "My tool is running", "Docker is running in WSL Ubuntu", "This computer is plugged in",
    "This computer runs on battery", "localhost:81/a /n is at least 3", "http://[ exists", "Missing check gone", "Missing check __proto__"]);
  assert.equal(say({ all: [{ probe: "ac" }, { any: [{ probe: "app" }, { probe: "dc" }] }, { not: { all: [{ probe: "t3" }, { probe: "ac" }] } }] }), "This computer is plugged in and (My tool is running or this computer runs on battery) and not (T3 has running or waiting chats and this computer is plugged in)");
  assert.equal(say({ all: [{ not: { probe: "ac" } }, { probe: "app" }] }), "Not (This computer is plugged in) and My tool is running"); assert.equal(say({ not: { any: [{ probe: "ac" }, { probe: "app" }] } }), "Not: (This computer is plugged in or My tool is running)");
});
test("rows show the owner's results in groups and never move while the user works", t => {
  const f = fixture(t), rule = (id, probe, enabled = true) => ({ id, enabled, when: { probe } }); f.draft.probes.ac = { type: "power", source: "ac", enabled: true, interval_ms: 5000 };
  f.draft.rules = [rule("one", "proc"), rule("two", "t3"), rule("three", "ac", false)]; f.saved.clear(); for (const item of f.draft.rules) f.saved.set(item, savedRule(f.draft, item));
  const root = f.doc.createElement("div"); f.doc.body.append(root); const list = renderRules(f.doc, root, f.draft, () => {}, () => {}, f.saved);
  const shown = () => [...root.querySelectorAll("section")].filter(group => !group.hidden).map(group => [...group.children].map(item => item.tagName === "H3" ? item.textContent : `${item.querySelector("summary").textContent}${item.className.slice(3)}`));
  const state = (id, state, extra = {}) => ({ id, state, retained: false, startup: false, ...extra });
  assert.deepEqual(shown(), [["No result", "Editor is running", "T3 has running or waiting chats"], ["Turned off", "This computer is plugged in off"]]);
  list.update([state("two", "active"), state("one", "unknown"), state("three", "active")]); assert.deepEqual(shown(), [["Active now", "T3 has running or waiting chatsActive live"], ["No result", "Editor is runningUnknown"], ["Turned off", "This computer is plugged in off"]]);
  const first = root.querySelector("summary"); first.focus(); list.update([state("one", "unknown", { retained: true }), state("two", "inactive")]); assert.equal(f.doc.activeElement, first);
  assert.deepEqual(shown()[0], ["Active now", "T3 has running or waiting chatsNot active"], "a row that stays has to say that it is not active"); assert.deepEqual(shown()[1], ["No result", "Editor is runningLast result kept live"]);
  first.blur(); first.parentElement.open = true; list.update([state("one", "inactive"), state("two", "inactive")]); assert.deepEqual(shown().map(group => group[0]), ["Active now", "No result", "Turned off"], "an open row moved");
  first.parentElement.open = false; list.update([state("one", "unknown", { startup: true }), state("two", "inactive")]); assert.deepEqual(shown().slice(0, 2), [["No result", "Editor is runningNo successful check yet live"], ["Not active", "T3 has running or waiting chats"]]);
  const toggle = [...root.querySelectorAll(".row > label input")].at(-1); assert.equal(toggle.getAttribute("aria-label"), "Rule enabled: This computer is plugged in"); toggle.checked = true; toggle.dispatchEvent(new f.dom.window.Event("input")); assert.equal(f.draft.rules[2].enabled, true);
});
test("HTTP fields are text, preserve credential references and never interpret markup", t => {
  const f = fixture(t); f.list.add("http"); f.draft.probes.http = f.draft.probes.http_1;
  f.draft.probes.http.credential_headers = { Authorization: "opaque-ref" };
  f.edit("Local HTTP URL", "http://localhost:1234/path"); f.edit("JSON pointer", '/<img src=x>'); f.edit("Comparison", "greater_than");
  f.edit("Expected JSON scalar (for example true, 42 or \"ready\")", "123456789012345678901234567890");
  assert.equal(f.draft.probes.http.value, "123456789012345678901234567890");
  assert.deepEqual(f.draft.probes.http.credential_headers, { Authorization: "opaque-ref" });
  assert.equal(f.root.querySelector("img"), null); assert.equal(f.root.querySelector("textarea"), null);
  assert.equal(f.root.querySelector('[type="password"]'), null);
});
test("probe timings, enabled flags and deletion are explicit draft edits", t => {
  const f = fixture(t); f.edit("Check enabled", true); f.edit("Check every (milliseconds)", "3000");
  f.edit("Timeout (milliseconds)", "1500"); f.edit("Delay before release (seconds)", "90"); f.edit("WSL distribution (empty for Windows)", "Ubuntu");
  assert.equal(f.draft.probes.proc.enabled, true); assert.equal(f.draft.probes.proc.interval_ms, 3000);
  assert.equal(f.draft.probes.proc.timeout_ms, 1500); assert.equal(f.draft.probes.proc.grace_seconds, 90);
  assert.equal(f.draft.probes.proc.wsl_distribution, "Ubuntu"); f.click("Delete check");
  assert.equal(Object.hasOwn(f.draft.probes, "proc"), false);
  // Keep the reference for server validation; do not silently weaken a rule.
  assert.equal(f.draft.rules[0].when.all[0].probe, "proc");
  f.edit("Match", "NOT", 0); assert.ok(f.draft.rules[0].when.not);
  f.edit("Match", "Probe", 0); assert.deepEqual(f.draft.rules[0].when, { probe: "t3" });
});
test("another kind of condition keeps the conditions, and a changed rule shows no result until it is saved", t => {
  const f = fixture(t), rule = { id: "two", enabled: true, when: { probe: "t3" } }; f.draft.rules = [rule]; f.saved.set(rule, savedRule(f.draft, rule));
  const root = f.doc.createElement("div"); f.doc.body.append(root); const list = renderRules(f.doc, root, f.draft, () => {}, () => {}, f.saved); list.update([{ id: "two", state: "active", retained: false, startup: false }]);
  const row = () => root.querySelector(".row"), choose = value => { const select = row().querySelector(".expression select"); select.value = value; select.dispatchEvent(new f.dom.window.Event("change")); assert.equal(f.doc.activeElement, row().querySelector(".expression select")); };
  assert.match(row().textContent, /^T3 has running or waiting chatsActive/);
  choose("ANY"); assert.deepEqual(rule.when, { any: [{ probe: "t3" }] }); [...row().querySelectorAll("button")].find(button => button.textContent === "Add condition").click(); assert.deepEqual(rule.when, { any: [{ probe: "t3" }, { probe: "proc" }] });
  assert.match(row().textContent, /^T3 has running or waiting chats or Editor is runningNot saved/); assert.doesNotMatch(row().className, /live/); assert.equal(row().querySelector(":scope > label input").getAttribute("aria-label"), "Rule enabled: T3 has running or waiting chats or Editor is running");
  choose("ALL"); assert.deepEqual(rule.when, { all: [{ probe: "t3" }, { probe: "proc" }] }); choose("NOT"); assert.deepEqual(rule.when, { not: { all: [{ probe: "t3" }, { probe: "proc" }] } });
  choose("ANY"); choose("Probe"); assert.ok(rule.when.probe); rule.when = { probe: "t3" }; f.doc.activeElement.blur(); list.update([{ id: "two", state: "active", retained: false, startup: false }]); assert.match(row().className, /live/);
});
test("the result belongs to the complete saved check, also when the sentence stays the same", t => {
  const f = fixture(t), p = f.draft.probes, rule = { id: "one", enabled: true, when: { any: [{ probe: "x" }, { not: { probe: "proc" } }] } }; p.x = { type: "process", executable: "C:\\A\\tool.exe", enabled: true, interval_ms: 5000 };
  f.draft.rules = [rule]; f.saved.set(rule, savedRule(f.draft, rule)); const root = f.doc.createElement("div"); f.doc.body.append(root); const list = renderRules(f.doc, root, f.draft, () => {}, () => {}, f.saved), state = () => root.querySelector(".row em").textContent;
  const show = () => list.update([{ id: "one", state: "active", retained: false, startup: false }]); show(); assert.equal(state(), "Active");
  p.x.executable = "C:\\B\\tool.exe"; show(); assert.equal(state(), "Not saved"); p.x.executable = "C:\\A\\tool.exe"; show(); assert.equal(state(), "Active"); p.proc.timeout_ms++; show(); assert.equal(state(), "Not saved", "a check inside NOT was not compared");
});
test("another owner of a check moves its editor and keeps the focus and the open rows", t => {
  const f = fixture(t), rule = { id: "one", enabled: true, when: { probe: "proc" } }; f.draft.rules = [rule]; f.saved.set(rule, savedRule(f.draft, rule)); const root = f.doc.createElement("div"); f.doc.body.append(root); renderRules(f.doc, root, f.draft, () => {}, () => {}, f.saved);
  const row = () => root.querySelector(".row"), fields = () => [...row().querySelectorAll("label")].map(label => label.firstChild.textContent), other = () => [...[...root.querySelectorAll("section")].at(-1).querySelectorAll(".text")].map(text => text.textContent);
  assert.ok(fields().includes("Process name")); assert.deepEqual(other(), ["T3 has running or waiting chats"]);
  for (const details of row().querySelectorAll("details")) { details.open = true; details.dispatchEvent(new f.dom.window.Event("toggle")); }
  const check = [...row().querySelectorAll(".expression select")][1]; check.focus(); check.value = "t3"; check.dispatchEvent(new f.dom.window.Event("change"));
  assert.ok(!fields().includes("Process name")); assert.ok(fields().includes("Existing local T3 environment")); assert.deepEqual(other(), ["Editor is running"]); assert.ok([...row().querySelectorAll("details")].every(details => details.open || details.firstChild.textContent === "Timing and errors"));
  assert.equal(f.doc.activeElement, [...row().querySelectorAll(".expression select")][1]);
});
test("a list that is not shown moves its rows, also with an open row", t => {
  const f = fixture(t), rule = { id: "one", enabled: true, when: { probe: "t3" } }; f.draft.rules = [rule]; f.saved.set(rule, savedRule(f.draft, rule)); const page = f.doc.createElement("section"), root = f.doc.createElement("div"); page.append(root); f.doc.body.append(page); const list = renderRules(f.doc, root, f.draft, () => {}, () => {}, f.saved);
  const where = () => root.querySelector(".row").parentElement.firstChild.textContent, show = state => list.update([{ id: "one", state, retained: false, startup: false }]); show("active"); root.querySelector("details").open = true; show("inactive"); assert.equal(where(), "Active now");
  page.hidden = true; show("inactive"); assert.equal(where(), "Not active"); list.update([]); assert.equal(where(), "No result"); assert.equal(root.querySelector("details").open, true);
});
test("a redraw and a list with another copy of the configuration keep every row in its group while the user works", t => {
  const f = fixture(t), group = { id: "group", enabled: true, when: { any: [{ probe: "proc" }] } }, simple = { id: "simple", enabled: true, when: { probe: "ac" } }; f.draft.probes = { ac: { type: "power", source: "ac", enabled: true }, ...f.draft.probes }; f.draft.rules = [group, simple, { id: "off", enabled: false, when: { probe: "t3" } }];
  for (const rule of f.draft.rules) f.saved.set(rule, savedRule(f.draft, rule)); const root = f.doc.createElement("div"); f.doc.body.append(root), f.doc.activeElement.blur();
  const active = ["group", "simple"].map(id => ({ id, state: "active", retained: false, startup: false })), list = renderRules(f.doc, root, f.draft, () => {}, () => {}, f.saved, active);
  const shown = where => [...where.querySelectorAll("section")].filter(part => !part.hidden).map(part => [part.firstChild.textContent, ...[...part.querySelectorAll(".row")].map(row => row.querySelector(".text").textContent + "|" + row.querySelector("em").textContent)]);
  assert.deepEqual(shown(root)[0], ["Active now", "Editor is running|Active", "This computer is plugged in|Active"], "the first drawing has no results");
  for (const details of root.querySelector(".row").querySelectorAll("details")) { details.open = true; details.dispatchEvent(new f.dom.window.Event("toggle")); }
  const add = [...root.querySelectorAll("button")].find(button => button.textContent === "Add condition"); add.focus(); add.click();
  assert.deepEqual(shown(root)[0], ["Active now", "Editor is running or this computer is plugged in|Not saved", "This computer is plugged in|Active"], "the edited row moved"); assert.equal(f.doc.activeElement.textContent, "Add condition");
  const copy = JSON.parse(JSON.stringify(f.draft)), saved = new Map(copy.rules.map(rule => [rule, savedRule(copy, rule)])), next = f.doc.createElement("div"), memory = list.memory(); f.doc.body.append(next);
  renderRules(f.doc, next, copy, () => {}, () => {}, saved, [active[1], { ...active[0], state: "inactive" }], memory); assert.deepEqual(shown(next)[0], ["Active now", "Editor is running or this computer is plugged in|Not active", "This computer is plugged in|Active"]);
  for (const details of root.querySelectorAll("details")) details.open = false; f.doc.activeElement.blur(); next.replaceChildren(); renderRules(f.doc, next, copy, () => {}, () => {}, saved, [active[1], { ...active[0], state: "inactive" }], list.memory());
  assert.deepEqual(shown(next).slice(0, 2).map(part => part[0]), ["Active now", "Not active"], "an idle list was not grouped again");
});
test("an edited check has its new name in every Check list, and a check that is off says so", t => {
  const f = fixture(t); f.draft.probes.pow = { type: "power", source: "ac", enabled: true, interval_ms: 5000 }; f.draft.rules = [{ id: "one", enabled: true, when: { probe: "pow" } }, { id: "two", enabled: true, when: { any: [{ probe: "t3" }] } }];
  const root = f.doc.createElement("div"), saved = new Map(f.draft.rules.map(rule => [rule, savedRule(f.draft, rule)])); f.doc.body.append(root); const list = renderRules(f.doc, root, f.draft, () => {}, () => {}, saved), options = () => [...root.querySelectorAll(".checks option")].filter(option => option.value === "pow").map(option => option.textContent);
  const change = (label, value) => { const control = [...root.querySelectorAll("label")].find(node => node.firstChild.textContent === label).querySelector("input,select"); if (control.type === "checkbox") control.checked = value; else control.value = value; control.dispatchEvent(new f.dom.window.Event(control.tagName === "SELECT" ? "change" : "input")); };
  assert.deepEqual(options(), ["This computer is plugged in (pow)", "This computer is plugged in (pow)"]); change("Power source", "battery"); assert.equal(root.querySelector(".body > p").textContent, "After a save: checked every 5 seconds. ID: one"); assert.deepEqual(options(), ["This computer runs on battery (pow)", "This computer runs on battery (pow)"]);
  const about = () => root.querySelector(".body > p").textContent; change("Power source", "ac"); assert.equal(about(), "Checked every 5 seconds. ID: one"); change("Check enabled", false); assert.equal(about(), "After a save: this check is turned off. ID: one"); change("Check enabled", true); assert.equal(about(), "Checked every 5 seconds. ID: one");
  f.draft.settings.monitoring = false; list.update([]); assert.equal(about(), "Checked every 5 seconds. ID: one", "an unsaved switch is told as a fact"); change("Power source", "battery"); assert.equal(about(), "After a save: rule checks are turned off in Settings. ID: one"); change("Power source", "ac");
  for (const rule of f.draft.rules) saved.set(rule, savedRule(f.draft, rule)); f.draft.settings.monitoring = true; list.update([]); assert.equal(about(), "Rule checks are turned off in Settings. ID: one"); for (const rule of f.draft.rules) saved.set(rule, savedRule(f.draft, rule));
  f.draft.probes.pow.enabled = false; for (const rule of f.draft.rules) saved.set(rule, savedRule(f.draft, rule)); list.update([]); assert.equal(about(), "This check is turned off. ID: one");
});
test("a rule that is turned on or off says that this is not saved", t => {
  const f = fixture(t), rule = { id: "one", enabled: true, when: { probe: "t3" } }; f.draft.rules = [rule]; f.saved.set(rule, savedRule(f.draft, rule)); const root = f.doc.createElement("div"); f.doc.body.append(root); const list = renderRules(f.doc, root, f.draft, () => {}, () => {}, f.saved), show = () => { list.update([{ id: "one", state: "active", retained: false, startup: false }]); return [root.querySelector(".row").parentElement.firstChild.textContent, root.querySelector("em").textContent]; };
  assert.deepEqual(show(), ["Active now", "Active"]); rule.enabled = false; assert.deepEqual(show(), ["Turned off", "Not saved"]); f.saved.set(rule, savedRule(f.draft, rule)); assert.deepEqual(show(), ["Turned off", ""]); rule.enabled = true; assert.deepEqual(show(), ["No result", "Not saved"]);
});
test("no row moves under the pointer, a shared check says that it is off, and limits count what is added", t => {
  const f = fixture(t), rules = ["proc", "t3"].map(probe => ({ id: probe, enabled: true, when: { any: [{ probe }] } })); f.draft.rules = rules; f.draft.probes.proc.enabled = true; for (const rule of rules) f.saved.set(rule, savedRule(f.draft, rule)); const root = f.doc.createElement("div"); f.doc.body.append(root); let refused = "";
  const list = renderRules(f.doc, root, f.draft, () => {}, text => { refused = text; }, f.saved, rules.map(rule => ({ id: rule.id, state: "inactive", retained: false, startup: false }))), first = () => root.querySelector("section:not([hidden]) .text").textContent, show = () => list.update([{ id: "t3", state: "active", retained: false, startup: false }]);
  const matches = root.matches.bind(root); let hover = true; root.matches = selector => selector === ":hover" ? hover : matches(selector); show(); assert.equal(first(), "Editor is running", "a row moved under the pointer"); hover = false; show(); assert.equal(first(), "T3 has running or waiting chats");
  const notes = () => [...root.querySelectorAll("section")].at(-1).textContent; assert.doesNotMatch(notes(), /set to off/); f.draft.probes.proc.enabled = false; show(); assert.match(notes(), /Rules can use this check\. It is set to off\. ID: proc/);
  for (let i = Object.keys(f.draft.probes).length; i < 256; i++) f.draft.probes[`p${i}`] = { type: "power", source: "ac", enabled: true }; list.add("http"); assert.match(refused, /maximum number/); list.add("group"); assert.equal(f.draft.rules.length, 3); assert.equal(refused, "");
});
test("web addresses differ by their path, a query is only marked, and a group without conditions has a name", t => {
  const { draft } = fixture(t), web = url => { draft.probes.web = { type: "http", url, pointer: "", operator: "equals", value: "true" }; return describe(draft, { probe: "web" }); };
  assert.deepEqual(["http://localhost:81/", "http://localhost:81/health", "http://localhost:81/busy?key=secret"].map(web), ["localhost:81 is true", "localhost:81/health is true", "localhost:81/busy?… is true"]); assert.equal(describe(draft, { all: [] }), "No conditions");
});
