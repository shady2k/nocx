#!/usr/bin/env python3
"""Unit checks for the proof's coordinator identity policy, not app acceptance."""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import threading
from unittest import mock
import unittest
from urllib.request import HTTPRedirectHandler


DIRECTORY = Path(__file__).resolve().parent
sys.path.insert(0, str(DIRECTORY))
SPEC = importlib.util.spec_from_file_location("update_proof_linux", DIRECTORY / "prove-linux.py")
proof = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(proof)


LAUNCHER = DIRECTORY.parent.parent / "internal/coordinator/launcher.go"


def replacement_notice_template(source):
    """The format string Launcher.replace gives NoticeSessionsLost.Message.

    Bound to the field that fills the dialog, never to the package's strings at
    large: internal/coordinator also logs "coordinator: replacing an
    incompatible coordinator", and a search of every literal there accepts that
    line while the dialog carries a different sentence (ALX-2588). Raises rather
    than passing when the message stops being one fmt.Sprintf of a literal, so
    the check is re-pointed instead of quietly ceasing to look.
    """
    notice = re.search(
        r'Kind:\s*NoticeSessionsLost,\s*Message:\s*fmt\.Sprintf\(\s*'
        r'((?:"(?:[^"\\]|\\.)*"\s*\+?\s*)+)', source)
    if notice is None:
        raise AssertionError(
            "launcher.go no longer builds NoticeSessionsLost.Message with "
            "fmt.Sprintf of a literal; re-point this check at the sentence the "
            "replacement dialog shows")
    return "".join(re.findall(r'"((?:[^"\\]|\\.)*)"', notice.group(1)))


class InstallOfferTests(unittest.TestCase):
    def test_confirms_an_upgrade_only_if_the_prompt_is_shown(self):
        for prompt in (False, True):
            with self.subTest(prompt=prompt):
                desktop = mock.Mock()
                state = ["Install now"]
                sequence = []

                def click(name):
                    self.assertIn(name, state)
                    sequence.append(name)
                    state[:] = ["Install update" if prompt and name == "Install now"
                                else "Restart now"]

                desktop.click.side_effect = click
                desktop.named.side_effect = lambda name, role: name in state
                with mock.patch.object(proof, "wait_for", side_effect=lambda desc, fn: fn()):
                    proof.install_offered_update(desktop)
                self.assertEqual(sequence, ["Install now", "Install update"] if prompt
                                 else ["Install now"])
                self.assertEqual(state, ["Restart now"])


