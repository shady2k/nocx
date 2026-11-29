# Background input request storyboard

Generated with the built-in imagegen tool. Conceptual UI; agent output is illustrative.

## Generation prompt

Use case: ui-mockup.
Create a NEW high-fidelity UX storyboard for nocx: a background terminal asks for input, the user switches with Command+2, answers, and the process continues. ONE large image, a polished 2-by-2 grid of FOUR equally sized realistic desktop application screenshots with concise numbered captions. Aim for 2400x1800 resolution, landscape 4:3. Light warm-gray presentation board, graphite application windows, generous gutters, crisp typography. The supplied image is ONLY a reference for colors and visual polish; do NOT copy its five-state layout, one-tab structure, redundant controls, Stop button, pin icon or Input: agent text.

Top board title: 'A background session needs you'
Subtitle: 'One request. No stolen focus. A keyboard path back.'
Four panels in reading order left-to-right top row, then left-to-right bottom row. Number and title above each app screenshot; one short transition caption below. All app screenshots have SAME size and consistent geometry. No gratuitous logos or illustrations.

SHARED UI RULES — IMPORTANT:
Dark flat #141619 canvas, #1b1e22 chrome, hairline neutral separators, warm white regular-weight monospace, muted readable gray metadata, a small periwinkle focus accent, restrained amber reserved for Needs input. Compact macOS window traffic lights followed by TWO TABS '1  Shell' and '2  Review', plus a small plus icon. The selected tab has a subtly raised background, NEVER a blue top border. Rightmost compact activity rail with small consistent thin-line Files, Connections, Git, Notifications, Settings icons; NO open sidebar in any frame. A single compact pane context header under tabs contains 'dev@devbox · ~/repos/nocx' at left, recipient label at right. Folder appears EXACTLY ONCE PER SCREEN, ONLY HERE. Never render path/branch prompts in command history, tab titles or composer. No pin or Focus terminal button. No bottom statusbar. No Send input button. No send arrow. No nested scrollbars.
Every shell command has one identical fixed-height heading row: command text left, quiet status/duration and actions right, output below. Same structure for completed 'git diff --stat' and running 'claude'. Do not create different header designs for agents. Command headings are plain slim horizontal rows, not cards. For claude, exactly ONE action 'Send Ctrl+C' in its command header next to the ellipsis menu. NO action named Stop, Kill or Cancel step anywhere.
The review process runs in MAIN BUFFER, beneath previous shell command history; not an alternate-screen TUI and not a GUI chat. Its own prompt is plain terminal text with a block caret. No nocx shell composer while claude runs. Agent output is explicitly illustrative, not a reproduction of a particular CLI version.

PANEL 1 TOP LEFT:
Title '01  The request arrives in the background'
Active tab '1  Shell'. Inactive tab '2  Review' shows BOTH a tiny filled amber unread dot BEFORE the numeral 2 AND a compact outlined question-in-circle plus text 'Needs input' AFTER Review. Must fit without crushing the label. NO spinner on the waiting tab. The keyboard focus STAYS in Shell.
Context header recipient 'Input: nocx'.
Visible command header 'git diff --stat' with '0.1s' and ellipsis on right. Output:
'frontend/src/terminal.ts | 12 ++++++------'
'1 file changed, 6 insertions(+), 6 deletions(-)'
Below is compact 44px nocx input at window bottom: small Run mode control and DRAFT TEXT 'git diff' with a visible caret. No send arrow. Main terminal area enough output to feel natural, no extra duplicated context.
Caption: 'The amber dot is unread. Needs input is unresolved. Focus stays in Shell.'
Small secondary board annotation below caption: 'Sound off by default; no automatic tab switch.'

PANEL 2 TOP RIGHT:
Title '02  Press ⌘2 to inspect'
Tab '2  Review' is now ACTIVE and its amber unread dot is GONE, but the outlined question icon and 'Needs input' label REMAIN. Tab 1 inactive plain.
Header recipient 'Input: claude'.
Earlier completed command header 'git status --short', right '0.1s', output ' M frontend/src/terminal.ts', thin divider.
Then identically shaped command heading 'claude', right 'Running · 00:42', ONE 'Send Ctrl+C' control, ellipsis.
Output:
'> Review the terminal changes'
'Reading frontend/src/terminal.ts'
'I can run the focused tests before continuing.'
'Run the tests? [y/N] ▉'
Keep a visible block caret at the question. No new shell editor.
Caption: 'Opening marks it read. It does not answer or clear the request.'
Small secondary board annotation: '⌘2 selects Review and focuses its current terminal.'

PANEL 3 BOTTOM LEFT:
Title '03  Answer in the terminal'
Same active Review tab still with Needs input and NO unread dot. Header Input: claude. Same command headers and output as panel 2, same geometry, duration '00:45'. At the question show EXACTLY 'Run the tests? [y/N] y▉'. This is the state AFTER typing y but BEFORE pressing Enter, so Needs input is still shown. No graphical yes/no dialog, no app-level approval buttons and no shell composer. Prompt belongs to the running program.
Caption: 'Type y, then Enter. Merely typing does not resolve the request.'
Small secondary board annotation: 'The answer goes to this terminal only.'

PANEL 4 BOTTOM RIGHT:
Title '04  The process continues'
Same active Review tab, NO unread dot, NO question icon, NO Needs input text. Instead a tiny subtle spinner and text 'Working' after Review. No green success/check mark: the process is still running.
Context header Input: claude.
Same completed git command above, same claude header 'Running · 00:47', ONE Send Ctrl+C control and ellipsis, same row height and positions.
The terminal transcript now reads:
'> Review the terminal changes'
'Run the tests? [y/N] y'
'Running focused tests…'
'Checking terminal input handling…'
No question caret; a quiet activity indicator beside the last line; no shell composer.
Caption: 'Clear Needs input when the session confirms it has resumed.'
Secondary annotation: '⌘1 returns to Shell; the git diff draft is preserved.'

Bottom board footer, small but readable:
'Unread and unresolved are separate states. One notification per new request.'
'Conceptual UI · illustrative agent output · not an implemented screen'
Emphasize continuity: exact same tabs, command anatomy, program identity, geometry. Clearly distinguish the unread DOT from the persistent Needs input LABEL, and maintain persistent waiting after focus until the answer is submitted and the program resumes. Make this look like a professional product design review artifact, sharp readable English text, no extraneous screens.

