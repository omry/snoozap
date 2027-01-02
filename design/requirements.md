# SnooZap requirements

Status: owner-approved requirements, renamed to SnooZap at the owner's request.
The pre-rename review and approval evidence is retained; its exact-byte stamp
does not attest this revision. On 2027-01-01 the owner replaced the earlier remote
wake requirements: a running SnooZap now wakes other SnooZap computers on the local
network itself. Requirements approval does not authorize implementation. See
[rename provenance](supporting/rename-notes.md).

## Purpose

Keep the local computer awake while selected work needs it, and allow normal
sleep when that work no longer needs the computer. Show why sleep is being
prevented and let the user control that behavior.

## Planning scope and delivery order

Design the whole agreed project. Deliver Windows first, then macOS, then Linux.
Complete and verify each platform through its user-facing workflows before
moving to the next platform. macOS includes continued work with the lid closed.
On 2027-01-02 the owner made one exception: macOS work starts while the last part of
the Windows work is still open. That part is not waived. The implementation plan lists
it, and Windows is not delivered before it is complete.
Waking another SnooZap computer is an optional capability with external prerequisites.

The repository is public at https://github.com/omry/snoozap. The approved
architecture selects Go as the implementation language.

## Activity and conditions

- Monitor work on the local machine, including work hosted in WSL on Windows.
- Support a generic condition that is active while a selected application runs.
- Support application-specific conditions for meaningful work state.
- Start with a specialized T3 condition. Running and waiting chats count as
  activity; an open T3 application alone does not establish active chat work.
  Count only work belonging to the local environment, including its local child
  agents; access to another machine through T3 does not itself make that remote
  work local activity.
- Let users combine conditions with AND, OR, and NOT.
- Keep detection state distinct from the resulting sleep-prevention state.
- Provide configurable built-in probes, including HTTP/API conditions through
  which users can express their own application-specific checks. This is an
  initial supported extension mechanism; arbitrary command/script probes are
  outside the current agreed scope.
- Include power-source conditions for use in logical combinations.

The architecture defines the exact rule configuration interface, the HTTP
condition contract and the specialized T3 integration.

## Monitoring failure

Behavior when a monitored source cannot be read must be configurable per probe.
Support the discussed alternatives: retain sleep prevention while activity
remains unconfirmed, or release sleep prevention after a grace period. Provide
a defensive default.

The defensive default protects potentially active work by retaining sleep
prevention when a previously active probe becomes unreadable.

A failed observation does not establish that work has finished. Show the
monitoring failure separately from a successful inactive observation. The
architecture defines the exact startup behavior, timeout settings and interaction
with logical combinations. A condition failure inside a NOT expression
must not be silently treated as a trustworthy true or false observation.

## User experience

- Keep normal setup and operation simple.
- Provide a persistent native status indicator appropriate to the OS, such as
  a Windows notification-area icon or a Mac menu-bar item.
- Open a UI from that indicator with current detected activity, the effective
  sleep-prevention state, useful diagnostic information and API-call history.
- Let the user enable or disable activity monitoring and sleep prevention.
- Support text operation with a TUI.
- Make UI and TUI explanations agree about activity, overrides and failures.

The architecture's public contract defines the exact control labels, manual
override behavior, diagnostic retention and configuration surfaces.

## Platform behavior

Use OS facilities to request sleep prevention. Routine idle-sleep prevention
must allow the display to turn off. Do not assume that an ordinary idle-sleep
request establishes closed-lid operation on a Mac.

Declare supported platform and hardware conditions, show failures truthfully,
and verify the actual behavior on each target platform. Support sleep prevention
on battery as well as while plugged in, with configurable battery limits. This
includes Mac closed-lid operation where technically supported. The architecture
defines the default battery policy and thresholds. The Mac closed-lid support
conditions and any privileged installation requirements remain open.

## Optional wake of other SnooZap computers

Let a running SnooZap instance wake another computer that runs SnooZap and
sleeps on the same local network. The feature is off by default.

Instances on the same local network find one another without a separate pairing
ceremony. Remember found computers and their network-adapter addresses, so that
sleeping computers stay available as wake targets.

