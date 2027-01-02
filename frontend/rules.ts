import type { RuleState } from "./status.js";

export type Expression = { probe?: string; all?: Expression[]; any?: Expression[]; not?: Expression };
export type Probe = {
  type: string; enabled: boolean; on_startup_unknown: string; on_error: string;
  grace_seconds: number; interval_ms: number; timeout_ms: number;
  name?: string; executable?: string; wsl_distribution?: string; local_environment?: string;
  source?: string; url?: string; pointer?: string; operator?: string; value?: string;
  credential_headers?: Record<string, string>;
};
export type Draft = {
  schema_version: number; probes: Record<string, Probe>;
  rules: { id: string; enabled: boolean; when: Expression }[];
  settings: { monitoring: boolean; battery: { ac_only: boolean; floor_percent: number; resume_percent: number } };
};

const WSL_RESTART_LIMITATION = "For WSL probes, running-state preflight is best-effort: if the distribution stops after preflight, inspection can restart it. SnooZap never automatically terminates a distribution.";

export function node<K extends keyof HTMLElementTagNameMap>(doc: Document, tag: K, text = "") {
  const value = doc.createElement(tag); value.textContent = text; return value;
}
export function button(doc: Document, text: string, action: () => void) {
  const value = node(doc, "button", text); value.type = "button";
  value.addEventListener("click", action); return value;
}
export function field(doc: Document, parent: HTMLElement, label: string, value: string | number | boolean,
  change: (value: string) => void, choices?: Record<string, string>) {
  const row = node(doc, "label", label);
  const control = choices ? node(doc, "select") : node(doc, "input");
  if (control instanceof doc.defaultView!.HTMLInputElement) {
    control.type = typeof value === "boolean" ? "checkbox" : typeof value === "number" ? "number" : "text";
    control.autocomplete = "off";
    if (typeof value === "boolean") control.checked = value;
    else control.value = String(value);
    control.addEventListener("input", () => change(control.type === "checkbox" ? String(control.checked) : control.value));
  } else {
    for (const [choice, text] of Object.entries(choices!)) {
      const option = node(doc, "option", text); option.value = choice; control.append(option);
    }
    control.value = String(value);
    control.addEventListener("change", () => change(control.value));
  }
  row.append(control); parent.append(row); return control;
}

type Rule = Draft["rules"][number];
// Each saved rule as the owner knows it. The key holds its condition and its complete checks; the text leaves details out.
export type Saved = Map<Rule, { id: string; enabled: boolean; monitoring: boolean; key: string; text: string }>;
type Memory = { folds: [string, Map<string, boolean>][]; groups?: [string, number][]; row?: string; at: number };
const onError = { retain: "Keep the last result", release_after: "Release after a delay" };
const onStartup = { wait: "Do not keep awake", hold: "Keep awake" };
export const policies = { onError, onStartup };
const comparisons = { equals: "is", not_equals: "is not", exists: "exists", greater_than: "is above", greater_or_equal: "is at least", less_than: "is below", less_or_equal: "is at most" };

