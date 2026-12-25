#!/bin/sh
# nocx completion dispatcher — one fixed script for bash, zsh and fish.
# It is delivered on stdin to `sh -s -- <args>`, so the far side's login shell
# never has to understand a heredoc (fish rejects those when invoked as
# `fish -c`). The user's cwd and line arrive as quoted arguments, never syntax.
#
# Arguments: $1=cwd  $2=line  $3=byte caret  $4=limit  $5=nonce  $6=shell hint

nonce="${5:-}"
cwd="${1:-}"
line="${2:-}"
pos="${3:-0}"
limit="${4:-50}"
hint="${6:-}"

# Inner shells must not read user startup hooks through the environment
# (bash reads BASH_ENV even with --norc; POSIX sh reads ENV). Empty values
# are ignored by both.
BASH_ENV=
ENV=
export BASH_ENV ENV

print_empty() {
  printf 'NONCE:%s:START\n' "$nonce"
  printf 'NONCE:%s:END\n' "$nonce"
}

detect_shell() {
  case "$hint" in
    bash|zsh|fish) printf '%s' "$hint"; return ;;
  esac
  pname=$(ps -o comm= -p "$PPID" 2>/dev/null | tr -d ' \t\r\n' || true)
  pname="${pname##*/}"
  pname="${pname#-}"
  case "$pname" in
    bash|zsh|fish) printf '%s' "$pname"; return ;;
  esac
  sname="${SHELL:-}"
  sname="${sname##*/}"
  sname="${sname#-}"
  case "$sname" in
    bash|zsh|fish) printf '%s' "$sname"; return ;;
  esac
  printf '%s' bash
}

shell=$(detect_shell)

cat_bash() {
  cat <<'NOCX_BASH_EOF'
@@NOCX_BASH_SCRIPT@@
NOCX_BASH_EOF
}

cat_zsh() {
  cat <<'NOCX_ZSH_EOF'
@@NOCX_ZSH_SCRIPT@@
NOCX_ZSH_EOF
}

cat_fish() {
  cat <<'NOCX_FISH_EOF'
@@NOCX_FISH_SCRIPT@@
NOCX_FISH_EOF
}

if [ "$shell" = zsh ]; then
  zbin=$(command -v zsh 2>/dev/null || true)
  if [ -n "$zbin" ]; then
    zsh_script=$(cat_zsh)
    exec "$zbin" -f -c "$zsh_script" nocx "$cwd" "$line" "$pos" "$limit" "$nonce"
  fi
fi

if [ "$shell" = fish ]; then
  fbin=$(command -v fish 2>/dev/null || true)
  if [ -n "$fbin" ]; then
    fish_script=$(cat_fish)
    exec "$fbin" --no-config -c "$fish_script" "$cwd" "$line" "$pos" "$limit" "$nonce"
  fi
fi

bbin=$(command -v bash 2>/dev/null || true)
if [ -n "$bbin" ]; then
  bash_script=$(cat_bash)
  exec "$bbin" --noprofile --norc -c "$bash_script" nocx "$cwd" "$line" "$pos" "$limit" "$nonce"
fi

print_empty
