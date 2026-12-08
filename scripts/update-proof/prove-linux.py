#!/usr/bin/env python3
"""Run two published AppImages through the real desktop update controls.

--channel nightly (the default) proves the previous dated nightly updates to
this run's nightly. --channel stable proves the previous stable AppImage
updates to the stable release this run promoted. The assertions are the same
on both channels: verify the signed bytes, swap them, and report healthy.

Run ONLY in a Nomad box or a Linux container, under dbus-run-session and xvfb-run.
Requires distro python3-pyatspi. No app build, fake bridge or fixture updater.
"""

import argparse
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import threading
import time
from urllib.request import Request, urlopen

from common import (ProofError, channel_pair, command, download_artifact,
                    is_dated_nightly, plain_version, read_pending, require, sha256,
                    verify_manifest)
from controls import (ACTIVATE, FOCUS, PRESS, REFUSE, UNREADABLE, Channel, Option,
                      Rail, Reveal, channel_action, channel_settled)
from transport import Relay


def install_offered_update(desktop):
    def visible(*controls):
        return next((name for name in controls if desktop.named(name, "push button")), None)

    desktop.click(wait_for("newer published update offer", lambda: visible("Install now", "Install")))
    next_control = wait_for("install confirmation or restart",
                            lambda: visible("Restart now", "Install update"))
    if next_control == "Install update":
        desktop.click(next_control)
        wait_for("installed update restart control", lambda: visible("Restart now"))


def wait_for(description, probe, timeout=120, describe=None):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = probe()
        if value:
            return value
        threading.Event().wait(0.1)
    if describe:
        # A timeout that says what the window looked like, not only what was
        # wanted; a window that died must not replace the timeout with its own
        # read error.
        try:
            description += " (last reading: " + describe() + ")"
        except Exception as error:
            description += " (last reading failed: " + str(error) + ")"
    raise ProofError("not observed: " + description)


def application_log(home):
    """Where a release build on Linux writes its OWN log.

    Read from the layout the product defines, never guessed: the driver hands
    the app `XDG_DATA_HOME=<work>/home/data`, internal/storage's Linux data
    directory is `<XDG_DATA_HOME>/nocx`, and internal/app writes `nocx.log`
    inside it. This is the file the app describes itself in; the launcher's
    stdout (`app.log`) is only what the process printed, and the candidate the
    PREVIOUS build launches inherits nothing of it (nocx-vh2hr.1.8), so this is
    the only account of a candidate that ran and did not finalise.
    """
    return Path(home) / "data" / "nocx" / "nocx.log"


def window_log(home):
    """Where the WINDOW process on Linux writes its own log.

    The backend's `nocx.log` belongs to nocx-server and holds no update line:
    Check/Apply/ReportHealthy run in the window, which until nocx-vh2hr.1.12
    wrote to stderr only. The window now owns this sibling file, so a candidate
    that ran and did not finalise is readable in it.
    """
    return Path(home) / "data" / "nocx" / "nocx-window.log"


def log_tail(path, lines=40):
    """The last `lines` of a file, or '' when it is not there yet."""
    try:
        text = Path(path).read_text(errors="replace")
    except OSError:
        return ""
    return "\n".join(text.splitlines()[-lines:])


def descendants(node):
    """Every accessible at or below `node`; objects that went away are skipped.

    A vanished child is not an exception somewhere up the tree: `getChildAtIndex`
    answers None for a row the toolkit has already dropped, and yielding that
    None put a literal "no accessible" in the middle of every caller's loop —
    2026-10-31 died on it as `'NoneType' object has no attribute 'getRoleName'`
    while it read the update-channel menu of a live desktop (nocx-vh2hr.1.8).
    The list is a snapshot of a moving tree; the iterator's job is to skip what
    is gone, never to hand it on.
    """
    if node is None:
        return
    try:
        yield node
        for index in range(node.childCount):
            yield from descendants(node.getChildAtIndex(index))
    except (RuntimeError, AttributeError):
        return