class ApplicationLogTests(unittest.TestCase):
    """The candidate's own words, at the path the product actually uses.

    The proof's launcher stdout stops at the previous window; the window that
    has to finalise writes to its own log, and the Linux data directory is
    `<XDG_DATA_HOME>/nocx` with `nocx.log` inside it (nocx-vh2hr.1.10).
    """

    def test_the_log_sits_under_the_xdg_data_home_the_driver_hands_the_app(self):
        self.assertEqual(str(proof.application_log("/work/nocx-macos-proof/home")),
                         "/work/nocx-macos-proof/home/data/nocx/nocx.log")

    def test_the_driver_still_points_xdg_data_home_at_that_home(self):
        # The path above is only right because the driver sets
        # XDG_DATA_HOME=<work>/home/data for every process it starts, including
        # the ones the app starts for itself.
        source = (DIRECTORY / "prove-linux.py").read_text()
        self.assertIn('XDG_DATA_HOME=str(home / "data")', source)

    def test_the_tail_is_bounded_and_absent_is_not_an_error(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "nocx.log"
            path.write_text("\n".join(f"line {i}" for i in range(100)) + "\n")
            tail = proof.log_tail(path, 3)
            self.assertEqual(tail.splitlines(), ["line 97", "line 98", "line 99"])
            self.assertEqual(proof.log_tail(Path(temp) / "never-written.log"), "")

    def test_the_restart_reading_quotes_the_candidates_log(self):
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            log = proof.application_log(home)
            log.parent.mkdir(parents=True)
            log.write_text('level=INFO msg="report healthy: refused — the reporting identity is not the installed build"\n')
            observation = proof.RestartObservation(
                {"version": "0.8.1"}, {"version": "0.8.1"}, [], {"coordinator": "c"},
                home / "nocx.AppImage", set(), home, home / "journal.json", home / "backup.app")
            reading = observation.describe()
            self.assertIn("app log tail:", reading)
            self.assertIn("report healthy: refused", reading)


class WindowLogTests(unittest.TestCase):
    """The window process's own file, beside the backend's (nocx-vh2hr.1.12).

    Check/Apply/ReportHealthy run in the window; nocx.log belongs to
    nocx-server and holds none of their lines. The window owns
    `nocx-window.log` in the same data directory.
    """

    def test_the_window_log_sits_beside_the_backends(self):
        self.assertEqual(str(proof.window_log("/work/home")),
                         "/work/home/data/nocx/nocx-window.log")

    def test_the_restart_reading_quotes_the_windows_log_too(self):
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            log = proof.window_log(home)
            log.parent.mkdir(parents=True)
            log.write_text('level=INFO msg="update apply: journal written, starting download"\n')
            observation = proof.RestartObservation(
                {"version": "0.8.1"}, {"version": "0.8.1"}, [], {"coordinator": "c"},
                home / "nocx.AppImage", set(), home, home / "journal.json", home / "backup.app")
            reading = observation.describe()
            self.assertIn("window log tail:", reading)
            self.assertIn("update apply: journal written", reading)


class VanishingAccessibleTests(unittest.TestCase):
    """The accessibility tree moves under the reader: rows and children go away
    between the listing and the read. A live desktop is exactly that race, and
    on 2026-10-31 it killed the proof with
    `'NoneType' object has no attribute 'getRoleName'` (nocx-vh2hr.1.8)."""

    class Node:
        def __init__(self, name="", role="push button", children=()):
            self.name, self.role = name, role
            self._children = list(children)

        @property
        def childCount(self):
            return len(self._children)

        def getChildAtIndex(self, index):
            # The toolkit answers None for a row it has already dropped.
            if index >= len(self._children):
                return None
            return self._children[index]

        def getRoleName(self):
            return self.role

        def getState(self):
            raise RuntimeError("accessible is defunct")

    def test_a_vanished_child_is_skipped_not_yielded(self):
        tree = self.Node("root", children=[self.Node("kept"), None])
        names = [node.name for node in proof.descendants(tree)]
        self.assertEqual(names, ["root", "kept"])

    def test_a_none_root_is_no_nodes(self):
        self.assertEqual(list(proof.descendants(None)), [])

    def test_a_defunct_node_ends_its_own_branch_only(self):
        tree = self.Node("root", children=[self.Node("kept"), self.Node("gone")])
        tree._children[1].getRoleName = lambda: (_ for _ in ()).throw(RuntimeError("defunct"))
        tree._children[1].getState = lambda: (_ for _ in ()).throw(RuntimeError("defunct"))
        names = [node.name for node in proof.descendants(tree)]
        self.assertEqual(names, ["root", "kept", "gone"])

    def test_the_channel_reading_survives_a_row_that_vanished_mid_read(self):
        class Collapsed:
            def contains(self, flag):
                return False

        combo = self.Node("Update channel", role="combo box", children=[
            self.Node("Nightly", role="menu item"),  # getState raises RuntimeError
        ])
        combo.getState = Collapsed
        desktop = proof.Desktop.__new__(proof.Desktop)
        desktop.named = lambda *args, **kwargs: combo
        desktop.atspi = mock.Mock(STATE_EXPANDED="expanded", STATE_SELECTED="selected",
                                  STATE_SHOWING="showing")
        reading = desktop.channel()
        self.assertIsNotNone(reading)
        self.assertEqual(reading.options, ())


class DesktopListingTests(unittest.TestCase):
    """The accessibility registry answers `None` for an application that has
    already left it, exactly as it does for a dropped row. Measured 2026-12-06
    in Nightly run 47651023676: prove-linux died on the first observation after
    the old window quit for the update restart, with
    `'NoneType' object has no attribute 'get_process_id'` — after the exchange
    itself had completed. A gone application is skipped, never handed on."""

    class Node:
        def __init__(self, name="", pid=1, children=()):
            self.name, self.pid = name, pid
            self._children = list(children)

        @property
        def childCount(self):
            return len(self._children)

        def getChildAtIndex(self, index):
            if index >= len(self._children):
                return None
            return self._children[index]

        def get_process_id(self):
            return self.pid

        def getRoleName(self):
            return "push button"

        def getState(self):
            class Showing:
                def contains(self, flag):
                    return True

            return Showing()

    def test_an_application_that_left_the_registry_is_skipped(self):
        kept = self.Node("NOCX", pid=os.getpid(), children=[self.Node("Settings sections")])
        desktop = proof.Desktop.__new__(proof.Desktop)
        desktop.home = "/nonexistent"
        desktop.atspi = mock.Mock(
            STATE_SHOWING="showing",
            Registry=mock.Mock(getDesktop=lambda index: [None, kept]),
        )
        with mock.patch.object(proof, "profile_pids", return_value={os.getpid()}):
            names = [node.name for node in desktop.nodes()]
        self.assertEqual(names, ["NOCX", "Settings sections"])


class ChannelSelectionTests(unittest.TestCase):
    """`--channel stable` meets a release build that already reads Stable.

    v0.9.0's post-release run (46758484795, 2026-12-01) failed in
    `select_channel("stable")` with `not observed: the channel to read stable
    (last reading: Stable | Nightly)`: the proof pressed the row that was
    already the value, WebKitGTK closed the list with no row SELECTED, and the
    value could never be read back (nocx-86e2f). The decision itself lives in
    controls.channel_action, where it needs no display; these drive the
    desktop's sequence with a fake tree.
    """

    class Action:
        def __init__(self, journal, name):
            self.journal, self.name = journal, name
            self.nActions = 1

        def doAction(self, index):
            self.journal.append(self.name)
            return True

    class Node:
        def __init__(self, journal, name):
            self.journal, self.name = journal, name

        def queryAction(self):
            return ChannelSelectionTests.Action(self.journal, self.name)

    STABLE = proof.Channel((proof.Option("Stable", True, True),
                            proof.Option("Nightly", False, True)))
    UNREADABLE = proof.Channel((proof.Option("Stable", False, True),
                                proof.Option("Nightly", False, True)))

    def desktop(self, reading_of):
        journal = []
        desktop = proof.Desktop.__new__(proof.Desktop)
        desktop.channel = lambda: reading_of(journal)

        def named(name, role=None, showing=True):
            if role == "combo box":
                return self.Node(journal, "press combo") if name == "Update channel" else None
            if role == "menu item":
                return self.Node(journal, "select " + name)
            return self.Node(journal, name)

        desktop.named = named
        desktop.click = lambda name: journal.append("click " + name)
        desktop.rail_click = lambda name: journal.append("rail " + name)
        return desktop, journal

    def giving_up(self, description, probe, timeout=120, describe=None):
        """wait_for without the waiting: the deadline is not what is under test."""
        value = probe()
        if value:
            return value
        message = "not observed: " + description
        if describe:
            message += " (last reading: " + describe() + ")"
        raise proof.ProofError(message)

    def test_a_select_already_on_stable_is_not_pressed_at_all(self):
        desktop, journal = self.desktop(lambda journal: self.STABLE)
        desktop.select_channel("stable")
        self.assertEqual(journal, ["click Settings", "click Updates", "rail About"])

    def test_switching_to_nightly_presses_the_row_and_then_verifies_it(self):
        def reading(journal):
            nightly = "select Nightly" in journal
            return proof.Channel((proof.Option("Stable", not nightly, True),
                                  proof.Option("Nightly", nightly, True)))

        desktop, journal = self.desktop(reading)
        desktop.select_channel("nightly")
        self.assertEqual(journal, ["click Settings", "click Updates", "press combo",
                                   "select Nightly", "rail About"])

    def test_a_combo_with_no_selected_row_is_refused_with_its_reading(self):
        desktop, journal = self.desktop(lambda journal: self.UNREADABLE)
        with mock.patch.object(proof, "wait_for", side_effect=self.giving_up):
            with self.assertRaises(proof.ProofError) as raised:
                desktop.select_channel("stable")
        self.assertIn("Stable | Nightly", str(raised.exception))
        self.assertEqual(journal, ["click Settings", "click Updates"])

    def test_a_press_that_does_not_switch_the_channel_still_fails(self):
        desktop, journal = self.desktop(lambda journal: self.STABLE)
        with mock.patch.object(proof, "wait_for", side_effect=self.giving_up):
            with self.assertRaises(proof.ProofError) as raised:
                desktop.select_channel("nightly")
        self.assertIn("press combo", journal)
        self.assertIn("select Nightly", journal)
        self.assertIn("the channel to read nightly", str(raised.exception))


class ReplacementNoticeTests(unittest.TestCase):
    """The warning's button lives inside an ALERT, and its name dies with the press.

    Nightly 42362329510 (nocx-vh2hr.1.22) failed with "the replacement warning
    has no button to press" while the accessibility snapshot in the same
    evidence block listed that button: GTK gives a GtkMessageDialog's own
    accessible the role ALERT, so the walk that looked for "dialog" passed the
    message, left the application and found nothing to search. Measured against
    the GTK 3.24.33 the AppImage bundles, the sentence's chain is
    label → filler → filler → filler → alert. The stock OK also answers '' for
    its name once the press has destroyed the dialog, so the name has to be
    read before the action — otherwise a press that worked still reads as none.
    """

    class Node:
        def __init__(self, role, name="", children=()):
            self.role, self.name = role, name
            self.children = list(children)
            self.parent = None
            for child in self.children:
                child.parent = self

        @property
        def childCount(self):
            return len(self.children)

        def getChildAtIndex(self, index):
            return self.children[index] if index < len(self.children) else None

        def getRoleName(self):
            return self.role

    class Button(Node):
        def __init__(self, name="OK", pressable=True, clears_name=False):
            super().__init__("push button", name)
            self.pressed = False
            self.pressable = pressable
            self.clears_name = clears_name

        def queryAction(self):
            button = self

            class Actions:
                nActions = 1

                def doAction(self, index):
                    if not button.pressable:
                        return False
                    button.pressed = True
                    if button.clears_name:
                        button.name = ""
                    return True

            return Actions()

    def desktop(self, root):
        desktop = proof.Desktop.__new__(proof.Desktop)
        desktop.nodes = lambda: list(proof.descendants(root))
        return desktop

    def warning(self, **button):
        """The tree the shipped GTK reports, with the sentence four hops down."""
        sentence = self.Node("label", proof.Desktop.NOTICE)
        ok = self.Button(**button)
        alert = self.Node("alert", "Warning", children=[
            self.Node("filler", children=[
                self.Node("filler", children=[self.Node("filler", children=[sentence])])]),
            self.Node("filler", children=[self.Node("filler", children=[ok])]),
        ])
        return sentence, ok, alert

    def test_the_alerts_own_button_is_pressed_and_the_windows_controls_are_not(self):
        _, ok, alert = self.warning()
        settings = self.Button("Settings")
        application = self.Node("application", children=[
            alert, self.Node("filler", children=[settings])])
        self.assertEqual(self.desktop(application).dismiss_notice(), "OK")
        self.assertTrue(ok.pressed)
        self.assertFalse(settings.pressed)

    def test_the_pressed_name_is_read_before_the_action_destroys_the_dialog(self):
        _, ok, alert = self.warning(clears_name=True)
        desktop = self.desktop(self.Node("application", children=[alert]))
        self.assertEqual(desktop.dismiss_notice(), "OK")
        self.assertEqual(ok.name, "", "the press is what emptied it")

    def test_a_warning_outside_a_message_dialog_is_named_and_not_searched_past(self):
        sentence = self.Node("label", proof.Desktop.NOTICE)
        settings = self.Button("Settings")
        application = self.Node("application", children=[
            self.Node("filler", children=[self.Node("filler", children=[sentence])]),
            self.Node("filler", children=[settings])])
        with self.assertRaises(proof.ProofError) as caught:
            self.desktop(application).dismiss_notice()
        self.assertIn("not inside a message dialog", str(caught.exception))
        self.assertIn("label → filler → filler → application", str(caught.exception))
        self.assertFalse(settings.pressed)

    def test_a_message_surface_without_a_pressable_control_is_refused(self):
        sentence = self.Node("label", proof.Desktop.NOTICE)
        alert = self.Node("alert", "Warning", children=[
            self.Node("filler", children=[self.Node("filler", children=[sentence])]),
            self.Node("filler", children=[self.Button("OK", pressable=False)])])
        with self.assertRaises(proof.ProofError) as caught:
            self.desktop(self.Node("application", children=[alert])).dismiss_notice()
        self.assertIn("no pressable control", str(caught.exception))


class CoordinatorTests(unittest.TestCase):
    def test_version_increase_requires_candidate_coordinator(self):
        initial = [{"executable": "/old/nocx-server", "sha256": "old-server"}]
        self.assertEqual(proof.permitted_coordinators(
            {"version": "0.8.0"}, {"version": "0.8.1"}, initial,
            {"coordinator": "new-server"}), {"new-server"})

    def test_restart_observation_refuses_old_coordinator_and_explains_why(self):
        for equal_version in (False, True):
            with self.subTest(equal_version=equal_version), tempfile.TemporaryDirectory() as temp:
                root = Path(temp)
                backup, journal = root / "backup", root / "journal"
                backup.touch()
                window = {"pid": 2, "executable": "/new/nocx", "sha256": "new-window",
                          "appimage": str(root / "nocx.AppImage")}
                old_server = {"pid": 3, "executable": "/old/nocx-server", "sha256": "old-server"}
                reading = proof.RestartObservation(
                    {"version": "0.8.0"}, {"version": "0.8.0" if equal_version else "0.8.1"},
                    [old_server], {"coordinator": "new-server", "window": "new-window"},
                    root / "nocx.AppImage", {1}, root, journal, backup)
                with mock.patch.object(proof, "profile_processes", return_value=[window, old_server]):
                    self.assertEqual(bool(reading.observe()), equal_version)
                diagnostic = reading.describe()
                self.assertIn("old-server", diagnostic)
                if not equal_version:
                    self.assertIn("version change requires candidate-only coordinator", diagnostic)
                    self.assertIn("expected coordinator SHA-256=['new-server']", diagnostic)
                    with self.assertRaisesRegex(proof.ProofError, "candidate-only coordinator"):
                        proof.wait_for("restart", reading.observe, timeout=0,
                                       describe=reading.describe)
                new_server = dict(old_server, sha256="new-server")
                with mock.patch.object(proof, "profile_processes", return_value=[window, new_server]):
                    self.assertEqual(reading.observe(), [window, new_server])
                    journal.touch()
                    self.assertIsNone(reading.observe())
                    self.assertIn("journal exists=True", reading.describe())

    def test_equal_version_permits_existing_coordinator(self):
        initial = [{"executable": "/old/nocx-server", "sha256": "old-server"},
                   {"executable": "/old/nocx", "sha256": "old-window"}]
        self.assertEqual(proof.permitted_coordinators(
            {"version": "0.8.0"}, {"version": "0.8.0"}, initial,
            {"coordinator": "new-server"}), {"new-server", "old-server"})


class StableSelectionTests(unittest.TestCase):
    """Which stable releases the proof would prove, decided without the network."""

    def test_selects_by_semver_not_text_or_list_order(self):
        tags = ["v0.10.0", "v0.8.10", "v0.9.0"]
        self.assertEqual(proof.stable_releases(tags), ["v0.8.10", "v0.9.0", "v0.10.0"])

    def test_the_pair_is_the_newest_promoted_stable_and_the_one_below_it(self):
        code, result = proof.stable_status(
            ["v0.7.2", "v0.8.0", "v0.8.1"], promoted="v0.8.1")
        self.assertEqual(code, 0)
        self.assertEqual(result["result"], "ready")
        self.assertEqual((result["candidate"], result["previous"], result["lower"]),
                         ("v0.8.1", "v0.8.0", "v0.7.2"))

    def test_a_promoted_stable_that_is_not_the_newest_fails_closed(self):
        for promoted in ("v0.8.0", "v0.8.2"):
            with self.subTest(promoted=promoted):
                code, result = proof.stable_status(
                    ["v0.7.2", "v0.8.0", "v0.8.1"], promoted=promoted)
                self.assertEqual(code, 1)
                self.assertEqual(result["result"], "failed")
                self.assertIn("refusing to prove another run's artifact", result["reason"])

    def test_blocked_is_exit_two_and_a_waiting_state_never_a_pass(self):
        for tags in ([], ["v0.8.1"], ["v0.8.0", "v0.8.1"]):
            with self.subTest(tags=tags):
                code, result = proof.stable_status(tags, promoted="v0.8.1")
                self.assertEqual(code, 2)
                self.assertEqual(result["result"], "blocked")

    def test_an_unreadable_release_tag_fails_closed_instead_of_being_skipped(self):
        for tag in ("v0.8", "0.8.0", "v01.8.0", "v0.8.0-rc.1", "nightly-20261025-1"):
            with self.subTest(tag=tag), \
                    self.assertRaisesRegex(proof.ProofError, "vMAJOR.MINOR.PATCH"):
                proof.stable_releases(["v0.7.2", "v0.8.0", tag])
            # A broken release set is a failure, not the "wait for more
            # releases" state that exit 2 reports.
            code, result = proof.stable_status(["v0.7.2", "v0.8.0", tag])
            self.assertEqual((code, result["result"]), (1, "failed"))

    def test_promoted_requires_the_stable_channel(self):
        with mock.patch.object(sys, "argv",
                               ["prove-linux.py", "--publication-status",
                                "--promoted", "v0.8.1"]):
            with self.assertRaises(SystemExit) as refused:
                proof.main()
        self.assertEqual(refused.exception.code, 2)


class PublicationStatusTests(unittest.TestCase):
    """What the readiness command reports, without reading GitHub."""

    def releases(self):
        return [
            {"tag_name": "v0.8.1", "prerelease": False, "draft": False},
            {"tag_name": "nightly-20261025-1", "prerelease": True, "draft": False},
            {"tag_name": "v0.8.0", "prerelease": False, "draft": False},
            {"tag_name": "v0.7.2", "prerelease": False, "draft": False},
            {"tag_name": "v0.9.0", "prerelease": False, "draft": True},
        ]

    def status(self, channel, promoted=None, releases=None):
        payload = io.BytesIO(json.dumps(releases or self.releases()).encode())
        output = io.StringIO()
        with mock.patch.object(proof, "urlopen", return_value=payload), \
                contextlib.redirect_stdout(output):
            code = proof.publication_status(channel, promoted)
        return code, json.loads(output.getvalue())

    def test_stable_readiness_ignores_prereleases_and_drafts(self):
        code, result = self.status("stable", "v0.8.1")
        self.assertEqual(code, 0)
        self.assertEqual((result["candidate"], result["previous"], result["lower"]),
                         ("v0.8.1", "v0.8.0", "v0.7.2"))
        self.assertNotIn("nightly-20261025-1", result["tags"])
        self.assertNotIn("v0.9.0", result["tags"])

    def test_nightly_readiness_counts_both_dated_spellings_and_the_alias_not(self):
        releases = self.releases() + [
            {"tag_name": "v0.8.1-nightly.202611021101", "prerelease": True, "draft": False},
            {"tag_name": "nightly", "prerelease": True, "draft": False},
        ]
        code, result = self.status("nightly", releases=releases)
        self.assertEqual(code, 0)
        self.assertEqual(result["tags"], ["nightly-20261025-1",
                                          "v0.8.1-nightly.202611021101"])

    def test_nightly_readiness_still_counts_only_dated_nightlies(self):
        code, result = self.status("nightly")
        self.assertEqual(code, 2)
        self.assertEqual(result["tags"], ["nightly-20261025-1"])
        two = self.releases() + [{"tag_name": "nightly-20261026-2",
                                  "prerelease": True, "draft": False}]
        code, result = self.status("nightly", releases=two)
        self.assertEqual(code, 0)
        self.assertEqual(result["result"], "ready")


class GitHubAuthenticationTests(unittest.TestCase):
    """The release list is read as the token the step was handed.

    Measured 2026-12-01: Nightly run 46429799017 read api.github.com with no
    Authorization header from a runner's shared address and GitHub answered
    `HTTP Error 403: rate limit exceeded`, so the readiness command reported
    nothing at all (nocx-32ebm). GH_TOKEN is what Actions' steps already carry
    and what `gh` uses locally; GITHUB_TOKEN is the fallback for a runner that
    only sets that one. A run with neither keeps working unauthenticated.
    """

    def request_and_output(self, env):
        # Both names are removed first, so the machine this test runs on cannot
        # authenticate a case that asks for none.
        clean = {name: value for name, value in os.environ.items()
                 if name not in ("GH_TOKEN", "GITHUB_TOKEN")}
        clean.update(env)
        output = io.StringIO()
        with mock.patch.dict(os.environ, clean, clear=True), \
                mock.patch.object(proof, "urlopen",
                                  return_value=io.BytesIO(b"[]")) as opened, \
                contextlib.redirect_stdout(output):
            proof.publication_status("nightly")
        request = opened.call_args[0][0]
        self.assertEqual(request.full_url, proof.RELEASE_LIST)
        return request, output.getvalue()

    def authorization(self, request):
        # The credential lives in `unredirected_hdrs`, which urllib does not
        # copy onto the request it follows a redirect with.
        return request.unredirected_hdrs.get("Authorization")

    def test_a_gh_token_authenticates_the_release_list(self):
        request, output = self.request_and_output({"GH_TOKEN": "gh-token"})
        self.assertEqual(self.authorization(request), "Bearer gh-token")
        self.assertEqual(request.headers.get("Accept"), "application/vnd.github+json")
        self.assertNotIn("gh-token", output)

    def test_the_token_is_not_among_the_headers_a_redirect_copies(self):
        # urllib rebuilds a redirected request from `headers`; `unredirected_hdrs`
        # is the only place a credential stays on api.github.com.
        request, _ = self.request_and_output({"GH_TOKEN": "gh-token"})
        self.assertIsNone(request.headers.get("Authorization"))

    def test_a_redirect_to_another_host_carries_no_token(self):
        request, _ = self.request_and_output({"GH_TOKEN": "gh-token"})
        redirected = HTTPRedirectHandler().redirect_request(
            request, None, 302, "Found", {},
            "https://mirror.example/nocx/releases")
        self.assertIsNotNone(redirected)
        self.assertEqual(redirected.full_url, "https://mirror.example/nocx/releases")
        self.assertIsNone(redirected.headers.get("Authorization"))
        self.assertIsNone(redirected.unredirected_hdrs.get("Authorization"))

    def test_the_actions_token_is_used_when_gh_token_is_absent_or_blank(self):
        for env in ({"GITHUB_TOKEN": "actions-token"},
                    {"GH_TOKEN": "", "GITHUB_TOKEN": "actions-token"},
                    {"GH_TOKEN": "   ", "GITHUB_TOKEN": "actions-token"}):
            with self.subTest(env=env):
                request, _ = self.request_and_output(env)
                self.assertEqual(self.authorization(request),
                                 "Bearer actions-token")

    def test_gh_token_wins_when_both_are_set(self):
        request, _ = self.request_and_output({"GH_TOKEN": "gh-token",
                                              "GITHUB_TOKEN": "actions-token"})
        self.assertEqual(self.authorization(request), "Bearer gh-token")

    def test_a_run_with_no_token_asks_unauthenticated(self):
        for env in ({}, {"GH_TOKEN": ""}, {"GH_TOKEN": " ", "GITHUB_TOKEN": "\n"}):
            with self.subTest(env=env):
                request, _ = self.request_and_output(env)
                self.assertIsNone(self.authorization(request))
                self.assertEqual(request.headers.get("User-agent"), "nocx-update-proof")

    def test_a_padded_token_is_sent_without_its_padding(self):
        request, _ = self.request_and_output({"GH_TOKEN": "  gh-token\n"})
        self.assertEqual(self.authorization(request), "Bearer gh-token")

    def test_a_token_that_cannot_be_a_header_value_is_refused_without_being_echoed(self):
        # A newline or an internal space lets a value append headers of its own,
        # so the token is refused instead of sent — and never quoted back, since
        # the whole point is that this string is a secret.
        for name in ("GH_TOKEN", "GITHUB_TOKEN"):
            for token in ("gh-token\r\nX-Injected: 1", "gh token", "gh-token\tmore"):
                with self.subTest(name=name, token=token):
                    message, output, error = self.refusal({name: token})
                    self.assertIn("invalid header characters", message)
                    for stream in (message, output, error):
                        self.assertNotIn(token, stream)
                        self.assertNotIn("gh-token", stream)

    def refusal(self, env):
        """The refusal's message and both streams, with no request ever made."""
        clean = {name: value for name, value in os.environ.items()
                 if name not in ("GH_TOKEN", "GITHUB_TOKEN")}
        clean.update(env)
        output, error = io.StringIO(), io.StringIO()
        with mock.patch.dict(os.environ, clean, clear=True), \
                mock.patch.object(proof, "urlopen") as opened, \
                contextlib.redirect_stdout(output), \
                contextlib.redirect_stderr(error), \
                self.assertRaises(proof.ProofError) as raised:
            proof.publication_status("nightly")
        opened.assert_not_called()
        return str(raised.exception), output.getvalue(), error.getvalue()


class ReleaseListWireTests(unittest.TestCase):
    """The credential is on the first request and off the next one.

    The tests above replace `urlopen`, so they prove what the Request holds and
    not that urllib sends an unredirected header at all — a suite that only
    checks the Request would stay green while the release list went out
    unauthenticated again. This one answers on loopback (nothing leaves the
    machine) and reads the headers off the wire.
    """

    def handler(self, seen, redirect_to):
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                seen.append({"path": self.path,
                             "authorization": self.headers.get("Authorization")})
                if self.path == "/releases" and redirect_to:
                    self.send_response(302)
                    self.send_header("Location", "http://127.0.0.1:%d/elsewhere"
                                     % self.server.server_address[1])
                    self.send_header("Content-Length", "0")
                    self.end_headers()
                    return
                body = b"[]"
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *arguments):
                pass

        return Handler

    def serve(self, handler):
        server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        return "http://127.0.0.1:%d" % server.server_address[1]

    def status_over_loopback(self, origin, env):
        clean = {name: value for name, value in os.environ.items()
                 if name not in ("GH_TOKEN", "GITHUB_TOKEN")}
        clean.update(env)
        with mock.patch.dict(os.environ, clean, clear=True), \
                mock.patch.object(proof, "RELEASE_LIST", origin + "/releases"), \
                contextlib.redirect_stdout(io.StringIO()):
            proof.publication_status("nightly")

    def test_the_token_is_sent_and_a_redirect_does_not_take_it_along(self):
        seen = []
        origin = self.serve(self.handler(seen, redirect_to=True))
        self.status_over_loopback(origin, {"GH_TOKEN": "gh-token"})
        self.assertEqual([request["path"] for request in seen],
                         ["/releases", "/elsewhere"])
        self.assertEqual(seen[0]["authorization"], "Bearer gh-token")
        self.assertIsNone(seen[1]["authorization"])

    def test_a_run_without_a_token_sends_no_authorization_at_all(self):
        seen = []
        origin = self.serve(self.handler(seen, redirect_to=False))
        self.status_over_loopback(origin, {})
        self.assertEqual([request["path"] for request in seen], ["/releases"])
        self.assertIsNone(seen[0]["authorization"])


