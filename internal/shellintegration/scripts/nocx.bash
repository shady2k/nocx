# nocx shell integration for bash
# Activated when NOCX_SHELL_INTEGRATION is set.
# Emits OSC 133 (A/B/C/D) command markers and OSC 7 (cwd).

if [[ -z "${NOCX_SHELL_INTEGRATION:-}" ]]; then
    return 2>/dev/null || exit 0
fi

if [[ -n "${__nocx_loaded:-}" ]]; then
    return 2>/dev/null || exit 0
fi
__nocx_loaded=1
__nocx_script_version=@NOCX_SCRIPT_VERSION@


# --- Authenticated lifecycle channel (ADR-0024, docs/lifecycle-protocol.md) ---
#
# The command lifecycle rides a channel that is not the tty; every envelope
# THIS SHELL SENDS is authenticated by the per-epoch capability. The
# capability reaches the shell through one of the two forms ADR-0049 left
# standing (internal/shellintegration/capability_source.go): read once from
# an inherited, already-unlinked descriptor and closed, or written into the
# text of an rcfile that is itself delivered through a descriptor. Either
# way it is NEVER in the environment, never exported, and never a filesystem
# name. A shell without a capability, a transport or an accept is a
# conventional terminal: the native prompt stays visible and no lifecycle
# event is sent (ADR-0024 decisions 3 and 9).
#
# Nothing the shell RECEIVES carries a capability, and that asymmetry is the
# point (nocx-aqz7o). This descriptor is inherited by every descendant of
# this shell, so a bearer written on the inbound-to-the-shell direction would
# be readable by exactly the actor the capability exists to exclude. Frames
# arriving here are identified by domain and epoch, which are names.
#
# The envelope addresses lane, domain and epoch explicitly — they are names,
# not secrets, and arrive via the launcher environment (NOCX_LIFECYCLE_*) or
# the in-band dispatcher. The transport is either an inherited descriptor
# (NOCX_LIFECYCLE_FD, local) or a loopback TCP port (NOCX_LIFECYCLE_PORT,
# remote and in-band).
__nocx_cap="${__nocx_cap:-}"
# A user rc running under `set -a` would auto-export the bootstrap's
# assignment, publishing the capability in /proc/<pid>/environ; drop the
# export attribute explicitly (the capability is assigned exactly once, so
# this sticks — same pattern as __nocx_snapshot_nonce).
export -n __nocx_cap 2>/dev/null
# The frame bound, declared ONCE and used both in the hello this shell sends
# and in the length check below. It was two literals, and raising only the
# advertised one left the reader rejecting frames the kernel was entitled to
# send: the ssh child's grant is a whole remote launcher (~77 KiB), so the
# read failed instantly and the parent ran the user's ssh conventionally with
# no diagnostic (nocx-beib). Keep in step with lifecycle.MaxFrameBytes.
__nocx_lc_max_frame=262144
# Reinstall current hooks after either the installer gate or launcher loaded
# us, retaining a live stream only for this full owner key (nocx-5qa8h):
# shell: another interpreter must not inherit this dialect's state.
# pid: a newly executed shell must establish its own channel.
# subshell depth: a fork retains $$ but cannot share a copied sequence.
# lane: another pane must not inherit this pane's stream.
# domain: a nested environment must not speak for its parent.
# epoch: a replacement channel must not inherit a retired sequence.
__nocx_lc_owns_channel() {
    [[ "${__nocx_lc_shell:-}" == "bash" \
    && "${__nocx_lc_owner:-}" == "$$" && "${__nocx_lc_active:-0}" == 1 \
    && "${__nocx_lc_subshell:-}" == "${BASH_SUBSHELL:-0}" \
    && "${__nocx_lc_lane:-}" == "${1-${__nocx_lc_lane:-}}" \
    && "${__nocx_lc_dom:-}" == "${2-${__nocx_lc_dom:-}}" \
    && "${__nocx_lc_epoch:-}" == "${3-${__nocx_lc_epoch:-}}" ]]
}
__nocx_lc_reuse=0
# In-band source assignments are temporary: runtime sends use the established
# address; a re-source must additionally match its prospective address.
if __nocx_lc_owns_channel "${NOCX_LIFECYCLE_LANE:-}" "${NOCX_LIFECYCLE_DOMAIN:-}" "${NOCX_LIFECYCLE_EPOCH:-}"; then
    __nocx_lc_reuse=1
else
    __nocx_lc_lane="${NOCX_LIFECYCLE_LANE:-}"
    __nocx_lc_dom="${NOCX_LIFECYCLE_DOMAIN:-}"
    __nocx_lc_epoch="${NOCX_LIFECYCLE_EPOCH:-}"
    __nocx_lc_fd="${NOCX_LIFECYCLE_FD:-}"
    __nocx_lc_port="${NOCX_LIFECYCLE_PORT:-}"
    if [[ "${NOCX_LIFECYCLE_TIMEOUT_MS:-}" =~ ^[0-9]+$ ]] && (( NOCX_LIFECYCLE_TIMEOUT_MS >= 1 )); then
        __nocx_lc_timeout_s=$(( (NOCX_LIFECYCLE_TIMEOUT_MS + 999) / 1000 ))
    else
        # Matches the kernel's hello_timeout (protocol doc §5): a shell that
        # gives up before the kernel's own budget would strand an accept that
        # arrives late, leaving an Established domain with no consumer.
        __nocx_lc_timeout_s=10
    fi
    __nocx_lc_active=0
    __nocx_lc_seq=0
    __nocx_lc_attempt_open=0
    __nocx_lc_attempt_n=0
    __nocx_lc_attempt_id=''
    __nocx_lc_last_completed_id=''
    __nocx_lc_last_completed_code=''
    __nocx_lc_desynced=0
    __nocx_lc_frame=''
    __nocx_lc_lane_esc=''
    __nocx_lc_dom_esc=''
    # How this shell answers "is the channel readable right now, consuming
    # nothing" — resolved ONCE by __nocx_lc_resolve_probe, never per call. See it
    # for why the answer is per-bash-version and why it is cached.
    __nocx_lc_probe_mode=''
    __nocx_lc_probe_helper=''
fi