export function describeProbe(probe: Probe): string {
  if (probe.type === "t3") return "T3 has running or waiting chats";
  if (probe.type === "power") return probe.source === "battery" ? "This computer runs on battery" : "This computer is plugged in";
  if (probe.type === "process") {
    const name = (probe.executable || probe.name || "An application").split(/[\\/]/).at(-1)!.replace(/\.exe$/i, "");
    return `${name.charAt(0).toUpperCase()}${name.slice(1)} is running${probe.wsl_distribution ? ` in WSL ${probe.wsl_distribution}` : ""}`;
  }
  let place = probe.url ?? "";
  try { const url = new URL(place); place = `${url.host}${url.pathname === "/" ? "" : url.pathname}${url.search ? "?…" : ""}`; } catch { /* an unfinished address is shown as it is */ }
  return [place, probe.pointer, comparisons[probe.operator as keyof typeof comparisons] ?? probe.operator, probe.operator === "exists" ? "" : probe.value].filter(Boolean).join(" ");
}
export function describe(draft: Draft, expression: Expression, nested = false): string {
  if (expression.not) return nested ? `not (${describe(draft, expression.not)})` : `Not: ${describe(draft, expression.not, true)}`;
  const children = expression.all ?? expression.any;
  if (!children) return Object.hasOwn(draft.probes, expression.probe ?? "") ? describeProbe(draft.probes[expression.probe!]) : `Missing check ${expression.probe ?? ""}`;
  if (!children.length) return "No conditions";
  const text = children.map((child, i) => describe(draft, child, true).replace(/^[tT]his|^not/, word => (i ? word[0].toLowerCase() : word[0].toUpperCase()) + word.slice(1))).join(expression.all ? " and " : " or ");
  return nested && children.length > 1 ? `(${text})` : text;
}
const probesOf = (expression: Expression): string[] => [...expression.probe === undefined ? [] : [expression.probe], ...[...expression.all ?? [], ...expression.any ?? [], ...expression.not ? [expression.not] : []].flatMap(probesOf)];
export function savedRule(draft: Draft, rule: Rule) {
  return { id: rule.id, enabled: rule.enabled, monitoring: draft.settings.monitoring, key: JSON.stringify([rule.when, probesOf(rule.when).map(id => Object.hasOwn(draft.probes, id) ? draft.probes[id] : null)]), text: describe(draft, rule.when) };
}
const uses = (expression: Expression, id: string): number => expression.probe === id ? 1
  : [...expression.all ?? [], ...expression.any ?? [], ...expression.not ? [expression.not] : []].reduce((sum, child) => sum + uses(child, id), 0);

