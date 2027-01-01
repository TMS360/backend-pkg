#!/usr/bin/env bash
#
# install-hooks.sh (DEV-2022)
#
# Install this repo's committed git hooks into .git/hooks.
#
# Why a committed installer rather than a symlink handed round the team: the
# DEV-727 hook was distributed by symlinking a file in one operator's workspace,
# so it was installed on exactly that operator's machine and nowhere else — a
# sweep on 3 September found no pre-push hook in ANY repo checkout. .git/hooks is
# not versioned, so the only reproducible way to ship a hook is to commit the
# hook and commit the command that installs it.
#
# Usage:
#   bash scripts/install-hooks.sh          # install (idempotent)
#   bash scripts/install-hooks.sh --force  # overwrite a foreign existing hook
#   make hooks                             # same thing — but note that several of
#                                          # these Makefiles open with a hard
#                                          # `include .env`, so every target
#                                          # there needs a local .env first
#
# Exit 0 installed/already installed, 1 refused (a foreign hook is in the way),
# 2 the repo layout is not what it should be. It never reports success without
# verifying the installed hook is present and executable.

set -euo pipefail

FORCE=0
[ "${1:-}" = "--force" ] && FORCE=1

# Every hook this script installs carries this line, so a stale copy of ours can
# be told apart from a hook somebody else installed.
MARKER='managed-by: scripts/install-hooks.sh'

root="$(git rev-parse --show-toplevel 2>/dev/null || true)"
[ -n "$root" ] || { echo "not a git repository" >&2; exit 2; }
cd "$root"

# The hooks directory git will actually consult (shared by every worktree).
common="$(git rev-parse --git-common-dir)"
case "$common" in /*) ;; *) common="$root/$common" ;; esac
hooks_dir="$(git config core.hooksPath || true)"
[ -n "$hooks_dir" ] || hooks_dir="$common/hooks"
case "$hooks_dir" in /*) ;; *) hooks_dir="$root/$hooks_dir" ;; esac
mkdir -p "$hooks_dir"

installed=0
for src in scripts/hooks/*; do
  [ -f "$src" ] || continue
  name="$(basename "$src")"
  dst="$hooks_dir/$name"

  if [ -e "$dst" ] || [ -L "$dst" ]; then
    if cmp -s "$dst" "$src"; then
      echo "✅ $name: already installed"
      installed=$((installed + 1))
      continue
    fi
    # Ours but stale (the committed hook moved on) → replace. Anything without
    # the marker was put there by someone or something else → never clobber it
    # silently; a lost hook is a lost gate.
    if grep -q "$MARKER" "$dst" 2>/dev/null; then
      cp "$src" "$dst"
      chmod +x "$dst" 2>/dev/null || true
      echo "✅ $name: updated from $src"
      installed=$((installed + 1))
      continue
    fi
    if [ "$FORCE" -eq 0 ]; then
      echo "✗ $name: a different hook is already installed at $dst" >&2
      echo "  inspect it, then re-run with --force to replace it" >&2
      exit 1
    fi
    rm -f "$dst"
  fi

  # A copy, deliberately, not a symlink: a symlink at .git/hooks/<name> makes
  # every tool that writes a hook (husky and friends) rewrite the repo's
  # COMMITTED hook through the link, without anyone noticing. Re-run this script
  # after the committed hook changes — it says "updated" when it replaces one.
  cp "$src" "$dst"
  chmod +x "$dst" 2>/dev/null || true
  echo "✅ $name: installed (copy of $src)"
  installed=$((installed + 1))
done

if [ "$installed" -eq 0 ]; then
  echo "✗ nothing installed — scripts/hooks/ holds no hook files" >&2
  exit 2
fi

# Verify rather than assume: an installed hook that git cannot execute is not
# installed. (A symlink's own mode is irrelevant; test what it points at.)
rc=0
for src in scripts/hooks/*; do
  [ -f "$src" ] || continue
  dst="$hooks_dir/$(basename "$src")"
  if [ ! -x "$dst" ]; then
    echo "✗ $(basename "$src"): installed at $dst but not executable — git will skip it" >&2
    rc=1
  fi
done
[ "$rc" -eq 0 ] || exit 1

echo "hooks directory: $hooks_dir"