The running instance sends the hardware wake packet itself after an explicit
local user action. SnooZap accepts no wake request from the network: it has no
wake page and no network server for other devices. An instance on a computer that
is always on can serve only to wake others. That role needs no sleep-prevention
hold.

Each computer's user decides whether and on which networks SnooZap announces that
computer as a wake target. When the user turns this off, the announcement ends.
Computers that still remember it can wake it.
There are no permissions for who may wake whom.
Conventional hardware Wake-on-LAN is not sender-authenticated, so SnooZap cannot
prevent direct wake packets from other devices on the local network. Finding a
computer grants no access to its diagnostics, configuration, credentials or
settings.

Targets need supported, enabled Wake-on-LAN. Distinguish a packet being sent from
the target becoming reachable, and report timeouts and failures truthfully.

Waking a computer from outside the local network is not a SnooZap feature. The
user documentation describes ways that use other tools, such as an always-on
router, or a remote session to a computer that runs SnooZap. Automatic waking
from an ordinary T3 or other remote-control connection attempt is outside the
current scope.

The architecture defines the discovery mechanism, the remembered-target lifecycle,
the wake results and the post-wake checks. Hardware wake states are verified on
each platform. Mac closed-lid wake must be verified separately from idle-sleep
prevention.

## Normal operation and boundaries

A user configures probes and logical conditions on the local machine. SnooZap
observes the selected activity, evaluates the conditions and explains whether
it currently requests sleep prevention. The user can disable monitoring or
sleep prevention. When the conditions no longer require a hold, SnooZap releases
its request and the OS applies its normal sleep policy. Releasing a hold does
not mean issuing an immediate Sleep command.

Keep local probe execution, local user controls and OS sleep control separate
from the optional wake feature. Discovery must not turn the application into a
remote probe runner or expose probe credentials. Waking applies to found SnooZap
computers under declared local-network conditions; it does not create a general
remote-management system.

SnooZap must report the effective result, including observation errors, user
controls, battery limits and OS request failures. Do not claim a machine is
protected merely because a rule matched, or claim a target woke merely because
a packet was transmitted. Diagnostics and API history must avoid exposing
credentials. Normal sleep prevention must not unlock the machine.

## Observable acceptance

1. A matching local activity condition causes an OS sleep-prevention request.
2. A successful observation that activity ended allows normal idle sleep,
   subject to other conditions and the user's selected controls.
3. Generic application presence and T3 chat activity can be combined logically.
   Configurable HTTP/API conditions and power-source conditions participate in
   the same rule behavior.
4. A monitoring failure follows the configured policy and is visible as a
   failure, rather than being reported as confirmed inactivity.
5. The native UI and TUI expose consistent detection and sleep-prevention state,
   diagnostic history and effective user controls.
6. Windows behavior is verified end to end before Windows is called delivered, and
   before Linux work starts.
7. On supported Macs, work continues with the lid closed under the declared
   operating conditions; unsupported conditions are identified.
8. A running instance wakes a supported sleeping target on the same local network
   and reports success or failure truthfully. Previously found sleeping targets
   remain visible, SnooZap opens no network server for this, and discovery grants
   no diagnostic, configuration or credential access.

## Remaining owner decisions and engineering work

All four interview topics and the original requirements summary, including the
defensive failure default, have received explicit owner approval. The owner also
approved the wake change of 2027-01-01. The approved architecture presents the
concrete public behavior and defaults, including settings, limits, startup and
failure cases. The Mac closed-lid mechanism still needs an owner decision.

The remaining work is implementation and platform verification: external T3
authentication, host-to-WSL access, OS-specific sleep prevention and recovery,
UI/TUI integration, packaging, startup, credential protection, diagnostic
redaction, optional discovery of other SnooZap computers, and the verification of
closed-lid and Wake-on-LAN behavior. [Interview and research evidence](supporting/requirements/interview-evidence.md)
is context, not a substitute for owner approval or platform verification.

## Current exclusions

The original planning workflow produced only requirements, architecture and an
implementation plan. The [implementation plan](implementation-plan.md) and the
[overview](overview.md) record the delivery authorization and progress.