export function renderRules(doc: Document, root: HTMLElement, draft: Draft, changed: () => void, message: (text: string) => void, saved: Saved = new Map(), states: RuleState[] = [], memory?: Memory) {
  const folds = new Map<object, Map<string, boolean>>(); // what the user opened stays open when the list is drawn again
  const parts = new Map<Rule, HTMLElement>(); // the condition editor of each rule
  let drawn = "", notes: (() => void)[] = [], rows: { key: object; rule?: Rule; item: HTMLElement; text: () => string; label: HTMLElement; state: HTMLElement; refresh?: (known?: { monitoring: boolean }) => void }[] = [];
  const headings = ["Active now", "No result", "Not active", "Turned off", "Other checks"];
  const groups = headings.map(heading => { const group = node(doc, "section"); group.append(node(doc, "h3", heading)); return group; });
  const empty = node(doc, "p", "No rules yet. Add a rule here, or choose Stay awake on the Status page."); empty.className = "note";
  root.tabIndex = -1;

  // A check that only one simple rule uses is a part of that rule: edited and deleted with it.
  const own = (rule: Rule) => {
    const id = rule.when.probe;
    return id !== undefined && Object.hasOwn(draft.probes, id) && draft.rules.reduce((sum, other) => sum + uses(other.when, id), 0) === 1 ? id : undefined;
  };
  // A row never moves while the user works in the shown list, also when it is drawn again. Its text then says where it belongs.
  const working = () => !root.closest("[hidden]") && rows.length > 0 && rows.every(row => row.item.isConnected) && (root.matches(":hover") || root.contains(doc.activeElement) || rows.some(row => (row.item.firstChild as HTMLDetailsElement).open));
  const placed = () => working() ? new Map(rows.map(row => [row.key, groups.indexOf(row.item.parentElement!)])) : undefined;
  const place = (before = placed()) => {
    const lists: HTMLElement[][] = groups.map(() => []);
    for (const { key, rule, item, text, label, state, refresh } of rows) {
      // The result belongs to the saved rule, so it is not shown for other checks.
      const known = rule && saved.get(rule), same = !!known && known.enabled === rule.enabled && known.key === savedRule(draft, rule).key;
      const live = rule?.enabled && same ? states.find(value => value.id === known!.id) : undefined;
      const holds = !!live && (live.state === "active" || live.retained || live.startup);
      const group = !rule ? 4 : !rule.enabled ? 3 : live?.state === "active" ? 0 : live?.state === "inactive" ? 2 : 1, stays = before?.get(key) ?? group;
      const words = (!rule ? "" : !same ? "Not saved" : !rule.enabled || !live ? "" : live.startup ? "No successful check yet" : live.retained ? "Last result kept" : { active: "Active", inactive: "", unknown: "Unknown" }[live.state]) || (stays === group ? "" : headings[group]);
      if (label.textContent !== text()) label.textContent = text();
      if (state.textContent !== words) state.textContent = words;
      refresh?.(same ? known : undefined);
      item.className = `row${holds ? " live" : ""}${rule && !rule.enabled ? " off" : ""}`;
      lists[stays].push(item);
    }
    for (const note of notes) note();
    groups.forEach((group, i) => {
      if (lists[i].some((item, at) => group.children[at + 1] !== item) || group.children.length !== lists[i].length + 1) group.replaceChildren(group.firstChild!, ...lists[i]);
      group.hidden = !lists[i].length;
    });
  };
  const owners = () => JSON.stringify(draft.rules.map(rule => own(rule) ?? null));
  // Another owner of a check moves its editor, so the list is drawn again. The focus stays in the condition editor.
  const checkName = (id: string) => `${describe(draft, { probe: id })} (${id})`;
  const edited = () => {
    changed(); if (owners() !== drawn) { draw(); return; }
    place(); for (const option of root.querySelectorAll<HTMLOptionElement>(".checks option")) option.textContent = checkName(option.value);
  };
  const fold = (parent: HTMLElement, title: string, key: object, name: string, fallback: boolean, fill: (body: HTMLElement) => void) => {
    const details = node(doc, "details"), summary = node(doc, "summary", title), body = node(doc, "div"); parent.append(details); details.append(summary, body); fill(body);
    const remember = () => { if (!folds.has(key)) folds.set(key, new Map()); folds.get(key)!.set(name, details.open); };
    details.open = folds.get(key)?.get(name) ?? fallback; details.addEventListener("toggle", () => { if (details.isConnected) remember(); });
    return { details, summary, body };
  };
  const row = (text: () => string, key: object, rule: Rule | undefined, fill: (body: HTMLElement) => void) => {
    const item = node(doc, "div"), label = node(doc, "span"), state = node(doc, "em"); label.className = "text";
    const { summary, body } = fold(item, "", key, "row", false, fill); body.className = "body"; summary.append(label, state);
    rows.push({ key, rule, item, text, label, state }); return item;
  };
  const free = (base: string) => { let i = 1; while (Object.hasOwn(draft.probes, `${base}_${i}`) || draft.rules.some(rule => rule.id === `${base}_${i}`)) i++; return `${base}_${i}`; };
  const freshExpression = (): Expression => ({ probe: Object.keys(draft.probes)[0] ?? "" });
  const editExpression = (parent: HTMLElement, expression: Expression, replace: (value: Expression) => void, depth = 0) => {
    const box = node(doc, "fieldset"); box.className = "expression"; parent.append(box);
    box.append(node(doc, "legend", "Condition"));
    const kind = expression.all ? "ALL" : expression.any ? "ANY" : expression.not ? "NOT" : "Probe";
    const kinds = { Probe: "One check", ALL: "All of these", ANY: "Any of these", NOT: "Not this" };
    field(doc, box, "Match", kind, value => {
      // Another kind keeps the conditions that are there.
      const parts = expression.all ?? expression.any ?? [expression.not ?? expression];
      const next: Expression = value === "ALL" ? { all: parts } : value === "ANY" ? { any: parts } : value === "NOT" ? { not: parts.length === 1 ? parts[0] : expression } : parts.find(part => part.probe !== undefined) ?? freshExpression();
      const before = box.nextSibling; box.remove(); replace(next); editExpression(parent, next, replace, depth);
      const drawn = parent.lastElementChild as HTMLElement; parent.insertBefore(drawn, before); drawn.querySelector("select")!.focus(); edited();
    }, depth >= 32 ? { Probe: kinds.Probe } : kinds);
    if (kind === "Probe") {
      const names = Object.fromEntries([...new Set([expression.probe ?? "", ...Object.keys(draft.probes)])].map(id => [id, checkName(id)]));
      field(doc, box, "Check", expression.probe ?? "", value => { expression.probe = value; edited(); }, names).className = "checks";
    } else if (expression.not) {
      editExpression(box, expression.not, value => { expression.not = value; }, depth + 1);
    } else {
      const children = expression.all ?? expression.any!;
      const list = node(doc, "div"); box.append(list);
      const renderChildren = () => {
        list.replaceChildren();
        children.forEach((child, i) => {
          const part = node(doc, "div"); list.append(part);
          editExpression(part, child, value => { children[i] = value; }, depth + 1);
          part.append(button(doc, "Remove condition", () => { children.splice(i, 1); renderChildren(); add.focus(); edited(); }));
        });
      };
      renderChildren();
      const add = button(doc, "Add condition", () => { children.push(freshExpression()); renderChildren(); edited(); }); box.append(add);
    }
  };
  const editProbe = (box: HTMLElement, probe: Probe) => {
    const edit = (parent: HTMLElement, label: string, key: keyof Probe, choices?: Record<string, string>) => field(doc, parent, label, probe[key] as string | number | boolean ?? "", value => {
      (probe as unknown as Record<string, unknown>)[key] = typeof probe[key] === "boolean" ? value === "true" : ["interval_ms", "timeout_ms", "grace_seconds"].includes(key) ? Number(value) : value;
      edited();
    }, choices);
    switch (probe.type) {
      case "process":
        edit(box, probe.executable ? "Exact executable path" : "Process name", probe.executable ? "executable" : "name");
        edit(box, "WSL distribution (empty for Windows)", "wsl_distribution");
        box.append(node(doc, "p", WSL_RESTART_LIMITATION)); break;
      case "t3": edit(box, "Existing local T3 environment", "local_environment"); break;
      case "power": edit(box, "Power source", "source", { ac: "Plugged in", battery: "Battery" }); break;
      case "http":
        edit(box, "Local HTTP URL", "url"); edit(box, "JSON pointer", "pointer"); edit(box, "Comparison", "operator", comparisons);
        edit(box, "Expected JSON scalar (for example true, 42 or \"ready\")", "value");
        box.append(node(doc, "p", "Only local HTTP endpoints are permitted. Existing credential references are preserved; this editor does not display or accept secrets.")); break;
    }
    fold(box, "Timing and errors", probe, "timing", false, body => {
      edit(body, "Check enabled", "enabled");
      edit(body, "Before the first successful check", "on_startup_unknown", onStartup); edit(body, "After an error", "on_error", onError);
      edit(body, "Delay before release (seconds)", "grace_seconds"); edit(body, "Check every (milliseconds)", "interval_ms"); edit(body, "Timeout (milliseconds)", "timeout_ms");
    });
  };
  const drop = (action: () => void) => { action(); changed(); draw(); root.focus(); };
  const controls = (element: HTMLElement) => [...element.querySelectorAll<HTMLElement>("summary, input, select, button")];
  function draw(before = placed()) {
    const active = doc.activeElement as HTMLElement, holder = draft.rules.find(rule => parts.get(rule)?.contains(active)), at = holder ? controls(parts.get(holder)!).indexOf(active) : -1;
    rows = []; notes = []; parts.clear(); drawn = owners();
    for (const rule of draft.rules) {
      const id = own(rule), text = () => describe(draft, rule.when);
      const probe = id === undefined ? undefined : draft.probes[id], info = node(doc, "p");
      const item = row(text, rule, rule, body => {
        body.append(info);
        fold(body, "Edit", rule, "edit", false, box => {
          field(doc, box, "Rule ID", rule.id, value => { rule.id = value; edited(); });
          if (probe) editProbe(box, probe);
          parts.set(rule, fold(box, "Combine with other checks", rule, "combine", !probe, part => editExpression(part, rule.when, value => { rule.when = value; })).body);
        });
        body.append(button(doc, "Delete rule", () => drop(() => {
          const last = own(rule); draft.rules.splice(draft.rules.indexOf(rule), 1); if (last !== undefined) delete draft.probes[last];
        })));
      });
      const toggle = field(doc, item, "Rule enabled", rule.enabled, value => { rule.enabled = value === "true"; edited(); });
      rows.at(-1)!.refresh = known => {
        const check = !(known ?? draft.settings).monitoring ? "rule checks are turned off in Settings." : !probe ? "" : probe.enabled ? `checked every ${probe.interval_ms / 1000} seconds.` : "this check is turned off.";
        const about = `${!check ? "Uses the checks that are listed below." : known ? check[0].toUpperCase() + check.slice(1) : `After a save: ${check}`} ID: ${rule.id}`, name = `Rule enabled: ${text()}`;
        if (info.textContent !== about) info.textContent = about;
        if (toggle.getAttribute("aria-label") !== name) toggle.setAttribute("aria-label", name);
      };
    }
    const owned = new Set(draft.rules.map(own));
    for (const [id, probe] of Object.entries(draft.probes)) if (!owned.has(id)) row(() => describeProbe(probe), probe, undefined, body => {
      const info = node(doc, "p"); body.append(info); notes.push(() => { info.textContent = `Rules can use this check.${probe.enabled ? "" : " It is set to off."} ID: ${id}`; });
      fold(body, "Edit", probe, "edit", false, box => editProbe(box, probe));
      body.append(button(doc, "Delete check", () => drop(() => { delete draft.probes[id]; })));
    });
    groups.forEach(group => group.replaceChildren(group.firstChild!));
    empty.hidden = draft.rules.length > 0; root.replaceChildren(empty, ...groups); place(before ?? new Map());
    if (holder) controls(parts.get(holder)!)[at]?.focus();
  }
  const named = (): [string, object][] => [...draft.rules.map((rule): [string, object] => [`rule ${rule.id}`, rule]), ...Object.entries(draft.probes).map(([id, probe]): [string, object] => [`check ${id}`, probe])];
  const before = new Map<object, number>();
  if (memory) for (const [name, key] of named()) {
    const open = memory.folds.find(([other]) => other === name), group = memory.groups?.find(([other]) => other === name);
    if (open) folds.set(key, open[1]); if (group) before.set(key, group[1]);
  }
  draw(before);
  if (memory?.row) { const key = named().find(([name]) => name === memory.row)?.[1], row = rows.find(row => row.key === key); if (row) (controls(row.item)[memory.at] ?? controls(row.item)[0]).focus(); }
  return {
    // What the user opened and where the focus is, by name, for a list with another copy of the configuration.
    memory: (): Memory => {
      const names = named(), groups = placed(), row = rows.find(row => row.item.contains(doc.activeElement));
      return { folds: names.flatMap(([name, key]): [string, Map<string, boolean>][] => folds.has(key) ? [[name, folds.get(key)!]] : []), groups: groups && names.flatMap(([name, key]): [string, number][] => groups.has(key) ? [[name, groups.get(key)!]] : []),
        row: names.find(([, key]) => key === row?.key)?.[0], at: row ? controls(row.item).indexOf(doc.activeElement as HTMLElement) : -1 };
    },
    update: (next: RuleState[]) => { states = next; place(); },
    add: (kind: "http" | "power" | "group") => {
      if (draft.rules.length >= 256 || kind !== "group" && Object.keys(draft.probes).length >= 256) { message("The configuration already contains the maximum number of checks or rules."); return; }
      if (kind === "group" && !Object.keys(draft.probes).length) { message("Add a rule with one check first. Then you can combine checks."); return; }
      const id = free(kind === "group" ? "rule" : kind), rule: Rule = { id, enabled: true, when: kind === "group" ? { any: [freshExpression()] } : { probe: id } };
      const probe: Probe = { type: kind, enabled: true, on_startup_unknown: "wait", on_error: "retain", grace_seconds: 60, interval_ms: 5000, timeout_ms: 2000 };
      if (kind === "http") Object.assign(probe, { url: "http://127.0.0.1:8080/", pointer: "", operator: "equals", value: "true" });
      if (kind === "power") probe.source = "ac";
      if (kind !== "group") draft.probes[id] = probe;
      draft.rules.push(rule); folds.set(rule, new Map([["row", true], ["edit", true]])); message(""); changed(); draw();
      (rows.find(value => value.rule === rule)!.item.querySelector("details details input") as HTMLElement).focus();
    },
  };
}
