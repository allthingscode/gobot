#!/bin/sh
# C-416 phase 1: run with Git Bash. All commands exercised in the fixture
# are stubs; the real hook and merge-gate scripts are never modified.
set -eu

repo=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/repo" "$tmp/bin" "$tmp/scratch"
cd "$tmp/repo"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
git init -q
git config core.autocrlf false

cat > "$tmp/bin/go" <<'EOF'
#!/bin/sh
if [ "${1:-}" = env ] && [ "${2:-}" = GOOS ]; then echo windows; fi
exit 0
EOF
cat > "$tmp/bin/golangci-lint" <<'EOF'
#!/bin/sh
if [ "${1:-}" = version ]; then echo v2.11.4; exit 0; fi
if [ "${1:-}" = run ] && [ "${GOOS:-}" = linux ]; then
    echo linux >> "$LINT_LOG"
    echo 'simulated Linux-only lint error'
    exit 1
fi
exit 0
EOF
chmod +x "$tmp/bin/go" "$tmp/bin/golangci-lint"
export PATH="$tmp/bin:$PATH" LINT_LOG="$tmp/lint.log"
export CRUCIBLE_SCRATCH_DIR="$tmp/scratch" GOFLAGS=-mod=readonly
export GOCACHE="$tmp/scratch/go-build"
failures=0

printf '//go:build !windows\n\npackage fixture\n\nfunc broken( ){ }\n' > fixture.go
git add fixture.go
: > "$LINT_LOG"
status=0
sh "$repo/scripts/hooks/pre-commit" > "$tmp/hook.log" 2>&1 || status=$?
if [ "$status" -ne 0 ] && [ -s "$LINT_LOG" ]; then
    echo 'PASS 1: Linux lint ran and rejected the simulated error'
else
    echo "FAIL 1: hook exit=$status; Linux lint calls=$(wc -l < "$LINT_LOG" | tr -d ' ') (expected rejection)"
    failures=$((failures + 1))
fi

git rm --cached -q fixture.go
cp fixture.go fixture_linux.go
git add fixture_linux.go
: > "$LINT_LOG"
status=0
sh "$repo/scripts/hooks/pre-commit" > "$tmp/hook.log" 2>&1 || status=$?
if [ "$status" -eq 0 ] || [ ! -s "$LINT_LOG" ]; then
    echo 'ERROR: Linux lint stub control did not reject fixture_linux.go'
    cat "$tmp/hook.log"
    exit 2
fi
echo 'CONTROL: matching _linux.go triggers the simulated Linux lint error'
git rm --cached -q fixture_linux.go
printf 'bad: \303\242\342\202\254\342\200\235\n' > encoding.txt
git add encoding.txt
status=0
sh "$repo/scripts/hooks/pre-commit" > "$tmp/hook.log" 2>&1 || status=$?
if [ "$status" -ne 0 ]; then
    echo 'PASS 2: hook rejected staged mojibake'
else
    echo 'FAIL 2: hook accepted staged double-encoded em-dash bytes'
    failures=$((failures + 1))
fi

if [ -f "$repo/scripts/premerge.ps1" ]; then
    echo 'PASS 3: scripts/premerge.ps1 exists (contents not validated)'
else
    echo 'FAIL 3: scripts/premerge.ps1 is missing'
    failures=$((failures + 1))
fi

# Structural check only: the actual Linux temp leg needs a separate behavioral
# test once its interface exists. Do not run WSL, tests, or gobot here.
if [ -f "$repo/scripts/premerge.ps1" ] &&
    grep -qi 'wsl' "$repo/scripts/premerge.ps1" &&
    grep -qiE 'check_test_temp|gobot-tests-' "$repo/scripts/premerge.ps1"; then
    echo 'PASS 4: merge gate references WSL and a temp leak check (behavior not validated)'
else
    echo 'FAIL 4: no local merge gate references a WSL temp leak check'
    failures=$((failures + 1))
fi
echo "Failures: $failures"
[ "$failures" -eq 0 ]
