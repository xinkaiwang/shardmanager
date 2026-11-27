#!/bin/bash
# exp03: TestSolverGroup_Basic scenario under testing/synctest, Go 1.25.0 toolchain, go.mod unchanged.
# 300 sequential runs, one process each. The probe file is copied into the solver package for the
# duration of the run and removed afterwards. No production code is modified by this script.
set -u
N=${N:-300}
export GOTOOLCHAIN=go1.25.0
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/../../.." && pwd)"
PKG="$REPO/services/shardmgr/internal/solver"
PROBE="$PKG/solver_group_synctest_probe_test.go"
cp "$HERE/synctest_probe_test.go" "$PROBE"
trap 'rm -f "$PROBE"' EXIT
cd "$REPO/services/shardmgr"
{
  echo "# commit=$(git -C "$REPO" rev-parse --short HEAD) N=$N go=$(go version | awk '{print $3}') go.mod=$(grep '^go ' go.mod) ncpu=$(sysctl -n hw.ncpu 2>/dev/null || nproc)"
  echo "# git status: $(git -C "$REPO" status --short | tr '\n' ';')"
  for i in $(seq 1 $N); do
    out=$(go test -count=1 -v -run '^(TestSoftSolver_FindProposal|TestSynctestProbe_SolverGroupBasic)$' ./internal/solver/ 2>&1)
    line=$(echo "$out" | grep -o 'PROBE .*')
    if [ -n "$line" ] && echo "$out" | grep -q '^ok'; then
      echo "run=$i $line"
    else
      echo "run=$i FAILED"
      echo "$out" | grep -v '^{' | grep -v '^20[0-9][0-9]/' | head -40 | sed 's/^/    /'
    fi
  done
} > "$HERE/result.log"
