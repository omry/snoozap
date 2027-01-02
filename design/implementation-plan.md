---
plan_key: snoozap
slice_convention: hierarchical-v1
slice_inventory: {"executable": false, "path": "slices.json", "sha256": "4ce698c411e7e6e5c3e5f81a339cdee31c5a42ea776b64399eacd09ad1acf1fe"}
---
# SnooZap implementation plan

Status: Windows delivery is owner-authorized under the original remote-review
and PR-stack campaign. Changed slice definitions require reviewed admission, and
completion requires their actual policy and native acceptance gates. The selected
UX and WSL lifecycle decisions remain approved. The Mac closed-lid mechanism is
explicitly owner-deferred; its dependent implementation and Mac completion are
not ready. Linux follows complete Mac delivery. The whole project is not yet
implementation ready. See the overview for delivery progress.

Governing documents: [requirements](requirements.md) and
[architecture](high-level-design.md). Pre-rename approval evidence is retained for their original reviewed bytes.
The name-only revisions and subsequent WSL amendment do not inherit old exact-byte
review stamps; see [rename provenance](supporting/rename-notes.md) and the
[WSL evidence and owner decision](supporting/implementation-plan/wsl-lifecycle-evidence.md).
[Selected UX notes](supporting/high-level-design/ux-design.md) elaborate
the interaction design. The [simulation](supporting/high-level-design/ux-prototype.html)
is context, not production code or native verification. Their wake page, wake-host and
Tailscale parts are superseded by the wake design in the architecture.

The single canonical ordered delivery inventory is [slices.json](slices.json).
It owns slice titles, complete descriptions, dependencies, paths, acceptance and
line ranges. This plan owns the plan key and engineering specification; it does
not embed a second inventory. [Overview](overview.md) is the short front page.
[Engineering evidence and estimate basis](supporting/implementation-plan/engineering-evidence.md)
records inspected prerequisites and uncertainty.

## Engineering baseline and delivery gates

The product is the Go module `github.com/omry/snoozap`. Its exact pins are Go 1.26.10, Wails v3.1.0, Bubble Tea v2.1.1 via
`charm.land/bubbletea/v2`, and official MCP Go SDK v1.8.0. Use standard Go HTTP,
JSON, contexts and tests, plus native platform calls behind build constraints.
Pin other direct native/discovery dependencies at implementation after API/source
inspection and record them in go.mod/go.sum. No floating `latest` in reproducible
builds. Validate the selected versions together before product integration; a
load-bearing incompatibility returns to the affected architecture decision.

The first Windows delivery candidate is Windows 11 x64, standard user, native
T3 or a locally running supported WSL distribution, and Edge WebView2 for desktop.
Verify ARM64 separately before claiming support. This is a verification target,
not a promise that every Windows/NIC/power model works. Record S3 and Modern
Standby AC/DC separately. Console-only builds exclude Wails/webview dependencies.
The full public OS/hardware support matrix is populated from actual acceptance,
not from successful cross-compilation. Mac versions/hardware and Linux desktops
are selected and tested in their phases before support claims.

Windows completes every agreed Windows journey, including optional wake, before
Windows is delivered and before Mac product code starts, unless a reviewed plan
change moves the open part of 12.1. By owner decision of 2027-01-02 the Mac
investigation (slice 13) runs earlier. Mac completion includes required closed-lid
work under declared conditions before Linux implementation begins. A temporarily
unavailable test machine does not justify marking a platform delivered. Do not ship
an early Linux helper for the media PC. WSL integration is part of Windows.

## Code ownership and interfaces

Use one shared engine and a small set of native adapters. Avoid a service bus,
plugin ABI, scripting runtime or a second daemon. Neither the desktop framework
nor the TUI owns an independent copy of observations or holds.

| Module | Responsibility and dependency direction |
| --- | --- |
| `internal/model`, `internal/config`, `internal/history` | Shared values, strict config, safe persistence and bounded diagnostics; no UI imports |
| `internal/engine` | Single event owner, policy, rules and scheduling; depends on adapter interfaces |
| `internal/probe` | Process/T3/HTTP/power checks; reports observations, never requests sleep prevention |
| `internal/platform/{windows,darwin,linux}` | Native power, battery, current-user processes, credentials and lifecycle |
| `internal/ipc`, `internal/cli` | User-restricted attach/control protocol and approved CLI shapes |
| `internal/desktop`, `frontend` | Wails tray/window and bundled UI; calls the local service |
| `internal/tui` | Bubble Tea views/input; same service or attached IPC client |
| `internal/wake` | Optional finding, remembering and waking of other SnooZap computers; no listening socket |
| `internal/app` | Shared Windows runtime composition extracted from the existing console entry point; uses engine, probes, platform and IPC, with no desktop imports |
| `cmd/snoozap`, `cmd/snoozap-tray`, `build`, `docs` | Native entry points, reproducible packaging and shipped instructions |

Define internal Go interfaces with these responsibilities. Concrete wire DTOs
remain separate from OS handles and credentials:

