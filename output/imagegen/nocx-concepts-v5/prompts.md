# Attention review storyboard prompts

Generated with the built-in imagegen tool. Conceptual UI; illustrative agent output.

## Generation

Use case: ui-mockup.
Generate a new high-fidelity nocx desktop UI storyboard, revision 5. FOUR large app screenshots arranged in a precise 2x2 grid on a pale warm-gray design board. Landscape 4:3, aim for 2800x2100 so the app controls remain readable. This is an implementable product design review artifact, not a promotional illustration. Reference supplied image ONLY for the calm graphite palette, sharp monospace output and general chrome. Improve its design and DO NOT copy its exact tab contents, sidebar icons or old captions. Board heading 'Read. Answer. Review.' and small subtitle 'Three independent states of one request.' Compact titles, generous consistent gutters. Each frame has identical window dimensions and layout.

ESSENTIAL VISUAL STRUCTURE:
Every frame shows five narrow FIXED-WIDTH horizontal session tabs after macOS traffic lights: '1 Shell', '2 Review', '3 Tests', '4 Build', '5 Docs'. Only compact glyphs fit after their names; NEVER put Needs input or Working text in the tabs. Reserve room for a tiny state glyph and a separate tiny unread dot, so tab widths never change. Selected tab uses background contrast, not a blue top border. Tab 2 shows an amber outlined question-in-circle while input is required, and a quiet blue spinner while working; the unread event dot is a separate solid amber dot.
App workspace: terminal left approximately 68%, Activity sidebar right approximately 28%, narrow activity rail far right approximately 4%. Activity sidebar stays OPEN in ALL FOUR frames, same width. Do not show Files sidebar. Rail icons must be distinct: folder, electrical plug for connections, git branch ONCE, note, bell, settings at bottom. Bell selected because Activity is open.
Palette: flat graphite #141619, slightly raised #1b1e22 chrome, hairline separators, off-white text, subtle periwinkle focus, restrained amber attention; no gradients or glow. Thin consistent icons, strong text readability.
The terminal context header appears once and contains 'dev@devbox · ~/repos/nocx' left and input recipient right. No other path display in tab title, command header or composer.
Command block anatomy always SAME: one fixed-height row with command left, status/time/actions right; output below. Plain thin separators, no cards. On the running claude block, exactly ONE 'Send Ctrl+C' control next to ellipsis. No Stop, Cancel step, Focus terminal or pin controls.
No bottom statusbar. No nested scrollbars. No send arrow. No app-owned input box when claude is running. Its prompt is plain monospace terminal text in the main buffer below previous command history.

ACTIVITY SIDEBAR:
Header 'Activity' with a small close icon.
Below, two view tabs: 'Needs review 2' selected and 'All events'. The number counts unreviewed QUEUE ITEMS, not unread notifications. Rows use plain typography and thin separators, not large badges.
Two event rows initially:
A. 'Review' title with a distinct unread dot only in frame 1. Main description 'Run the tests?'. Below, live-status line 'Needs input' with amber outlined question glyph. Quiet metadata 'Not read · Unreviewed' in frame 1; 'Seen · Unreviewed' in frames 2 and 3. Row actions on their own stable line: 'Go to request' and 'Mark reviewed'. These are two different actions; going to the request DOES NOT mark reviewed.
B. 'Build' title, no unread dot because already seen. Description 'Build finished'. Quiet metadata 'Seen · Unreviewed'. Actions 'Open result' and 'Mark reviewed'. This second row stays unchanged in every frame.
A single low-contrast sidebar footer: 'Sound off'. No repeated toasts or OS banners. This is one event shown through the Activity owner, not parallel notification systems.

FRAME 1, upper left:
Outside title '01  Not read · waiting · unreviewed'.
Shell tab selected. Review tab has both separate amber unread dot and outlined question icon. Bell also has tiny unread dot.
Pane recipient 'Input: nocx'. Completed command 'git diff --stat' header '0.1s' and ellipsis, output 'frontend/src/terminal.ts | 12 ++++++------' and '1 file changed, 6 insertions(+), 6 deletions(-)'.
Compact bottom shell editor with Run selector and draft 'git diff' visible caret. The background request does not steal focus.
Activity shows rows A and B as described, count 2.
Outside caption 'Choose Go to request to open the exact terminal. The Shell draft stays intact.'

FRAME 2, upper right:
Title '02  Seen · waiting · unreviewed'.
Review tab selected. Its unread dot is removed, amber QUESTION ICON REMAINS. Bell unread dot removed. Needs review count STILL 2.
Header recipient 'Input: claude'.
Terminal includes completed 'git status --short' heading, output ' M frontend/src/terminal.ts', separator, then claude heading with 'Running · 00:42', Send Ctrl+C, ellipsis.
Main-buffer agent transcript:
'> Review the terminal changes'
'Reading frontend/src/terminal.ts'
'I can run focused tests before continuing.'
'Run the tests? [y/N] ▉'
Activity row A still Needs input, now 'Seen · Unreviewed', SAME Go to request and Mark reviewed actions. Build row unchanged.
Caption 'The explicit request action focuses claude. Reading does not answer or dismiss.'

FRAME 3, lower left:
Title '03  Seen · answered · unreviewed'.
Review still selected. Review tab question icon changes to subtle blue spinner, NO unread dot. Bell remains without unread dot. Needs review count remains EXACTLY 2.
Input: claude. Same history, same command heading with 'Running · 00:47'.
Agent transcript includes 'Run the tests? [y/N] y' then 'Running focused tests…' and 'Checking terminal input handling…'. NO shell composer.
Activity row A remains in the queue, same position, title Review and description Run the tests?, but live-status line changes to neutral 'Request cleared'. Metadata 'Seen · Unreviewed'. Action changes from Go to request to 'Open session'; explicit 'Mark reviewed' remains visible with fine focus outline indicating the next user action. Build row stays unchanged.
Caption 'The session resumed. Its live question is gone; the queue item still needs review.'

FRAME 4, lower right:
Title '04  Explicitly reviewed'.
Review tab still selected and quietly working. Same claude transcript and header, elapsed '00:49'. The command is NOT finished, no success badge. Do not add a shell composer or move focus back into the process. Pane recipient now 'Input: Activity', because the user activated Mark reviewed inside Activity. No terminal cursor or terminal focus outline.
Activity selected view now 'Needs review 1'. Review row A is REMOVED only because user explicitly marked it reviewed. Build row B remains at top and unchanged. Show a subtle keyboard focus outline on the Needs review view tab so keyboard focus is not lost when row disappears. All events view remains available.
Caption 'Mark reviewed removes the queue item. The event remains in All events.'

Small board footer with three concise statements:
'Normal tab switching restores previous focus.'
'Go to request targets the requesting terminal.'
'Live state comes from a supported source; output text alone is not proof.'
And an understated note 'nocx concept · illustrative agent output'.
Make every frame consistent. The key story is that READ, LIVE REQUEST, and EXPLICIT REVIEW change at separate moments. Never equate program continuation with queue dismissal. No invented additional features. Keep all UI text in English, exact labels where specified.

## Corrective edit

Precise single-text UI correction to the supplied four-panel nocx storyboard. In ONLY PANEL 03, the lower-left application screenshot, change the pane-header text 'Input: claude' to 'Input: Activity'. The Mark reviewed button in that panel has keyboard focus, so this label must name Activity. Preserve every other pixel, composition, panel, caption, illustration, tab state, text, icon, font, color and spacing as closely as possible. In panel 02 keep 'Input: claude'. In panel 01 keep 'Input: nocx'. In panel 04 keep 'Input: Activity'. Do not redesign or add any elements.

