#!/usr/bin/env zsh
# nocx completion script — zsh tier. Runs outside the interactive PTY in a
# separate process; the user's line arrives as an argument and is never
# evaluated as zsh syntax.
#
# Arguments: $1=cwd  $2=line  $3=byte caret  $4=limit  $5=nonce
emulate -L zsh
setopt no_aliases
export LC_ALL=C

cwd="${1:-}"
line="${2:-}"
pos="${3:-0}"
limit="${4:-50}"
nonce="${5:-}"

if [[ -n "$cwd" && -d "$cwd" ]]; then
  cd "$cwd" 2>/dev/null || true
fi

tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/nocx-zsh.XXXXXX") || exit 1
outfile="$tmpdir/out"
initfile="$tmpdir/init.zsh"
zpty_name="nocx_${nonce}"

cleanup() {
  zpty -d "$zpty_name" 2>/dev/null || true
  rm -rf -- "$tmpdir" 2>/dev/null || true
}
trap 'cleanup; exit 129' HUP
trap 'cleanup; exit 130' INT
trap 'cleanup; exit 143' TERM
trap 'cleanup' EXIT

export NOCX_LINE="$line"
export NOCX_POS="$pos"
export NOCX_OUT="$outfile"
export NOCX_NONCE="$nonce"
export NOCX_LIMIT="$limit"

cat > "$initfile" <<'INIT'
setopt no_aliases
unsetopt beep
PS1=''
PROMPT=''
RPROMPT=''

autoload -Uz compinit
compinit -i -D -u >/dev/null 2>&1

# Capture what the completion functions hand to compadd. compadd itself is
# left to the real implementation for dump calls; normal calls are harvested
# through its -O query mode, then the hidden prefix/suffix are applied.
function compadd {
  emulate -L zsh
  local -a args copy tmp
  args=("$@")
  copy=("$@")
  local skip=0 pfx='' sfx='' i=1 a
  while (( i <= $#copy )); do
    a="${copy[$i]}"
    case "$a" in
      --) break ;;
      -D|-O) skip=1 ;;
      -p|-P)
        (( i++ ))
        pfx="${copy[$i]}"
        ;;
      -s|-S)
        (( i++ ))
        sfx="${copy[$i]}"
        ;;
      -p*) pfx="${a#-p}" ;;
      -s*) sfx="${a#-s}" ;;
    esac
    (( i++ ))
  done
  if (( skip )); then
    builtin compadd "$@"
    return $?
  fi
  tmp=()
  builtin compadd -O tmp "$@" 2>/dev/null
  local r=$?
  local x
  for x in "${tmp[@]}"; do
    [[ -z "$x" ]] && continue
    print -r -- "${pfx}${x}${sfx}" >> "$NOCX_OUT"
  done
  if (( ${#tmp} > 0 )); then
    return 0
  fi
  return $r
}

function nocx_dump {
  BUFFER="$NOCX_LINE"
  CURSOR="$NOCX_POS"
  zle _nocx_complete 2>/dev/null
  print -r -- "NOCX_DONE_${NOCX_NONCE}" > /dev/tty
}
zle -C _nocx_complete complete-word _main_complete
zle -N nocx_dump
bindkey '^X' nocx_dump
INIT

if ! zmodload zsh/zpty 2>/dev/null; then
  print -r -- "NONCE:${nonce}:START"
  print -r -- "NONCE:${nonce}:END"
  exit 0
fi

zbin=zsh
zpty "$zpty_name" "${(q)zbin} -f" || {
  print -r -- "NONCE:${nonce}:START"
  print -r -- "NONCE:${nonce}:END"
  exit 0
}
zpty -w "$zpty_name" "source ${(q)initfile}; print -r -- NOCX_READY_\${NOCX_NONCE}"
if ! zpty -r -m "$zpty_name" chunk "*NOCX_READY_${nonce}*"; then
  zpty -d "$zpty_name" 2>/dev/null || true
  print -r -- "NONCE:${nonce}:START"
  print -r -- "NONCE:${nonce}:END"
  exit 0
fi
zpty -w -n "$zpty_name" $'\x18'
zpty -r -m "$zpty_name" chunk "*NOCX_DONE_${nonce}*" || true
zpty -d "$zpty_name" 2>/dev/null || true

print -r -- "NONCE:${nonce}:START"
n=0
seen=""
if [[ -r "$outfile" ]]; then
  while IFS= read -r word; do
    [[ -z "$word" ]] && continue
    isdir=0
    if [[ "$word" == */ && "$word" != "/" ]]; then
      isdir=1
      word="${word%/}"
    fi
    if [[ "$seen" == *"|$word|"* ]]; then
      continue
    fi
    seen="$seen|$word|"
    abs=""
    ispath=0
    if [[ "$word" == /* ]]; then
      abs="$word"
      if [[ -e "$abs" || $isdir -eq 1 ]]; then ispath=1; fi
    elif [[ "$word" == ~* ]]; then
      abs="${word/#\~/$HOME}"
      if [[ -e "$abs" || $isdir -eq 1 ]]; then ispath=1; fi
    else
      abs="$PWD/$word"
      if [[ -e "$abs" || $isdir -eq 1 ]]; then ispath=1; fi
    fi
    if [[ $ispath -eq 1 ]]; then
      if [[ -d "$abs" ]]; then isdir=1; fi
      name="${word##*/}"
      printf 'path\t%s\t%s\t%d\n' "$name" "$abs" "$isdir"
    else
      pfx="${line[1,$pos]}"
      ptrim="${pfx#"${pfx%%[! $'\t']*}"}"
      if [[ "$ptrim" != *" "* && "$ptrim" != *$'\t'* ]]; then
        printf 'command\t%s\n' "$word"
      else
        printf 'function\t%s\n' "$word"
      fi
    fi
    n=$((n+1))
    if [[ $n -ge $limit ]]; then break; fi
  done < "$outfile"
fi
print -r -- "NONCE:${nonce}:END"