```go
type Probe interface {
    Check(context.Context) Observation
}
type PowerBackend interface {
    SetRequired(context.Context, bool) error
    Close() error
}
type CredentialStore interface {
    Read(context.Context, CredentialRef) ([]byte, error)
    Write(context.Context, CredentialRef, []byte) error
    Delete(context.Context, CredentialRef) error
}
type Service interface {
    Snapshot(context.Context) (Snapshot, error)
    Execute(context.Context, Command) (CommandResult, error)
    Subscribe(context.Context) (<-chan Snapshot, error)
}
```

Inject Clock/Timer, process inventory, system-power reader, network selector,
credential store, opener and MCP/HTTP clients. Native OS resources never enter
status JSON. Only the composition layer selects implementations. Tests can drive
state without sleeping or invoking a real OS power request.

## Serialized state and observation lifetime

The engine goroutine owns config generation, monitoring epoch, observations,
rule hold memory, manual mode/deadline, battery guard and the
last native request result. Adapter workers return immutable results tagged with
probe ID, config generation and epoch. Discard obsolete results after edits,
disable/re-enable or shutdown. Snapshot sequence numbers increase monotonically
within one runtime; clients replace snapshots atomically and can reconnect for
a complete current snapshot. A slow subscriber receives the latest snapshot,
not an unbounded event backlog.

Poll every enabled probe immediately on enable, then at its configured interval.
Limit total concurrent checks to eight and at most one per probe. Scheduled work
that is still running is not duplicated. Every poll has a context timeout; shared
T3 connection setup has a separate two-minute interactive deadline and cancel
path. An authorization page can remain open, but it cannot turn into an infinite
poll or retain an OAuth callback listener after cancellation. Use bounded retries
for transient connection setup only; observations do not hide a failed attempt.

An observation contains activity, completed-at, last-success-at, error category,
config generation/epoch and success history. First failed observation starts the
failure episode; continued failures do not extend release-after grace. A completed
successful observation resets it. Scheduling starvation or a check that ignores
cancellation produces unknown rather than leaving an old active result fresh
forever. The engine owns the deadline even if an adapter worker misbehaves; cap
abandoned workers and stop scheduling a wedged adapter until reset.

On resume, invalidate observations and reconcile mode expiry and fresh battery
state before acquiring. Preserve existing rule-hold memory only under approved
retention semantics during refresh. No old observations are restored on process
restart. Editing a probe resets affected observations/rule history, not unrelated
rules or a manual timer. Monitoring off cancels checks and automatic holds;
turning it back on starts a fresh epoch.

## Rule evaluation and hold controller

Evaluate a rule into `(truth, uncertaintyContributors)`. A known result has no
uncertainty contributors. A leaf unknown contributes its probe ID. NOT preserves
unknown contributors. ALL returns false if any child is false; otherwise unknown
with the union of unknown children, otherwise true. ANY returns true if any child
is true; otherwise unknown with the union, otherwise false. This also specifies
mixed nested expressions without an exponential expansion into all possible
worlds. De-duplicate repeated probe references when applying policies.

For each enabled rule retain a separate prior hold bit. True sets it; false
clears it. Unknown with an existing hold retains only while every contributor's
on-error policy permits retention. An expired release-after contributor clears
that rule hold. Unknown without an existing hold can acquire startup protection
only if all contributors have never succeeded in this epoch and all select
startup hold. A probe that previously succeeded cannot regain startup status
merely because it fails again. A different confirmed rule remains sufficient.

Reconcile in this order on every relevant event:

1. Expire a manual deadline and return to Auto if due.
2. Evaluate current observations/rules and update per-rule hold memory.
3. Determine causes: manual awake, or in Auto any rule hold.
4. Apply Allow sleep and the battery guard to every cause.
5. Call the native backend only when required state changes, or after a known
   resource-loss/resume event requiring reacquisition.
6. Publish desired request, API acceptance, reasons and known platform limits.

Repeated snapshot reads must not increment Windows power request counts. Release
attempts and errors remain observable; close the native handle on shutdown even
when an explicit clear fails. Retry an operational native failure with bounded
backoff (one, two, five, then thirty seconds), cancelled immediately by a release
or shutdown. Retries repair a failed native call; they do not renew a successful
request to bypass Modern Standby policy.

Manual deadlines use an elapsed-time clock that includes suspend, paired with a
wall timestamp for display. On Windows use a suspend-inclusive native clock;
other ports provide its equivalent. Reconcile missed expiry immediately after
resume. Changes to calendar time cannot extend a duration. Timers are in-memory,
replace the previous timer, and reset to Auto after runtime exit. Battery floor
and recovery use fresh telemetry, including confirmed battery absence; errors
on a battery-capable machine block holds. Preserve why a requested manual hold
is suppressed in the snapshot.

## Configuration, storage and credentials

Use the HLD version-1 schema and defaults unchanged. Decode with duplicate-key
checking and strict per-type fields, bounded to 1 MiB config, 256 probes, 256 rules,
32 expression levels and 4096 expression nodes. These are parser/resource bounds,
not a new rule language. Reject invalid refs, ambiguous operators, empty groups,
unsupported schema and incompatible fields before any candidate becomes active.
Compare JSON numbers with exact decimal semantics for scalar ordering/equality;
do not round all input through float64 or coerce strings/booleans into numbers.