# JSON-escape one string into __nocx_lc_json_escaped. Backslash, quote and
# the C0/DEL bytes JSON forbids are escaped; raw UTF-8 passes through (the
# byte length — not the character length — is what frames are sized by, so
# __nocx_lc_send computes it under LC_ALL=C).
__nocx_lc_json_escape() {
    local s="$1" i c code hex out LC_ALL=C
    out=${s//\\/\\\\}
    out=${out//\"/\\\"}
    out=${out//$'\n'/\\n}
    out=${out//$'\t'/\\t}
    out=${out//$'\r'/\\r}
    out=${out//$'\b'/\\b}
    out=${out//$'\f'/\\f}
    # Remaining C0 (0x01-0x08, 0x0b, 0x0c, 0x0e-0x1f) and DEL break a JSON
    # string; the common escapes above already took \t \n \r \b \f, so only
    # the rare bytes reach the loop. Everything else passes through.
    if [[ "$out" == *[$'\001'-$'\010'$'\013'$'\014'$'\016'-$'\037'$'\177']* ]]; then
        for ((i = 0; i < ${#out}; i++)); do
            c="${out:i:1}"
            printf -v code '%d' "'$c"
            if (( code < 32 || code == 127 )); then
                printf -v hex '%02x' "$code"
                out="${out:0:i}\\u00${hex}${out:i+1}"
            fi
        done
    fi
    __nocx_lc_json_escaped=$out
}

# Send one envelope: 4-byte big-endian length prefix then the JSON bytes
# (protocol doc §6). Every envelope carries the full addressing tuple and
# the bearer capability; the sequence increments per envelope (doc §11).
__nocx_lc_send() {
    # $1 = event kind; $2 = extra JSON fields (leading comma) or empty
    local __evt="$1" __extra="${2:-}" __json __len __b0 __b1 __b2 __b3 LC_ALL=C
    [[ "$__evt" == hello ]] || __nocx_lc_owns_channel || return 1
    __nocx_lc_seq=$(( __nocx_lc_seq + 1 ))
    __json="{\"v\":1,\"lane\":\"${__nocx_lc_lane_esc}\",\"dom\":\"${__nocx_lc_dom_esc}\",\"epoch\":${__nocx_lc_epoch},\"seq\":${__nocx_lc_seq},\"cap\":\"${__nocx_cap}\",\"evt\":\"${__evt}\"${__extra}}"
    __len=${#__json}
    __b0=$(( (__len >> 24) & 0xff )); __b1=$(( (__len >> 16) & 0xff ))
    __b2=$(( (__len >> 8) & 0xff )); __b3=$(( __len & 0xff ))
    builtin printf "\\$(printf '%03o' "$__b0")\\$(printf '%03o' "$__b1")\\$(printf '%03o' "$__b2")\\$(printf '%03o' "$__b3")%s" "$__json" >&"$__nocx_lc_fd" 2>/dev/null
}

# Decide, once per shell, how to ask "is the channel readable right now?"
# without consuming a byte. Consuming is not allowed: the frame's 4-byte
# length prefix is mostly NULs, `read` cannot hold a NUL, and dd must see the
# prefix whole — a probe that took one byte would corrupt the frame it was
# probing for.
#
#   builtin  bash 4.1+: `read -t 0 -N 0` is exactly this operation.
#   helper   bash 3.2 (macOS's /bin/bash) has NO such operation at all —
#            `-N` is 4.1+ and `-t 0` in 3.2 is a zero-second timeout, not a
#            poll. perl's select() is, and perl is part of the macOS base
#            system. Measured at 2ms per call, against ~2ms for the fence's
#            own od+tr, and the child inherits the descriptor with no
#            redirection (both measured on a real 3.2).
#   none     neither: the channel cannot be read, so it is never activated
#            and the session is a conventional terminal with its native
#            prompt — the honest floor, reached on no machine this product
#            ships to, and present so the refusal is stated rather than
#            silent.
#
# Cached rather than re-tested per call because the shell's version is a
# constant for the life of the process, and the refresh poll runs at EVERY
# prompt — the user's critical path.
#
# This replaced the same `read -r -t 0 -N 0` inlined at three call sites,
# which is how bash 3.2 came to hang its handshake in three places at once
# (nocx-sw4p): the hello was sent, the accept could never be read, the domain
# never activated, and every macOS bash session was a conventional terminal.
__nocx_lc_resolve_probe() {
    if (( ${BASH_VERSINFO[0]:-0} > 4 || (${BASH_VERSINFO[0]:-0} == 4 && ${BASH_VERSINFO[1]:-0} >= 1) )); then
        __nocx_lc_probe_mode=builtin
        return 0
    fi
    local __cand
    for __cand in /usr/bin/perl perl; do
        if command -v "$__cand" >/dev/null 2>&1; then
            __nocx_lc_probe_helper="$__cand"
            __nocx_lc_probe_mode=helper
            return 0
        fi
    done
    __nocx_lc_probe_mode=none
    return 1
}

# THE INTERRUPT HAS A SECOND WITNESS, and it does not depend on any trap
# (nocx-ouru5.1.11). It lives here, above the first wait that calls it,
# because a shell can wait while it is still sourcing this file (the grant a
# nested activation reads is one) and a call to a function defined further
# down is a `command not found` in the pane.
#
# A cancel window's wait is a loop of short blocking children — the `sleep 1`
# between probes, the `dd` that reads a frame — and the window's INT trap arms
# for exactly that time. That trap is the first witness, and it is not a
# promise. bash runs a trap for a foreground child only once that child exits,
# and CI captured the case where the trap's own run was LOST outright: the pane
# printed
#
#   bash: interrupt trap: line 2: unexpected EOF while looking for matching `)'
#
# and went on waiting — `^C` echoed, then nothing — for as long as the test
# watched: ten rounds of the loop with the cancel fact still unset. The
# open-question wait has no deadline by design, so nothing else could end it:
# the launch the person cancelled sat inside the wrapper for ever.
#
# The second witness is the wait child itself. bash reports a child killed by
# SIGINT as 130 (131 for SIGQUIT), and the shell observes that status whether
# or not any trap ever ran. Recording it makes the cancel independent of the
# trap's fate, which is where it belonged: the interrupt did reach the pane,
# and the pane must say so.
__nocx_agent_note_int() {
    case "${1:-0}" in
        130|131) : ;;
        *) return 0 ;;
    esac
    # Only a window reads a child's death as this cancel: outside one, a Ctrl+C
    # at the prompt is the prompt's business.
    (( ${__nocx_agent_cancel_armed:-0} )) || return 0
    __nocx_agent_cancelled=1
    __nocx_agent_launch_cancelled=1
    return 0
}

# Succeeds iff a byte is available on the channel right now. Consumes
# nothing, blocks never — both arms are non-blocking by construction.
#
# The helper arm interpolates the descriptor NUMBER into a perl program, so
# __nocx_lc_fd must be digits; __nocx_lc_init's config gate is what
# guarantees that, and it is a hard requirement of this function rather than
# a nicety.
__nocx_lc_probe_readable() {
    case "$__nocx_lc_probe_mode" in
        builtin)
            LC_ALL=C IFS= read -r -t 0 -N 0 <&"$__nocx_lc_fd" 2>/dev/null
            ;;
        helper)
            # The channel arrives on the helper's STDIN, via the same `<&$fd`
            # redirection dd uses two functions down — NOT by letting the
            # helper inherit the descriptor by number.
            #
            # That distinction is the whole correctness of this arm. A
            # redirection DUPS, and a dup clears close-on-exec for the copy;
            # plain inheritance does not, so a close-on-exec channel simply
            # is not there in the helper. select() on a descriptor that is not
            # open returns -1, which is indistinguishable from "no data" — the
            # probe reports empty forever on a channel that has a frame
            # waiting. Measured: the nested child's accept sat readable on fd
            # 3 (dd took its 0000009b header immediately) while this arm
            # answered "empty" four times a second (nocx-aupk).
            #
            # It also takes the descriptor number out of the helper's program
            # text, so the poll cannot be shaped by the environment at all.
            "$__nocx_lc_probe_helper" -e \
                'vec($r,0,1)=1; exit(select($r,undef,undef,0)>0 ? 0 : 1)' \
                <&"$__nocx_lc_fd" 2>/dev/null
            ;;
        *)
            return 1
            ;;
    esac
}

# Wait for the transport to become readable, bounded by the handshake
# timeout, consuming nothing. bash's `read` cannot hold NUL bytes, so the
# binary length prefix must be read by dd|od instead. A closed channel fails on
# the first probe instead of waiting it out (fail-open, decision 3).
#
# THE BOUND IS ELAPSED TIME, AND THE POLL IS A SLICE, because the answer here
# is what the pane's whole startup waits on. It used to be ten rounds of
# `sleep 1`, which is a bound in FORKS rather than seconds: `sleep` is not a
# builtin, so a loaded machine makes a round cost more than the second it
# asks for (the same defect __nocx_prompt_command's snapshot grace was fixed
# for), a round whose `sleep` cannot fork burns the whole budget in
# microseconds, and the pane cannot notice its accept before the next
# round — measured here: an accept written 1.5 s after hello was picked up
# at 2.03 s, so half a second of the startup was spent asleep with the frame
# already waiting. The slice is 50 ms where a live kernel answers (the first
# second of the wait) and 250 ms after that, so a late frame is noticed within
# a quarter second and a dead channel still costs a few dozen forks and not two
# hundred (nocx-a62cl.6.5).
__nocx_lc_wait_readable() {
    # $1 = timeout in seconds (defaults to the handshake timeout). The
    # refresh poll passes a short bound: the prompt is the user's critical
    # path, and a partial or stalled frame must never hold it.
    local __t="${1:-$__nocx_lc_timeout_s}" __deadline __fine __probe_rc __slice=0.05
    # $SECONDS is bash's own integer counter — no fork to read the clock, and
    # present in every bash this script parses on (3.2 included).
    __deadline=$(( SECONDS + __t ))
    __fine=$(( SECONDS + 1 ))
    while :; do
        __probe_rc=0
        __nocx_lc_probe_readable || __probe_rc=$?
        if (( __probe_rc == 0 )); then
            return 0 # data is available; the caller reads it
        fi
        # A probe interrupted by the interrupt reports 130 too: the window's
        # second witness, recorded before any sleep is even started.
        __nocx_agent_note_int "$__probe_rc"
        (( SECONDS < __deadline )) || return 1 # the bound expired: fail open
        (( SECONDS < __fine )) || __slice=0.25
        sleep "$__slice"
        __nocx_agent_note_int $?
    done
}

# Read one length-prefixed JSON frame into __nocx_lc_frame. Any framing
# failure (EOF, garbage, oversize) returns non-zero and the caller fails
# open: a conventional terminal is the safe direction. $1, when given, is
# the per-read timeout in seconds (the refresh poll bounds the prompt).
__nocx_lc_read_frame() {
    local __hdr __len LC_ALL=C __t="${1:-}"
    __nocx_lc_wait_readable "${__t:-$__nocx_lc_timeout_s}" || return 1
    # `dd bs=1 count=4` and not `od -N4`: od reads its input through stdio,
    # so on a socket it takes a whole buffer — the frame's body with its
    # header — and -N only limits what it prints. The body is then gone and
    # the read below finds nothing (macOS ci-mac, a nested bash child under
    # fish: hello sent, prompt_ready never). dd with a one-byte block reads
    # exactly the four bytes and leaves the body on the channel
    # (nocx-a62cl.6.5).
    __hdr="$(dd bs=1 count=4 2>/dev/null <&"$__nocx_lc_fd" | od -An -tx1)"
    __hdr="${__hdr//[[:space:]]/}"
    [[ "$__hdr" =~ ^[0-9a-f]{8}$ ]] || return 1
    __len=$(( 16#$__hdr ))
    (( __len > 0 && __len <= __nocx_lc_max_frame )) || return 1
    __nocx_lc_wait_readable "${__t:-$__nocx_lc_timeout_s}" || return 1
    __nocx_lc_frame="$(dd bs=1 count="$__len" 2>/dev/null <&"$__nocx_lc_fd")"
    # A frame whose bytes stopped short because dd died of the interrupt is the
    # interrupt, not a dead channel (nocx-ouru5.1.11): a window records it.
    __nocx_agent_note_int $?
    (( ${#__nocx_lc_frame} == __len )) || return 1
    return 0
}

# Answer a pending refresh_request with an authenticated snapshot (protocol
# doc §10, ADR-0024 decision 7). The kernel demands this when a framing gap
# desynchronized the domain; ONLY a snapshot answering the request restores
# authority, so this runs at every prompt and must not lose the request.
#
# The shell can only speak from a prompt — an idle shell in readline runs no
# traps (nocx-z9s9.16) — so the poll is prompt-boundary. It is non-blocking
# in the common case (`read -t 0` probes, consuming nothing): no frame
# pending, the prompt costs nothing.
# The shell names its own attempts: it mints an id per command at start —
# the app mints its own and no outbound envelope carries one back
# (protocol §8) — and the kernel learns the shell's id at attach, resolving
# it as a per-attempt alias. The snapshot reports last_completed — the
# attempt the shell just finished, with the REAL exit status — whenever one
# exists, so a completion the gap swallowed still reconciles to its real
# status instead of to unknown. active_attempt is never reported: the shell
# answers only from a prompt, where nothing is running. shell_state is
# at_prompt because this runs from a prompt; next_seq is the shell's next
# sequence, strictly greater than the snapshot's own (the kernel rejects
# `next_seq <= seq`).
# On success restores a visible prompt: a Desynchronized domain is not live
# (decision 9), and the marker-only suppression would leave an invisible
# prompt taking raw input. The shell cannot observe the snapshot's
# acceptance (no ack envelope exists), so once desynced it keeps the visible
# prompt — a visible prompt is never the failure mode; an invisible one over
# a desynchronized domain is.
__nocx_lc_ans_refresh() {
    local __rid
    # Handoff gate (nocx-u7uh.11): while a nested child is live, the child
    # owns the channel stream — the parent reads nothing (§9). The parent
    # resumes at its next prompt boundary, which is exactly when the latch
    # clears.
    if [[ "${__nocx_nested_active:-0}" == "1" ]]; then
        return 1
    fi
    if ! __nocx_lc_probe_readable; then
        return 1
    fi
    # A frame is buffered (the kernel writes each envelope in one write);
    # the short bound is a stall guard, not a working budget.
    __nocx_lc_read_frame 1 || return 1
    case "$__nocx_lc_frame" in
        *'"evt":"refresh_request"'*) : ;;
        *) return 1 ;; # not a refresh; leave it buffered for the next prompt
    esac
    __rid="${__nocx_lc_frame#*\"request\":\"}"
    __rid="${__rid%%\"*}"
    # Kernel-minted shape: req-<16 hex>. Anything else is not a request we
    # can answer — quoting it into the JSON would forge one.
    [[ "$__rid" =~ ^req-[0-9a-f]{16}$ ]] || return 1
    # The snapshot's own seq is seq+1 after this call; next_seq must be
    # strictly greater than it, and is the sequence the NEXT envelope will
    # carry — so it is seq+2 in pre-send terms.
    #
    # last_completed is the shell's own view (its id + the real exit
    # status), recorded by __nocx_prompt_command before the refresh can
    # preempt the complete. When no command just finished — the shell
    # genuinely has nothing to report — the field is omitted and the kernel
    # reconciles open attempts as unknown, never success.
    if [[ -n "${__nocx_lc_last_completed_id:-}" ]]; then
        __nocx_lc_send snapshot ',"request":"'"$__rid"'","shell_state":"at_prompt","last_completed":{"attempt":"'"$__nocx_lc_last_completed_id"'","exit_code":'"$__nocx_lc_last_completed_code"'},"next_seq":'"$(( __nocx_lc_seq + 2 ))"
    else
        __nocx_lc_send snapshot ',"request":"'"$__rid"'","shell_state":"at_prompt","next_seq":'"$(( __nocx_lc_seq + 2 ))"
    fi
    __nocx_lc_desynced=1
    return 0
}

# The render fence: 32 random bytes (64 hex chars) the shell generates when
# a command finishes and writes to the pty after the output. It is a
# rendezvous for render ordering and carries NO authority (protocol doc §8);
# when /dev/urandom is unavailable a session-scoped pseudo-random fallback
# is honest for a nonce whose only job is matching.
__nocx_lc_fence() {
    local f i
    f="$(od -An -N32 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')"
    if [[ -z "$f" ]]; then
        for ((i = 0; i < 16; i++)); do
            builtin printf -v f '%s%04x' "$f" "$RANDOM"
        done
    fi
    f="${f:0:64}"
    if [[ "$f" =~ ^[0-9a-f]{64}$ ]]; then
        __nocx_lc_fence_hex=$f
        return 0
    fi
    return 1
}

# Establish the channel: connect (or use the inherited descriptor), send
# hello (sequence 1), and wait — bounded — for accept. Only after accept may
# the shell suppress its prompt or emit lifecycle events (decision 3). Any
# failure leaves a conventional terminal with a visible native prompt.
__nocx_lc_init() {
    [[ "$__nocx_lc_reuse" == 1 ]] && return 0
    # A fork inherits the descriptor and credentials, never its ownership.
    if [[ "${__nocx_lc_owner:-}" == "$$" \
        && "${__nocx_lc_subshell:-}" != "${BASH_SUBSHELL:-0}" ]]; then
        return 0
    fi
    local __cfg_ok=0
    __nocx_lc_active=0
    # The descriptor and the port are DIGITS or they are nothing. Both come
    # from the environment, and both are interpolated into something that
    # executes: the descriptor into the probe helper's program text, the port
    # into a /dev/tcp path. Every other field here was already pinned to a
    # shape; these two were checked only for being non-empty.
    if [[ -n "$__nocx_cap" ]] && [[ "$__nocx_cap" =~ ^[0-9a-f]{64}$ ]] \
        && [[ -n "$__nocx_lc_lane" ]] && [[ -n "$__nocx_lc_dom" ]] \
        && [[ "$__nocx_lc_epoch" =~ ^[0-9]+$ ]] \
        && [[ -z "$__nocx_lc_fd" || "$__nocx_lc_fd" =~ ^[0-9]+$ ]] \
        && [[ -z "$__nocx_lc_port" || "$__nocx_lc_port" =~ ^[0-9]+$ ]] \
        && [[ -n "$__nocx_lc_fd" || -n "$__nocx_lc_port" ]]; then
        __cfg_ok=1
    fi
    if [[ "$__cfg_ok" != "1" ]]; then
        return 0
    fi
    # Before the first read of any kind — __nocx_lc_read_frame below is one.
    if ! __nocx_lc_resolve_probe; then
        return 0
    fi
    if [[ -n "$__nocx_lc_port" ]]; then
        # Remote / in-band transport: bash network redirection. The bind
        # address is the literal 127.0.0.1, never localhost (ADR-0024).
        #
        # A FIXED high descriptor, not bash's `exec {fd}<>...` dynamic
        # allocation: the {var} form is bash 4.1+, and macOS ships bash 3.2,
        # where the same text would open a file literally named "{var}".
        # fd 200 sits above the 3-9 range user scripts and POSIX sh use.
        # The 2>/dev/null is scoped to the GROUP: for `exec` every
        # redirection is permanent, and an unscoped one would redirect the
        # shell's stderr to /dev/null for the rest of the session —
        # readline writes the prompt to stderr, so the restored native
        # prompt (decisions 8/9) would be invisible.
        if ! { exec 200<>"/dev/tcp/127.0.0.1/$__nocx_lc_port"; } 2>/dev/null; then
            return 0
        fi
        __nocx_lc_fd=200
    fi
    __nocx_lc_json_escape "$__nocx_lc_lane"
    __nocx_lc_lane_esc=$__nocx_lc_json_escaped
    __nocx_lc_json_escape "$__nocx_lc_dom"
    __nocx_lc_dom_esc=$__nocx_lc_json_escaped
    # The bundle this shell was brought up from, so the backend can record
    # which hosts carry an installation without guessing. Only the far side
    # knows it: the publish prelude installs "v<version>" when it publishes
    # and ADOPTS whatever the manifest names when a newer bundle is already
    # there. Escaped rather than trusted — the launcher's own value is a
    # validated safe name, but NOCX_GENERATION is an ordinary environment
    # variable and anyone can set it before starting a shell.
    __nocx_lc_json_escape "${NOCX_GENERATION-}"
    __nocx_lc_gen_esc=$__nocx_lc_json_escaped
    if ! __nocx_lc_send hello ',"shell":"bash","max_frame":'"$__nocx_lc_max_frame"',"gen":"'"$__nocx_lc_gen_esc"'"'; then
        return 0
    fi
    if ! __nocx_lc_read_frame; then
        return 0
    fi
    # Three independent substring checks, not one ordered pattern: the
    # envelope's field order is the adapter's, and a case pattern like
    # *evt*dom* would silently reject a valid accept whose fields arrive in
    # the other order.
    #
    # The identity checked is the DOMAIN and the EPOCH, not the capability.
    # It used to be the capability, and that was wrong twice over: it made
    # the kernel echo the bearer back onto a descriptor every descendant of
    # this shell inherits (nocx-aqz7o), and it could never have authenticated
    # the peer anyway — the hello one frame earlier hands that peer the
    # capability. What the check is actually FOR is "is this accept mine",
    # and the domain and the epoch answer that exactly, out of values that
    # are already in this shell's environment and are not secrets. The epoch
    # pattern keeps its trailing comma so that epoch 12 does not match 123;
    # the envelope always has fields after the epoch, so the comma is there.
    case "$__nocx_lc_frame" in
        *'"evt":"accept"'*) : ;;
        *) return 0 ;;
    esac
    case "$__nocx_lc_frame" in
        *'"dom":"'"$__nocx_lc_dom_esc"'"'*) : ;;
        *) return 0 ;;
    esac
    case "$__nocx_lc_frame" in
        *'"epoch":'"$__nocx_lc_epoch"','*) : ;;
        *) return 0 ;;
    esac
    __nocx_lc_active=1
    __nocx_lc_shell=bash
    __nocx_lc_owner=$$
    __nocx_lc_subshell=${BASH_SUBSHELL:-0}
    export -n __nocx_lc_owner 2>/dev/null
    return 0
}
__nocx_lc_init

# --- Nested environments (nocx-u7uh.11) ---
# A nested environment (sudo -i, su -, ssh host) is a DIFFERENT shell than
# the parent, and protocol doc §9 gives it its own authenticated domain.
# The parent requests the child over this channel (domain_request), reads
# the grant (the kernel's answer, carrying the opaque bootstrap the parent
# executes), sends domain_suspended, and launches the child. The child owns
# the channel stream from its exec until it exits; the parent resumes at its
# next prompt boundary and sends domain_activated — the only way a suspended
# parent returns. A child that never establishes (refused bootstrap, sudo
# policy, no forwarding) still ends with the parent's activation: the
# stillborn interval (§9) is the expected path, not an error.
__nocx_nested_active=0
__nocx_nested_n=0
__nocx_nested_env=
__nocx_nested_host=
__nocx_nested_user=
__nocx_nested_port=0
# The ssh options the detector collected, in the order they were typed
# (nocx-c6z0). An array, because each token is one argv entry on the user's
# side and must stay one on the far side of the wire.
__nocx_nested_opts=()
__nocx_grant_bootstrap=
__nocx_nested_rc=
# Bounds the grant wait: the grant is composed synchronously by the backend
# pump (or refused with an empty bootstrap), so a few seconds is generous
# and a dead channel fails open without holding the user's command.
# Declared once per shell, not once per source: the rcfile deliberately
# re-sources the embedded script over an installer-era install (the same
# guard __nocx_snapshot_wait_ms uses), and a readonly cannot be re-declared.
if [[ -z "${__nocx_lc_grant_timeout_s:-}" ]]; then
    readonly __nocx_lc_grant_timeout_s=5
fi

# JSON unescape (bash): the grant's bootstrap is a JSON string on the wire
# (the frame is one JSON document); the shell extracts and decodes it. A
# decoding failure corrupts the rcfile, which makes the child conventional —
# the safe direction — so the decoder is best-effort by construction.
__nocx_lc_json_unescape() {
    # bash 3.2's ${var//pattern/replacement} is quadratic, and this decodes a
    # whole rcfile: measured 4655ms for 22 KiB against 8ms on bash 5, a factor
    # of 580, and the grant is larger than that. That is not a slow prompt, it
    # is a nested launch that misses its window — the user types `sudo -i` and
    # watches a frozen terminal while the shell decodes (nocx-aupk). Same
    # shape as nocx-beib, where a `${frame##*...}` scan cost 1.65s per
    # expansion; different string operation, same cliff.
    #
    # The helper resolved for the readable-probe decodes it in one pass
    # instead. The condition is the same condition — this bash is a 3.2 — so
    # it is read off the same latch rather than tested twice.
    if [[ "$__nocx_lc_probe_mode" == "helper" ]]; then
        __nocx_lc_json_unescape_helper "$1" && return 0
        # Falling through on helper failure is deliberate: a corrupted decode
        # makes the child conventional, which is the safe direction, but a
        # SLOW correct decode is better than a wrong one.
    fi
    __nocx_lc_json_unescape_native "$1"
}

# One left-to-right pass, which is also what makes it correct: a lone `\\`
# followed by `u0041` is a literal backslash then the text "u0041", and any
# decoder that resolves \uXXXX in a separate earlier pass gets that wrong.
# The trailing sentinel survives command substitution's newline stripping —
# the bootstrap legitimately ends in a newline, and losing it truncates the
# rcfile's last line.
__nocx_lc_json_unescape_helper() {
    local __out
    # The program is q{}/qq{} throughout so it can live inside a shell
    # single-quoted string without a quote of its own: one stray ' would end
    # the shell quoting and the rest would be parsed as shell.
    __out="$(
        builtin printf '%s' "$1" | "$__nocx_lc_probe_helper" -e '
            local $/; my $s = <STDIN>;
            my %m = (q{"},q{"}, q{\\},q{\\}, q{/},q{/}, q{b},qq{\b}, q{f},qq{\f},
                     q{n},qq{\n}, q{r},qq{\r}, q{t},qq{\t});
            $s =~ s{\\(?:u([0-9a-fA-F]{4})|(.))}
                   {defined $1 ? chr(hex $1) : (exists $m{$2} ? $m{$2} : $2)}gse;
            utf8::encode($s) if utf8::is_utf8($s);
            print $s, qq{\1};
        ' 2>/dev/null
    )" || return 1
    case "$__out" in
        *$'\1') : ;;
        *) return 1 ;; # no sentinel: the helper died mid-write
    esac
    __nocx_lc_json_unescaped="${__out%$'\1'}"
    return 0
}

__nocx_lc_json_unescape_native() {
    local s="$1" LC_ALL=C hex oct
    # Protect literal backslashes (\\ in JSON) before the single-char
    # escapes: a literal backslash must not be consumed by the \" or \n
    # passes below. The marker is DOMAIN-scoped: the payload being decoded
    # is itself shell source that CONTAINS this function's text, so any
    # fixed marker (like the payload's own __NOCX_BS__ references) would
    # collide with itself; the runtime domain value appears nowhere in the
    # payload's static text.
    s="${s//\\\\/__NOCX_BS_${__nocx_lc_dom}__}"
    s="${s//\\\"/\"}"
    s="${s//\\n/$'\n'}"
    s="${s//\\t/$'\t'}"
    s="${s//\\r/$'\r'}"
    s="${s//\\b/$'\b'}"
    s="${s//\\f/$'\f'}"
    s="${s//\\\//\/}"
    # \uXXXX is rare in the rcfile (printable ASCII dominates); convert it
    # to octal so one printf %b pass below decodes it with the rest.
    #
    # `\0` AND THREE DIGITS, and both halves are load-bearing. bash's
    # printf %b reads \0 followed by UP TO three octal digits, so the escape
    # must be exactly four characters or it eats the character after it
    # whenever that character is itself an octal digit. Go's JSON encoder
    # escapes <, > and & by default, so this text is full of them and the
    # adjacency is ordinary rather than exotic: the carrier loader's
    # `exec 2>&1` arrived as `exec 2>1`, because & came in as \u0026, was
    # written here as \046, and %b then read `\0461` as octal 461 — 305,
    # truncated to the byte 0x31, which is the digit 1. The remote loader
    # ran with its stderr redirected to a FILE named `1`, the far side never
    # integrated, and the only visible trace was a stray file in the
    # repository root (nocx-eoijp, nocx-tgl0k).
    #
    # The zsh twin needs the padding and NOT the zero: `(g:o:)` reads \NNN,
    # exactly three digits. Same idea, two grammars — which is precisely how
    # this survived, so do not copy one side's fix onto the other by eye.
    while [[ "$s" =~ \\u([0-9a-fA-F]{4}) ]]; do
        hex="${BASH_REMATCH[1]}"
        printf -v oct '%03o' "$((16#$hex))"
        s="${s//\\u$hex/\\0$oct}"
    done
    printf -v s '%b' "$s"
    s="${s//__NOCX_BS_${__nocx_lc_dom}__/\\}"
    __nocx_lc_json_unescaped="$s"
}