class Desktop:
    def __init__(self, relay, home):
        import pyatspi
        self.atspi = pyatspi
        self.relay = relay
        self.home = home

    def nodes(self):
        # Query the real GTK/WebKit accessibility tree on every observation:
        # old accessible objects become defunct after a window restart.
        desktop = self.atspi.Registry.getDesktop(0)
        pids = profile_pids(self.home)
        result = []
        for application in desktop:
            # The registry answers None for an application that has already left
            # it, the same way it answers None for a dropped row — and it does
            # so in exactly the reading this makes after a restart. Measured
            # 2026-12-06 in Nightly run 47651023676: prove-linux died on the
            # first observation following the old window's update-restart quit
            # with `'NoneType' object has no attribute 'get_process_id'`, after
            # the exchange itself had completed.
            if application is None:
                continue
            if application.get_process_id() in pids:
                result.extend(descendants(application))
        return result

    def named(self, name, role=None, showing=True):
        for node in self.nodes():
            try:
                if node.name == name and (role is None or node.getRoleName() == role):
                    if not showing or node.getState().contains(self.atspi.STATE_SHOWING):
                        return node
            except RuntimeError:
                continue
        return None

    def rail(self):
        """One reading of the settings rail: every row, and the ones on screen."""
        nav = self.named("Settings sections")
        if nav is None:
            return None
        rows, showing = [], []
        for node in descendants(nav):
            try:
                if node.getRoleName() != "push button":
                    continue
                rows.append(node.name or "")
                if node.getState().contains(self.atspi.STATE_SHOWING):
                    showing.append(node.name or "")
            except RuntimeError:
                continue
        return Rail(tuple(rows), tuple(showing))

    def rail_click(self, name):
        """Activate a settings-rail row, scrolling the rail to it first.

        The rail is taller than the window: at the default 1024x768 the last
        rows are in the tree, FOCUSABLE, and not SHOWING (the About row sits
        about 270px below the rail's bottom edge), so waiting for a shown
        control never returned. A person scrolls the rail; asking the engine to
        focus the row is how this does it, and WebKitGTK then scrolls the rail
        until the row is on screen (measured on 2.52). Only then is the row
        activated, and a row that focusing cannot reveal is reported with the
        reading that refused it.
        """
        reveal = Reveal(name)
        deadline = time.monotonic() + 120
        reading = None
        while time.monotonic() < deadline:
            reading = self.rail()
            if reading is not None:
                step = reveal.step(reading)
                if step == ACTIVATE:
                    row = self.named(name, "push button")
                    require(row is not None, "rail row announced but not addressable: " + name)
                    actions = row.queryAction()
                    require(actions.nActions > 0 and actions.doAction(0),
                            "rail row refused activation: " + name)
                    return
                if step == FOCUS:
                    row = self.named(name, "push button", showing=False)
                    if row is not None:
                        row.queryComponent().grabFocus()
                elif step == REFUSE:
                    raise ProofError(reveal.refusal(reading))
            threading.Event().wait(0.1)
        raise ProofError("not observed: settings row " + name
                         + ("; " + reading.describe() if reading else "; no settings rail"))

    def wait_for_channel(self, wanted):
        """Wait until the combo's own value is `wanted`.

        The press counts only once the value changed, and the value is the row
        the combo marks SELECTED — never a row that merely carries the name.
        """
        def settled():
            reading = self.channel()
            return reading if reading is not None and channel_settled(reading, wanted) else None
        wait_for("the channel to read " + wanted, settled,
                 describe=lambda: (self.channel() or Channel()).describe())

    def channel(self):
        """One reading of the update-channel combo, or None before it is announced."""
        combo = self.named("Update channel", "combo box")
        if combo is None:
            return None
        options = []
        expanded = combo.getState().contains(self.atspi.STATE_EXPANDED)
        for node in descendants(combo):
            try:
                if node.getRoleName() != "menu item":
                    continue
                state = node.getState()
                options.append(Option(node.name or "",
                                      state.contains(self.atspi.STATE_SELECTED),
                                      state.contains(self.atspi.STATE_SHOWING)))
            except (RuntimeError, AttributeError):
                # The row went away between the listing and this read. One
                # menu item that is no longer there is a shorter menu, not a
                # proof failure (nocx-vh2hr.1.8).
                continue
        return Channel(tuple(options), expanded)

    def text(self):
        result = []
        for node in self.nodes():
            try:
                if node.getState().contains(self.atspi.STATE_SHOWING):
                    result.append(node.name or "")
                    try:
                        text = node.queryText()
                        result.append(text.getText(0, text.characterCount))
                    except NotImplementedError:
                        pass
            except RuntimeError:
                continue
        return "\n".join(result)

    def click(self, name):
        node = wait_for("visible control " + name, lambda: self.named(name, "push button"))
        actions = node.queryAction()
        require(actions.nActions > 0 and actions.doAction(0), "control refused activation: " + name)

    NOTICE = "The running nocx backend needs to restart because"
    # THE SENTENCE IS FOUND BY ITS STABLE OPENING, NOT BY THE WHOLE TEMPLATE.
    # launcher.replace builds the message with the reason substituted for %s
    # ("...because %s. Some sessions may end during the restart."), so nothing
    # past that placeholder can be matched against what the dialog shows. The
    # fragment used to be the whole previous sentence, and when the sentence
    # changed with the helper-protocol warning (4757fa050) only this proof kept
    # the old words — the nightly found out on the first protocol bump, months
    # later. test_prove_linux.py now binds this fragment to the template that
    # fills NoticeSessionsLost.Message in launcher.replace, and to nothing else
    # the package says, so the drift is an ordinary CI failure.
    #
    # THE SURFACE THE TOOLKIT GIVES THIS WARNING (nocx-vh2hr.1.22). The notice
    # is a Wails message dialog, which is a GtkMessageDialog, and GTK gives
    # that widget's own accessible the role ALERT — not DIALOG, which is what a
    # plain GtkDialog reports. Measured against the GTK 3.24.33 the AppImage
    # bundles: the sentence's chain is label → filler → filler → filler →
    # alert, and the stock OK is a push button two fillers below the alert.
    # Looking for "dialog" walked past the message, out of the application and
    # into nothing, so the proof reported a warning with no button while the
    # accessibility snapshot listed the button.
    NOTICE_SURFACES = ("alert", "dialog")

    def notice(self):
        """The replacement warning as a person sees it, or ''.

        D4 says the loss of the old coordinator's sessions must be said out
        loud, and ADR-0104 makes a protocol change the case that has to say it.
        Read from the real accessibility tree: the sentence is a node in the
        alert, and the alert is a child of this profile's application.
        """
        node = self.named_notice()
        return (node.name or "") if node is not None else ""

    def named_notice(self):
        """The accessible carrying the warning's sentence, or None.

        The node, not its text: dismissing needs the alert around it.
        """
        for node in self.nodes():
            try:
                if self.NOTICE in (node.name or ""):
                    return node
            except RuntimeError:
                continue
        return None

    def notice_surface(self, message):
        """The message surface the warning sits in, and the roles on the way up.

        Stops at the FIRST ancestor that is a message dialog. Nothing above it
        is ever searched: the application holds the window's own controls, and
        the first push button there belongs to the terminal, not to the
        warning.
        """
        node = message
        roles = []
        for _ in range(8):
            try:
                role = node.getRoleName()
            except (RuntimeError, AttributeError):
                return None, roles
            roles.append(role)
            if role in self.NOTICE_SURFACES:
                return node, roles
            try:
                node = node.parent
            except (RuntimeError, AttributeError):
                return None, roles
            if node is None:
                return None, roles
        return None, roles

    def dismiss_notice(self):
        """Press the warning's own button; the name it pressed, or ''.

        The dialog is deliberately LEFT UP until this is called
        (nocx-vh2hr.1.19): a window that only reports healthy once somebody
        presses OK is an update that depends on a person.

        A surface it cannot find, or one without a pressable control in it, is
        refused with the roles it did see, so the failure names the tree
        instead of the symptom.
        """
        message = self.named_notice()
        if message is None:
            return ""
        surface, roles = self.notice_surface(message)
        if surface is None:
            raise ProofError("the replacement warning is not inside a message "
                             "dialog; from its sentence the tree reads "
                             + " → ".join(roles))
        for child in descendants(surface):
            try:
                if child.getRoleName() != "push button":
                    continue
                actions = child.queryAction()
                if actions.nActions == 0:
                    continue
                # THE NAME IS READ BEFORE THE PRESS (nocx-vh2hr.1.22). The
                # action destroys the dialog, and GTK answers '' for the name
                # of the accessible that just went away — which the caller read
                # as "no button", after one had been pressed.
                name = child.name or ""
                if actions.doAction(0):
                    return name
            except (RuntimeError, AttributeError):
                continue
        raise ProofError("the replacement warning has no pressable control; "
                         "from its sentence the tree reads " + " → ".join(roles))

    def select_channel(self, channel):
        """Set the update channel through the shipped select, by its own value.

        The combo's value is read BEFORE it is touched, and the row is pressed
        only when it differs. Pressing the row that is already the value is
        not a no-op in WebKitGTK: the list closes without a change and the
        combo then marks NO row SELECTED, so the value became unreadable by
        the press that was supposed to confirm it. A release build starts on
        the stable channel, so `--channel stable` pressed Stable every time
        and could never read the value back (v0.9.0 post-release run
        46758484795, `last reading: Stable | Nightly`, nocx-86e2f).
        """
        label = {"nightly": "Nightly", "stable": "Stable"}[channel]
        self.click("Settings")
        self.click("Updates")
        combo = wait_for("Update channel", lambda: self.named("Update channel", "combo box"))

        def readable():
            reading = self.channel()
            if reading is None or channel_action(reading, channel) == UNREADABLE:
                return None
            return reading

        reading = wait_for("the update channel to read its own value", readable,
                           describe=lambda: (self.channel() or Channel()).describe())
        if channel_action(reading, channel) == PRESS:
            require(combo.queryAction().nActions > 0 and combo.queryAction().doAction(0),
                    "channel select did not accept its press")
            # Every option is a menu item in the tree whether or not it is the
            # value, so the row is addressed without requiring it to be on screen.
            option = wait_for("the " + label + " option",
                              lambda: self.named(label, "menu item", showing=False))
            require(option.queryAction().doAction(0), label + " option refused selection")
        self.wait_for_channel(channel)
        # About is the last row of the rail and starts below the fold.
        self.rail_click("About")
        wait_for("the About page", lambda: self.named("Check for updates", "push button"))

    def check(self, refused=False):
        start = len(self.relay.requests)
        self.relay.arm_check()
        try:
            self.click("Check for updates")
            wait_for("manual check started", lambda: self.named("Checking…", "push button"))
            wait_for("signature response reached transport barrier",
                     self.relay.signature_reached.is_set)
        finally:
            self.relay.release_check()
        def fetched_signature():
            requests = self.relay.requests[start:]
            errors = [item["error"] for item in requests if "error" in item]
            require(not errors, "nightly producer/relay failed: " + "; ".join(errors))
            return all(any(item["path"].endswith(suffix) and item.get("ok")
                               and item["mode"] == self.relay.mode for item in requests)
                       for suffix in ["/manifest.json", "/manifest.json.sig"])
        wait_for("this check fetched a detached signature", fetched_signature)
        if refused:
            return wait_for("visible failed signature check",
                            lambda: "signature" in self.text().lower()
                            and "failed" in self.text().lower())
        return wait_for("completed check", lambda: self.named("Check for updates", "push button")
                        and self.named("Check for updates", "push button").getState().contains(self.atspi.STATE_ENABLED)
                        and ("You're up to date" in self.text()
                             or self.named("Install now", "push button")
                             or self.named("Install", "push button")))


