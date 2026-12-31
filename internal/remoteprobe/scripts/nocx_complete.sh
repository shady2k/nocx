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

# A completion tier never inherits the user's environment: clean_env launches
# it with `env -i` and an explicit allowlist, so startup hooks (BASH_ENV, ENV,
# ZDOTDIR, FPATH), shell-control variables (IFS, CDPATH, GLOBIGNORE) and
# exported bash functions (BASH_FUNC_*) cannot turn the fixed probe into the
# user's shell even on an SSH account with arbitrary exported variables.
clean_env() {
  _bin="$1"
  shift
  exec env -i \
    "PATH=${PATH:-/usr/local/bin:/usr/bin:/bin}" \
    "HOME=${HOME:-/tmp}" \
    "USER=${USER:-}" \
    "LOGNAME=${LOGNAME:-}" \
    "SHELL=${SHELL:-/bin/sh}" \
    "TMPDIR=${TMPDIR:-/tmp}" \
    "TERM=${TERM:-dumb}" \
    "LANG=${LANG:-}" \
    "LC_ALL=${LC_ALL:-}" \
    "LC_CTYPE=${LC_CTYPE:-}" \
    "$_bin" "$@"
}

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
    clean_env "$zbin" -f -c "$zsh_script" nocx "$cwd" "$line" "$pos" "$limit" "$nonce"
  fi
fi

if [ "$shell" = fish ]; then
  fbin=$(command -v fish 2>/dev/null || true)
  if [ -n "$fbin" ]; then
    fish_script=$(cat_fish)
    clean_env "$fbin" --no-config -c "$fish_script" "$cwd" "$line" "$pos" "$limit" "$nonce"
  fi
fi

bbin=$(command -v bash 2>/dev/null || true)
if [ -n "$bbin" ]; then
  bash_script=$(cat_bash)
  clean_env "$bbin" --noprofile --norc -c "$bash_script" nocx "$cwd" "$line" "$pos" "$limit" "$nonce"
fi

print_empty