# Read the grant answering request $1 (bounded). Sets __nocx_grant_env and
# __nocx_grant_bootstrap; non-grant frames (a refresh demand, a stale grant
# from an earlier request) are handled or skipped. Returns non-zero on
# timeout or a dead channel — the parent then runs its command
# conventionally.
__nocx_lc_read_grant() {
    local __rid="$1" __t=0 __env __bootstrap
    __nocx_grant_bootstrap=
    __nocx_grant_env=
    while (( __t < __nocx_lc_grant_timeout_s )); do
        if ! __nocx_lc_probe_readable; then
            sleep 1
            __t=$(( __t + 1 ))
            continue
        fi
        __nocx_lc_read_frame 1 || return 1
        case "$__nocx_lc_frame" in
            *'"evt":"domain_grant"'*) : ;;
            *'"evt":"refresh_request"'*) __nocx_lc_ans_refresh || true; continue ;;
            *) continue ;; # a stale frame (e.g. a late accept): skip it
        esac
        case "$__nocx_lc_frame" in
            *'"request":"'"$__rid"'"'*) : ;;
            *) continue ;; # a grant for a different request: skip (stale)
        esac
        __env="${__nocx_lc_frame#*\"env\":\"}"
        __env="${__env%%\"*}"
        # The bootstrap is the grant's LAST field (the wire order is pinned
        # by the codec): when present, everything after its opening quote,
        # minus the closing quote and brace. Its own escaped quotes are
        # untouched.
        # The strips are %? (one char) — a pattern of } would be read by
        # bash as an empty pattern plus a literal brace, stripping nothing.
        # SHORTEST match, deliberately: ## scans the whole frame for the
        # LAST occurrence, which on a ~78 KiB grant costs seconds of CPU in
        # the shell — measured 1.65 s for one such expansion against 1 ms
        # for this one, and the ssh child's grant hit several of them, which
        # is where the eleven seconds before the ssh prompt went (nocx-beib).
        # It is also the more correct match: the field precedes its own
        # value, so the FIRST occurrence is the real one, while ## would
        # prefer a lookalike inside the bootstrap text.
        # The extraction is a MATCH, not an assumption: the codec omits an
        # empty bootstrap (`bootstrap,omitempty`), so a refused grant carries
        # no "bootstrap":" at all, and a bare # strip would hand back the
        # WHOLE FRAME — which the ssh branch evals in this parent, parsing
        # the frame's JSON as shell source and losing the person's line to
        # the eval's own exit status (nocx-40rlu). A frame with no
        # bootstrap field is the refusal, exactly like an empty one; the
        # guard below reads it as that.
        case "$__nocx_lc_frame" in
            *'"bootstrap":"'*)
                __bootstrap="${__nocx_lc_frame#*\"bootstrap\":\"}"
                __bootstrap="${__bootstrap%?}"
                __bootstrap="${__bootstrap%\"}"
                ;;
            *) __bootstrap= ;;
        esac
        __nocx_lc_json_unescape "$__bootstrap"
        __nocx_grant_bootstrap="$__nocx_lc_json_unescaped"
        __nocx_grant_env="$__env"
        return 0
    done
    return 1
}

# ── The enrolment act (nocx-szb40.5, protocol doc §15) ────────────────────
#
# nocx keeps a live screen for a pane only between an explicit enrolment and
# its withdrawal, and enrolment has to be an ACT rather than a guess: the AD-6
# amendment forbids inferring it from a title or a command word, because an
# inferred set has no upper bound and no audit. This is that act, and it lives
# HERE, in the integration script, rather than in a separate launcher binary,
# for the reason ADR-0024 decision 2 gives: the per-epoch capability is held by
# THIS SHELL and never enters the environment, so a child process could reach
# the descriptor and could not authenticate on it. "Could not" is only true
# because the kernel writes no capability on the direction that descriptor
# delivers either (nocx-aqz7o) — see the header of this file.
#
# The wrapper BRACKETS the agent instead of exec'ing it. §7.1 describes a
# launcher that execs so its pid survives to carry a pin; the pin is what the
# dispatcher needs (nocx-dkawo) and not what a grid needs, and bracketing gives
# the interval a second end this shell cannot forget — the withdrawal runs when
# the agent returns, whatever it returned.

__nocx_agent_n=0
__nocx_agent_enrolled=0
__nocx_agent_pending=0
__nocx_agent_cancelled=0
# 1 while a cancel window's trap is armed: what lets __nocx_agent_note_int read
# a wait child's death as that window's cancel, and nothing else's.
__nocx_agent_cancel_armed=0
__nocx_agent_rid=
__nocx_agent_reason=
__nocx_agent_helper_path="${NOCX_AGENT_HELPER_PATH:-nocx-helper}"
__nocx_agent_tool_socket="${NOCX_TOOL_SOCKET:-}"
__nocx_agent_launch_dir=
__nocx_agent_launch_lease=
# Whether this launch has a nocx tool surface to be pointed at, which the
# backend classifies separately from whether a record applies (agent_launch.go,
# nocx-xn63t.6.49). Declared here rather than only decoded below because every
# delivery needs a defined value: a published generation never resolves, and an
# unset variable in `(( ))` is a compile-time error in zsh.
__nocx_agent_launch_surface=0
__nocx_agent_old_exit=
__nocx_agent_old_int=
__nocx_agent_old_term=
__nocx_agent_old_hup=

# Read the answer to agent request $1 (bounded, same budget as a grant). Sets
# __nocx_agent_enrolled, __nocx_agent_pending and __nocx_agent_reason. Returns
# non-zero on timeout or a dead channel, which the caller reads as a refusal.
#
# With $2 = wait it has NO deadline, because what it waits for is a person: the
# frame closing a question nocx is asking (nocx-cyhfw). Only Ctrl+C ends that
# wait early, and it returns 130 — see __nocx_agent_enrol. The bounded read
# does not stop for Ctrl+C: the answer is already on its way, and the caller
# needs it to know whether an interval opened that the cancel must close.
__nocx_lc_read_agent_answer() {
    local __rid="$1" __wait="${2:-}" __t=0 __reason
    __nocx_agent_enrolled=0
    __nocx_agent_pending=0
    __nocx_agent_reason=
    while [[ "$__wait" == wait ]] || (( __t < __nocx_lc_grant_timeout_s )); do
        [[ "$__wait" == wait ]] && (( __nocx_agent_cancelled )) && return 130
        if ! __nocx_lc_probe_readable; then
            sleep 1
            __nocx_agent_note_int $?
            __t=$(( __t + 1 ))
            continue
        fi
        if ! __nocx_lc_read_frame 1; then
            (( __nocx_agent_cancelled )) && return 130
            return 1
        fi
        case "$__nocx_lc_frame" in
            *'"evt":"agent_enrolled"'*|*'"evt":"agent_withdrawn"'*) : ;;
            *'"evt":"refresh_request"'*) __nocx_lc_ans_refresh || true; continue ;;
            *) continue ;; # a stale frame (a late accept, an old grant): skip
        esac
        case "$__nocx_lc_frame" in
            *'"request":"'"$__rid"'"'*) : ;;
            *) continue ;; # an answer to a different request: stale
        esac
        # CONSENT IS THE PRESENCE OF THE FIELD. The backend omits `enrolled`
        # entirely when it refuses, so everything this reader does not
        # positively recognise — a truncated frame, an older backend, a frame
        # half-composed by something hostile — leaves the flag at 0. Matching
        # the FIELD and not the word matters: the event kind is itself
        # `agent_enrolled`, so a test for the bare word finds consent in every
        # refusal ever sent.
        case "$__nocx_lc_frame" in
            *'"enrolled":true'*) __nocx_agent_enrolled=1 ;;
        esac
        # A wait is never consent. The backend never sends both fields, and a
        # frame that carries both is not one this reader may resolve in the
        # agent's favour.
        case "$__nocx_lc_frame" in
            *'"pending":true'*) __nocx_agent_pending=1; __nocx_agent_enrolled=0 ;;
        esac
        case "$__nocx_lc_frame" in
            *'"reason":"'*)
                __reason="${__nocx_lc_frame#*\"reason\":\"}"
                __reason="${__reason%%\"*}"
                __nocx_lc_json_unescape "$__reason"
                __nocx_agent_reason="$__nocx_lc_json_unescaped"
                ;;
        esac
        [[ "$__wait" == wait ]] && (( __nocx_agent_cancelled )) && return 130
        return 0
    done
    return 1
}

# The pane's geometry, for the grid to start at. bash maintains COLUMNS and
# LINES from SIGWINCH when checkwinsize is on, which an interactive shell has;
# stty is the fallback for the case where it is not, and the last resort is a
# conventional 80x24 rather than a refusal — a wrong starting size is corrected
# by the first window change, which reaches the grid from the pty's own path.
__nocx_agent_geometry() {
    __nocx_agent_cols=${COLUMNS:-0}
    __nocx_agent_rows=${LINES:-0}
    if (( __nocx_agent_cols <= 0 || __nocx_agent_rows <= 0 )); then
        local __size
        __size="$(command stty size 2>/dev/null)" || __size=
        if [[ "$__size" =~ ^([0-9]+)[[:space:]]+([0-9]+)$ ]]; then
            __nocx_agent_rows="${BASH_REMATCH[1]}"
            __nocx_agent_cols="${BASH_REMATCH[2]}"
        fi
    fi
    (( __nocx_agent_cols > 0 )) || __nocx_agent_cols=80
    (( __nocx_agent_rows > 0 )) || __nocx_agent_rows=24
}

__nocx_agent_stage_reason=
__nocx_agent_sweep() {
    # The lease compares pid plus ps lstart, not pid alone. lstart has
    # one-second granularity and busybox may not provide it: missing or
    # changed data rejects staging or sweeps the directory, but same-second
    # pid reuse is outside what this check can distinguish.
    local __root="${TMPDIR:-/tmp}" __dir __pid __start
    for __dir in "$__root"/nocx-agent-launch.*; do
        [[ -d "$__dir" ]] || continue
        [[ "$__dir" == "$__nocx_agent_launch_dir" ]] && continue
        __pid=
        __start=
        if [[ -r "$__dir/lease" ]]; then
            IFS= read -r __pid < "$__dir/lease" || __pid=
            __start="$(command sed -n '2p' "$__dir/lease" 2>/dev/null)"
        fi
        if [[ -z "$__pid" || -z "$__start" ]] ||
            ! kill -0 "$__pid" 2>/dev/null ||
            [[ "$(ps -o lstart= -p "$__pid" 2>/dev/null | tr -s ' ')" != "$__start" ]]; then
            command rm -rf -- "$__dir" 2>/dev/null || true
        fi
    done
}

__nocx_agent_cleanup() {
    if [[ -n "$__nocx_agent_launch_dir" ]]; then
        command rm -rf -- "$__nocx_agent_launch_dir" 2>/dev/null || true
        __nocx_agent_launch_dir=
        __nocx_agent_launch_lease=
    fi
}

__nocx_agent_stage() {
    local __helper="$1" __socket="$2" __root="${TMPDIR:-/tmp}" __dir __lease __config __start
    __nocx_agent_stage_reason=
    __nocx_agent_launch_dir=
    __nocx_agent_launch_lease=
    # NOCX SAID WHY THERE IS NO TOOL SURFACE (nocx-e2bws): the launch names a
    # code, this shell owns the sentence. "Path is not configured" would send a
    # person looking for a setting no host has.
    if [[ -z "$__helper" || -z "$__socket" ]] && [[ -n "${NOCX_AGENT_TOOLS_ABSENT:-}" ]]; then
        __nocx_agent_stage_reason='no nocx helper is installed on this host, so the agent gets no nocx tools'
        return 1
    fi
    if [[ -z "$__helper" ]]; then
        __nocx_agent_stage_reason='nocx helper path is not configured'
        return 1
    fi
    if [[ -z "$__socket" ]]; then
        __nocx_agent_stage_reason='nocx tool socket path is not configured'
        return 1
    fi
    __nocx_agent_sweep
    __dir="$(command mktemp -d "$__root/nocx-agent-launch.XXXXXX" 2>/dev/null)" || {
        __nocx_agent_stage_reason='could not create the private launch directory'
        return 1
    }
    if ! command chmod 700 "$__dir" 2>/dev/null; then
        command rm -rf -- "$__dir" 2>/dev/null || true
        __nocx_agent_stage_reason='could not secure the private launch directory'
        return 1
    fi
    __lease="$__dir/lease"
    __config="$__dir/mcp.json"
    if ! (
        umask 077
        __start="$(ps -o lstart= -p "$$" 2>/dev/null | tr -s ' ')" || exit 1
        [[ -n "$__start" ]] || exit 1
        printf '%s\n%s\n' "$$" "$__start" > "$__lease" || exit 1
        __nocx_lc_json_escape "$__helper" || exit 1
        __helper_json="$__nocx_lc_json_escaped"
        __nocx_lc_json_escape "$__socket" || exit 1
        __socket_json="$__nocx_lc_json_escaped"
        # THE AGENT'S BEARER, and the only place a child of this shell sees it
        # (nocx-50w7p.16). It arrives as a NON-EXPORTED variable from the
        # descriptor stage-1 read (capability_source.go), so nothing this shell
        # runs inherits it; it is written here, 0600 inside the 0700 launch
        # directory, and it goes in `env` rather than `args` because a far
        # host's argv is world-readable and this file is not.
        __nocx_lc_json_escape "${__nocx_agent_token:-}" || exit 1
        __token_json="$__nocx_lc_json_escaped"
        __env_json=
        if [[ -n "$__token_json" ]]; then
            __env_json=",\"env\":{\"@NOCX_AGENT_TOKEN_ENV@\":\"$__token_json\"}"
        fi
        printf '{"mcpServers":{"nocx":{"type":"stdio","command":"%s","args":["mcp","--socket","%s"]%s}}}\n' \
            "$__helper_json" "$__socket_json" "$__env_json" > "$__config" || exit 1
        command chmod 600 "$__lease" "$__config"
    ); then
        command rm -rf -- "$__dir" 2>/dev/null || true
        __nocx_agent_stage_reason='could not write the private MCP configuration'
        return 1
    fi
    __nocx_agent_launch_dir="$__dir"
    __nocx_agent_launch_lease="$__lease"
    return 0
}

__nocx_agent_capture_traps() {
    __nocx_agent_old_exit="$(trap -p EXIT 2>/dev/null)" || __nocx_agent_old_exit=
    __nocx_agent_old_int="$(trap -p INT 2>/dev/null)" || __nocx_agent_old_int=
    __nocx_agent_old_term="$(trap -p TERM 2>/dev/null)" || __nocx_agent_old_term=
    __nocx_agent_old_hup="$(trap -p HUP 2>/dev/null)" || __nocx_agent_old_hup=
    trap '__nocx_agent_cleanup' INT
    trap '__nocx_agent_cleanup' TERM HUP
    trap '__nocx_agent_cleanup' EXIT
}

__nocx_agent_restore_traps() {
    trap - EXIT INT TERM HUP
    [[ -z "$__nocx_agent_old_exit" ]] || eval "$__nocx_agent_old_exit"
    [[ -z "$__nocx_agent_old_int" ]] || eval "$__nocx_agent_old_int"
    [[ -z "$__nocx_agent_old_term" ]] || eval "$__nocx_agent_old_term"
    [[ -z "$__nocx_agent_old_hup" ]] || eval "$__nocx_agent_old_hup"
    __nocx_agent_old_exit=
    __nocx_agent_old_int=
    __nocx_agent_old_term=
    __nocx_agent_old_hup=
}

# Run a function under the CANCEL trap, so an interrupt during a wait it makes
# sets __nocx_agent_cancelled and the wait returns 130 instead of aborting the
# wrapper with no cancel sentence (nocx-xn63t.6.29, nocx-xn63t.6.30).
#
# TWO WAITS NEED IT AND THEY ARE CONSECUTIVE — the launch resolution first, the
# enrolment after it — and the person cannot tell one window from the other. So
# the trap, and the job-control handling below, have ONE owner: a second copy is
# how one of the two windows would stop being armed without anybody noticing.
#
# THE INT TRAP IS NOT ENOUGH IN BASH. The waits run children (sleep, dd, the
# probe helper), and with job control on each child is the terminal's foreground
# group: the interrupt goes to the child only, and bash answers the child's
# death by SIGINT by aborting the function without running the trap. Measured:
# about one Ctrl+C in three aborted the wait that way, reporting 130 with no
# cancel behind it. With `set +m` the children stay in this shell's group, the
# shell receives the interrupt too, and the trap runs.
#
# The INT trap that was there before is put back, and __nocx_agent_cancelled is
# cleared, whichever way the wait ends.
__nocx_agent_cancel_on_int() {
    local __old_int __rc __monitor=0 __armed_outer="${__nocx_agent_cancel_armed:-0}"
    __old_int="$(trap -p INT 2>/dev/null)" || __old_int=
    __nocx_agent_cancelled=0
    [[ $- == *m* ]] && __monitor=1
    set +m
    # BOTH FLAGS: this window's own, and the wrapper's (nocx-atpw5.1.42). The
    # window's flag is reset at every arm on purpose; the wrapper's is not, so
    # an interrupt that lands between two windows still cancels the launch
    # instead of being forgotten by the next arm.
    trap '__nocx_agent_cancelled=1; __nocx_agent_launch_cancelled=1' INT
    # From here to the restore, a wait child's death of SIGINT IS this cancel
    # (__nocx_agent_note_int): the trap is not the only door.
    __nocx_agent_cancel_armed=1
    "$@"
    __rc=$?
    __nocx_agent_cancel_armed="$__armed_outer"
    trap - INT
    (( __monitor )) && set -m
    [[ -z "$__old_int" ]] || eval "$__old_int"
    __nocx_agent_cancelled=0
    return $__rc
}

