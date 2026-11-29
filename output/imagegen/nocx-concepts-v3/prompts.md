# Session transition storyboard prompts

Generated with the built-in imagegen tool. Conceptual UI only; agent output is illustrative.

## Initial generation

Use case: ui-mockup.
Create a high-resolution UX transition storyboard for nocx showing FIVE STATES OF ONE TERMINAL SESSION, not five unrelated design options. Use the reference image only for graphite palette, typography and application chrome; correct its duplicated paths and avoid copying its two-pane layout. Deliver one meticulously designed landscape/near-square design board, approximately 2400x2100 pixels, with a 2-column by 3-row grid. Cells 1-5 each contain a numbered title, a realistic sharp desktop UI screenshot, and one short transition caption below. Cell 6 is a compact textual interaction legend, NOT a sixth application screen. Read order left-to-right then top-to-bottom. Pale neutral gray board background, dark graphite app screenshots, dark board labels, generous precise gutters. Screenshots use consistent identical window dimensions, context, spacing and content across all five frames. Strong readable type at final resolution; concise UI copy; no marketing slogans, glow, decorative illustrations, or fake graphical agent chat.

GLOBAL APP DESIGN / INVARIANTS:
Every screenshot shows the SAME ONE terminal pane. Dark flat #141619 terminal, #1b1e22 chrome, delicate separators, warm off-white regular-weight monospace terminal text, restrained periwinkle focus accent. macOS traffic lights in a reserved left area of 40px top chrome, ONE tab '1  nocx' selected with subtle background only; no blue tab top line. Narrow RIGHT activity rail with small folder, connection, git, notes icons and settings bottom. One compact pane header contains 'dev@devbox · ~/repos/nocx' ONCE ONLY per screenshot, and a short keyboard recipient label at right. Do not repeat the path in tab names, command headers or composer. Current context has one owner. At most ONE Stop action per screenshot, located in the running command header, never in footer. No send arrows, no Send input button, no bottom statusbar, no UTF-8. One scrollbar for the whole terminal history, NEVER a scrollbar nested inside a command. No large empty space. Agent is running in the MAIN BUFFER: previous shell output remains visible above its command. It is not alternate-screen, not a modal and not an app-owned chat. The agent's own text prompt is unboxed terminal content; visually different from the nocx boxed shell editor.

STATE 1, top left:
Title outside screenshot '01  Compose'.
Pane header recipient 'Input: nocx'.
Transcript shows prior shell command 'git status --short', output ' M frontend/src/terminal.ts', thin separator. Bottom compact 44px nocx shell editor contains small 'Run' mode control and typed 'claude' with visible caret. No path inside editor. Active editor has fine focus border, no submit arrow. Caption outside: 'Enter launches the process and transfers keyboard input.'

STATE 2, top right:
Title '02  Agent owns input'.
Same preceding git command still visible. Below, shell command header 'claude' with 'Running · 00:18' and ONE small Stop button. The compact nocx shell editor is entirely absent.
Agent terminal output, all plain monospace:
'> Review the terminal changes'
'Reading frontend/src/terminal.ts'
'Found two places to simplify focus handling.'
'Show the proposed diff? [y/N]'
Show a block caret immediately after '[y/N]' so ordinary typing clearly answers the agent.
Pane header 'Input: agent' and small app-focus action icon with tooltip 'Focus nocx controls' (no invented key binding). Caption: 'Type y + Enter directly. Use Files or the app-focus shortcut to leave.'
Make agent output a realistic short interactive terminal transcript without huge branding or invented GUI controls.

STATE 3, middle left:
Title '03  Inspect files'.
The SAME agent process remains live, same command header, ONE Stop action. Terminal occupies left 65% inside window; Files sidebar is open to the right, immediately before activity rail. Sidebar header 'Files · devbox', small pin glyph signifying fixed source, no repeated directory path. Simple tree 'frontend' > 'src' > selected 'terminal.ts', also 'docs', 'internal', 'README.md'. A visible fine focus outline on selected file row. Agent transcript now reads 'Proposed diff ready.' and '> ' with NO visible caret, since agent does not own keyboard. Pane header recipient 'Input: Files', with an explicit compact 'Focus terminal' text action. Terminal remains readable, no disabling overlay. Caption: 'Files keeps its source. The agent keeps running without keyboard focus.'

STATE 4, middle right:
Title '04  Return to agent'.
Sidebar remains open with the SAME source and file selection, but selection no longer has a focus outline. Terminal now has focus, indicated by a fine perimeter accent (not tab styling). Pane header 'Input: agent'. Same claude running header and exactly one Stop action. In agent's unboxed plain monospace prompt show '> Show the diff' with visible caret after diff. Nocx shell editor is absent. Caption: 'Click the terminal or choose Focus terminal. Keystrokes return to the agent.'

STATE 5, bottom left:
Title '05  Back to shell'.
Keep Files sidebar open with the same source. Agent command header 'claude' is now 'Finished · 02:14', NO Stop action. Transcript retains the previous output and shows user '> /exit' then 'Session ended.' Only now a compact nocx boxed shell editor reappears at bottom, small Run control and typed 'git diff' with caret. Header 'Input: nocx'. Caption: 'On process exit, restore shell input if focus was still in the terminal.'

CELL 6 bottom right:
A compact beautifully typeset legend on the light board (no application window), heading 'Interaction contract'.
Five short plain text lines, ample spacing:
'Context lives in the pane header.'
'One keyboard recipient at a time.'
'One Stop action. One history scrollbar.'
'Agent redraws replace content in place.'
'Exiting never steals focus from Files.'
Then a small understated flow at bottom 'nocx → agent → Files → agent → nocx'.
All text English, exact concise wording. Small footer 'nocx / session interaction concept' and 'Illustrative agent output'. Do not imply actual implementation, no test results as evidence.
Prioritize faithful behavior and consistency over ornamental beauty. Five readable app frames, precisely aligned.

## Final corrective edit

Edit the supplied nocx five-state storyboard. Preserve the complete 2-column/3-row board composition, every frame, captions, palette, dimensions, typography, sidebar, and all unrelated content. Make ONLY these precise corrections consistently: (1) In ALL FIVE terminal screenshots, remove the redundant terminal prompt metadata line '~/repos/nocx on [branch icon] main' above '$ git status --short'. This path must appear ONLY ONCE in each screenshot, in the existing top pane header 'dev@devbox · ~/repos/nocx'. Keep the '$ git status --short' command and file output; let this content move up by the removed single line. No cwd anywhere inside the transcript or shell editor. (2) In screenshot 03 'Inspect files', replace the ellipsis at the right of the pane header with a clearly readable small text action 'Focus terminal'. Keep 'Input: Files' visible; shorten the left header's hostname to 'devbox' if needed for width but keep '~/repos/nocx' once. If needed place 'Focus terminal' in one compact second header line within this frame only, but prefer a single header. This action is the explicit keyboard return from Files to the running program. (3) In screenshot 02, change the caption to 'Type y + Enter directly. Click Files or Focus nocx controls to leave.' This removes the claim about an unspecified shortcut. Keep the existing Focus nocx controls tooltip. No other changes. This is a precise UI cleanup, do not redesign, do not insert extra windows, do not add more paths, input editors, status bars or Stop buttons.

