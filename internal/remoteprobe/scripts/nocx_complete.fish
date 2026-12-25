#!/usr/bin/env fish
# nocx completion script — fish tier. Runs outside the interactive PTY in a
# separate process; the user's line arrives as an argument and is never
# evaluated as fish syntax.
#
# Arguments: $argv[1]=cwd  $argv[2]=line  $argv[3]=byte caret  $argv[4]=limit  $argv[5]=nonce

set -l cwd $argv[1]
set -l line $argv[2]
set -l pos $argv[3]
set -l limit $argv[4]
set -l nonce $argv[5]

set -gx LC_ALL C

function nocx_abort --on-signal HUP --on-signal INT --on-signal TERM
    kill -TERM 0 2>/dev/null
end

if test -n "$cwd"; and test -d "$cwd"
    cd "$cwd"
end

# Pin the completion path to the system directories so a user's fish config
# cannot run during a completion probe.
set -l comp_dirs
for d in /usr/share/fish/completions /usr/local/share/fish/completions /opt/homebrew/share/fish/completions /usr/share/fish/vendor_completions.d
    if test -d "$d"
        set -a comp_dirs "$d"
    end
end
if test (count $comp_dirs) -gt 0
    set -g fish_complete_path $comp_dirs
end

set -l pfx ''
if test "$pos" -gt 0
    set pfx (printf '%s' $line | dd bs=1 count=$pos 2>/dev/null | string collect)
end

printf 'NONCE:%s:START\n' "$nonce"

set -l n 0
set -l seen
for raw in (complete -C -- $pfx 2>/dev/null)
    if test $n -ge $limit
        break
    end
    set -l parts (string split -m 1 \t -- $raw)
    set -l word $parts[1]
    if test -z "$word"
        continue
    end
    set -l isdir 0
    if string match -q '*/' -- $word; and test "$word" != '/'
        set isdir 1
        set word (string replace -r '/$' '' -- $word)
    end
    if contains -- $word $seen
        continue
    end
    set -a seen $word
    set -l abs ''
    if string match -q '/*' -- $word
        set abs $word
    else if string match -q '~*' -- $word
        set abs (string replace -r '^~' "$HOME" -- $word)
    else
        set abs "$PWD/$word"
    end
    set -l ispath 0
    if test -e "$abs"; or test $isdir -eq 1
        set ispath 1
    end
    if test $ispath -eq 1
        if test -d "$abs"
            set isdir 1
        end
        set -l segs (string split / -- $word)
        set -l name $segs[-1]
        printf 'path\t%s\t%s\t%d\n' "$name" "$abs" "$isdir"
    else
        set -l trimmed (string trim -l -- $pfx)
        if string match -qr '[[:space:]]' -- "$trimmed"
            printf 'function\t%s\n' "$word"
        else
            printf 'command\t%s\n' "$word"
        end
    end
    set n (math $n + 1)
end

printf 'NONCE:%s:END\n' "$nonce"