def profile_pids(home):
    # WebKit may expose accessibility from WebKitWebProcess rather than the
    # window's PID. Restrict by our unique inherited HOME, not process name.
    marker = ("HOME=" + str(home)).encode()
    pids = set()
    for entry in Path("/proc").iterdir():
        if entry.name.isdecimal():
            try:
                if marker in (entry / "environ").read_bytes().split(b"\0"):
                    pids.add(int(entry.name))
            except OSError:
                pass
    return pids


EXECUTABLE_DIGESTS = {}


def executable_digest(path):
    stat = path.stat()
    identity = (stat.st_dev, stat.st_ino, stat.st_size, stat.st_mtime_ns)
    if identity not in EXECUTABLE_DIGESTS:
        EXECUTABLE_DIGESTS[identity] = sha256(path)
    return EXECUTABLE_DIGESTS[identity]


def profile_processes(home, digest=True):
    matches = []
    for entry in Path("/proc").iterdir():
        if not entry.name.isdecimal():
            continue
        try:
            env = (entry / "environ").read_bytes().split(b"\0")
            if ("HOME=" + str(home)).encode() not in env:
                continue
            executable = str((entry / "exe").readlink())
            cmdline = (entry / "cmdline").read_bytes().replace(b"\0", b" ").decode(errors="replace")
            if "nocx" not in executable and "AppRun.wrapped" not in executable:
                continue
            matches.append({"pid": int(entry.name), "executable": executable,
                            "command": cmdline,
                            "sha256": executable_digest(entry / "exe") if digest else None,
                            "appimage": next((x.decode().removeprefix("APPIMAGE=") for x in env
                                              if x.startswith(b"APPIMAGE=")), "")})
        except (OSError, ProcessLookupError):
            continue
    return matches


