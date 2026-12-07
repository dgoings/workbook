#!/bin/sh
# Run the whole test suite at the package and test caps measured to leave a
# laptop usable, and keep the `go test -json` stream so a slow run leaves
# numbers behind. Arguments after the script name are passed to `go test`
# before the package pattern, e.g.:
#
#   scripts/full-suite.sh                  # whole tree at the measured caps
#   scripts/full-suite.sh -short           # the short suite, under the same lock
#   scripts/full-suite.sh -run TestSync    # extra go test flags
#   WORKBOOK_TEST_P=18 WORKBOOK_TEST_PARALLEL=18 scripts/full-suite.sh
#
# Only one run per machine at a time: a second run started while one holds the
# lock exits at once, naming the holder, rather than doubling the load. A lock
# left by a process that is gone is taken over.
#
# The JSON stream goes to test-reports/<UTC time>-<commit>.json (override the
# directory with WORKBOOK_TEST_REPORT_DIR); the readable output and the skip
# report come from scripts/skipreport, as in CI. The exit status is go test's,
# or skipreport's when go test passed but a capability was missing.
set -eu

if ! command -v go >/dev/null 2>&1; then
	echo "workbook full-suite: go is required but was not found in PATH" >&2
	exit 1
fi

# Measured on an 18-core M5 Pro with 64 GB; see "Running the full suite
# locally" in CONTRIBUTING.md before changing them.
packages=${WORKBOOK_TEST_P:-2}
tests=${WORKBOOK_TEST_PARALLEL:-4}

case $0 in
	*/*) script_directory=${0%/*} ;;
	*) script_directory=. ;;
esac
repository_root=$(CDPATH='' cd -- "${script_directory}/.." && pwd)

lock=${WORKBOOK_FULL_SUITE_LOCK:-${TMPDIR:-/tmp}/workbook-full-suite.lock}
if ! mkdir -- "${lock}" 2>/dev/null; then
	holder=$(cat -- "${lock}/pid" 2>/dev/null || true)
	if [ -n "${holder}" ] && kill -0 "${holder}" 2>/dev/null; then
		echo "workbook full-suite: another run (pid ${holder}) holds ${lock}; run one at a time" >&2
		exit 1
	fi
	echo "workbook full-suite: taking over ${lock} from a run that is gone" >&2
	rm -rf -- "${lock}"
	mkdir -- "${lock}"
fi
echo $$ >"${lock}/pid"
status_file=${lock}/status
trap 'rm -rf -- "${lock}"' EXIT
trap 'exit 130' INT TERM

short_commit=$(git -C "${repository_root}" rev-parse --short HEAD 2>/dev/null || echo unknown)
report_directory=${WORKBOOK_TEST_REPORT_DIR:-${repository_root}/test-reports}
mkdir -p -- "${report_directory}"
report=${report_directory}/$(date -u +%Y%m%dT%H%M%SZ)-${short_commit}.json

cd -- "${repository_root}"
echo "workbook full-suite: go test -p ${packages} -parallel ${tests}${*:+ $*} ./... -> ${report}" >&2
started=$(date +%s)

# POSIX sh has no pipefail, so go test's status travels through a file.
echo 1 >"${status_file}"
{
	set +e
	go test -p "${packages}" -parallel "${tests}" -count=1 -timeout 45m -json "$@" ./...
	echo $? >"${status_file}"
} | tee -- "${report}" | go run ./scripts/skipreport && skipreport_status=0 || skipreport_status=$?
test_status=$(cat -- "${status_file}")

echo "workbook full-suite: $(($(date +%s) - started))s, go test exit ${test_status}; JSON in ${report}" >&2
if [ "${test_status}" -ne 0 ]; then
	exit "${test_status}"
fi
exit "${skipreport_status}"
