#!/bin/sh
set -eu

# Prints the packages one part of the macOS test suite covers, one import path
# to a line, for `go test` to be handed.
#
# The macos-15 runner starts a process about five times slower than
# ubuntu-24.04 and has three cores, all of them busy for the whole suite, so the
# time a run takes there is the work divided by three. CI therefore runs the
# suite on macOS as three matrix entries at once, each with a runner to itself,
# and this decides which packages each one tests. See "Continuous integration"
# in CONTRIBUTING.md for when those entries run.
#
# The parts are sized by what each package cost on macos-15 when this was
# written (2026-12-08, the share of the suite's package time on main and on
# maint/v0.7):
#
#   cli      internal/cli                                         37% and 29%
#   storage  internal/gitstore, internal/projection,
#            internal/perf, scripts                               33% and 27%
#   other    everything else, internal/webui and
#            internal/release the largest                         30% and 44%
#
# "other" is whatever the first two do not name, not a list of its own, so a
# package added later is tested without anyone editing this file.
# scripts/ci_workflow_test.go holds the split to covering every package once.

usage() {
	cat <<'USAGE'
usage: scripts/ci-shard-packages.sh <cli|storage|other>

Prints the import paths of the packages that part of the macOS test suite
covers, one to a line.
USAGE
}

fail() {
	echo "workbook ci: $1" >&2
	exit 2
}

if [ "$#" -ne 1 ]; then
	usage >&2
	fail "exactly one part is required"
fi
shard=$1
case ${shard} in
	cli | storage | other) ;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		usage >&2
		fail "unknown part: ${shard}"
		;;
esac

# The packages are the module's, wherever this is run from.
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "${root}"

# Both are read before anything is printed, so a failing `go list` stops here
# and is not mistaken for a part with no packages.
module=$(go list -m)
packages=$(go list ./...)

# part_of names the part a package belongs to, from its path inside the module:
# "" for the module's root package, "/internal/cli" and so on below it.
part_of() {
	case $1 in
		/internal/cli | /internal/cli/*)
			echo cli
			;;
		/internal/gitstore | /internal/gitstore/* | \
			/internal/projection | /internal/projection/* | \
			/internal/perf | /internal/perf/* | \
			/scripts | /scripts/*)
			echo storage
			;;
		*)
			echo other
			;;
	esac
}

selected=
for package in ${packages}; do
	if [ "$(part_of "${package#"${module}"}")" = "${shard}" ]; then
		selected="${selected}${package}
"
	fi
done

if [ -z "${selected}" ]; then
	fail "part ${shard} holds no package"
fi
printf '%s' "${selected}"