def extract_identities(appimage, destination):
    destination.mkdir()
    result = command([appimage, "--appimage-extract"], cwd=destination)
    require(result.returncode == 0, "cannot inspect downloaded candidate AppImage")
    appdir = destination / "squashfs-root"
    return {"window": sha256(appdir / "usr/bin/nocx"),
            "coordinator": sha256(appdir / "usr/bin/nocx-server")}


def permitted_coordinators(previous, candidate, initial, identities):
    # ADR-0104 allows reuse only within one Version. A version change must
    # replace the serving coordinator, even when its protocol is compatible.
    permitted = {identities["coordinator"]}
    if previous["version"] == candidate["version"]:
        permitted.update(p["sha256"] for p in initial if "nocx-server" in p["executable"])
    return permitted


class RestartObservation:
    """One restart observation, shared by the wait predicate and its diagnostic."""

    def __init__(self, previous, candidate, initial, identities, install, old_windows,
                 home, journal, backup, desktop=None):
        self.permitted = permitted_coordinators(previous, candidate, initial, identities)
        self.policy = ("same-Version coordinator reuse permitted"
                       if previous["version"] == candidate["version"] else
                       "version change requires candidate-only coordinator")
        self.identities, self.install, self.old_windows = identities, install, old_windows
        self.home, self.journal, self.backup = home, journal, backup
        self.log = application_log(home)
        self.window = window_log(home)
        self.processes = []
        self.windows = []
        self.servers = []
        self.old_still_running = False
        self.desktop = desktop
        # What the person was actually shown while the update was still
        # pending. Sampled from every observation, so "the warning was up and
        # the update finalised anyway" is a fact and not an inference from the
        # log (nocx-vh2hr.1.19).
        self.notice_seen = ""
        # A warning read in the tick that already found the update finished.
        # Nothing in that reading proves it was up while the update was still
        # pending, so it can never satisfy criterion 6 (ALX-2588).
        self.notice_after_finalisation = ""
        self.window_text = ""

    def observe(self):
        self.window_text = log_tail(self.window, 400)
        notice = ""
        if self.desktop is not None and not self.notice_seen:
            notice = self.desktop.notice()
        self.processes = profile_processes(self.home)
        self.windows = [p for p in self.processes
                        if p["sha256"] == self.identities["window"]
                        and p["pid"] not in self.old_windows
                        and p["appimage"] == str(self.install)]
        self.servers = [p for p in self.processes if "nocx-server" in p["executable"]
                        and p["sha256"] in self.permitted]
        self.old_still_running = any(p["pid"] in self.old_windows for p in self.processes)
        finalised = bool(self.windows and self.servers and not self.old_still_running
                         and not self.journal.exists() and self.backup.exists())
        if notice:
            if finalised:
                self.notice_after_finalisation = notice
            else:
                self.notice_seen = notice
        return self.processes if finalised else None

    def wait_for_notice(self, timeout=120):
        """The warning, but only as evidence for criterion 6.

        `docs/agents/update-proof.md` asks for the warning on screen WHILE the
        update is still pending. It is raised before the old coordinator is
        stopped (Launcher.replace announces first), so an ordinary run has it up
        for many ticks before the journal goes; that sample is the evidence and
        it is reused rather than re-read.

        main.go hands the dialog to GTK's main loop from its own goroutine
        (`go w.shell.Present(n)`), so a first appearance AFTER the tick whose
        journal cleanup completes the observation is possible. Waiting for it is
        still worth doing — the failure can then name what was shown and when —
        but it is a failure: the person was told only once the update had already
        finished, which is exactly what the old unqualified wait turned green
        (ALX-2588).
        """
        if self.notice_seen:
            return self.notice_seen
        if self.desktop is None:
            return ""
        late = self.notice_after_finalisation or wait_for(
            "the replacement warning the new window raises after replacing a coordinator",
            self.desktop.notice, timeout=timeout, describe=self.desktop.text)
        raise ProofError(
            "the replacement warning first appeared after the update had finalised; "
            "criterion 6 wants it on screen while the update is still pending, and a "
            "run that only sees it afterwards proves the opposite: " + late)

    def replaced_coordinator(self):
        """Whether the new window says it stopped a previous coordinator.

        The line is the launcher's own, written before the notice is raised, so
        it decides whether a warning is REQUIRED on this run: a proof of two
        builds that speak the same protocol replaces nothing and has nothing to
        announce (ADR-0104).
        """
        text = self.window_text
        newest = text.rfind("nocx window starting up")
        if newest >= 0:
            text = text[newest:]
        return "replacing an incompatible coordinator" in text

    def describe(self):
        observed = [p["sha256"] for p in self.processes if "nocx-server" in p["executable"]]
        reading = (f"{self.policy}; expected coordinator SHA-256={sorted(self.permitted)}; "
                   f"observed coordinator SHA-256={observed}; candidate windows="
                   f"{[p['pid'] for p in self.windows]}; old window running={self.old_still_running}; "
                   f"journal exists={self.journal.exists()}; backup exists={self.backup.exists()}")
        # THE CANDIDATE'S OWN WORDS. The window that has to finalise writes its
        # startup, its reconciliation and its pair judgment to this file, and
        # nothing else in the proof can see them (nocx-vh2hr.1.10).
        tail = log_tail(self.log)
        window = log_tail(self.window)
        return reading + ("; app log tail: " + tail if tail
                          else f"; app log absent at {self.log}") + (
            "; window log tail: " + window if window
            else f"; window log absent at {self.window}")