# Enrol this pane for agent $1. Returns 0 when enrolled, with the interval's
# request id in __nocx_agent_rid; 130 when the person pressed Ctrl+C; 1 for
# every refusal, with the backend's sentence, if it sent one, in
# __nocx_agent_reason.
#
# CTRL+C CANCELS THE LAUNCH from the moment the enrolment is sent, not only once
# the question is known to be up. The person cannot tell those moments apart,
# and an INT this shell has no trap for aborts the wrapper instead: no cancel
# sentence, no cancelled ticket, and whatever status the shell leaves — zsh
# left 2 (nocx-xn63t.6.29). The question stays on screen and an answer given
# later is still kept for the next start, but the agent the person stopped
# waiting for does not run. __nocx_agent_cancel_on_int owns the trap that makes
# the interrupt this function's answer rather than the wrapper's end.
__nocx_agent_enrol() {
    __nocx_agent_cancel_on_int __nocx_agent_handshake "$1"
}


# THE QUESTION COMES FIRST (nocx-cyhfw). An agent nobody has answered for is not
# refused: the backend answers "pending" inside the handshake's bound and puts
# the question on screen. The wait for the answer is HERE, outside the
# handshake, because it waits on a person — nocx-t7xds is what happened while it
# sat inside the five-second bound. The frame that closes the question is never
# consent: the enrolment sent after it is what the answer admits or refuses. A
# question that closes with a sentence was never answered, and is not raised
# again.
__nocx_agent_handshake() {
    local __agent="$1" __rc __ticket_field
    __ticket_field=
    if [[ -n "${__nocx_agent_launch_ticket:-}" ]]; then
        __ticket_field=',"ticket":"'"$__nocx_agent_launch_ticket"'"'
    fi
    while :; do
        __nocx_agent_reason=
        __nocx_agent_geometry
        __nocx_agent_rid="a-$__nocx_lc_dom-$(( __nocx_agent_n++ ))"
        __nocx_lc_send agent_enrol ',"request":"'"$__nocx_agent_rid"'","agent":"'"$__agent"'","cols":'"$__nocx_agent_cols"',"rows":'"$__nocx_agent_rows""$__ticket_field" \
            || return 1
        if ! __nocx_lc_read_agent_answer "$__nocx_agent_rid"; then
            (( __nocx_agent_cancelled )) && return 130
            return 1
        fi
        if (( __nocx_agent_cancelled )); then
            # Admitted before the cancel reached it: close the interval the
            # answer opened, since no agent will run inside it.
            if (( __nocx_agent_enrolled == 1 )); then
                __nocx_lc_send agent_withdraw ',"request":"'"$__nocx_agent_rid"'"' || true
                __nocx_lc_read_agent_answer "$__nocx_agent_rid" || true
            fi
            return 130
        fi
        (( __nocx_agent_enrolled == 1 )) && return 0
        (( __nocx_agent_pending == 1 )) || return 1
        __nocx_lc_read_agent_answer "$__nocx_agent_rid" wait
        __rc=$?
        (( __rc == 0 )) || return $__rc
        [[ -z "$__nocx_agent_reason" ]] || return 1
    done
}