Windows uses a current-user local-app-data folder with a restrictive ACL; Unix
ports use user config/data paths, private directories and regular files with
0600 mode. Reject symlink/reparse redirection for protected state and credential
bindings. Separate config, machine-local environment bindings and remembered
wake targets. The runtime is their sole writer. Manual modes, observations,
history and wake results are not persisted. No database is required.

Validate the entire candidate, write a same-directory temporary file with private
permissions, flush it and atomically replace the destination using the native
platform operation. Activate the new generation only after persistence succeeds.
A persistence failure leaves the old valid config active. Save the previous file
for explicit schema migrations; none exists yet. Unknown schema does not silently
reset to defaults. Startup with unreadable/invalid config reports the problem,
allows direct manual controls through an empty validated engine configuration,
and does not overwrite the invalid file or create an implicit rule.

Store OAuth/token/header material only in Windows Credential Manager, macOS
Keychain or Linux Secret Service through a narrow adapter. Config references are
opaque local IDs. Tokens are never placed in command arguments, environment dumps,
IPC status, browser assets, exported config or logs. Failure to store credentials
aborts credentialed setup; there is no plaintext fallback. Setup writes a binding
only after identity validation and credential persistence. On cancelled/failed
setup delete temporary secrets. Export carries IDs without endpoint binding or
secret material; import requires local rebinding. Delete removes the associated
binding and credentials without affecting another probe's shared reference.

History records only the HLD's safe fields, using separate 500-entry rings. Build
safe diagnostic values at the adapter boundary instead of logging raw errors and
trying to redact later. URLs stored in history contain no userinfo, query or
fragment; OAuth paths/codes, headers and response payloads never enter records.
Untrusted names are rendered as text, and terminal control sequences are escaped.

## Local ownership, IPC and frontend bridge

Windows singleton identity is the current-user SID, independent of data-dir.
Use a named mutex plus a local-only named pipe protected for that SID; deny remote
pipe clients. The owner creates protected resources before accepting control.
A crashed owner releases kernel resources; no stale lock-file takeover is needed.
Unix ports use a private user runtime directory, lock and socket with peer UID
verification. A second start attaches/focuses or reports the existing owner; it
cannot create another hold. Failure to identify the owner is an error, not a
reason to spawn a replacement.

Use length-prefixed UTF-8 JSON with a maximum 1 MiB frame and an internal protocol
version of 1. Requests contain request ID, version, operation and typed arguments;
responses contain the matching ID and result or bounded error. Allow only the
approved local command set and setup/test operations. Mutating commands have
connection-local de-duplication IDs; reconnecting clients resolve uncertain
results through the current snapshot rather than silently replaying a mutation.
A version mismatch gives an upgrade message and never starts a competing owner.

The desktop owner can call Service directly; when a headless owner already exists
it uses the same restricted IPC. Wails exposes only the fixed local bridge methods,
not arbitrary file reads, shell or network dispatch. Bundle trusted assets and
load scripts, styles and other resources only from the app's exact origin.
The owner accepted an application-level isolation boundary for stock Wails
v3.1.0 after native Windows probes demonstrated both cross-origin bridge access
and an effective supported middleware guard. On Windows the trusted origin is
exactly `http://wails.localhost` (default HTTP port); arbitrary localhost names,
ports, `file:` and opaque origins are not trusted. Before every privileged
request, require the expected origin, method, route and typed operation; reject
missing or different origins and cross-origin simple requests before dispatch.
Do not rely on CORS response filtering, browser Fetch Metadata headers, a
window ID or a JavaScript navigation handler as authorization. Expose only the
fixed local Service bridge; validate arguments in Go. Render external labels
and diagnostic text as text, never executable HTML. Use a restrictive CSP.

Private snapshots must be returned only to authorized requests. Do not push
private state through `ExecJS` or broadcast events into a window that may have
navigated; use guarded view requests against the existing Controller snapshot.
Avoid automatic replay of an uncertain mutation. Open approved sign-in links
through the system browser after validation. Go callbacks/commands cross to
Wails' UI thread using its supported dispatch. View requests stop with the view.
TUI output/input never blocks the engine or native shutdown.

Host-enforced navigation and popup rejection is explicitly deferred hardening.
Best-effort prevention of links, forms, popups and file/URL drops remains useful,
but does not establish a native veto. A navigated external document may still
replace or imitate the UI; it must not gain Service access or private state.
Native acceptance must prove legitimate commands still work and external GET,
simple POST, frame and navigated-page requests cannot call the bridge or obtain
private snapshots. Review host-to-page data delivery separately from RPC.

- [ ] When a suitable stock Wails release provides stronger navigation/popup
  restrictions, adopt and validate them on each delivered platform. Retain the
  exact-origin Service boundary; remove redundant best-effort handlers when
  the native policy covers their invariant. No fork is part of this decision.

The tray is delivered first as native quick-menu controls, followed by the
bundled status window. Both cuts use the existing Service and Windows owner;
extract console startup and balanced cleanup once into `internal/app/windows.go`.
Keep the console dependency graph free of Wails and webview packages. The tray
attaches through the existing IPC when a console owns the runtime. Use Wails
UI-instance activation only to open or focus its current-user tray/window; do
not interpret second-instance arguments as Service commands or trust them as
credentials. Native engine singleton and command authorization remain the
existing Windows owner and IPC.