def require_lower_probe(channel, lower, previous, candidate):
    """The downgrade probe must be a version the installed app can refuse.

    The nightly workflow's probe is `releases/latest`, which after a promotion
    can equal the previous nightly's version, so nightly keeps the check it has
    always had — below the candidate. A stable proof has three published
    stables and therefore a probe strictly below the app it installs; assert
    that too, because "below the candidate" alone would accept a probe newer
    than the installed app and prove nothing about downgrades.
    """
    lower_version = plain_version(lower, "lower", "stable")
    require(lower_version < plain_version(candidate, "candidate", channel),
            "lower-version refusal needs a signed lower semver below the candidate")
    if channel == "stable":
        require(lower_version < plain_version(previous, "previous", "stable"),
                "the stable downgrade probe must be below the installed previous stable")


def require_promoted(args, candidate):
    """A stable proof must be proving the tag this run published (nocx-86e2f).

    Without it the driver would happily prove the newest stable pair that
    happens to exist — before v0.8.1, v0.7.2 -> v0.8.0 — and a release job
    would report a pass belonging to an earlier promotion. The nightly channel
    has no promoted tag of its own to name: its candidate is this run's
    nightly, selected by the job.
    """
    if args.channel != "stable":
        return
    require(args.promoted is not None,
            "the stable channel needs --promoted naming the tag this run published")
    require("v" + candidate["version"] == args.promoted,
            "candidate manifest is v" + candidate["version"] + ", but this run promoted "
            + args.promoted)


