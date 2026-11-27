#!/bin/bash
# exp02: same probe as exp01, after ThreadPool tasks are counted as in-flight work (thread_pool.go).
# 300 sequential runs, one process each. Does not modify production code; the probe file is
# copied into the solver package for the duration of the run and removed afterwards.
set -u
N=300
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/../../.." && pwd)"
PKG="$REPO/services/shardmgr/internal/solver"
PROBE="$PKG/solver_group_aprobe_test.go"
cp "$HERE/probe_test.go" "$PROBE"
trap 'rm -f "$PROBE"' EXIT
cd "$REPO/services/shardmgr"
{
  echo "# commit=$(git -C "$REPO" rev-parse --short HEAD) (working tree has uncommitted changes) N=$N go=$(go version | awk '{print $3}') ncpu=$(sysctl -n hw.ncpu 2>/dev/null || nproc)"
  for i in $(seq 1 $N); do
    go test -count=1 -v -run '^(TestSoftSolver_FindProposal|TestProbe_SolverGroupBasic)$' ./internal/solver/ 2>&1 | grep -o 'PROBE .*' | sed "s/^/run=$i /"
  done
} > "$HERE/result.log"