Slice 7.1 is usable through its native menu: Stay awake, the 15-minute, 1-hour
and 4-hour presets, Auto and Allow sleep. Until the window cut exists, primary
click and repeated tray launch open that menu. The revised status-window leaf
7.2.1 replaces the original unimplemented 7.2 contract and completes the selected
Open SnooZap and Custom… actions through the same bundled status window; do not
build a second duration-entry form for the intermediate cut. Custom… opens or
focuses the window's duration field. Accept the existing CLI/IPC positive duration
syntax and Service bound. Invalid input keeps focus and shows
an error; cancellation preserves the running mode and deadline. Submit one mode
command only after valid confirmation, then render the returned snapshot.
Check custom entry from both tray and window, cancellation, invalid and overflow
input, replacement and expiry, including an attached console owner. Parent 7 is
complete only after 7.2.1 passes these checks and the full parent acceptance,
with host navigation enforcement deferred under the explicit decision above.

Compile the status TypeScript at build time using pinned development tooling in
`frontend/package.json` and its lockfile. `frontend/assets.go` embeds the local
HTML, CSS and generated status JavaScript. Generated frontend output and installed
development dependencies are ignored build products and are regenerated for
validation. Ship neither a Node server nor runtime access to development files.
The status-window slice also owns the necessary CI frontend integration:
use an exact Node/tooling version, immutable setup-action pin and lockfile-based
install, then compile and test the frontend before Go formatting, vet, tests
and builds on all three CI platforms. Retain a clean-checkout build check so
ignored generated assets cannot mask a missing build prerequisite.
The native tray cut owns its runtime integration and lifecycle tests once; the
status-window cut adds its view, bridge and accessibility checks. Reused runtime
code moved out of the console is not counted again as new delivered foundation.

## Probe-specific engineering

**Windows processes.** Use native process enumeration and token SID filtering,
with exact executable-path or explicit process-name matching. Normalize Windows
path spelling/case through native APIs; never use command-line substring matches.
A process disappearing during lookup is a normal race, but inaccessible matching
candidates or incomplete enumeration makes the result unknown. A complete empty
set is inactive. Keep other-user activity and full process arguments out of the UI.

**WSL processes.** Enumerate distributions and running status through fixed
`wsl.exe` operations. Bind to a particular registered distribution and its default
user's numeric UID. Immediately before each fixed `/usr/bin/id` or `/usr/bin/ps`
execution, obtain a current running-state result for that distribution. If it is
stopped, missing or enumeration fails, launch no inspection command and report
unknown. Use argument arrays and no shell/user template.
The check and execution are not atomic: a distribution can stop between them,
and `wsl.exe` can restart it. This owner-approved race is a declared limitation,
not proof of an absolute no-start guarantee. Do not add a resident WSL helper or
private COM path to avoid it. Never terminate a distribution after inspection;
there is no reliable exclusive-start ownership, and another user action or
application may already depend on it. Do not claim SnooZap caused a restart from
running-state samples alone. Show the best-effort skip/restart limitation during
WSL application selection and in its settings. T3 polling continues through its
existing authenticated local endpoint without process-inspection launches.
For name checks read only `comm`; for path checks read only `exe`, one complete
field per line. Bound output and reject malformed/truncated/unrepresentable
records. Verify procps availability and semantics in the Windows/WSL acceptance
fixture; missing capability is unknown. A stopped or missing distribution is a
visible unavailable source, not proof that all monitored work ended. Verify both
paths: an observed stopped distribution receives no inspection launch; a
controlled stop after a running result may restart it, with no automatic
termination or false no-start claim. The native isolated lifecycle experiment
and exact owner approval are retained in the linked evidence; product acceptance
must still verify the implemented preflight, fixed commands and UI explanation.

**T3.** Use streamable HTTP MCP and supported OAuth discovery/PKCE, callback state
validation and a random loopback callback port. Request/verify read-only access.
Use the endpoint selected by local setup, never connected remote environments.
Validate an environment/server identity through the supported API and local
endpoint ownership, including WSL/native port collision checks; store it with
the binding. If the current T3 interface cannot prove which local environment
answered, stop setup and return the integration choice to HLD. Do not add a
silent database scrape or executable-script fallback.

Query only the thread-list metadata needed for activity. Include all projects,
subagents and busy statuses from the HLD. A valid nonempty busy result is active;
a complete empty result is inactive. Follow pagination to prove emptiness when
client-side filtering is necessary; truncated/incompatible answers are unknown.
Pin the verified T3 tool schema in adapter contract fixtures. Revocation, expiry,
unreachable transport and unknown schema report bounded unknown. Do not auto
request stronger permissions or prompt repeatedly while polling. Reconnect is an
explicit user setup action. A live MCP connection does not itself prove activity.

Slice 6.1 retains Slice 6's HTTP/power behavior and acceptance with explicit
configuration, Windows composition and native acceptance ownership. It replaces
the inline probe resolver with the built-in registry while reusing the existing
engine scheduler and native power/process/T3 adapters.

