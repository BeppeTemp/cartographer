# shellcheck shell=bash
# bounded.sh — sourced by scripts/land.sh and scripts/signoff.sh (never run).
#
# bounded <command...>: runs it in its own process group, killed whole past LAND_GH_TIMEOUT seconds
# (exit 124), so a child that keeps a $(...) pipe open goes with it. Every gh call of the lander and
# of the signoff goes through it: one that hung on a dead connection held a composition for an hour
# and a half.
bounded() { bounded_for "${LAND_GH_TIMEOUT:-120}" "$@"; }
# bounded_for <seconds> <command...>: the same, with its own limit.
bounded_for() {
  perl -e 'my $t = shift; my $p = fork; defined $p or exit 127;
    if (!$p) { setpgrp(0, 0); exec @ARGV or exit 127 }
    $SIG{ALRM} = sub { kill "KILL", -$p; exit 124 }; alarm $t; waitpid($p, 0);
    exit($? & 127 ? 128 + ($? & 127) : $? >> 8)' "$@"
}