class PromotedStableTests(unittest.TestCase):
    """A stable proof must be about the release this run promoted."""

    def args(self, channel, promoted):
        return mock.Mock(channel=channel, promoted=promoted)

    def test_stable_proof_refuses_a_candidate_that_is_not_the_promoted_tag(self):
        proof.require_promoted(self.args("stable", "v0.8.1"), {"version": "0.8.1"})
        for promoted in (None, "v0.8.0", "v0.9.0"):
            with self.subTest(promoted=promoted), \
                    self.assertRaises(proof.ProofError):
                proof.require_promoted(self.args("stable", promoted), {"version": "0.8.1"})

    def test_nightly_proof_has_no_promoted_stable_tag_to_match(self):
        proof.require_promoted(self.args("nightly", None), {"version": "0.8.1"})
        proof.require_promoted(self.args("nightly", "v9.9.9"), {"version": "0.8.1"})


class LowerProbeTests(unittest.TestCase):
    """The downgrade probe must actually be below the app that installs."""

    def manifest(self, version):
        return {"version": version}

    def test_nightly_keeps_the_latest_stable_probe_even_when_it_equals_previous(self):
        # The first nightly after a promotion: previous 0.8.0, this run 0.8.1,
        # and releases/latest is still 0.8.0. That is the window
        # nocx-vh2hr.1.3 exists for; it must keep passing.
        proof.require_lower_probe("nightly", self.manifest("0.8.0"),
                                  self.manifest("0.8.0"), self.manifest("0.8.1"))

    def test_stable_probe_must_be_below_the_installed_previous(self):
        proof.require_lower_probe("stable", self.manifest("0.7.2"),
                                  self.manifest("0.8.0"), self.manifest("0.8.1"))
        with self.assertRaisesRegex(proof.ProofError, "below the installed previous"):
            proof.require_lower_probe("stable", self.manifest("0.8.0"),
                                      self.manifest("0.8.0"), self.manifest("0.8.1"))

    def test_a_probe_at_or_above_the_candidate_is_refused_on_every_channel(self):
        for channel in ("nightly", "stable"):
            for lower in ("0.8.1", "0.9.0"):
                with self.subTest(channel=channel, lower=lower), \
                        self.assertRaisesRegex(proof.ProofError, "below the candidate"):
                    proof.require_lower_probe(channel, self.manifest(lower),
                                              self.manifest("0.8.0"), self.manifest("0.8.1"))