**HTTP.** Validate every actual TCP destination as loopback using a custom dialer;
disable environment proxies and redirects. Resolve localhost explicitly and
reject nonloopback resolved addresses before sending credentials. Validate header
names/values and forbid overriding routing headers such as Host. Require 2xx,
limit response to 1 MiB, use typed JSON Pointer and exact scalar comparisons.
Missing pointer is inactive for exists and unknown for other operations. Decode
errors, type mismatch and invalid TLS remain unknown; never disable TLS checking.

**Power source.** Reuse the native system-power reader; do not query another
frontend's cached interpretation. Confirmed source is active/inactive per selected
AC/battery condition. Unknown power data is an unknown probe and separately
triggers the battery guard where the machine is battery-capable.

## Desktop and text behavior

Implement the selected UX with native tray quick commands, a compact default
Status view and Rules/History/Computers/Settings. Shared view-model derivation owns wording
for activity, desired hold, API acceptance, manual countdown and suppression
reasons. Preserve focus, input drafts and expanded details while new snapshots
arrive. No per-second whole-window replacement. Follow system theme, scaling,
keyboard focus and accessibility semantics. Status changes are live-readable
without announcing every poll.

Add T3/app/HTTP flows submit validated config through Service. External sign-in
belongs to the system browser; no credential entry inside the embedded window.
A Test check is observational, does not enable a rule or acquire a hold and cannot
become a second background scheduler. Setup must preserve current manual mode
and timer. Editing rules uses the exact approved ALL/ANY/NOT grammar. First
launch has no implicit rule. Manual control needs no setup: the window opens on its
Status page, which has the modes and the timer, and the tray menu has them too.

Desktop setup is delivered in two independently testable leaves under replaced
slice 8.2. Slice 8.2.1 owns native/WSL application selection and the shared bounded
owner/IPC/bridge setup and one-shot Test plumbing. It retains 8.1 and requires 8.4.1
before implementation. Slice 8.2.2 follows 8.2.1 and adds verified local T3 setup,
system-browser authorization and protected credential/binding lifecycle using
that plumbing. Both preserve drafts, configuration revisions and manual timers;
observational Test never enables a rule or acquires a hold. Slice 8.3 follows
8.2.2. The replaced 8.2 entry retains its original admitted intent for history;
its children own the delivered behavior and divide its existing line envelope
without counting shared plumbing twice.

Tray primary click opens/focuses the window; secondary/keyboard invocation shows
quick controls. Close hides; Quit stops all owned runtime work. Autostart is
explicit opt-in, current-user only, and cleared when disabled. Do not change
Windows taskbar pin preferences. A foreground TUI owner exits cleanly on q;
an attached TUI detaches without stopping protection. Shortcut letters become
ordinary text inside editing dialogs.

Slice 9 is delivered in four independently testable leaves, in this order.
Slice 9.1 is replaced by 9.1.1, 9.1.2 and 9.1.3; slice 9.2 follows 9.1.3.

- Slice 9.1.1 binds an attached IPC client to the one owner lifetime that it
  verified first. It never sends an operation to a replacement owner.
- Slice 9.1.2 adds the terminal session, foreground and attached lifetime, live
  observed status, refresh and clean exit. It owns the existing CLI integration
  and the exact Bubble Tea v2.1.1 module pin. It has no controls.
- Slice 9.1.3 adds manual and timed controls, timer entry, and the Probes and
  History pages.
- Slice 9.2 adds bounded configuration drafts using the same candidate validation
  and exact configuration-revision precondition. A lost save reply is
  unconfirmed; refresh configuration and its revision before an explicit retry,
  without automatic replay or rollback.

All four use the existing Service; terminal rendering never owns policy or blocks
native shutdown. The leaves divide the replaced 9.1 contract as follows:

| Replaced 9.1 check | Owning leaves |
| --- | --- |
| Snapshots agree with desktop and CLI in every mode, unknown source and failure | 9.1.2 for status; 9.1.3 on every page and after mode changes |
| Foreground exit releases the owned runtime and holds; attached exit only detaches | 9.1.2; 9.1.1 and 9.1.3 for a replaced owner |
| Resize, keyboard, non-TTY, error paths and disconnect change no policy | 9.1.2; 9.1.3 for its own keys and pages |
| Timer entry takes shortcut letters as text and sends nothing before confirmation | 9.1.3 |

