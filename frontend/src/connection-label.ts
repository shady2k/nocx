// How a saved connection is named to the person who saved it (nocx-ouru5.1.2).
//
// The owner, 2026-11-08: an ssh tab opened from a saved connection showed the
// host alone — the IP — in the tab, and `dev@<ip> : ~` in the composer. What
// they wanted was BOTH, the name first and the host beside it, because the
// name is the thing they chose and the host is the thing the machine calls
// itself. A connection with no name keeps the host alone.
//
// Two surfaces say it — the tab strip's title and the composer's place line —
// so the wording has one owner here. The two disagreeing is how a tab and the
// prompt beside it start naming different connections.
//
// The composer does NOT use the string: it renders the two facts as separate
// parts of its PromptContext, so the name reads at the same weight as the rest
// of that line and the host keeps its own (strong) emphasis. What both share is
// the RULE — name first, host beside it, host alone when there is no name —
// and this function is it.

/** Whether a connection's NAME is the machine said a second time (nocx-ygfkq).
 *
 *  The owner's `macmini` connection was saved with its own hostname as its
 *  name, so every surface that says both printed `macmini · macmini` — a tab
 *  whose title was one word twice, and a composer line whose "which
 *  connection" and "which machine" answers were the same word.
 *
 *  `hosts` are the spellings a surface prints for that machine: the bare host
 *  a tab's title carries, and the `user@host` a prompt line on the far side
 *  shows. A name equal to any of them adds nothing a reader does not already
 *  have, and an EMPTY name repeats it too — a surface that prints " · host"
 *  for a blank name is the separator bug, not a name.
 *
 *  Both surfaces ask this one function, because neither can see the other's
 *  rendering: a tab drops the duplicate by `connectionLabel`'s rule and the
 *  composer drops the same one before it hands the name to PromptContext. */
export function nameRepeatsHost(name: string | undefined, ...hosts: string[]): boolean {
  const chosen = name?.trim() ?? ''
  if (chosen === '') return true
  return hosts.some((host) => host !== '' && chosen === host)
}

/** `Production · 10.0.0.5`, or `10.0.0.5` when the connection has no name,
 *  or `''` when there is no host either (a local pane is not a connection). */
export function connectionLabel(name: string | undefined, host: string): string {
  if (host === '') return ''
  // A NAME THAT IS THE HOST IS NOT A SECOND FACT (nocx-ygfkq). Comparing them
  // here is the only place that can: both callers pass the same pair, and
  // neither can see the other's rendering.
  if (nameRepeatsHost(name, host)) return host
  return `${name?.trim() ?? ''} · ${host}`
}