# Run agent $1 with the pane enrolled for its lifetime.
#
# THE REFUSAL IS VISIBLE AND THE AGENT STILL RUNS. "Failure is closed" (D4)
# means no enrolment implies no orchestration — it does not mean nocx refuses
# to start the program the user asked for, which would be a terminal emulator
# declining to run a command because a feature of its own is unavailable. What
# it does mean is that the pane says so, in the pane, where the person is
# looking, and not only in a log the person never reads.
#
# A QUESTION IS NOT A REFUSAL. While nocx is asking whether the agent may use
# its tools, the agent does not start; it starts when the question closes —
# with tools after a yes, without them after a no — and not at all if the
# person cancels the wait.
# @NOCX_AGENT_LAUNCH_HELPERS_START@
# Decode one UTF-8 field carried as even-length hex. NUL is not representable
# in argv or environment and is refused rather than truncated by the shell.
__nocx_agent_launch_hex_to_value() {
    local __hex="$1" __pair __escaped= __i
    [[ $(( ${#__hex} % 2 )) == 0 && "$__hex" != *[!0-9a-f]* ]] || return 1
    for ((__i=0; __i<${#__hex}; __i+=2)); do
        __pair="${__hex:$__i:2}"
        [[ "$__pair" != "00" ]] || return 1
        __escaped+="\\x$__pair"
    done
    builtin printf -v __nocx_agent_launch_decoded '%b' "$__escaped"
}

# Read one delimiter-terminated payload line, preserving an empty field.
__nocx_agent_launch_next_line() {
    [[ "$__nocx_agent_launch_rest" == *$'\n'* ]] || return 1
    __nocx_agent_launch_line="${__nocx_agent_launch_rest%%$'\n'*}"
    __nocx_agent_launch_rest="${__nocx_agent_launch_rest#*$'\n'}"
}

# The payload is v1, argv count, hex argv fields (executable first), env count,
# then key<TAB>value hex pairs. It is data throughout; no eval or shell parser.
__nocx_agent_launch_decode() {
    local __payload="$1" __count __i __entry __keyhex __valuehex __key __value
    __nocx_agent_launch_command=
    __nocx_agent_launch_args=()
    __nocx_agent_launch_env=()
    __nocx_agent_launch_rest="$__payload"
    __nocx_agent_launch_next_line || return 1
    [[ "$__nocx_agent_launch_line" == "v1" ]] || return 1
    __nocx_agent_launch_next_line || return 1
    __count="$__nocx_agent_launch_line"
    [[ "$__count" =~ ^[0-9]+$ ]] || return 1
    (( __count >= 1 && __count <= ${#__payload} )) || return 1
    for ((__i=0; __i<__count; __i++)); do
        __nocx_agent_launch_next_line || return 1
        __nocx_agent_launch_hex_to_value "$__nocx_agent_launch_line" || return 1
        if (( __i == 0 )); then
            __nocx_agent_launch_command="$__nocx_agent_launch_decoded"
        else
            __nocx_agent_launch_args+=("$__nocx_agent_launch_decoded")
        fi
    done
    [[ -n "$__nocx_agent_launch_command" ]] || return 1
    __nocx_agent_launch_next_line || return 1
    __count="$__nocx_agent_launch_line"
    [[ "$__count" =~ ^[0-9]+$ ]] || return 1
    (( __count <= ${#__payload} )) || return 1
    for ((__i=0; __i<__count; __i++)); do
        __nocx_agent_launch_next_line || return 1
        __entry="$__nocx_agent_launch_line"
        [[ "$__entry" == *$'\t'* ]] || return 1
        __keyhex="${__entry%%$'\t'*}"
        __valuehex="${__entry#*$'\t'}"
        __nocx_agent_launch_hex_to_value "$__keyhex" || return 1
        __key="$__nocx_agent_launch_decoded"
        [[ "$__key" == [A-Za-z_]* && "$__key" != *[^A-Za-z0-9_]* ]] || return 1
        __nocx_agent_launch_hex_to_value "$__valuehex" || return 1
        __value="$__nocx_agent_launch_decoded"
        __nocx_agent_launch_env+=("$__key=$__value")
    done
    [[ -z "$__nocx_agent_launch_rest" ]] || return 1
    return 0
}

__nocx_agent_launch_readable() {
    if [[ -n "${ZSH_VERSION:-}" ]]; then
        if zmodload zsh/zselect 2>/dev/null; then
            zselect -t 0 -r "$__nocx_lc_fd" 2>/dev/null
        else
            return 0
        fi
    else
        __nocx_lc_probe_readable
    fi
}

__nocx_agent_launch_read_answer() {
    local __rid="$1" __t=0 __raw __ticket __payload
    __nocx_agent_launch_local=0
    __nocx_agent_launch_surface=0
    __nocx_agent_launch_non_launch=
    __nocx_agent_launch_valid=0
    __nocx_agent_launch_ticket=
    __nocx_agent_launch_payload=
    __nocx_agent_launch_reason=
    while (( __t < __nocx_lc_grant_timeout_s )); do
        (( __nocx_agent_cancelled )) && return 130
        if ! __nocx_agent_launch_readable; then
            sleep 1
            __nocx_agent_note_int $?
            __t=$(( __t + 1 ))
            continue
        fi
        if ! __nocx_lc_read_frame 1; then
            (( __nocx_agent_cancelled )) && return 130
            return 1
        fi
        case "$__nocx_lc_frame" in
            *'"evt":"agent_launch_resolved"'*) : ;;
            *'"evt":"refresh_request"'*) __nocx_lc_ans_refresh || true; continue ;;
            *) continue ;;
        esac
        case "$__nocx_lc_frame" in
            *'"request":"'"$__rid"'"'*) : ;;
            *) continue ;;
        esac
        case "$__nocx_lc_frame" in
            *'"reason":"'*)
                __raw="${__nocx_lc_frame#*\"reason\":\"}"
                __raw="${__raw%%\"*}"
                __nocx_lc_json_unescape "$__raw"
                __nocx_agent_launch_reason="$__nocx_lc_json_unescaped"
                ;;
        esac
        # THE SURFACE IS A SECOND QUESTION, asked of every answer
        # (nocx-xn63t.6.49). It is not read out of `local`, because a worker's
        # command stays literal while its pane is still on this machine: the
        # two classifications disagree exactly there, and believing `local`
        # alone is what started a spawned worker with no nocx tools.
        case "$__nocx_lc_frame" in
            *'"tool_surface":true'*) __nocx_agent_launch_surface=1 ;;
        esac
        # THE RECORD'S NON-LAUNCH WORDS (nocx-3an1s.1.3): `claude update` is
        # the agent's own maintenance command, not an agent launch, so its argv
        # reaches the CLI unchanged and without the tool surface. One
        # space-joined field rather than an array because this script reads the
        # frame without a JSON parser; agentrecord refuses a word that is not a
        # plain spelling, so the split is exact.
        case "$__nocx_lc_frame" in
            *'"non_launch_subcommands":"'*)
                __raw="${__nocx_lc_frame#*\"non_launch_subcommands\":\"}"
                __raw="${__raw%%\"*}"
                __nocx_agent_launch_non_launch="$__raw"
                ;;
        esac
        case "$__nocx_lc_frame" in
            *'"local":true'*)
                __nocx_agent_launch_local=1
                __raw="${__nocx_lc_frame#*\"ticket\":\"}"
                if [[ "$__raw" == "$__nocx_lc_frame" ]]; then
                    [[ "$__nocx_lc_frame" != *'"payload":'* ]] || return 1
                    __nocx_agent_launch_valid=0
                    return 0
                fi
                __ticket="${__raw%%\"*}"
                [[ ${#__ticket} -eq 43 && "$__ticket" != *[^A-Za-z0-9_-]* ]] || return 1
                __nocx_agent_launch_ticket="$__ticket"
                __raw="${__nocx_lc_frame#*\"payload\":\"}"
                if [[ "$__raw" == "$__nocx_lc_frame" ]]; then
                    __nocx_agent_launch_cancel
                    return 1
                fi
                __raw="${__raw%%\"*}"
                __nocx_lc_json_unescape "$__raw"
                __payload="$__nocx_lc_json_unescaped"
                if [[ -z "$__payload" ]]; then
                    __nocx_agent_launch_cancel
                    return 1
                fi
                __nocx_agent_launch_payload="$__payload"
                if ! __nocx_agent_launch_decode "$__payload"; then
                    __nocx_agent_launch_cancel
                    __nocx_agent_launch_clear
                    return 1
                fi
                __nocx_agent_launch_valid=1
                return 0
                ;;
            *'"local":false'*)
                if [[ "$__nocx_lc_frame" == *'"ticket":'* || "$__nocx_lc_frame" == *'"payload":'* ]]; then
                    return 1
                fi
                __nocx_agent_launch_valid=1
                return 0
                ;;
            *) return 1 ;;
        esac
    done
    return 1
}

# Ask the backend what this launch is: 0 when the pane knows what to run, 130
# when the person pressed Ctrl+C while it was being resolved, 1 for a refusal.
#
# THE RESOLVE IS A WAIT ON A ROUND TRIP and it comes BEFORE the enrolment, so an
# interrupt here reaches a wrapper with no trap and no cancel behind it — the
# same defect the enrolment had, one window earlier (nocx-xn63t.6.30).
# __nocx_agent_cancel_on_int owns the trap for both windows.
__nocx_agent_launch_resolve() {
    __nocx_agent_cancel_on_int __nocx_agent_launch_resolve_answer "$1"
}

# The body of one launch resolution, run under the cancel trap above. The answer
# loop already returns 130 on __nocx_agent_cancelled; what it was missing was
# somebody to set it.
__nocx_agent_launch_resolve_answer() {
    local __agent="$1" __rid="a-$__nocx_lc_dom-$(( __nocx_agent_n++ ))" __rc
    __nocx_agent_launch_agent="$__agent"
    local __pane_path __pane_cwd
    __nocx_lc_json_escape "${PATH-}" || return 1
    __pane_path="$__nocx_lc_json_escaped"
    __nocx_lc_json_escape "$PWD" || return 1
    __pane_cwd="$__nocx_lc_json_escaped"
    __nocx_lc_send agent_launch_resolve ',"request":"'"$__rid"'","agent":"'"$__agent"'","pane_path":"'"$__pane_path"'","pane_cwd":"'"$__pane_cwd"'"' || return 1
    __nocx_agent_launch_read_answer "$__rid"
    __rc=$?
    (( __rc == 0 )) || return $__rc
    if (( __nocx_agent_launch_local && ! __nocx_agent_launch_valid )); then
        return 0
    fi
    return 0
}

__nocx_agent_launch_cancel() {
    if [[ -n "${__nocx_agent_launch_ticket:-}" && "${__nocx_lc_active:-0}" == "1" ]]; then
        __nocx_lc_send agent_launch_cancel ',"agent":"'"$__nocx_agent_launch_agent"'","ticket":"'"$__nocx_agent_launch_ticket"'"' || true
    fi
}

__nocx_agent_launch_clear() {
    __nocx_agent_launch_ticket=
    __nocx_agent_launch_agent=
    __nocx_agent_launch_payload=
    __nocx_agent_launch_command=
    __nocx_agent_launch_args=()
    __nocx_agent_launch_env=()
    __nocx_agent_launch_local=0
    __nocx_agent_launch_surface=0
    __nocx_agent_launch_non_launch=
    __nocx_agent_launch_valid=0
    __nocx_agent_launch_reason=
}

# Is this invocation a subcommand the agent record says is NOT a launch?
#
# `claude update` is the agent's own maintenance command, and Claude rejects
# nocx's tool-surface argument on it with "unknown option '--mcp-config'"
# (nocx-3an1s.1.3, GitHub #541). A subcommand is not an agent session: it runs
# the record's program with the person's argv and nothing else. The RECORD owns
# the list — see agentrecord.Document.NonLaunchSubcommands — and the resolve
# answer carries it, so the wrapper is never a second place the words live.
# The first typed word is compared whole: a launch whose argument merely starts
# with one ("update-config") is still a launch.
__nocx_agent_launch_maintenance() {
    [[ -n "$__nocx_agent_launch_non_launch" && $# -gt 0 ]] || return 1
    local __word
    for __word in $__nocx_agent_launch_non_launch; do
        [[ "$1" == "$__word" ]] && return 0
    done
    return 1
}

# Run the agent this pane resolved, with or without the tool surface ($1 = 1
# appends --mcp-config).
#
# TWO COMMANDS LIVE HERE, and which one runs follows the SAME field it always
# did: a record launch runs the record's executable with the record's argv and
# environment, and a launch with no record — a worker's literal command line —
# runs the name the person or the coordinator typed, with the arguments it was
# called with and nothing else. The surface is independent of that choice, and
# keeping them independent is the whole of nocx-xn63t.6.49: a worker command
# that quietly acquired a record's arguments would be a different program
# running than the one that was asked for.
#
# `__agent` is the wrapper's own agent name, kept by __nocx_agent_run, which is
# where every caller of this function lives.
__nocx_agent_launch_exec() {
    local __surface="$1" __assignment
    shift
    # THE LAST DOOR (nocx-atpw5.1.42): whatever the windows above decided, a
    # person's Ctrl+C anywhere in this launch's resolution stops the agent
    # here rather than running it. Nothing below this line checks anything.
    (( ${__nocx_agent_launch_cancelled:-0} )) && return 130
    if (( __nocx_agent_launch_local )); then
        (
            for __assignment in "${__nocx_agent_launch_env[@]}"; do
                export "$__assignment" || exit 126
            done
            if [[ "$__surface" == "1" ]]; then
                command "$__nocx_agent_launch_command" "${__nocx_agent_launch_args[@]}" \
                    "$@" --mcp-config "$__nocx_agent_launch_dir/mcp.json"
            else
                command "$__nocx_agent_launch_command" "${__nocx_agent_launch_args[@]}" "$@"
            fi
        )
    elif [[ "$__surface" == "1" ]]; then
        command "$__agent" "$@" --mcp-config "$__nocx_agent_launch_dir/mcp.json"
    else
        command "$__agent" "$@"
    fi
}
# @NOCX_AGENT_LAUNCH_HELPERS_END@

__nocx_agent_run() {
    local __agent="$1" __rid __rc __stage_reason __staged=0
    shift
    # The wrapper's own cancel fact, kept for its whole resolution: see
    # __nocx_agent_cancel_on_int and the check after the enrolment.
    __nocx_agent_launch_cancelled=0
    if [[ "${__nocx_lc_active:-0}" != "1" ]]; then
        builtin printf 'nocx: not orchestrated — this pane has no lifecycle channel\n' >&2
        # @NOCX_AGENT_UNORCHESTRATED@
    fi
    # @NOCX_AGENT_LAUNCH_SETUP@
    __nocx_agent_enrol "$__agent"
    __rc=$?
    if (( __rc == 130 )); then
        # @NOCX_AGENT_LAUNCH_CANCEL@
        builtin printf '\nnocx: cancelled — %s was not started\n' "$__agent" >&2
        return 130
    fi
    # AN INTERRUPT BETWEEN THE TWO WINDOWS IS STILL THE PERSON'S CANCELLATION
    # (nocx-atpw5.1.42). The resolution's trap is removed before the enrolment
    # arms its own, and the enrolment's arm resets its window flag; without
    # this check the ^C of that gap was forgotten and the agent started. The
    # sentence and the words are the enrolment's own, because to a person this
    # is the same gesture in the same second.
    if (( __nocx_agent_launch_cancelled )); then
        builtin printf '\nnocx: cancelled — %s was not started\n' "$__agent" >&2
        # The teardown is LOCAL: a published wrapper has no ticket to release
        # and no launch state to clear, and the helpers that do it are not in
        # its bytes (agents.go, nocx-pd55v).
        # @NOCX_AGENT_LAUNCH_CANCEL@
        # AN ACCEPTED ENROLMENT OPENED AN INTERVAL AND NOBODY WILL RUN IN IT
        # (nocx-pd55v). The withdrawal usually happens at the far end of the
        # agent's life, and this branch is the one return that skips that end:
        # the backend still reads the interval as "an agent is running in this
        # pane" until the session's output ends. Only an rc of 0 means the
        # enrolment was admitted; a refusal opened nothing to close.
        if (( __rc == 0 )); then
            __nocx_lc_send agent_withdraw ',"request":"'"$__nocx_agent_rid"'"' || true
            __nocx_lc_read_agent_answer "$__nocx_agent_rid" || true
        fi
        # @NOCX_AGENT_LAUNCH_CLEAR@
        return 130
    fi
    __rid="$__nocx_agent_rid"
    if (( __rc != 0 )); then
        if [[ -n "$__nocx_agent_reason" ]]; then
            builtin printf 'nocx: not orchestrated — %s\n' "$__nocx_agent_reason" >&2
        else
            builtin printf 'nocx: not orchestrated — nocx did not answer\n' >&2
        fi
        # @NOCX_AGENT_ENROL_REFUSAL@
    fi
    # THE SURFACE IS STAGED WHENEVER THE BACKEND SAYS THERE IS ONE, which is a
    # question about this machine and not about the record (nocx-xn63t.6.49):
    # a worker's launch carries no record and still gets tools. Gating this on
    # __nocx_agent_launch_local is what left every spawned worker without one.
    if (( __nocx_agent_launch_surface )); then
        if __nocx_agent_stage "${NOCX_AGENT_HELPER_PATH:-$__nocx_agent_helper_path}" \
            "${NOCX_TOOL_SOCKET:-$__nocx_agent_tool_socket}"; then
            __staged=1
            __nocx_agent_capture_traps
        else
            __stage_reason="$__nocx_agent_stage_reason"
            builtin printf 'nocx: tool surface unavailable — %s\n' "$__stage_reason" >&2
        fi
    fi
    # THE LAST PER-AGENT ARGUMENT IN THE BUNDLE, and it does not reach a host:
    # the wrapper block above carries NAMES because this script is published to
    # hosts nobody here controls, and the staged exec below is rendered with a
    # tool-surface argument for a LOCAL pane and without one for a published
    # generation (nocx-t5e7d). The argument is Claude's and its rule is kept
    # where it is used: variadic, so it goes LAST — placed before "$@" it would
    # swallow a user's positional prompt as another config path.
    # Cleared before the agent is exec'd: the staging above has taken its copy,
    # nothing after this point needs the bearer, and a shell that ran a child
    # with it still in its own variable space is one `printenv`-style accident
    # away from publishing it (nocx-50w7p.16). The unset is the second lock on
    # the same door — a non-exported variable is not inherited anyway — and it
    # is kept because the cost is one builtin.
    unset __nocx_agent_token 2>/dev/null || true
    # THE STAGED EXEC, and the ONE block that differs by delivery (nocx-t5e7d):
    # a pane on this machine is pointed at its tool surface, while a published
    # generation carries agent names and no per-agent argument at all, because
    # that argument is this machine's configuration and a host is not ours.
    # agents.go renders both forms and says why.
    # @NOCX_TOOL_SURFACE@
    __rc=$?
    # The other end of the interval, and it runs whatever the agent returned —
    # a crash, an interrupt and a clean exit all close it. The answer is read
    # and discarded: nothing here can act on a failed withdrawal, and the
    # backend closes the same interval again when the session's output ends.
    __nocx_lc_send agent_withdraw ',"request":"'"$__rid"'"' || true
    __nocx_lc_read_agent_answer "$__rid" || true
    if (( __staged )); then
        __nocx_agent_cleanup
        __nocx_agent_restore_traps
    fi
    # @NOCX_AGENT_LAUNCH_CLEAR@
    return $__rc
}

# The agents nocx wraps, GENERATED from the agent record (nocx-t5e7d): the line
# below is replaced, before this script is stripped and delivered, by one
# wrapper per ENABLED agent — by NAME and nothing else, because this script is
# published to hosts nobody here controls and a person's record is not theirs to
# receive (agents.go says why in full).
#
# A FUNCTION, not an alias, and not exported. What it wraps is what the user
# TYPES in a nocx pane; a script that runs `claude` in a subshell gets the real
# binary, because bash does not pass functions to children unless told to. That
# is the right scope: orchestration is a property of the pane the person is
# sitting in front of, not of everything that pane ever spawns.
# @NOCX_AGENT_WRAPPERS@

# Classify a typed line as a nested environment. Conservative by design:
# anything ambiguous is NOT nested and runs conventionally — the honest
# fallback, never a guessed launch. Sets __nocx_nested_env (sudo|su|ssh)
# plus the ssh destination parts.
__nocx_nested_detect() {
    __nocx_nested_env=
    __nocx_nested_host=
    __nocx_nested_user=
    __nocx_nested_port=0
    [[ "${__nocx_lc_active:-0}" == "1" ]] || return 1
    local __line="$1"
    # sudo: -i/--login/-s/--shell with NO command — a login/shell session,
    # not `sudo -i ls` (which is a command, not a nested shell).
    if [[ "$__line" =~ ^sudo[[:space:]]+(-i|--login|-s|--shell)[[:space:]]*$ ]]; then
        __nocx_nested_env=sudo
        return 0
    fi
    # su: no -c (a command), no shell metacharacters, only known flags and
    # at most one username.
    if [[ "$__line" =~ ^su([[:space:]]+.*)?$ ]] && [[ "$__line" != *[\;\|\&\<\>\`]* ]] \
        && [[ ! "$__line" =~ -c([[:space:]]|$) ]]; then
        local __rest="${__line#su}" __tok __users=0
        for __tok in $__rest; do
            case "$__tok" in
                -|-l|--login|-p|-m|--preserve-environment) : ;;
                -*) return 1 ;; # an option we do not model: refuse
                *) __users=$(( __users + 1 )); (( __users > 1 )) && return 1 ;;
            esac
        done
        __nocx_nested_env=su
        return 0
    fi
    # ssh: a simple interactive login — known flags, exactly one
    # destination, no remote command. The frontend's classifier is the
    # authority for editor lines; this is the conservative shell fallback.
    if [[ "$__line" =~ ^ssh([[:space:]]+.*)?$ ]] && [[ "$__line" != *[\;\|\&\<\>\`]* ]]; then
        local -a __toks
        read -r -a __toks <<< "$__line"
        local __i __tok __dest="" __skip=0 __want_port=0 __want_opt=0
        # The options are COLLECTED, not merely tolerated. The backend
        # rebuilds the command line from what this sends, so an option that
        # is recognised here and not carried is an option the user typed and
        # the shell then ran without: `ssh -i ~/.ssh/prod -J bastion host`
        # went out as a bare `ssh host`, with the block still showing the
        # line they typed (nocx-c6z0).
        #
        # -p is not collected because it is modelled as the port, and -t/-tt
        # are not because the composer adds its own -t and ssh reads a second
        # one as -tt — a different request from the one the user made.
        __nocx_nested_opts=()
        for ((__i = 1; __i < ${#__toks[@]}; __i++)); do
            __tok="${__toks[$__i]}"
            if (( __skip )); then
                (( __want_port )) && __nocx_nested_port="$__tok"
                (( __want_opt )) && __nocx_nested_opts[${#__nocx_nested_opts[@]}]="$__tok"
                __want_port=0
                __want_opt=0
                __skip=0
                continue
            fi
            case "$__tok" in
                -t|-tt) : ;;
                -4|-6|-v|-C|-x|-X) __nocx_nested_opts[${#__nocx_nested_opts[@]}]="$__tok" ;;
                -p) __skip=1; __want_port=1 ;;
                -l|-o|-i|-F|-J|-e|-b|-c|-m)
                    __nocx_nested_opts[${#__nocx_nested_opts[@]}]="$__tok"
                    __skip=1; __want_opt=1 ;;
                -*) return 1 ;; # an option we do not model: refuse
                *) [[ -n "$__dest" ]] && return 1; __dest="$__tok" ;;
            esac
        done
        # An option whose argument never arrived (`ssh -i` and nothing after
        # it) is a line ssh itself would refuse. Refusing it here keeps the
        # collected list and the typed line the same thing.
        (( __skip )) && return 1
        [[ -z "$__dest" ]] && return 1
        if [[ "$__dest" =~ ^([A-Za-z0-9._-]+@)?[A-Za-z0-9._-]+(:[0-9]+)?$ ]]; then
            local __h="${__dest##*@}"
            __nocx_nested_host="${__h%%:*}"
            [[ "$__dest" == *@* ]] && __nocx_nested_user="${__dest%%@*}"
            [[ "$__h" == *:* ]] && __nocx_nested_port="${__h##*:}"
            __nocx_nested_env=ssh
            return 0
        fi
        return 1
    fi
    return 1
}

# sudo's descriptor-preservation flag is not portable: older sudo builds and
# compatible substitutes reject the long option. Probe the executable itself,
# not a version table, and do it BEFORE emitting start/domain_request: a
# negative answer leaves the line untouched for the normal DEBUG path to run
# exactly once. `--help` needs no authentication; the option spelling is
# stable even when the surrounding prose is localized.
__nocx_sudo_supports_preserve_fds() {
    local __help
    __help="$(LC_ALL=C command env -u BASHOPTS sudo --help 2>&1)" || true
    case "$__help" in
        *--preserve-fds*) return 0 ;;
        *) return 1 ;;
    esac
}

# Request the child domain and launch it. Runs from the DEBUG-trap wrapper,
# which returns 1 (skipping the user's original command) only when this
# returns 0. The launch BLOCKS here for the child's whole lifetime — the
# parent shell is inside this call while the child owns the stream, which is
# exactly the handoff interval §9 names.
__nocx_nested_launch() {
    local __line="$1" __rid __extra __nocx_boot_fd=0 __nocx_boot_w
    __nocx_nested_detect "$__line" || return 1
    if [[ "$__nocx_nested_env" == "sudo" ]] && ! __nocx_sudo_supports_preserve_fds; then
        return 1
    fi
    __rid="r-$__nocx_lc_dom-$(( __nocx_nested_n++ ))"
    __extra='"request":"'"$__rid"'","env":"'"$__nocx_nested_env"'"'
    if [[ "$__nocx_nested_env" == "ssh" ]]; then
        __extra+=',"host":"'"$__nocx_nested_host"'"'
        [[ -n "$__nocx_nested_user" ]] && __extra+=',"user":"'"$__nocx_nested_user"'"'
        (( __nocx_nested_port != 0 )) && __extra+=',"port":'"$__nocx_nested_port"
        # The options the user typed, so the composer can rebuild the line
        # they actually asked for (nocx-c6z0). Escaped one token at a time:
        # an ssh option argument is an arbitrary path or config string, and
        # the composer shell-quotes each one on the far side.
        #
        # The ${#arr[@]} guard is not decoration: under `set -u`, bash 3.2 —
        # still /bin/bash on macOS — treats an EMPTY array expansion as an
        # unbound variable, so the loop below must not be reached at all when
        # nothing was collected.
        if (( ${#__nocx_nested_opts[@]} > 0 )); then
            local __opt __opts_json=''
            for __opt in "${__nocx_nested_opts[@]}"; do
                __nocx_lc_json_escape "$__opt"
                __opts_json+=',"'"$__nocx_lc_json_escaped"'"'
            done
            __extra+=',"opts":['"${__opts_json#,}"']'
        fi
    fi
    __nocx_lc_send domain_request ",$__extra" || return 1
    if ! __nocx_lc_read_grant "$__rid"; then
        return 1 # no grant: channel dead or refused without a reply
    fi
    # A grant whose bootstrap is EMPTY is the protocol's refusal echo: the
    # backend's grant builder declined this child and the publisher answered
    # with the echo rather than with no reply at all (lifecyclepub's
    # Publisher leaves Bootstrap zero when the builder returns an error).
    # The documented contract for that echo is the honest fallback — run the
    # user's line conventionally — and it is checked HERE, above the
    # suspend, for two reasons. There is no child, so nothing may be
    # suspended and no domain may be claimed. And `eval ""` succeeds: the
    # ssh branch below would return 0 for a launch that never happened, and
    # 0 is what tells the caller to skip the user's line (nocx-tyyo).
    if [[ -z "$__nocx_grant_bootstrap" ]]; then
        eval "$__line"
        __nocx_nested_rc=$?
        return 0
    fi
    # The child's hello requires the parent Suspended (§9) — never exec the
    # child before this frame is written.
    __nocx_lc_send domain_suspended
    __nocx_nested_active=1
    if [[ "$__nocx_nested_env" == "ssh" ]]; then
        # The bootstrap is the backend-composed rewritten line (ADR-0022):
        # the -R reverse forward plus the in-band payload piped into ssh -t.
        eval "$__nocx_grant_bootstrap"
        __nocx_nested_rc=$?
    else
        # Same machine: stage the child's rcfile into a preserved descriptor
        # and launch. The child reads it via --rcfile /dev/fd/4 (ADR-0024's
        # preferred answer: the capability never enters a filesystem
        # object); fd 3 is the inherited lifecycle channel, preserved so the
        # child speaks over the SAME transport as the parent.
        # Stage the rcfile into the preserved descriptor with NO writer
        # race: bash reads a pipe rcfile chunk-at-a-time, so a child that
        # starts before the writer finishes gets a truncated rcfile — the
        # exact failure the top-level launcher solved with a file, which
        # ADR-0024 forbids here (the per-epoch capability never enters a
        # filesystem object). The coproc lets the PARENT wait for the
        # writer and close the write end (EOF) before launching; the child
        # then reads the complete rcfile. bash 3.2 (macOS) has no coproc:
        # the substitution's single fast printf is the fallback, and a
        # truncated read fails open — the child is a conventional shell and
        # the parent re-activates at its next prompt (§9's stillborn
        # interval), never a hung session.
        # A redirect on a commandless `exec` is PERMANENT (the script's
        # own warning at the /dev/tcp group) — the coproc's exec must not
        # carry a 2>/dev/null, or the parent's stderr (and the child's
        # inherited copy) would go to /dev/null for the rest of the
        # session. The coproc's own printf redirect is scoped inside its
        # braces instead.
        # bash's coproc and {var} fds are CLOSE-ON-EXEC (measured), so the
        # preserved descriptor must be a LITERAL fd in the free single-digit
        # range (4-9, the POSIX-sh guarantee), opened FRESH from the coproc's
        # read end via /dev/fd/N — an OPEN never sets CLOEXEC, where a dup
        # (N<&src) preserves the source's. A busy user fd is never clobbered
        # (the /dev/fd check first).
        # The `coproc NAME { ...; }` form is bash 4.0+ SYNTAX, and a version
        # test cannot guard syntax: bash parses a function body whole before
        # it runs a line of it, so 3.2 rejected the file at this token and
        # every shell on macOS started with no integration at all. It is
        # `eval`ed for that reason and no other — the string is parsed only
        # when this branch is actually taken, which 3.2 never does. Same rule
        # for `exec {var}>&-` below (bash 4.1+).
        __nocx_stage_ok=0
        __nocx_boot_fd=0
        if (( ${BASH_VERSINFO[0]:-0} > 4 || (${BASH_VERSINFO[0]:-0} == 4 && ${BASH_VERSINFO[1]:-0} >= 1) )); then
            eval "coproc __nocx_boot { builtin printf '%s' \"\$__nocx_grant_bootstrap\" 2>/dev/null; }"
            for __nocx_cand in 4 5 6 7 8 9; do
                if [[ ! -e /dev/fd/$__nocx_cand ]]; then
                    case $__nocx_cand in
                        4) if exec 4</dev/fd/${__nocx_boot[0]}; then __nocx_boot_fd=4; fi ;;
                        5) if exec 5</dev/fd/${__nocx_boot[0]}; then __nocx_boot_fd=5; fi ;;
                        6) if exec 6</dev/fd/${__nocx_boot[0]}; then __nocx_boot_fd=6; fi ;;
                        7) if exec 7</dev/fd/${__nocx_boot[0]}; then __nocx_boot_fd=7; fi ;;
                        8) if exec 8</dev/fd/${__nocx_boot[0]}; then __nocx_boot_fd=8; fi ;;
                        9) if exec 9</dev/fd/${__nocx_boot[0]}; then __nocx_boot_fd=9; fi ;;
                    esac
                    if (( __nocx_boot_fd != 0 )); then
                        # Close the parent's copy of the write end — EOF for
                        # the child — then wait for the writer: the pipe is
                        # complete before the child ever reads it.
                        __nocx_boot_w="${__nocx_boot[1]}"
                        eval 'exec {__nocx_boot_w}>&-'
                        wait "$__nocx_boot_PID" 2>/dev/null
                        __nocx_stage_ok=1
                    fi
                    break
                fi
            done
        else
            # bash 3.2 (macOS): no coproc. The substitution's single fast
            # printf is the fallback (the writer race can truncate — the
            # child then fails open conventionally, §9's stillborn
            # interval); the fd is still a checked-free literal.
            for __nocx_cand in 4 5 6 7 8 9; do
                if [[ ! -e /dev/fd/$__nocx_cand ]]; then
                    case $__nocx_cand in
                        4) if exec 4< <(builtin printf '%s' "$__nocx_grant_bootstrap"); then __nocx_boot_fd=4; fi ;;
                        5) if exec 5< <(builtin printf '%s' "$__nocx_grant_bootstrap"); then __nocx_boot_fd=5; fi ;;
                        6) if exec 6< <(builtin printf '%s' "$__nocx_grant_bootstrap"); then __nocx_boot_fd=6; fi ;;
                        7) if exec 7< <(builtin printf '%s' "$__nocx_grant_bootstrap"); then __nocx_boot_fd=7; fi ;;
                        8) if exec 8< <(builtin printf '%s' "$__nocx_grant_bootstrap"); then __nocx_boot_fd=8; fi ;;
                        9) if exec 9< <(builtin printf '%s' "$__nocx_grant_bootstrap"); then __nocx_boot_fd=9; fi ;;
                    esac
                    break
                fi
            done
            if (( __nocx_boot_fd != 0 )); then
                __nocx_stage_ok=1
            fi
        fi
        if (( __nocx_stage_ok == 1 )); then
            # su has no --preserve-fds: the whole launch rests on the rcfile
            # descriptor surviving su's own exec. Measured/verified 2026-08-09
            # (nocx-u7uh.30): util-linux su (v2.42.2, login-utils/su-common.c
            # run_shell) and shadow su (4.19.4, execve_shell) end in a plain
            # execv/execve with no fd sweep, BSD/macOS su (FreeBSD lineage) is
            # the same, and the real shadow su on this host preserved fd 7
            # through the exact launcher line — but NONE of them promise
            # preservation in a man page; it is an incidental property of plain
            # exec. The fallback when one does not preserve: the child bash
            # cannot read its rcfile, starts as a conventional shell (measured:
            # bash silently ignores the unreadable --rcfile), never
            # establishes, and the parent stillborn-activates at its next
            # prompt — asserted by the fd-closed su test.
            if [[ "$__nocx_nested_env" == "sudo" ]]; then
                env -u BASHOPTS sudo --preserve-fds=3,$__nocx_boot_fd -i env -u BASH_ENV -u BASHOPTS bash --rcfile /dev/fd/$__nocx_boot_fd -i
            else
                env -u BASHOPTS su -l -c 'env -u BASH_ENV -u BASHOPTS bash --rcfile /dev/fd/'"$__nocx_boot_fd"' -i'
            fi
            __nocx_nested_rc=$?
            # The child closed its own copy when it read the rcfile (the
            # bootstrap's closing line); the parent's copy must not linger,
            # or every nested launch on this pane keeps one descriptor of the
            # free 4-9 range until there is none left and each later sudo
            # runs conventionally with no integration in the child
            # (nocx-zsh-nested-sudo-loses-stderr-qylu6 — the zsh tier has
            # always closed it here). eval because the number is a variable
            # and `exec <var><&-` needs the value, not the name; the redirect
            # the close needs is not there, since a commandless exec's own
            # redirection would belong to the shell for good.
            eval "exec ${__nocx_boot_fd}<&-"
        else
            # Cannot stage (no free fd): run the command conventionally — the
            # child is a plain sudo/su session and the parent still
            # activates at its next prompt.
            eval "$__line"
            __nocx_nested_rc=$?
        fi
    fi
    return 0
}

__nocx_first_prompt=
__nocx_in_prompt_command=0
# Set while __nocx_is_prompt_hook decides whether a command came from the
# prompt cycle. The wrapper consults it exactly as it consults
# __nocx_in_prompt_command, so the decision's own commands (extdebug fires the
# trap inside them) are never announced as the person's.
__nocx_in_prompt_hook=0
# Latch so the command-start (C) marker fires once per entered line, not once
# per simple command — a pipeline or list fires the DEBUG trap for each element.
#
# Initialised DISARMED (1), not armed (0): the DEBUG trap is live from the
# moment `trap ... DEBUG` runs below, and the remaining lines of THIS sourced
# script (and the rest of .bashrc after it) are ordinary commands — e.g. the
# `[[ ... ]]` tests below do not match the `__nocx_*` skip. Armed, the very
# first such test fires a spurious C, driving the input machine to RUNNING_RAW
# before the first A→B ever arrives; the first real prompt is then untrusted
# and the DOM editor never takes ownership until a command has run once
# (nocx-4ff: "editor appears only after the first command"). __nocx_precmd arms
# the latch (=0) at each prompt, so the first genuine command line still fires C.
__nocx_preexec_done=1

__nocx_encode_url() {
    local s="$1"
    s="${s// /%20}"
    s="${s//$'\t'/%09}"
    s="${s//$'\n'/%0a}"
    builtin printf '%s' "$s"
}

# The exit status is passed in as $1: the caller captures $? before any other
# command (even an assignment) can clobber it.
__nocx_precmd() {
    local __nocx_exit="$1"
    if [[ -n "$__nocx_first_prompt" ]]; then
        __nocx_marker D "$__nocx_exit"
    fi
    # The previous program's screen ends here (nocx-zg3k3.23). A program that
    # parked the cursor above rows it had painted — an inline TUI quitting, as
    # omp does — left those rows below the prompt, and the next command's
    # output was written over them: its block began with the leftover row
    # ("Hi!" on omp's input background) or carried its tail ("NEXT-OUTOW").
    # Erasing from the cursor to the end of the screen BEFORE the prompt's own
    # A marker clears exactly what no command wrote; the previous block was
    # sealed by its fence before this function runs, so nothing it owns moves.
    # zsh's own line editor does the same on every prompt; bash does not.
    builtin printf '\e[J'
    __nocx_marker A
    builtin printf '\e]7;file://%s%s\a' \
        "$(__nocx_encode_url "${HOSTNAME%%.*}")" \
        "$(__nocx_encode_url "$PWD")"
    __nocx_first_prompt=1
    # Arm the command-start marker for the next command line. The prompt-hook
    # probe's own flag is cleared here too, so a probe interrupted mid-way
    # cannot leave it set and silence every later command.
    __nocx_preexec_done=0
    __nocx_in_prompt_hook=0
}

# Emit one OSC 133 lifecycle marker — \e]133;A, \e]133;B, \e]133;C or
# \e]133;D[;<exit>]. A/B partition prompt bytes from output bytes for
# rendering. D is the standard's command-boundary marker, kept for
# third-party interop only (ADR-0024 decision 1: nocx does not consume it,
# but any other tool reading the stream still can, and it carries no
# authority here).
#
# C is DIFFERENT since nocx-2v80t.3.12: the emulator's port sights it
# (internal/emulator/ghostty's scanMarkers, alongside the render fence) and
# the runtime uses the FIRST one inside an interval to LOCATE where that
# interval's own output begins — never to open, close or authorise an
# interval on its own (ADR-0024 decision 1's carve-out, the same one the
# render fence uses: a sighted marker may only locate an already-
# authenticated event, and here the event is the interval itself, already
# authenticated by other means). Rows above the C row — a prompt, an
# app-submitted command's own echoed line — are that interval's prefix and
# are never stored as its output. Only the first C per interval counts; a
# later one (a nested command's own preexec) is ordinary output. A shell
# without this hook, or one whose integration never activated, sights no C
# at all, and the interval's output is everything it printed, as before.
__nocx_marker() {
    local __kind="$1" __code="${2:-}"
    if [[ -n "$__code" ]]; then
        builtin printf '\e]133;%s;%s\a' "$__kind" "$__code"
    else
        builtin printf '\e]133;%s\a' "$__kind"
    fi
}

__nocx_preexec() {
    # $1 = the user's command line, captured by the DEBUG trap BEFORE this
    # function ran — inside the function $BASH_COMMAND would be our own
    # current command, not the user's.
    __nocx_marker C
    if [[ "${__nocx_lc_active:-0}" == "1" ]]; then
        # Shell-originated start, named with the shell's own attempt id: the
        # shell mints one per command because it never learns the app-minted
        # id (protocol §8 — no outbound envelope carries one back), and its
        # id is the only name it can report in a snapshot. The kernel
        # attaches to a pending app attempt (recording the id as a
        # per-attempt alias) or creates a shell-originated attempt under
        # this id. The id carries the domain (s-<dom>-<counter>): PID spaces
        # are not shared across domains, so s-$$-<n> collides whenever a
        # docker exec / ssh shell shares a low PID with another domain's
        # shell, and the kernel's global id table would reject the second
        # domain's first command. The domain is the disambiguator; the
        # per-shell counter keeps ids unique within it. The command text is
        # truncated to the kernel's command budget (4096 bytes); a longer
        # line loses its tail, never its frame.
        local __cmd="${1:-}" LC_ALL=C
        __cmd="${__cmd:0:4000}"
        __nocx_lc_json_escape "$__cmd"
        __nocx_lc_attempt_id="s-$__nocx_lc_dom-$(( __nocx_lc_attempt_n++ ))"
        __nocx_lc_send start ',"attempt":"'"$__nocx_lc_attempt_id"'","command":"'"$__nocx_lc_json_escaped"'"'
        __nocx_lc_attempt_open=1
    fi
}

# The lifecycle channel died mid-session: a send failed at a prompt
# boundary (local fd closed, or the forwarded socket broken). Clear the
# active latch — the domain is lost and nothing more may be emitted over the
# dead transport — and mark the session recovered so the prompt-boundary arm
# restores a visible native prompt with the one-shot recovery fence (ADR-
# 0024 decision 8). nocx matches that fence and acknowledges the
# restoration; until it lands, the session is neither an authenticated
# terminal nor a usable conventional one.
__nocx_lc_recover() {
    __nocx_lc_active=0
    __nocx_lc_recovered=1
}

# In marker-only mode __nocx_prompt_command runs the user/framework
# PROMPT_COMMAND first, then emits D/A/OSC 7, then sets PS1 to the
# marker-only B prompt as the final action — so a hostile framework
# PROMPT_COMMAND that rewrites PS1 cannot win. In baseline mode the
# original order is preserved (precmd first, then old PC).
__nocx_prompt_command() {
    # Capture the just-finished command's status FIRST — the assignment below
    # would otherwise reset $? to 0 before __nocx_precmd could read it. A
    # nested child whose command the DEBUG trap skipped leaves $? = 0 (the
    # skip is not the child's exit); the child's real status was captured
    # right after the launch and overrides here.
    #
    # THESE TWO LINES ARE ORDERED, and the order is the fix for nocx-678o.
    # extdebug makes the DEBUG trap fire inside functions, so it fires for
    # every line of this one — and the wrapper suppresses that with two
    # guards: the command text starting `__nocx_`, and __nocx_in_prompt_command.
    # The capture used to be `local __nocx_exit=$?`, which satisfies NEITHER:
    # its text begins with `local`, and the flag was set four lines further
    # down. That leaves exactly one unguarded command at the top of the prompt
    # cycle, and one moment where the C-marker latch is still armed — after an
    # INTERRUPT, where the user ran nothing and __nocx_precmd armed the latch
    # at the previous prompt. So Ctrl-C at a prompt announced nocx's own line
    # to the kernel as the user's command: an OSC 133 C, a `start` naming
    # `local __nocx_exit=$?`, and a `complete` carrying SIGINT's 130.
    # Reproduced identically on bash 3.2 and 5.x.
    #
    # A global for the capture, so its own text matches the `__nocx_*` skip;
    # the flag goes up immediately after, so everything below is covered by
    # the flag instead. `local` cannot come first: it would reset $?.
    __nocx_prompt_exit=$?
    __nocx_in_prompt_command=1
    __nocx_arm_extdebug
    local __nocx_exit=$__nocx_prompt_exit
    if [[ -n "${__nocx_nested_rc:-}" ]]; then
        __nocx_exit=$__nocx_nested_rc
        __nocx_nested_rc=
    fi
    # --- Authenticated channel: activate, refresh, complete, fence, prompt_ready ---
    if [[ "${__nocx_lc_active:-0}" == "1" ]]; then
        # The child closed (the parent was blocked inside the launch); the
        # parent owns the stream again. Activation MUST precede the complete
        # — a completion for a suspended domain is rejected, and only an
        # authenticated activation restores the parent (§9).
        if [[ "${__nocx_nested_active:-0}" == "1" ]]; then
            __nocx_lc_send domain_activated
            __nocx_nested_active=0
        fi
        # Record the just-finished command's completion BEFORE the refresh
        # can preempt the complete: the snapshot reports what the shell
        # actually knows — its own attempt id and the real exit status — so
        # a completion the gap swallowed reconciles to its real status
        # rather than to unknown.
        if [[ "${__nocx_lc_attempt_open:-0}" == "1" ]]; then
            __nocx_lc_last_completed_id="$__nocx_lc_attempt_id"
            __nocx_lc_last_completed_code="$__nocx_exit"
        fi
        # A framing gap may have desynchronized the domain while the shell
        # was busy; the kernel's refresh_request is buffered. Answer it
        # FIRST — only a snapshot answering it restores authority (decision
        # 7), and while the domain is desynchronized the complete and
        # prompt_ready below would be quarantined anyway.
        if __nocx_lc_ans_refresh; then
            # The refresh was answered; the desync also ended the marker-only
            # suppression (decision 9), so PS1 below takes the visible arm.
            __nocx_lc_attempt_open=0
        elif [[ "${__nocx_lc_attempt_open:-0}" == "1" ]]; then
            # Complete the attempt: the exit status and a fresh fence nonce,
            # and write the SAME nonce to the pty after the command's output
            # — the render-order rendezvous (decision 1 carve-out, doc §8).
            # The complete names the attempt this shell minted at start —
            # the block's identity, stable across coordinators, so a
            # completion delivered twice closes the same block once
            # (ADR-0077). For a command the app submitted it is the alias
            # the kernel recorded at start.
            if __nocx_lc_fence; then
                if __nocx_lc_send complete ',"attempt":"'"$__nocx_lc_attempt_id"'","exit_code":'"$__nocx_exit"',"fence":"'"$__nocx_lc_fence_hex"'"'; then
                    builtin printf '\e]1337;NOCX_FENCE;%s\a' "$__nocx_lc_fence_hex"
                else
                    __nocx_lc_recover
                fi
            fi
            __nocx_lc_attempt_open=0
        fi
        # The editor may own keys only at a ready prompt; the kernel rejects
        # prompt_ready while any attempt is open. A failed send means the
        # transport is dead — the domain is lost, the visible native prompt
        # must be restored (decision 8), and no further send is attempted
        # this boundary (recover cleared the active latch).
        if [[ "${__nocx_lc_active:-0}" == "1" ]]; then
            __nocx_lc_send prompt_ready || __nocx_lc_recover
        fi
    fi
    if [[ "${NOCX_PROMPT_MODE:-}" == "marker-only" ]] && [[ "${__nocx_arm_marker_only:-}" == 1 ]]; then
        # Top-level session: arm the marker-only overlay.
        # 1) run the user/framework prompt command FIRST.
        if [[ -n "${__nocx_old_pc_arr+x}" ]]; then
            local __c
            for __c in "${__nocx_old_pc_arr[@]}"; do eval "$__c"; done
        elif [[ -n "${__nocx_old_pc:-}" ]]; then
            eval "$__nocx_old_pc"
        fi
        # 2) emit D/A/OSC7.
        __nocx_precmd "$__nocx_exit"
        # 3) set the marker-only prompt as the FINAL action — and only when
        # the authenticated channel is live: suppressing the native prompt
        # without a live domain is the phishing primitive decision 9
        # forbids. Not live, the framework's prompt stands visible, with the
        # render-only B partition marker appended exactly as baseline mode
        # wraps it (the marker suppresses nothing by itself).
        if [[ "${__nocx_lc_active:-0}" == "1" ]]; then
            if [[ "${__nocx_lc_desynced:-0}" == "1" ]]; then
                # decision 9: a Desynchronized domain is not live. The
                # suppressed marker-only prompt would be an invisible prompt
                # taking raw input — restore a visible native prompt until
                # resynchronization succeeds. The shell cannot observe the
                # snapshot's acceptance (no ack envelope exists), so the
                # visible prompt stays: a visible prompt is never the
                # failure mode; an invisible one over a desynchronized
                # domain is.
                PS1='\w \$ '"$__nocx_b_marker"
            else
                PS1="$__nocx_b_marker"
            fi
        elif [[ "${__nocx_lc_recovered:-0}" == 1 ]]; then
            # The channel died mid-session (a send failed): a visible native
            # prompt stands, never a suppressed one taking raw input
            # (decision 8). The one-shot recovery fence rides exactly the
            # FIRST prompt's bytes — nocx matches it and acknowledges the
            # restoration; afterwards PS1 is rebuilt without it, so the
            # nonce reaches the terminal once and is never reused.
            __nocx_native_mode
            if [[ "${__nocx_lc_recovery_emitted:-0}" != 1 ]] && [[ -n "${__nocx_lc_recovery:-}" ]]; then
                PS1="${PS1}"'\[\e]1337;NOCX_RECOVERY;'"${__nocx_lc_recovery}"'\a\]'
                __nocx_lc_recovery_emitted=1
            fi
            PS1="${PS1}${__nocx_b_marker}"
        elif [[ "$PS1" != *"$__nocx_b_marker" ]]; then
            PS1="${PS1}${__nocx_b_marker}"
        fi
    else
        __nocx_precmd "$__nocx_exit"
        if [[ -n "${__nocx_old_pc_arr+x}" ]]; then
            local __c
            for __c in "${__nocx_old_pc_arr[@]}"; do eval "$__c"; done
        elif [[ -n "${__nocx_old_pc:-}" ]]; then
            eval "$__nocx_old_pc"
        fi
    fi

    # Command-existence snapshot (OSC 636): the background compgen started at
    # source time (below). The FIRST prompt gives it a bounded grace period
    # so a freshly opened tab is marked immediately — the owner's test is
    # typing a nonexistent command before running anything, and a snapshot
    # that arrives only after an unrelated command reads as a broken feature.
    # On timeout (compgen takes seconds on NFS) the snapshot is left for a
    # later prompt rather than delaying this one; the wait applies once per
    # session. The payload is only ever written from a prompt, while the
    # shell is the sole writer to the tty, so it cannot interleave with
    # command output.
    if [[ -n "${__nocx_snap_staging:-}" ]] && [[ "${__nocx_snapshot_done:-0}" != "1" ]]; then
        if [[ -f "$__nocx_snap_file" ]]; then
            __nocx_snapshot_emit
        elif [[ "${__nocx_snapshot_waiting:-0}" != "1" ]]; then
            __nocx_snapshot_waiting=1
            # The bound is on ELAPSED TIME, not on a number of iterations.
            #
            # This loop used to count: ten passes of `sleep 0.025`, adding 25 to
            # a counter each time. That assumed a sleep costs what it asks for.
            # `sleep` is not a builtin — every pass forks and execs — and on a
            # loaded machine the fork dominates: CI measured a first prompt held
            # for 1.319s by a bound this file documents as 250 ms. The user's
            # prompt is what pays, which makes it a broken promise rather than a
            # slow test.
            if [[ -n "${EPOCHREALTIME:-}" ]]; then
                # bash 5: a monotonic-enough clock with no fork. The substitution
                # strips the decimal separator to get microseconds; the class
                # covers locales where that separator is a comma.
                local __nocx_deadline=$(( ${EPOCHREALTIME//[.,]/} + __nocx_snapshot_wait_ms * 1000 ))
                while (( ${EPOCHREALTIME//[.,]/} < __nocx_deadline )); do
                    if [[ -f "$__nocx_snap_file" ]]; then
                        __nocx_snapshot_emit
                        break
                    fi
                    sleep 0.025
                done
            else
                # bash 3.2 — still /bin/bash on macOS — has no clock that does
                # not cost a fork, so reading the time to bound the loop would
                # spend the thing being bounded. Spend the whole budget in ONE
                # sleep instead: less responsive than polling, and bounded by
                # construction, which is the property that was missing.
                sleep 0.25
                if [[ -f "$__nocx_snap_file" ]]; then
                    __nocx_snapshot_emit
                fi
            fi
        fi
    fi
    __nocx_in_prompt_command=0
}

if [[ "${PROMPT_COMMAND:-}" == '__nocx_prompt_command' ]]; then
    : # A re-source retains the original predecessor, never our own wrapper.
elif [[ -z "${PROMPT_COMMAND:-}" ]]; then
    PROMPT_COMMAND='__nocx_prompt_command'
elif [[ "$(declare -p PROMPT_COMMAND 2>/dev/null)" == declare\ -a* ]]; then
    # Array form: save and replace.
    eval "__nocx_old_pc_arr=(\"\${PROMPT_COMMAND[@]}\")"
    PROMPT_COMMAND='__nocx_prompt_command'
else
    __nocx_old_pc="$PROMPT_COMMAND"
    PROMPT_COMMAND='__nocx_prompt_command'
fi

# Decode only the shell-quoted declaration produced by Bash's own trap -p.
# Removing its outer quotes leaves embedded single quotes escaped as source,
# not as the handler body; chaining then changes quoted paths and arguments.
# set -- parses that trusted declaration without executing the quoted body.
__nocx_trap_body() {
    [[ -n "$1" ]] || return 0
    eval "set -- ${1#trap -- }"
    builtin printf '%s' "$1"
}

# Save the original DEBUG trap so we can chain to it after our preexec hook.
__nocx_current_debug="$(trap -p DEBUG 2>/dev/null)"
__nocx_current_debug="$(__nocx_trap_body "$__nocx_current_debug")"
if [[ "$__nocx_current_debug" != '__nocx_preexec_wrapper' ]]; then
    __nocx_old_debug="$__nocx_current_debug"
fi
unset __nocx_current_debug

# extdebug (nocx-u7uh.11): with it, a DEBUG trap returning non-zero SKIPS
# the next command. That is the nested-environment interception: the parent
# detects `sudo -i` / `su -` / `ssh host` in its preexec hook, launches the
# child (which runs to completion inside the trap), and returns 1 so the
# original command never also runs. The wrapper therefore returns 0 on
# every non-nested path — explicitly, because extdebug would otherwise let a
# non-zero return from the USER's own old DEBUG trap start skipping their
# commands. It never returns 2 (which extdebug turns into a synthetic
# `return` from the enclosing function). extdebug also makes the DEBUG trap
# fire inside functions and command substitutions; the __nocx_* /
# in_prompt_command / preexec_done guards in __nocx_prompt_command are
# exactly what keeps that from recursing.
#
# IT IS NOT SWITCHED ON HERE, and the timing is the whole of nocx-1ebrs.23.
# bash keeps one flag behind `shopt -s extdebug`, and when a `bash -c`
# invocation finishes its startup files with that flag set, bash calls
# start_debugger(): it looks for bashdb, and on a host that has none it prints
# two lines into the person's transcript — "bashdb-main.inc: No such file or
# directory" and "warning: cannot start debugger; debugging mode disabled" —
# and then CLEARS the flag, so the skip below silently stopped working as well.
# The shell that met it was the LOGIN bash sshd starts with `-c` to run nocx's
# loader: an installer-era gate line in the user's profile sources this file,
# so the flag was set during startup and bash reached for the debugger before
# the loader ran. The first prompt is the nearest boundary that is after every
# startup file and before anything the person types, and a shell that never
# shows a prompt (that `-c` one) has no preexec hook to arm.
__nocx_arm_extdebug() {
    if [[ "${__nocx_extdebug_armed:-0}" != "1" ]]; then
        __nocx_extdebug_armed=1
        # `|| :` and the explicit success are load-bearing, not tidiness: this
        # runs at the TOP of __nocx_prompt_command, and a person's `set -e`
        # would take the whole shell down for a non-zero status here — including
        # one raised by a shell that has no `shopt` at all, which must simply
        # never arm rather than end the session.
        shopt -s extdebug 2>/dev/null || :
    fi
    return 0
}

# A command the prompt cycle runs is prompt bytes, not a command line
# (nocx-1ebrs.66.1.18). The wrapper is installed last, so after the install
# PROMPT_COMMAND is exactly `__nocx_prompt_command` (ADR-0006) — but a
# configuration loaded AFTER it can still append to that list, and both
# `PROMPT_COMMAND+=(hook)` and `PROMPT_COMMAND="$PROMPT_COMMAND; hook"` are
# ordinary things for a framework or a tool's `init` to do. bash runs the list
# it read for this prompt, so an appended element runs AFTER
# __nocx_prompt_command returned: __nocx_in_prompt_command is 0 and
# __nocx_precmd has just armed the latch — byte for byte the state a typed line
# is in. Announced, the hook is a phantom command: its `start` opens an attempt
# nothing ever completes unless the person types something, the lane sits in
# running at a ready prompt, and the next line is attributed to the hook's
# attempt instead of getting one of its own. That is the live-sshd failure
# (accepted `start` after prompt_ready, no `complete`, lane stuck running),
# and it is not specific to that fixture: any host whose prompt hooks are
# registered late meets it.
#
# The list itself is the discriminator, because the list is what bash ran: a
# command it runs now is either one of that text's simple commands, or a
# function the text names — the latch is deliberately NOT consumed, so the
# hook's body reaches the trap too, and under extdebug the caller's name is in
# FUNCNAME. Both comparisons are delimited by a shell separator or space, so
# `hook` cannot match inside `prefix_hook_suffix`. Not consuming the latch is
# the other half of the fix: the person's next line still gets its own start.
__nocx_is_prompt_hook() {
    __nocx_in_prompt_hook=1
    local __nocx_cmd="$1" __nocx_pc __nocx_frame __nocx_rc=1
    # The delimiters a command can sit between in a PROMPT_COMMAND text. Held
    # in a variable because bash's case lexer will not read a literal `;` or
    # `&` inside a bracket expression — it ends the pattern at them. Expanded
    # unquoted, it is the bracket expression again.
    local __nocx_sep='[[:space:];&|(){}]'
    __nocx_pc=" ${PROMPT_COMMAND[*]} "
    if [[ -n "$__nocx_cmd" && "$__nocx_pc" != " __nocx_prompt_command " ]]; then
        case "$__nocx_pc" in
            *${__nocx_sep}"$__nocx_cmd"${__nocx_sep}*) __nocx_rc=0 ;;
        esac
        for __nocx_frame in "${FUNCNAME[@]}"; do
            if [[ "$__nocx_rc" == 0 ]]; then
                break
            fi
            case "$__nocx_frame" in
                ''|__nocx_is_prompt_hook|__nocx_preexec_wrapper) continue ;;
            esac
            case "$__nocx_pc" in
                *${__nocx_sep}"$__nocx_frame"${__nocx_sep}*) __nocx_rc=0 ;;
            esac
        done
    fi
    __nocx_in_prompt_hook=0
    return "$__nocx_rc"
}

__nocx_preexec_wrapper() {
    local __nocx_current_command=${BASH_COMMAND}
    # Fire the command-start marker once per entered line. Skip our own
    # internal commands, anything that runs while servicing PROMPT_COMMAND,
    # every command after the first (the DEBUG trap fires per simple
    # command, so a pipeline/list would otherwise emit several C markers),
    # commands inside the nested launch itself, and commands a prompt hook
    # appended after our install is running (__nocx_is_prompt_hook).
    if [[ "$__nocx_current_command" != __nocx_* ]] \
        && [[ "${__nocx_in_prompt_command:-0}" != "1" ]] \
        && [[ "${__nocx_in_nested_launch:-0}" != "1" ]] \
        && [[ "${__nocx_in_prompt_hook:-0}" != "1" ]] \
        && [[ "${__nocx_preexec_done:-0}" != "1" ]] \
        && ! __nocx_is_prompt_hook "$__nocx_current_command"; then
        __nocx_preexec_done=1
        __nocx_preexec "$__nocx_current_command" || :
        # Nested environment: the parent requests a child domain and runs
        # the child here, inside the trap. Returning 1 skips the original
        # command (extdebug), so the child runs exactly once; the parent
        # shell survives and re-activates at its next prompt (§9).
        # `&& VAR=0` rather than `VAR=$?`: a command inside a DEBUG trap that
        # returns non-zero is the SHELL's failure under `set -e`, and an
        # AND-list's left side is exempt from that. Measured: a trap that fails
        # ends the whole shell, silently and with no output at all. The trace is
        # a diagnostic and must never be able to close somebody's terminal
        # (nocx-1ebrs.23).
        local __nested_rc=1
        __nocx_in_nested_launch=1
        __nocx_nested_launch "$__nocx_current_command" && __nested_rc=0
        __nocx_in_nested_launch=0
        if (( __nested_rc == 0 )); then
            # Skipping is extdebug's: with it OFF bash reads this return as the
            # command's own status, and a person's `set -e` then ends the shell
            # for it — measured, a DEBUG trap returning 1 under errexit exits 1
            # with NO output at all, which is a silent death rather than a skip.
            # Before the first prompt has armed extdebug (nocx-1ebrs.23) that
            # state exists, so the skip is claimed only when it can be honoured.
            if shopt -q extdebug 2>/dev/null; then
                return 1 # the launch ran; skip the original command
            fi
        fi
    fi
    # Chain to the previous DEBUG trap, if any. `|| :` because it is the
    # person's own trap: its status must not become this wrapper's, which under
    # `set -e` is the same silent death the skip above avoids.
    if [[ -n "${__nocx_old_debug:-}" ]]; then
        eval "$__nocx_old_debug" || :
    fi
    # Explicit 0 on every non-nested path (see the extdebug note above).
    return 0
}
trap '__nocx_preexec_wrapper' DEBUG
__nocx_b_marker='\[\e]133;B\a\]'

if [[ "${NOCX_PROMPT_MODE:-}" != "marker-only" ]] || [[ "${__nocx_arm_marker_only:-}" != 1 ]]; then
    # Baseline mode or nested marker-only (nocx-4ff.13): wrap PS1 with
    # the B marker so the prompt is visible. Top-level marker-only leaves
    # PS1 untouched — __nocx_prompt_command sets it at runtime.
    if [[ -z "${__nocx_prompt_wrapped:-}" ]]; then
        # Use ANSI-C quoting with doubled backslashes so \[ and \] are emitted
        # literally; they tell bash that the OSC sequence is non-printing.
        PS1="${PS1:-}"$'\\[\e]133;B\\a\\]' 
        __nocx_prompt_wrapped=1
    fi
fi

# Nested-session gate (nocx-4ff.13): record the owning session at source
# time so child shells see the guard and keep a visible prompt.
# ALSO capture owner-ness into __nocx_arm_marker_only before the export,
# so __nocx_prompt_command can distinguish owner from nested descendant.
if [[ "${NOCX_PROMPT_MODE:-}" == "marker-only" ]] && [[ -z "${__nocx_owned_session:-}" ]]; then
    __nocx_owned_session="${NOCX_SESSION_ID:-}"
    export __nocx_owned_session
    __nocx_arm_marker_only=1
fi

#   OSC 636 ; S ; <nonce> ; <names> ST          snapshot; <names> is
#                                               `;`-joined and hex-escaped
#                                               (\\ for backslash, \xHH for
#                                               control/C1 bytes and ';')
#   OSC 636 ; H ; <nonce> ST                    session hello — the FIRST 636
#                                               message, before any command
# The nonce is a per-session secret generated here: any process can print an
# OSC — a command's own output can forge a snapshot — so the frontend
# discards any payload that does not carry the established nonce. It is
# emitted at source time, before the first prompt, when no user command has
# run; the frontend accepts exactly one hello, so a forged re-hello cannot
# re-anchor the nonce.
#
# WHAT IS IN THIS PAYLOAD, AND WHAT IS NOT (carrier design §8). It carries
# the SESSION-LOCAL tables only: aliases, builtins, keywords and functions —
# `compgen -abkA function`. It deliberately no longer carries the PATH
# executables, which `compgen -c` used to merge in.
#
# The split is by whose truth it is. A function or an alias belongs to THIS
# shell and to no other, so it must be answered by this shell and may never
# be cached for another session — cache it and a tab claims a function
# defined in a different tab. The PATH executables are the opposite: the same
# set for every session to the same host, and expensive to enumerate
# (`compgen -c | sort -u` measured ~37 ms here and takes seconds on NFS). So
# they are computed once per host by the backend, shared across every tab,
# and invalidated by the mtime of each PATH directory — where ten tabs in an
# hour used to mean ten full scans of thousands of files.
#
# That is also what disarms the background job below. It used to run an
# unbounded directory enumeration whose 250 ms budget stopped the WAIT and
# not the WORK; what it runs now is a read of tables the shell already holds
# in memory. The staging file, the atomic rename and the exit-time kill are
# kept because the job is still a job, but there is no longer a thousands-of-
# files pipeline behind them to be orphaned.
#
# The snapshot is computed in a background job started at SOURCE time — the old reason for
# deferring it to the first prompt was "the environment is final only once
# the rc has finished", weighed and rejected: the gate line is appended at
# the END of ~/.bashrc, so in the common case sourcing already happens last
# and commands defined after it are missed either way. Starting early is what
# makes a freshly opened tab mark commands before the user runs anything.
# The payload is emitted from a prompt — the only moment the shell is the
# sole writer to the tty — so it can never interleave with other output. One
# snapshot per session; staleness is deliberately a later problem
# (per-prompt fingerprints cost the same enumeration they were meant to
# save).
#
# The snapshot is staged in a mktemp file whose name carries no secret — the
# nonce must never appear in a path, in any argv, or exported — and mode 600
# from creation. An EXIT trap (chained, like the DEBUG trap) removes the
# staging and final files even when the shell exits before the snapshot was
# emitted, and the final name only exists after the atomic mv, so a prompt
# can never read a partial payload.
__nocx_gen_nonce() {
    # 32 hex chars from the kernel RNG; RANDOM+$$ fallback if od is missing.
    local n
    n="$(od -An -N16 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')"
    if [[ -n "$n" ]]; then
        builtin printf '%s' "$n"
    else
        builtin printf '%04x%04x%04x%04x' "$RANDOM" "$RANDOM" "$RANDOM" "$RANDOM"
    fi
}
# ONCE PER SHELL, NOT ONCE PER SOURCE — the same rule, and the same reason,
# as __nocx_snapshot_wait_ms one screen above.
#
# The launcher rcfile deliberately unsets __nocx_loaded and sources this
# script a second time, so the session's authenticated copy installs over the
# installer-era one the user's ~/.bashrc already sourced. That is EVERY local
# enhanced session, not an edge case. Minting a fresh nonce on the second
# pass emitted a SECOND hello, and the renderer's forgery defence is
# "exactly one hello per session" (command-snapshot.ts): it keeps the first
# nonce and discards the second. The snapshot is then emitted from a prompt
# carrying the second nonce, fails the match, and is discarded — so the store
# stays `unavailable` for the life of the session and command completion
# never learns a single command name. Observed directly: two H frames with
# different nonces, then one 6699-byte S frame that no longer matched.
#
# The renderer is right and is not the place to fix it — accepting a re-hello
# is exactly the re-anchoring the rule exists to prevent. The script simply
# must not claim to be a new session when it is the same shell.
#
# `__nocx_loaded` cannot serve as the latch: the rcfile unsets it on purpose,
# which is what makes the second pass happen at all.
#
# The latch is the PID, not merely the nonce's presence, and that distinction
# is load-bearing. "Is the variable set" cannot tell a RE-SOURCE from an
# INHERITED value, and the two need opposite answers: a re-source must stay
# quiet, a child shell must announce itself. A nonce that leaked into the
# environment — a user rc under `set -a` auto-exports every assignment, which
# is the hazard the `export -n` below exists for — would otherwise silence a
# legitimately new session for good: no hello, so no snapshot is ever
# accepted, and completion is dead with nothing said. Measured, on a child
# shell started with the nonce exported: zero hello frames, zero snapshots.
#
# That would also be a fail-CLOSED degrade, which is the wrong direction
# everywhere else in this file. $$ is the shell's own pid and differs in any
# child, so a child mints its own nonce however it inherited the variable,
# and a re-source of the same shell does not.
if [[ "${__nocx_snapshot_owner:-}" != "$$" ]] || [[ -z "${__nocx_snapshot_nonce:-}" ]]; then
    __nocx_snapshot_nonce="$(__nocx_gen_nonce)"
    __nocx_snapshot_owner=$$
    __nocx_snapshot_announce=1
else
    __nocx_snapshot_announce=0
fi
export -n __nocx_snapshot_owner
# A user rc running under `set -a` would auto-export every assignment,
# publishing the nonce in /proc/<pid>/environ; drop the export attribute
# explicitly (the nonce is assigned exactly once, so this sticks).
export -n __nocx_snapshot_nonce
# The snapshot is staged in a mktemp file whose name carries NO secret: the
# nonce must never appear in a path (ls /tmp is world-readable), in any argv
# (ps reads argv), or exported (/proc/<pid>/environ) — the nonce is the whole
# forgery defence of OSC 636. mktemp creates the file mode 600 from the
# start (no create-then-chmod window) with O_EXCL (no symlink pre-emption).
# The atomic mv to the .snap name below is what tells a later prompt the
# payload is complete; the .snap name inherits the staging file's 600 mode.
#
# Staged once per shell for the same reason as the nonce, and this half
# matters independently: a second mktemp would repoint __nocx_snap_file at a
# name the FIRST pass's background job is never going to write, so even a
# correctly-nonced snapshot would never be found at a prompt — and the first
# staging file would leak, because the EXIT trap only knows the latest name.
if (( __nocx_snapshot_announce )); then
    __nocx_snap_staging="$(mktemp "${TMPDIR:-/tmp}/nocx-snap.XXXXXX" 2>/dev/null)"
    __nocx_snap_file="${__nocx_snap_staging:+${__nocx_snap_staging}.snap}"
    __nocx_snapshot_done=0
fi

# How long the FIRST prompt waits for the source-time snapshot job before
# degrading to the later-prompt schedule. 250 ms: fast when compgen is local,
# bounded when it is not (NFS); the prompt never waits longer than this, and
# only once per session.
#
# The __nocx_ prefix is not decoration: this script is sourced INTO the user's
# interactive shell, so every name it defines is a name the user no longer
# has. A readonly one is worse — it cannot even be unset, so a collision
# breaks their shell for the rest of the session with no way back.
#
# NOCX_SNAPSHOT_WAIT_MS overrides it, and exists for the tests. 250 ms is a
# budget for a HUMAN's prompt, so a test that asserts the snapshot mechanism
# works is really asserting that the machine finished compgen inside a UX
# deadline — which a loaded CI runner does not, and a user's laptop does. The
# override lets such a test state a budget of its own and go on testing the
# mechanism. A non-numeric value falls back to the default rather than
# breaking the arithmetic in someone's prompt.
#
# Declared once per shell, not once per source. The launcher rcfile
# deliberately unsets __nocx_loaded and sources this script again so a
# session's authenticated copy installs over an installer-era one the user's
# ~/.bashrc already sourced — which is EVERY local enhanced session, because
# the app writes that gate line itself. A readonly cannot be unset and cannot
# be re-declared, so re-declaring printed "__nocx_snapshot_wait_ms: readonly
# variable" into the user's terminal as the first thing they saw
# (nocx-u7uh.22). The value is identical on both passes, so keeping the first
# is not a compromise; readonly still holds for the rest of the session.
if [[ -z "${__nocx_snapshot_wait_ms:-}" ]]; then
    if [[ "${NOCX_SNAPSHOT_WAIT_MS:-}" =~ ^[0-9]+$ ]]; then
        readonly __nocx_snapshot_wait_ms="$NOCX_SNAPSHOT_WAIT_MS"
    else
        readonly __nocx_snapshot_wait_ms=250
    fi
fi

# Nothing may survive the shell: a session that exits before the snapshot was
# emitted (the leak path) must leave no file behind. Kill the background
# compgen first — it could otherwise mv the .snap name into place AFTER the
# rm below — then remove both files, then chain the shell's pre-existing EXIT
# trap, the same pattern the DEBUG trap above uses.
#
# The job is disowned (see the start below) so it prints no job-control
# notification, which means `jobs -p` can no longer vouch for it. The kill is
# guarded by a process-identity check instead: the job's PID plus the start
# time captured at spawn, read back via `ps -o lstart=` at exit. A reaped
# child's PID may have been reused — a reused PID has a different start time,
# so it is never killed.
__nocx_current_exit="$(trap -p EXIT 2>/dev/null)"
__nocx_current_exit="$(__nocx_trap_body "$__nocx_current_exit")"
if [[ "$__nocx_current_exit" != '__nocx_exit_cleanup' ]]; then
    __nocx_old_exit="$__nocx_current_exit"
fi
unset __nocx_current_exit
__nocx_exit_cleanup() {
    # The DEBUG trap fires for every simple command below (and inside trap
    # handlers on some bash versions); mark the exit path as "in a prompt
    # command" so the wrapper suppresses any spurious OSC 133 C.
    __nocx_in_prompt_command=1
    # Tell the kernel the domain is ending (best-effort: the transport may
    # already be gone, and the kernel marks open attempts unknown on close).
    # No explicit fd close: the process exit closes it, which is what the
    # adapter reads as the transport ending.
    if __nocx_lc_owns_channel; then
        __nocx_lc_send domain_closed
        __nocx_lc_active=0
    fi
    if [[ -n "${__nocx_snap_job:-}" ]] && [[ -n "${__nocx_snap_lstart:-}" ]] \
        && [[ "$(ps -o lstart= -p "$__nocx_snap_job" 2>/dev/null | tr -s ' ')" == "$__nocx_snap_lstart" ]]; then
        # Group-kill when the job is a process-group leader (interactive job
        # control): that also stops the pipeline's compgen/sort/build, which a
        # plain kill of the subshell would orphan. In scripts (no job control)
        # the group form fails harmlessly and the fallback kills the subshell.
        kill -- -"$__nocx_snap_job" 2>/dev/null || kill "$__nocx_snap_job" 2>/dev/null
        # wait closes the rename-in-flight window: after it returns the job is
        # dead, so no mv can recreate the .snap name after the rm below.
        wait "$__nocx_snap_job" 2>/dev/null
    fi
    if [[ -n "${__nocx_snap_staging:-}" ]]; then
        rm -f "$__nocx_snap_staging" "$__nocx_snap_file"
    fi
    if [[ -n "${__nocx_old_exit:-}" ]]; then
        eval "$__nocx_old_exit"
    fi
}
trap '__nocx_exit_cleanup' EXIT

# Hex-escape one command name into the global payload accumulator, appending
# a `;` separator. Bytes that would break or fake the OSC sequence are
# escaped as \xHH; backslash is \\ (VS Code's scheme). Raw UTF-8 (>= 0xa0)
# passes through — the terminal decodes the byte stream, and escaping every
# byte would double the payload for no safety.
__nocx_encode_hex_into() {
    local s="$1" i c code hex LC_ALL=C
    # Fast path: a name needing no escaping is appended whole.
    #
    # This is the difference between making the first prompt's grace and
    # missing it. The loop below runs per CHARACTER with a `printf -v` in it,
    # and a normal PATH is ~700 names of ~10 characters — about 7000 forks'
    # worth of builtin work, measured at ~85ms of the ~104ms the whole
    # snapshot pipeline took in the e2e container (compgen and sort together
    # were 17ms). The grace is 250ms and there is no second chance at it: a
    # shell idle in readline runs no traps, so a job that misses the window
    # waits for a prompt a fresh tab never produces (nocx-z9s9.16).
    #
    # The test is a strict subset of what the loop passes through unchanged —
    # printable ASCII under LC_ALL=C is 32..126, and the two bytes with
    # meaning in the payload are excluded explicitly — so this cannot encode
    # anything differently, only faster. Everything else still takes the loop:
    # control bytes, DEL, 127..159, and UTF-8 (non-printable in C).
    if [[ "$s" != *[![:print:]]* && "$s" != *'\'* && "$s" != *';'* ]]; then
        __nocx_payload+="$s;"
        return
    fi
    for ((i = 0; i < ${#s}; i++)); do
        c="${s:i:1}"
        if [[ "$c" == '\' ]]; then
            __nocx_payload+='\\'
        elif [[ "$c" == ';' ]]; then
            __nocx_payload+='\x3b'
        else
            builtin printf -v code '%d' "'$c"
            (( code < 0 )) && (( code += 256 ))
            if (( code < 32 || (code >= 127 && code <= 159) )); then
                builtin printf -v hex '%02x' "$code"
                __nocx_payload+="\\x$hex"
            else
                __nocx_payload+="$c"
            fi
        fi
    done
    __nocx_payload+=';'
}

# Fill __nocx_payload with the hex-escaped, `;`-joined names, capped at
# 4096 names and 65536 encoded characters. Returns non-zero when the list is
# empty — an empty snapshot must never reach the frontend: "every command is
# unknown" is the same lie as "every command exists", pointing the other way.
#
# 4096, not 8192: this payload is now the SESSION-LOCAL half only (see the
# enumeration below), and 4096 is the bound the carrier design puts on it.
# The PATH half is bounded separately, at 8192, by the backend that owns it.
__nocx_snapshot_build() {
    __nocx_payload=''
    local line n=0 before LC_ALL=C
    while IFS= read -r line; do
        before=${#__nocx_payload}
        __nocx_encode_hex_into "$line"
        if (( ${#__nocx_payload} > 65536 )); then
            __nocx_payload="${__nocx_payload:0:before}"
            break
        fi
        n=$((n + 1))
        if (( n >= 4096 )); then
            break
        fi
    done
    # Emit the payload on stdout — the caller redirects it into the temp file.
    if [[ -n "$__nocx_payload" ]]; then
        builtin printf '%s' "$__nocx_payload"
        return 0
    fi
    return 1
}

# Emit the finished snapshot once and remove the staging files. Only ever
# called from __nocx_prompt_command — the shell is the sole writer to the
# tty there, so the payload cannot interleave with command output.
#
# It has to be a prompt, and that is a constraint rather than a preference:
# a shell idle in readline runs no traps at all. Measured on bash 5.2 and
# 5.3, a SIGUSR1 raised while the user is sitting at a prompt does not run
# its handler until the next command is submitted, and SIGWINCH does not
# flush it either — so there is no way for the shell to speak on its own
# (nocx-z9s9.16).
__nocx_snapshot_emit() {
    __nocx_snapshot_done=1
    __nocx_payload="$(< "$__nocx_snap_file")"
    builtin printf '\e]636;S;%s;%s\a' "$__nocx_snapshot_nonce" "$__nocx_payload"
    rm -f "$__nocx_snap_staging" "$__nocx_snap_file"
}

# The snapshot job starts HERE, at source time — not at the first prompt —
# so a freshly opened tab is marked before the user runs anything (see the
# protocol comment above for why the late start was rejected). The first
# prompt grants a bounded grace period (__nocx_snapshot_wait_ms).
#
# That grace is the ONLY automatic delivery point, which is why the encoder
# above was made cheap: bash idle in readline runs no traps, so a job that
# misses this window waits for a prompt a fresh tab may never produce
# (nocx-z9s9.16).
#
# Both the job and the hello are gated on the once-per-shell latch: a second
# source must not start a second enumeration, and must not announce a session
# that has already been announced. See the latch's own comment for what the
# second hello cost.
if (( __nocx_snapshot_announce )); then
    # IT GIVES THE TERMINAL BACK BEFORE IT RUNS (nocx-evj4b.1.5). A background
    # job inherits the shell's descriptors, and the pty is three of them: a job
    # that is still holding it when the shell exits keeps the SESSION alive,
    # because sshd ends a pty session by draining that pty — `exit` returns the
    # shell and not the session, the tab hangs, and a closed window leaves a
    # session behind on the machine. That is the class ci-mac met as a stand
    # waiting 20 s for a session to end after `exit` (PR #752); which process
    # held the pty there is not something this box can settle, and it does not
    # need to be settled to fix the only process nocx itself leaves behind: no
    # background work of ours should own a descriptor of the person's terminal.
    # `</dev/null` plus the subshell-level stderr keep every one of them out,
    # and the job writes its snapshot to a file and reads nothing, which is
    # what makes both redirections exact rather than merely harmless.
    ( compgen -abkA function 2>/dev/null | LC_ALL=C sort -u | __nocx_snapshot_build \
        >| "$__nocx_snap_staging" 2>/dev/null \
        && mv -f "$__nocx_snap_staging" "$__nocx_snap_file" ) </dev/null 2>/dev/null &
    __nocx_snap_job=$!
    # Record the job's identity for the EXIT trap (PID + start time), then
    # disown: without disown, bash prints "[N]+ Done ( compgen ... )" — the
    # job's implementation, verbatim — into the user's output when it finishes.
    # Only OUR job is disowned, so no other job loses its notification.
    __nocx_snap_lstart="$(ps -o lstart= -p "$__nocx_snap_job" 2>/dev/null | tr -s ' ')" || :
    # `|| :` for the same reason as the block above: `disown` returns non-zero
    # once the job has already finished and been reaped, which is a race with
    # how fast compgen is on the machine — and under `set -e` it ends the shell
    # instead of being ignored.
    disown "$__nocx_snap_job" 2>/dev/null || :

    # Announce the session nonce before the first prompt.
    builtin printf '\e]636;H;%s\a' "$__nocx_snapshot_nonce"
fi

# Restore a visible native prompt. Real caller: the prompt-boundary arm's
# recovered branch (ADR-0024 decision 8) — after the lifecycle channel dies
# mid-session, the user must never be left at a suppressed prompt taking raw
# input, which is the worst of both. The older nocx-4ff.9 "user hits escape"
# attribution had no caller and is deleted: the escape surface it described
# no longer exists. PS1 is rebuilt fresh here, so a framework PROMPT_COMMAND
# that rewrote PS1 cannot win after a loss — the same ordering the
# marker-only arm guarantees while live.
__nocx_native_mode() {
    PS1='\w \$ '
}