def run(args, evidence):
    require(sys.platform == "linux", "this is the Linux proof")
    require(os.environ.get("DISPLAY") and os.environ.get("DBUS_SESSION_BUS_ADDRESS"),
            "run under dbus-run-session and xvfb-run in a box or a Linux container")
    previous = verify_manifest(args.previous_manifest, args.previous_signature, args.verifier)
    candidate = verify_manifest(args.candidate_manifest, args.candidate_signature, args.verifier)
    lower = verify_manifest(args.lower_manifest, args.lower_signature, args.verifier)
    require_promoted(args, candidate)
    before, after = channel_pair(args.channel, previous, candidate, "linux", "amd64")
    version = candidate["version"]
    require_lower_probe(args.channel, lower, previous, candidate)
    evidence.update(channel=args.channel, previous=previous, candidate=candidate, lower=lower,
                    manifestDigests={"previous": sha256(args.previous_manifest),
                                     "candidate": sha256(args.candidate_manifest)})
    root = args.work.resolve()
    require(not root.exists(), "work directory must be absent (never reuse a developer profile)")
    root.mkdir(parents=True)
    home = root / "home"
    home.mkdir()
    install = args.appimage.resolve()
    require(not install.exists(), "AppImage installation must not already exist")
    require(install.parent == root, "AppImage must be installed directly in the disposable work directory")
    download_artifact(before, install)
    install.chmod(0o755)
    pristine = root / "candidate.AppImage"
    download_artifact(after, pristine)
    pristine.chmod(0o755)
    previous_identities = extract_identities(install, root / "inspect-previous")
    identities = extract_identities(pristine, root / "inspect-candidate")
    require(previous_identities["window"] != identities["window"],
            "the two AppImages must contain different window executables, "
            "not only packaging differences")
    evidence["previousExecutables"] = previous_identities
    evidence["candidateExecutables"] = identities
    relay = Relay(root, (args.previous_manifest, args.previous_signature),
                  (args.candidate_manifest, args.candidate_signature),
                  (args.lower_manifest, args.lower_signature), channel=args.channel)
    try:
        relay.verify_live()
    except Exception:
        relay.close()
        raise
    # The launcher and all restarts inherit this isolated HOME and transport CA.
    # APPIMAGE_EXTRACT_AND_RUN keeps the actual AppImage runtime in use on pods
    # without /dev/fuse. Never execute an extracted binary as the install target.
    env = dict(os.environ, HOME=str(home), XDG_CONFIG_HOME=str(home / "config"),
               XDG_DATA_HOME=str(home / "data"), XDG_CACHE_HOME=str(home / "cache"),
               APPIMAGE=str(install), APPIMAGE_EXTRACT_AND_RUN="1",
               GTK_MODULES="gail:atk-bridge", NO_AT_BRIDGE="0",
               HTTPS_PROXY=relay.url, https_proxy=relay.url, SSL_CERT_FILE=str(relay.cert),
               WEBKIT_DISABLE_SANDBOX_THIS_IS_DANGEROUS="1")
    # An inherited bypass list must not let a refusal check miss the relay.
    for name in ["NO_PROXY", "no_proxy", "APPDIR", "LD_LIBRARY_PATH", "GTK_PATH"]:
        env.pop(name, None)
    runtime = home / "run"
    runtime.mkdir(mode=0o700)
    env["XDG_RUNTIME_DIR"] = str(runtime)
    # Prevent a channel-change startup check from leaving an earlier candidate
    # offer visible while the lower-version refusal is being asserted.
    relay.mode = "lower"
    journal = home / "data/nocx/.nocx-update-journal.json"
    swap, backup = root / ".nocx-swap.app", root / ".nocx-backup.app"
    app_log = (root / "app.log").open("w")
    try:
        process = subprocess.Popen([str(install)], env=env, stdout=app_log, stderr=subprocess.STDOUT,
                                   start_new_session=True, cwd=home)
    except Exception:
        app_log.close()
        evidence["applicationLog"] = log_tail(application_log(home), 200)
        evidence["windowLog"] = log_tail(window_log(home), 200)
        relay.close()
        raise
    evidence["initialLauncherPID"] = process.pid
    desktop = None
    try:
        desktop = Desktop(relay, home)
        desktop.select_channel(args.channel)
        initial = profile_processes(home)
        evidence["initialProcesses"] = initial
        require(any(p["appimage"] == str(install) and p["sha256"] == previous_identities["window"]
                    for p in initial), "the real AppImage runtime did not set the installed target")
        require(not (root / ".nocx-update.lock").exists(), "lock must not be beside install")
        wait_for("profile update lock", lambda: (home / "data/nocx/.nocx-update.lock").exists())
        # The signed lower version must not offer a downgrade. The only replaced
        # network bytes are the authenticated manifest and detached signature.
        relay.mode = "lower"
        desktop.check()
        require("You're up to date" in desktop.text(), "lower semver offered an update")
        require(not journal.exists() and sha256(install) == before["sha256"],
                "lower-semver check mutated the installation")
        evidence["lowerSemverRefused"] = True
        relay.mode = "unsigned"
        desktop.check(refused=True)
        require(not journal.exists() and sha256(install) == before["sha256"],
                "unsigned manifest mutated the installation")
        evidence["unsignedRefused"] = True
        relay.verify_live()
        relay.mode = "live"
        desktop.check()
        install_offered_update(desktop)
        pending = read_pending(journal, install, {**after, "version": version})
        evidence["pendingBeforeRestart"] = pending
        require(sha256(install) == after["sha256"], "$APPIMAGE was not replaced")
        require(sha256(swap) == before["sha256"], "atomic swap did not retain previous bytes")
        old_windows = {p["pid"] for p in initial if p["sha256"] == previous_identities["window"]
                       and p["appimage"] == str(install)}
        # ADR-0104 deliberately permits a protocol-compatible same-Version
        # coordinator to survive a different-Commit nightly. Require a REAL
        # serving executable, but do not invent a coordinator takeover policy.
        restarted = RestartObservation(previous, candidate, initial, identities, install,
                                       old_windows, home, journal, backup, desktop)
        desktop.click("Restart now")
        evidence["restartedProcesses"] = wait_for(
            "new window and serving coordinator, ReportHealthy finalization",
            restarted.observe, describe=restarted.describe)
        # THE WARNING, AND THE PERSON WHO DOES NOT PRESS IT (nocx-vh2hr.1.19).
        # A protocol change replaces the running coordinator, and D4 requires
        # the person be told. The proof leaves the dialog exactly where a
        # person who is not looking at the screen leaves it — up — and the
        # update above has already had to finalise in that state. Then it
        # presses OK and requires the sentence to go away, which is the other
        # half: an update must neither depend on the answer nor ignore a
        # dismissal.
        if restarted.replaced_coordinator():
            # THE WARNING MUST PRECEDE THE FINALISATION, not merely arrive. The
            # sample the observation took while the journal was still there is
            # the evidence; a dialog whose first appearance comes after the
            # journal is gone is refused by name (ALX-2588).
            notice = restarted.wait_for_notice()
            evidence["replacementNotice"] = notice
            # dismiss_notice refuses, with the roles it read, a warning that
            # is not in a message surface or has nothing pressable in it; ''
            # therefore means the warning went away before it could be
            # dismissed, which is the other way this assertion still fails.
            pressed = desktop.dismiss_notice()
            require(pressed, "the replacement warning vanished before it could be dismissed")
            evidence["replacementNoticeDismissedWith"] = pressed
            wait_for("the replacement warning to close", lambda: not desktop.notice())
            evidence["updateFinalisedWhileNoticeUnpressed"] = True
        else:
            evidence["replacementNotice"] = "not required: this pair speaks one protocol"
        evidence["coordinatorPolicy"] = (
            "ADR-0104 acceptance #3: same-Version/different-Commit nightlies may run "
            "the new window against the previous coordinator by design"
            if previous["version"] == candidate["version"] else
            "ADR-0104 acceptance #1: a version change requires the candidate coordinator")
        # The decisive assertion happens AFTER the new window has run, not merely
        # after Apply or after an app-reported version string.
        require(sha256(install) == after["sha256"], "post-restart installed digest is not candidate")
        require(sha256(backup) == before["sha256"] and not swap.exists(),
                "health finalization did not retain the old artifact as backup")
        evidence["installedSHA256AfterRestart"] = sha256(install)
        metadata = command([install, "--version"], env=env, cwd=home)
        require(metadata.returncode == 0 and metadata.stdout.startswith("nocx " + version + " "),
                "restarted installation does not report the signed version")
        evidence["installedVersionAfterRestart"] = metadata.stdout.strip()
        evidence["reportHealthyFinalized"] = True
        desktop.click("Settings")
        desktop.rail_click("About")
        wait_for("the About page", lambda: desktop.named("Check for updates", "push button"))
        desktop.check()
        require("You're up to date" in desktop.text(), "already-current artifact offered itself again")
        evidence["alreadyCurrentRefused"] = True
        # Replay the previously published signed release: requires the
        # producer's monotonic identity (.66.1.8), not a harness-only
        # timestamp comparison.
        relay.mode = "stale"
        desktop.check()
        require("You're up to date" in desktop.text(), "stale signed release was offered")
        require(sha256(install) == after["sha256"] and not journal.exists(),
                "stale manifest changed installed artifact")
        evidence["staleRefused"] = True
        evidence["result"] = "passed"
    finally:
        # THE TWO PROCESSES' OWN FILES, whatever the verdict: the backend's
        # (nocx.log) and the window's (nocx-window.log, where the update path
        # speaks). The launcher's stdout is only what the process printed.
        evidence["applicationLog"] = log_tail(application_log(home), 200)
        evidence["windowLog"] = log_tail(window_log(home), 200)
        evidence["transportRequests"] = relay.requests
        try:
            evidence["accessibilitySnapshot"] = desktop.text() if desktop else "driver unavailable"
            reading = desktop.rail() if desktop else None
            evidence["settingsRail"] = reading.describe() if reading else "settings rail not open"
        except Exception as error:
            evidence["snapshotError"] = str(error)
        owned_pids = profile_pids(home)
        for pid in owned_pids:
            try:
                os.kill(pid, signal.SIGTERM)
            except ProcessLookupError:
                pass
        if process.poll() is None:
            process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=10)
        # Helpers/coordinator may be detached; every PID here carries the
        # unique disposable HOME, so no other test or developer process is hit.
        for pid in owned_pids & profile_pids(home):
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        app_log.close()
        relay.close()
        evidence["initialLauncherExit"] = process.returncode


