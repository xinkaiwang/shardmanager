#!/bin/bash
# exp04: a core test (AssembleSsAll) driven by testing/synctest via internal/synctime.
# Phase solo: only the new test, N runs. Phase pkg: whole core package, N runs.
# One process per run. Does not modify any source file.
set -u
N=${N:-100}
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/../../.." && pwd)"
cd "$REPO/services/shardmgr"
obs() { grep -o 'OBS [^:]*: {[^}]*}' | sed 's/OBS //' | tr '\n' '|'; }
{
  echo "# commit=$(git -C "$REPO" rev-parse --short HEAD) N=$N go=$(go version | awk '{print $3}') go.mod=$(grep '^go ' go.mod)/$(grep '^toolchain ' go.mod) ncpu=$(sysctl -n hw.ncpu 2>/dev/null || nproc)"
  echo "# git status: $(git -C "$REPO" status --short | tr '\n' ';')"
  for i in $(seq 1 $N); do
    out=$(go test -count=1 -v -run '^TestAssembleWorkerCrashDuringAddShard_SyncTest$' ./internal/core/ 2>&1)
    res=$(echo "$out" | grep -E '^(ok|FAIL)' | head -1 | awk '{print $1}')
    echo "phase=solo run=$i pkg=$res $(echo "$out" | obs)"
  done
  for i in $(seq 1 $N); do
    out=$(go test -count=1 -v ./internal/core/ 2>&1)
    res=$(echo "$out" | grep -E '^(ok|FAIL)' | head -1 | awk '{print $1}')
    new=$(echo "$out" | grep -E '^--- (PASS|FAIL): TestAssembleWorkerCrashDuringAddShard_SyncTest' | awk '{print $2}')
    failed=$(echo "$out" | grep -E '^--- FAIL' | awk '{print $3}' | tr '\n' ',')
    pan=$(echo "$out" | grep -E '^panic:|SyncTestProviderOutsideBubble|^fatal error' | head -1 | cut -c1-160)
    echo "phase=pkg run=$i pkg=$res newTest=$new failedTests=[$failed] panic=[$pan] $(echo "$out" | grep 'synctest_test.go' | obs)"
  done
} > "$HERE/result.log"
