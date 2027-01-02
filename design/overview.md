# SnooZap design overview

Status: current requirements, architecture and detailed-plan reviews are clean,
including the three-part 9.1 split.
The architecture and selected UX are owner-approved, including the amended
WSL process-check policy: skip an observed stopped distribution, accept the
rare restart race, and never automatically shut it down. See
[WSL evidence and decision](supporting/implementation-plan/wsl-lifecycle-evidence.md)
and [rename provenance](supporting/rename-notes.md). Original reviews remain
historical evidence; current helper-owned proofs bind the reviewed bytes.
The owner approved implementation and checkpoint commits under the retained
campaign. Remote reviews and PR-stack publication remain selected. The Windows
console, probes, desktop setup and startup slices through 8.3 are complete in
the campaign. The TUI is split into 9.1.1, 9.1.2, 9.1.3 and 9.2. Merges and
release publication are not authorized.

Keep the local computer awake for selected work, with immediate manual controls
and clear reasons. Build Windows first, then Mac, then Linux. An optional
feature wakes other SnooZap computers on the same network, without a network server.
See [requirements](requirements.md).

The [architecture](high-level-design.md) uses one local Go engine, native power
adapters, a Wails tray/window and Bubble Tea TUI. Local process/T3/HTTP/power probes
share AND/OR/NOT rules and defensive per-probe failure policies. The selected
[UX](supporting/high-level-design/ux-design.md) makes Stay awake and timed controls
usable without setup; status distinguishes selected mode from effective holds.

The [implementation plan](implementation-plan.md) defines internal contracts and
uses [one ordered slice inventory](slices.json). Shared engine and full Windows
work precede Mac investigation/port/closed-lid verification, then Linux. Estimates
count final incremental nonblank physical production/test lines, not edit churn.

Next step: deliver 9.1.1, which stops an attached terminal session from sending
commands to a replacement owner. 9.1.2 then adds the basic terminal screen and
9.1.3 adds its controls, timer entry, Probes and History. 9.2 follows with bounded
configuration editing. A saved draft of the TUI code is reused where it fits; no
TUI code is delivered yet. The same owner check for the desktop app is separate
work after 9.1 and must be complete before the Windows release.

Windows delivery is in progress. Full-project readiness remains partial because the Mac closed-lid mechanism is owner-deferred.
Complete native Windows/WSL acceptance before real-Mac investigation. Obtain the
Mac mechanism/privilege/installation decision and affected review before its
dependent implementation. Complete Mac acceptance before Linux. The complete agreed project
remains in scope; no release publication or hardware acceptance is implied.