RELEASE_LIST = "https://api.github.com/repos/shady2k/nocx/releases?per_page=100"

# A stable release tag, and only that: vMAJOR.MINOR.PATCH with no leading zero.
STABLE_TAG = re.compile(r"v((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))")


def stable_releases(tags):
    """The three stable releases a stable proof needs, ordered by semver.

    Version decides, never publication order: the updater compares semver, and
    a re-dispatched promotion can be published out of order. A non-prerelease
    release whose tag is not vMAJOR.MINOR.PATCH fails closed, as ADR-79b6cy61
    decides for the same question elsewhere: skipping an unreadable tag would
    silently prove an older pair.
    """
    numbered = []
    for tag in tags:
        match = STABLE_TAG.fullmatch(tag)
        if match is None:
            raise ProofError("a stable-channel release tag is not vMAJOR.MINOR.PATCH: " + tag)
        numbered.append((tuple(int(part) for part in match.group(1).split(".")), tag))
    numbered.sort()
    return [tag for _, tag in numbered]


def stable_status(tags, promoted=None):
    """Readiness for a stable proof: the exit code and the JSON result.

    Blocked (exit 2) means the releases a proof needs do not exist yet — a
    state to wait for, never a pass. Failed (exit 1) means the newest stable is
    not the tag this run promoted, so a pass would belong to another run's
    bytes.
    """
    try:
        ordered = stable_releases(tags)
    except ProofError as error:
        # A malformed tag is a broken release set, not a state to wait for.
        return 1, {"result": "failed", "reason": str(error), "channel": "stable",
                   "tags": list(tags)}
    if len(ordered) < 3:
        return 2, {"result": "blocked",
                   "reason": "fewer than three stable releases are published; the pair and a "
                             "below-previous downgrade probe need three",
                   "channel": "stable", "tags": list(tags)}
    lower, previous, candidate = ordered[-3:]
    if promoted is not None and promoted != candidate:
        return 1, {"result": "failed",
                   "reason": "the newest stable release is " + candidate + ", but this run "
                             "promoted " + promoted + "; refusing to prove another run's artifact",
                   "channel": "stable", "tags": list(tags)}
    return 0, {"result": "ready",
               "reason": "the promoted stable and two releases below it are published",
               "channel": "stable", "candidate": candidate, "previous": previous,
               "lower": lower, "tags": list(tags)}