if __name__ == "__main__":
    unittest.main()


class ReplacementWarningTests(unittest.TestCase):
    """What the proof requires when a protocol change replaces a coordinator.

    nocx-vh2hr.1.19: the new window must tell the person the old one was
    stopped, the update must finalise while that warning is UNPRESSED, and OK
    must then take it away. Whether a warning is required at all is decided by
    the new window's own log line, not by the manifest — two builds that speak
    one protocol replace nothing (ADR-0104).
    """

    def observation(self, home, desktop=None):
        return proof.RestartObservation(
            {"version": "0.8.1"}, {"version": "0.8.1"}, [],
            {"coordinator": "c", "window": "w"},
            home / "nocx.AppImage", set(), home, home / "journal.json", home / "backup.app",
            desktop)

    def tick(self, observation, home):
        """One restart observation: the candidate's window and coordinator are up."""
        install = str(home / "nocx.AppImage")
        processes = [
            {"pid": 2, "executable": install, "sha256": "w", "appimage": install},
            {"pid": 3, "executable": "/opt/nocx/usr/bin/nocx-server", "sha256": "c",
             "appimage": install},
        ]
        with mock.patch.object(proof, "profile_processes", return_value=processes):
            return observation.observe()

    def update(self, home, finalised):
        """The journal and backup as an unfinished or a finalised update leaves them."""
        journal, backup = home / "journal.json", home / "backup.app"
        if finalised:
            journal.unlink(missing_ok=True)
            backup.write_text("previous")
        else:
            journal.write_text("{}")
            backup.unlink(missing_ok=True)

    def test_the_sentence_the_proof_waits_for_is_the_launchers_current_message(self):
        """A reworded notice is a proof failure in ordinary CI, not at a protocol bump.

        The proof finds the warning by a fragment of the exact template
        launcher.replace gives NoticeSessionsLost.Message. It drifted once
        already: the sentence changed with the helper protocol warning
        (4757fa050), and the nightly only noticed on the first protocol bump that
        reached the branch at all. The whole template is not the check — it
        carries the substituted reason — so the stable opening is.
        """
        template = replacement_notice_template(LAUNCHER.read_text())
        self.assertIn(proof.Desktop.NOTICE, template,
                      "Desktop.NOTICE is not in the sentence NoticeSessionsLost.Message "
                      "carries; the proof would look for words the dialog never shows")
        self.assertNotIn("%s", proof.Desktop.NOTICE,
                         "the matched fragment must not carry the substituted reason")

    def test_the_check_reads_the_notice_and_not_the_launchers_log_lines(self):
        """The line beside the notice is not the sentence the person is shown.

        A search of every literal in internal/coordinator accepts the log line
        "coordinator: replacing an incompatible coordinator" as readily as the
        dialog's sentence, which is how the previous check could pass while the
        nightly failed (ALX-2588).
        """
        source = LAUNCHER.read_text()
        log_line = "coordinator: replacing an incompatible coordinator"
        self.assertIn(log_line, source)
        self.assertNotIn(log_line, replacement_notice_template(source))

    def test_a_message_no_longer_built_from_one_literal_is_refused_loudly(self):
        with self.assertRaisesRegex(AssertionError, "re-point this check"):
            replacement_notice_template(
                "Notice{Kind: NoticeSessionsLost, Message: message}")

    def test_a_warning_first_shown_after_the_journal_is_gone_is_a_named_failure(self):
        """Criterion 6 wants the warning up while the update was still pending.

        The dialog is handed to GTK's main loop from another goroutine, so it can
        arrive after the tick whose journal cleanup completes the observation.
        The old check waited for it at any time and then recorded
        `updateFinalisedWhileNoticeUnpressed = True`: a green run although the
        person was told only once the update had already finished. The sequence
        below is journal gone → dialog first appears, and it must be refused.
        """
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            desktop = mock.Mock()
            desktop.notice.side_effect = ["", proof.Desktop.NOTICE]
            desktop.text.return_value = "Settings About"
            observation = self.observation(home, desktop)
            self.update(home, finalised=True)
            self.assertIsNotNone(self.tick(observation, home))
            with self.assertRaisesRegex(proof.ProofError,
                                        "after the update had finalised"):
                observation.wait_for_notice()

    def test_a_warning_up_while_the_update_was_pending_is_the_evidence(self):
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            desktop = mock.Mock()
            desktop.notice.return_value = proof.Desktop.NOTICE
            observation = self.observation(home, desktop)
            self.update(home, finalised=False)
            self.assertIsNone(self.tick(observation, home))
            self.assertEqual(observation.notice_seen, proof.Desktop.NOTICE)
            self.update(home, finalised=True)
            self.assertIsNotNone(self.tick(observation, home))
            self.assertEqual(observation.wait_for_notice(), proof.Desktop.NOTICE)

    def test_a_warning_shown_with_the_finalising_tick_is_not_pending_evidence(self):
        # The sample and the completion are read in one tick, so a warning first
        # seen there cannot be said to have been up while the update was pending.
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            desktop = mock.Mock()
            desktop.notice.return_value = proof.Desktop.NOTICE
            desktop.text.return_value = "Settings About"
            observation = self.observation(home, desktop)
            self.update(home, finalised=True)
            self.assertIsNotNone(self.tick(observation, home))
            self.assertEqual(observation.notice_seen, "")
            with self.assertRaisesRegex(proof.ProofError,
                                        "after the update had finalised"):
                observation.wait_for_notice()

    def test_a_warning_seen_while_the_update_was_pending_is_not_polled_for_again(self):
        with tempfile.TemporaryDirectory() as temp:
            desktop = mock.Mock()
            observation = self.observation(Path(temp), desktop)
            observation.notice_seen = proof.Desktop.NOTICE
            self.assertEqual(observation.wait_for_notice(), proof.Desktop.NOTICE)
            desktop.notice.assert_not_called()

    def test_a_warning_that_never_appears_is_a_named_failure(self):
        with tempfile.TemporaryDirectory() as temp:
            desktop = mock.Mock()
            desktop.notice.return_value = ""
            desktop.text.return_value = "Settings About"
            observation = self.observation(Path(temp), desktop)
            with self.assertRaisesRegex(
                    proof.ProofError, "not observed: the replacement warning"):
                observation.wait_for_notice(timeout=0)

    def test_a_protocol_change_is_announced_and_required(self):
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            log = proof.window_log(home)
            log.parent.mkdir(parents=True)
            log.write_text('level=WARN msg="coordinator: replacing an incompatible coordinator" '
                           'reason="it speaks discovery protocol 12 and this build speaks 13"\n')
            observation = self.observation(home)
            observation.observe()
            self.assertTrue(observation.replaced_coordinator())

    def test_a_pair_that_replaced_nothing_is_not_required_to_warn(self):
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            log = proof.window_log(home)
            log.parent.mkdir(parents=True)
            log.write_text('level=INFO msg="coordinator: found a running coordinator"\n')
            observation = self.observation(home)
            observation.observe()
            self.assertFalse(observation.replaced_coordinator())

    def test_an_absent_log_is_not_a_replacement(self):
        with tempfile.TemporaryDirectory() as temp:
            observation = self.observation(Path(temp))
            observation.observe()
            self.assertFalse(observation.replaced_coordinator())