Each leaf is limited to 750 physical production additions plus deletions. Stop
and replan a leaf that would exceed this limit. This limit applies only to these
four leaves. [Measured prototypes](supporting/implementation-plan/engineering-evidence.md#slice-91-draft-and-prototypes) raised the
Slice 9 envelope from 600–950 production and 500–850 test lines to 1,076–1,320
and 2,269–3,010. The replaced 9 and 9.1 entries preserve their original admitted
intent.

The desktop app attached to an existing owner still uses a client without this
owner check. The owner decided that this is separate work after 9.1 and that it
must be complete before the Windows release. Slices 9.1.1–9.1.3 do not resolve it.
This is a release gate: do not accept slice 12.1 or call Windows delivered until a
reviewed slice has added this check to the desktop app. Slice 20 adds it, and slice
12.1 depends on slice 20.

Slice 21 gives the desktop window its final look. On 2027-01-02 the owner saw the
delivered window, found it ugly and crowded, and approved a clickable example with five
pages. The page order then follows the selected UX design, which the delivered window did
not: Status is the first page, the page buttons are at the top, and setup is not on the
Status page. Two parts of the UX design change by the approved example: the control that
turns rule checks on or off stays on Settings, and the results of the checks are on Rules
and History instead of a list on Status. The names and the chat count in the example are
samples. A T3 rule shows only its state, and a web rule reads as its address and
comparison, because the configuration has no other name. The History sentences are samples
too: a line states only what its record contains, without a duration or a cause that the
record does not have. The reported limitations stay reachable on Status. The rules of this
design are:

- One line for each rule, as a sentence that is made from its checks. The editor of a rule
  opens below its line. A rule that has one check and no condition group owns this check
  if no other rule uses it: the check is edited and deleted with the rule. All other checks
  have their own group at the end and stay when a rule is deleted.
- The result of a rule comes from the status snapshot that the window already polls. There
  is no second poll. A new rule, or a rule whose checks were changed, shows no result before
  it is saved. Unknown, retained and startup results have their own group, never the group of
  inactive rules. No result is shown while the window holds an older configuration.
- An automatic hold names its rules in the same words when each of them is confirmed active
  and saved in the loaded configuration. Retained and startup holds keep their own text.
  A manual choice uses the words of the approved example. Allow sleep also keeps the
  explanation that it does not put the computer to sleep now. Other reasons stay as the
  owner process wrote them.
- Save and Discard stay hidden until there is something to save or to repair. The status
  snapshot has the configuration revision. When it differs from the loaded one, the window
  loads the configuration again, but never over unsaved changes or an open setup.
- Status changes stay spoken. Results that change in the list are not spoken one by one.

Slice 21 comes after slice 20 and before the merge of the Windows work. The inventory does
not list it as a dependency of slice 12.1, because issued intent is not rewritten. Do not
accept slice 12.1 before slice 21 is complete: its journeys use this window.

## Waking other SnooZap computers

On 2027-01-01 the owner decided that a running SnooZap wakes other SnooZap computers
itself and accepts no wake request from the network. Slice 11 (the remote wake page)
and the LAN listener of slice 10 are removed. Slice 10 is replaced by 10.1 and
10.2, and 10.2 by 10.2.1 and 10.2.2.
A security review of the concept preceded this decision. Its accepted results are in
the rules below.

Slice 10.1 finds and remembers computers. Slice 10.2.1 wakes them, observes the
outcome and serves the command line. Slice 10.2.2 adds the Computers page to the
desktop window and the terminal. The split keeps each review small: 10.1 needed about
1,400 production lines instead of the forecast 500 to 750, mainly for Windows network
and callback code. The last acceptance item of 10.2.2, a physical computer that wakes,
was not passed. On 2027-01-02 the owner deferred it to slice 12.1. All three slices use
the HLD rules without additions:

- The runtime owner is the only component that announces, finds, remembers and
  wakes. CLI, desktop and TUI use local IPC.
- Machine-local wake state is one private file beside the other protected state. It
  holds the installation ID, the announce setting, the enabled networks and the
  remembered computers. It is not part of the portable configuration or its export.
- Identify a network by the network identity that Windows supplies for the connected
  profile, together with the adapter. Exclude loopback, VPN, tunnel, WSL and other
  virtual adapters. If several eligible adapters are connected, use the wired one. If
  more than one remains, or the identity is missing, wake is unavailable with a visible
  reason. A common private address range is not evidence of the same network.
- Stop announcing and finding at once when the network changes, is disabled, or the
  runtime stops. Nothing is announced on a network that is not enabled.
- Use the Windows DNS-SD functions. Prove first, on a standard-user Windows account
  with the default firewall, that they announce, find and send without a firewall prompt or
  rule, can be limited to one adapter, tell a fresh answer from a cached record, and
  announce again after resume. If any part fails, stop and return to the owner. Do not add an mDNS library.
- Validate each received record before it is used: required keys, lengths, ID and
  address formats, and the receiving interface. Limit the rate of changes that reach
  the runtime. Received data is never logged in full.
- A remembered computer that stops announcing is shown as not seen, not as asleep.
- Only the owner process creates a packet, only for a remembered computer on the
  current enabled network. There is no automatic retry.

Later platforms reuse `internal/wake` and add only their native network identity,
DNS-SD adapter and acceptance.

The guide for waking from outside the local network is `docs/wake-setup.md` in slice
12.1. It names an always-on router and a remote session as examples. It makes no claim
about a product that was not tested.

## Slice 12.1 is partly done

On 2027-01-02 the owner decided to leave slice 12.1 open, to write here what is missing,
and to start the Mac work (slice 13) before it is complete. This list does not weaken
the acceptance items in slices.json. Windows is not delivered, no Windows release is
made, and Linux work does not start, before every item is done.

The inventory still says that 13 depends on 12.1, because issued intent is not
rewritten. So the Mac investigation runs now, as evidence and disposable experiments.
Slice 13 is accepted, and Mac product code starts, only after 12.1 is complete or a
reviewed plan change moves its open part behind the Mac slices.

Done by earlier slices:

- Autostart for the current user (slice 8.3). The path `autostart.go` of 12.1 is not needed.
- CI builds the tray program and the console program on Windows.
- Native tests in a virtual Windows system, as a standard user, cover manual and timed
  modes, tray, window, terminal, configuration, History and the owner check.
- One virtual Windows system woke another one that was asleep. The virtual machine host
  did the work of the network card.

Missing:

- The portable archive with both programs, a manifest and checksums, and the scripts that
  build it from the pinned toolchain.
- The user guides `docs/windows.md` and `docs/wake-setup.md`.
- A clear message when WebView2 is missing. By the source of Wails 3.1.0 the tray program
  then ends without a message. The change needs `internal/desktop/app.go` or
  `cmd/snoozap-tray/main.go`, which are not in the paths of 12.1, so it needs a reviewed
  change of the paths first.
- The integrated tests `tests/windows/end_to_end_test.go` and `tests/windows/release_test.go`.
- A run of the packaged programs from a clean extraction as a standard user, including the
  console program on a system without WebView2.
- The complete user journeys on one final build, with a real T3 sign-in, blocked and
  revoked T3 authorization, and WSL, and the supported system matrix.
- Physical checks: S3 sleep and resume, Modern Standby on AC and battery, battery limits,
  lock and display-off, normal idle sleep after a release, release after a crash, and a
  physical computer that is woken by another running SnooZap. The record names its adapter,
  firmware and sleep state.

The physical checks need this hardware: a computer that supports S3 sleep and Wake-on-LAN
on a wired network card, a second Windows system that sends, and a portable computer with
Modern Standby and a battery.

## Platform-specific remaining work

Windows power handles balance Set/Clear on transitions. Register resume/power
notifications and use GetSystemPowerStatus plus capability queries to identify
battery absence and Modern Standby limits. Register user autostart without admin.
Release resources on graceful stop; crash/kill kernel-handle cleanup is verified.
Portable desktop and console output have independent native subsystem entry
points but share all policy/config/probe code. Ship WebView2 prerequisite guidance;
console operation must not load desktop libraries.

Mac ordinary idle protection uses IOKit assertions; use native notifications,
Keychain and current-user inventory, then reuse common IPC/UI/TUI/wake behavior.
The first Mac slice investigates actual closed-lid behavior on hardware. Keep
`closed_lid` unavailable until an explicit mechanism decision and affected review.
The future adapter must reconcile desired enabled state, ownership, battery/mode
suppression and restore/recovery; that is an interface responsibility, not an
approved privileged helper implementation. Any system-wide change, installer,
lease or recovery mechanism requires the retained owner decision. No ordinary
assertion-only or external-display substitute completes the required outcome.

Linux uses logind's narrow idle inhibitor with descriptor lifetime plus desktop
policy verification; test that it preserves explicit user Suspend and display-off.
Use UPower/native notifications, current-user procfs, Secret Service and shared
Unix IPC. Verify supported desktop tray/webview dependencies and optional user
session autostart. Missing native services fail visibly. This is future Linux
work after full Mac completion, not an implicitly authorized media-PC helper.

## Validation, coverage and completion

Use Go unit/property tests for rule/controller/config boundaries, bounded local
protocol fixtures for adapters/IPC/wake records, and frontend interaction tests
for UI state/focus. Use a fake clock for policy/timer tests. Run `go test ./...`,
`go vet ./...`, native supported race checks and frontend type/interaction checks
against each affected build. Build headless and desktop separately. Native test
drivers are opt-in and must not change firmware, sleep policy or global network
settings. Physical sleep/auth/credential/network evidence is required in addition
to mocks and source inspection.

### Continuous integration before the next desktop slice

Owner-requested slice `snoozap/19` runs immediately after 7.1 and before the status-window leaf.
Its unused ID preserves every existing slice ID and intent; execution follows
the canonical inventory order, not numeric sorting. The CI slice depends on
7.1. It adds engineering checks for the existing source on all three systems;
it does not begin the Mac or Linux product phases or change their prerequisites.

Use one GitHub Actions workflow with native hosted Windows, macOS and Linux
jobs on pull requests and pushes, without path filters. Read the exact Go
version from `go.mod`; do not select a floating Go version or silently upgrade
module dependencies. Pin external actions to full commit hashes. Give the
workflow only `contents: read`, disable persisted checkout credentials, use no
repository secrets, and use `pull_request` rather than a privileged PR trigger.
Set finite job timeouts and keep the other platform jobs running when one fails.
Use stable platform check names and record them in `docs/ci.md`; this slice does
not change branch protection or other repository settings.

On each OS, check Go formatting, `go mod verify`, `go vet ./...`, ordinary
`go test ./...` and `go build ./...` against the platform's actual build
constraints. Run race-enabled tests on supported runner/Go targets and document
the exact matrix. Windows additionally builds the console and tray commands
separately, including the tray's Windows GUI linker setting. Keep existing
native-acceptance and live-service opt-ins disabled. Do not turn a command
failure into success, accept dependency drift, or treat a skipped package as
coverage of an absent platform port. Validate workflow syntax, trigger and
permission contracts; demonstrate that command failure makes the job fail.
Retain actual successful runs on all three runner systems before accepting the
slice, and provide the equivalent local commands and the observed exclusions.

Hosted CI does not replace native tray interaction, selected WSL integration,
live authentication, sleep/lid/battery/network hardware checks or the current
7.1 acceptance failures. Those keep their existing explicit acceptance gates.
No release artifacts, deployment or product support claim comes from this slice.
The workflow and CI-only configuration count as test lines; local operator
instructions count as production lines under the existing estimate convention.

| Parent obligation | Owning slices and integrated acceptance |
| --- | --- |
| Requirements 1–2: activity requests/releases sleep prevention | 1–4 own state/controller/native request; 12.1 proves actual Windows idle/lock/display behavior; 16.1 and 18.1 prove ports |
| Requirement 3: generic/T3/HTTP/power plus logical combinations | 2 owns logic; 3/5/6 own adapters; 12.1 verifies Windows/WSL with actual T3 work |
| Requirement 4: per-probe errors and defensive default | 1/2/5/6 own policies/observations; 8/9 explain them; 12.1 verifies outage/recovery and mixed expressions |
| Requirement 5: native UI/TUI/status/history/simple controls | 4/7/8/9; 12.1 verifies manual zero-setup/timed mode, monitoring distinctions, diagnostics and access |
| Requirement 6: complete Windows before its delivery and before Linux | 12.1 is a hard dependency for 13; only the Mac investigation runs earlier, by owner decision of 2027-01-02; 16.1 is a hard dependency for 17.1 |
| Requirement 7: Mac closed-lid on AC/battery | 13 owner-deferred hardware/mechanism decision; 15 conditional implementation; 16.1 physical acceptance; no idle-only substitution |
| Requirement 8: wake of remembered SnooZap computers, truthful results and no network server | 10.1/10.2.1/10.2.2 own finding, memory, wake and its controls; 12.1/16.1/18.1 verify actual target wake and the absence of a listening socket |
| Prose: battery limits, startup/reset, display/locking | 2/3 own common/Windows behavior; 14.1/15/17.1 own native additions; complete platform slices verify actual outcomes |
| Prose: portability, safe credentials/config, diagnostics, startup | 1/3/4/8 own shared/Windows behavior; 12.1/14.1/16.1/17.1/18.1 port/package/verify |
| Selected UX and unconditional timed controls | 2 owns semantics; 7/8/9/21 implement selected native/text flows; 12.1 verifies keyboard, scaling, state and release |

Five integrated acceptance journeys follow the HLD: unattended local native/WSL
T3 work to settled idle; unreadable active source with retain/release/recovery;
manual/timed/monitoring/battery/OS failure; real Mac closed-lid work and recovery;
and waking a remembered sleeping computer from another running SnooZap computer.
Each platform record identifies OS/hardware/power state/dependency versions,
steps, expected/observed results and limitations. No platform is delivered from
compile-only or fake tests. Stop on a requirement invalidating result and return
the evidence to its governing design decision.

## Size and current readiness

Estimates are incremental final delivered nonblank physical lines, excluding
comment-only lines. Count docstrings and multiline statements physically.
Production includes shipped code/UI/configuration/packaging/instructions. Tests
include test-only helpers/configuration/generators/integration drivers. Exclude
design documents, static fixture data, images, generated files, lockfiles,
dependencies and disposable probes. Do not use added-plus-removed edit churn.
Shared foundations/tests are counted once in their owning Windows prerequisite.
Every canonical slice has separate inclusive production/test line ranges.

Project envelope: **12,478–19,540 production lines** and **14,999–23,830 test
lines**. This includes a conditional Mac closed-lid envelope of 800–1,600 production
and 900–1,800 test lines, not a chosen mechanism or a ready implementation task.
The design investigation counts zero shipped/test code because it delivers
planning evidence. Estimates have greenfield and native/hardware uncertainty;
real evidence can require an affected reviewed replan. There is no agreed global
slice cap, time estimate or new accounting mechanism.

Windows slices 1–12.1 and the intervening slices 19, 20 and 21 are authorized for delivery
under the retained campaign,
subject to their explicit engineering, current review and physical acceptance
prerequisites. Slice 8.4 is replaced by 8.4.1, which retains its complete stale-save behavior and line envelope and explicitly owns the frontend save-revision regression. The original 8.4 intent and published source remain history. Slice 8.4.1 is the required follow-up to 8.1 and owns the shared revision fields needed to reject stale desktop configuration saves before application/T3 setup in 8.2.1 and 8.2.2 proceeds. Existing source may be reused only after current admission and enrollment; its earlier publication does not establish campaign acceptance or a historical pre-work check. This authority does not permit merge or release.
Slice 13 requires real Mac access. By owner decision of 2027-01-02 its investigation
starts while slice 12.1 is open. Slices 15 and 16.1 are not ready
until the retained Mac mechanism decision, updated engineering and renewed affected
review/approval exist. Linux slices 17.1 and 18.1 depend on complete Mac delivery. The
whole-project design must preserve this partial readiness rather than claim a
finished ready-to-implement stack or quietly omit later platforms.