def github_token():
    """The token the step was handed, or "" when this run has none.

    A runner's shared address is rate-limited without one: Nightly run
    46429799017 read this list unauthenticated and GitHub answered `HTTP Error
    403: rate limit exceeded`, which reads as a release set that does not exist
    (nocx-32ebm). GH_TOKEN is what the workflow steps set and what `gh` uses
    locally; GITHUB_TOKEN is the name a runner sets for itself.
    """
    for name in ("GH_TOKEN", "GITHUB_TOKEN"):
        token = os.environ.get(name, "").strip()
        if not token:
            continue
        # A token is a header value, and a value carrying a newline or any other
        # whitespace can append headers of its own (a split credential). Refuse
        # it rather than send it; the value itself is never quoted, in the error
        # or anywhere else, because the defect is precisely that it is a secret
        # nobody validated.
        if any(ord(character) < 0x20 or ord(character) == 0x7f
               or character.isspace() for character in token):
            raise ProofError("GH_TOKEN/GITHUB_TOKEN contains invalid header characters")
        return token
    return ""


def release_list_request():
    """The releases request, carrying the token only when there is one.

    The token is registered as an UNREDIRECTED header: urllib copies `headers`
    onto a request it follows a redirect with, and copies `unredirected_hdrs`
    not at all, so a redirect aimed at another host cannot take the credential
    with it. A local run without either variable keeps asking unauthenticated,
    which is what it always did; the token is never printed.
    """
    request = Request(RELEASE_LIST,
                      headers={"User-Agent": "nocx-update-proof",
                               "Accept": "application/vnd.github+json"})
    token = github_token()
    if token:
        request.add_unredirected_header("Authorization", "Bearer " + token)
    return request


def publication_status(channel="nightly", promoted=None):
    request = release_list_request()
    with urlopen(request, timeout=60) as response:
        releases = json.load(response)
    if channel == "stable":
        # Stable is what GitHub's `latest` redirect follows: neither a
        # prerelease nor a draft. The nightly tags are excluded by that rule,
        # so stable_releases only ever sees release tags.
        tags = [release["tag_name"] for release in releases
                if not release["prerelease"] and not release["draft"]]
        code, result = stable_status(tags, promoted)
        print(json.dumps(result))
        return code
    # Both dated spellings count: the old nightly-<date>-<run> copies are still
    # published until the pruner retires them, and a proof run right after the
    # switch has to see them (nocx-vh2hr.1.17).
    tags = [release["tag_name"] for release in releases
            if release["prerelease"] and not release["draft"]
            and is_dated_nightly(release["tag_name"])]
    result = {"result": "ready" if len(tags) >= 2 else "blocked",
              "reason": "two nightlies published" if len(tags) >= 2 else
                        "no nightly published yet" if not tags else
                        "only one nightly published; two are required",
              "tags": tags}
    print(json.dumps(result))
    return 0 if len(tags) >= 2 else 2


PROOF_INPUTS = ["previous-manifest", "previous-signature", "candidate-manifest",
                "candidate-signature", "lower-manifest", "lower-signature", "verifier",
                "appimage", "work", "evidence"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--channel", choices=["nightly", "stable"], default="nightly",
                        help="which published pair to prove (default: nightly)")
    parser.add_argument("--publication-status", action="store_true",
                        help="report readiness and exit; proves nothing")
    parser.add_argument("--promoted",
                        help="the stable tag this run promoted; it must be the newest stable")
    for name in PROOF_INPUTS:
        parser.add_argument("--" + name, type=Path)
    args = parser.parse_args()
    if args.promoted is not None and args.channel != "stable":
        parser.error("--promoted names a stable tag and requires --channel stable")
    if args.publication_status:
        sys.exit(publication_status(args.channel, args.promoted))
    missing = [name for name in PROOF_INPUTS
               if getattr(args, name.replace("-", "_")) is None]
    if missing:
        parser.error("missing required arguments: " + ", ".join("--" + name for name in missing))
    for key, value in vars(args).items():
        if isinstance(value, Path):
            setattr(args, key, value.resolve())
    evidence = {"result": "failed", "channel": args.channel,
                "proof": "nocx-1ebrs.35.6" if args.channel == "nightly" else "nocx-86e2f"}
    try:
        run(args, evidence)
    except Exception as error:
        evidence["error"] = str(error)
        # THE PROOF'S ONLY ACCOUNT of a candidate that ran and did not report.
        # The launcher's stdout stops at the previous window's last line, and
        # the candidate it starts inherits none of it (nocx-vh2hr.1.8); the
        # app's own log is where that window said what it did.
        home = Path(args.work).resolve() / "home"
        tail = log_tail(application_log(home))
        window = log_tail(window_log(home))
        print(str(error), file=sys.stderr)
        print("--- the application's own log ---", file=sys.stderr)
        print(tail if tail else "(no log: the app never wrote one)", file=sys.stderr)
        print("--- the window's own log ---", file=sys.stderr)
        print(window if window else "(no window log: the app never wrote one)", file=sys.stderr)
        raise
    finally:
        args.evidence.parent.mkdir(parents=True, exist_ok=True)
        args.evidence.write_text(json.dumps(evidence, indent=2) + "\n")


if __name__ == "__main__":
    main()