<!-- awd:slice-table:start -->
| Status | Slice ID | Short description | Production lines | Test lines |
| --- | --- | --- | ---: | ---: |
| ✅ Done | `snoozap/1` | Usable Windows manual console control | 650–950 | 700–1,100 |
| ✅ Done | `snoozap/2` | Application rules, battery and timed controls | 800–1,200 | 1,100–1,650 |
| ✅ Done | `snoozap/3` | Safe settings, credentials and diagnostics | 650–1,000 | 550–900 |
| ✅ Done | `snoozap/4` | One per-user owner and local command interface | 650–1,000 | 650–1,000 |
| ↪ Replaced | `snoozap/5` | T3 OAuth and local Windows/WSL probes | 1,000–1,500 | 1,000–1,600 |
| ✅ Done | `snoozap/5.1` | T3 OAuth and local Windows/WSL probes | 1,000–1,500 | 1,000–1,600 |
| ↪ Replaced | `snoozap/6` | Typed HTTP checks and probe scheduling | 450–700 | 550–850 |
| ✅ Done | `snoozap/6.1` | Typed HTTP checks and probe scheduling | 450–700 | 550–850 |
| ↪ Replaced | `snoozap/7` | Tray and status window usable without setup | 650–1,000 | 500–800 |
| ✅ Done | `snoozap/7.1` | Direct native tray controls sharing the existing runtime | 450–650 | 350–550 |
| ✅ Done | `snoozap/19` | Cross-platform build and automated test CI | 30–60 | 100–180 |
| ↪ Replaced | `snoozap/7.2` | Accessible status window using the delivered tray and Service | 400–650 | 350–550 |
| ✅ Done | `snoozap/7.2.1` | Accessible status window with exact-origin Service isolation | 450–750 | 450–750 |
| ↪ Replaced | `snoozap/8` | Add T3/apps, edit rules and inspect history | 850–1,350 | 700–1,100 |
| ✅ Done | `snoozap/8.1` | Edit rules, settings and safe history in the desktop | 650–950 | 600–900 |
| ↪ Replaced | `snoozap/8.4` | Reject stale desktop configuration saves | 120–260 | 180–360 |
| ✅ Done | `snoozap/8.4.1` | Reject stale desktop configuration saves | 120–260 | 180–360 |
| ↪ Replaced | `snoozap/8.2` | Add local applications and authorize T3 from the desktop | 650–950 | 600–900 |
| ✅ Done | `snoozap/8.2.1` | Add native and WSL application rules from the desktop | 250–350 | 220–330 |
| ↪ Replaced | `snoozap/8.2.2` | Authorize verified local T3 rules from the desktop | 400–600 | 380–570 |
| ✅ Done | `snoozap/8.2.2.1` | Recover complete local T3 setup and retry temporary-secret cleanup | 452–600 | 650–800 |
| ✅ Done | `snoozap/8.3` | Control current-user Windows startup from Settings | 180–300 | 180–300 |
| ↪ Replaced | `snoozap/9` | TUI with the same status and manual controls | 600–950 | 500–850 |
| ↪ Replaced | `snoozap/9.1` | Observed TUI status, controls, history and exact ownership exit | 400–650 | 300–500 |
| ✅ Done | `snoozap/9.1.1` | Bind attached IPC operations to one owner lifetime | 180–230 | 460–650 |
| ✅ Done | `snoozap/9.1.2` | Basic terminal screen: live status, refresh and clean exit | 563–600 | 1,265–1,450 |
| ✅ Done | `snoozap/9.1.3` | Terminal controls, timer entry, Probes and History pages | 133–190 | 344–560 |
| ✅ Done | `snoozap/9.2` | Bounded TUI configuration drafts using existing candidate validation | 200–300 | 200–350 |
| ↪ Replaced | `snoozap/10` | Optional LAN targets and truthful wake outcomes | 850–1,300 | 850–1,300 |
| ✅ Done | `snoozap/10.1` | Found and remembered computers, without a network server | 500–750 | 450–800 |
| ↪ Replaced | `snoozap/10.2` | Wake from CLI, desktop and TUI with truthful results | 450–750 | 400–750 |
| ✅ Done | `snoozap/10.2.1` | Wake from the command line with truthful results | 300–400 | 300–500 |
| ✅ Done | `snoozap/10.2.2` | Computers page in the desktop window and the terminal | 300–450 | 300–500 |
| — Removed | `snoozap/11` | Wake-only page through existing Tailscale Serve | 700–1,100 | 750–1,150 |
| ✅ Done | `snoozap/20` | Attached desktop app never commands a replacement owner | 40–150 | 80–250 |
| ⏳ Pending | `snoozap/21` | Readable desktop window in the approved design | 480–800 | 170–400 |
| ↪ Replaced | `snoozap/12` | Windows portable release and integrated acceptance | 300–550 | 700–1,100 |
| ⏳ Pending | `snoozap/12.1` | Partly done: package, guides, WebView2 message, full run and physical checks are missing | 300–550 | 700–1,100 |
| ⏳ Pending | `snoozap/13` | Mac hardware investigation and owner decision | 0–0 | 0–0 |
| ↪ Replaced | `snoozap/14` | Mac assertions, local services and menu bar | 700–1,100 | 650–1,050 |
| ⏳ Pending | `snoozap/14.1` | Mac assertions, local services and menu bar | 700–1,100 | 650–1,050 |
| ⏳ Pending | `snoozap/15` | Conditional Mac closed-lid implementation | 800–1,600 | 900–1,800 |
| ↪ Replaced | `snoozap/16` | Mac app/CLI and physical platform acceptance | 250–500 | 600–1,000 |
| ⏳ Pending | `snoozap/16.1` | Mac app/CLI and physical platform acceptance | 250–500 | 600–1,000 |
| ↪ Replaced | `snoozap/17` | Linux inhibitors, credentials and desktop integration | 700–1,150 | 650–1,050 |
| ⏳ Pending | `snoozap/17.1` | Linux inhibitors, credentials and desktop integration | 700–1,150 | 650–1,050 |
| ↪ Replaced | `snoozap/18` | Linux release and full-project acceptance | 250–500 | 650–1,100 |
| ⏳ Pending | `snoozap/18.1` | Linux release and full-project acceptance | 250–500 | 650–1,100 |
| | **Project total** | Current slices; replaced parents excluded. | **12,478–19,540** | **14,999–23,830** |
<!-- awd:slice-table:end -->
