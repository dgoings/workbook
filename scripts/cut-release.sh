#!/bin/sh
set -eu

# Cuts a Workbook release by tagging a commit on the default branch, or a
# patch to an older line by tagging its maint/vMAJOR.MINOR branch.
#
# Releases are periodic version bumps over trunk-based development: features
# merge to main continuously, and a release gathers whatever has landed since
# the last tag. A line branch exists only to patch a minor version main has
# moved past; see start-release-line.sh. This script only creates and pushes
# the tag. Pushing it starts .github/workflows/release.yml, which builds the
# archives, publishes them to GitHub Releases, and updates the Homebrew tap.

usage() {
	cat <<'USAGE'
usage: scripts/cut-release.sh <version> [options]

Tags the current default-branch commit as vMAJOR.MINOR.PATCH, or as
vMAJOR.MINOR.PATCH-rcN for a pre-release, and pushes the tag, which starts the
release workflow.

Options:
  --dry-run        report every check and stop before tagging or pushing
  --skip-tests     do not run the test suite before tagging
  --remote NAME    remote to publish to (default origin)
  --branch NAME    branch releases must be cut from (default main); a
                   maint/vMAJOR.MINOR line cuts stable patches to that line only
  -h, --help       show this message

The release workflow builds and publishes the archives and the Homebrew
formula, so nothing else has to be run by hand after this succeeds.

A pre-release publishes its archives flagged as a pre-release and leaves the
Homebrew tap alone.
USAGE
}

fail() {
	echo "workbook release: $1" >&2
	exit "${2:-1}"
}

version=
dry_run=no
skip_tests=no
remote=origin
branch=main

while [ "$#" -gt 0 ]; do
	case $1 in
		--dry-run)
			dry_run=yes
			;;
		--skip-tests)
			skip_tests=yes
			;;
		--remote)
			[ "$#" -ge 2 ] || fail "--remote requires a value" 2
			remote=$2
			shift
			;;
		--remote=*)
			remote=${1#--remote=}
			;;
		--branch)
			[ "$#" -ge 2 ] || fail "--branch requires a value" 2
			branch=$2
			shift
			;;
		--branch=*)
			branch=${1#--branch=}
			;;
		-h | --help)
			usage
			exit 0
			;;
		-*)
			usage >&2
			fail "unknown option: $1" 2
			;;
		*)
			[ -z "${version}" ] || fail "only one version may be given" 2
			version=$1
			;;
	esac
	shift
done

if [ -z "${version}" ]; then
	usage >&2
	fail "a release version is required" 2
fi

case $0 in
	*/*) script_directory=${0%/*} ;;
	*) script_directory=. ;;
esac
# shellcheck source=scripts/release-version.sh
. "${script_directory}/release-version.sh"
# Reject the version before anything reaches the remote, using the same rule
# the workflow and the formula renderer apply.
require_safe_release_version "${version}" "workbook release"
# A maint/vMAJOR.MINOR branch ships stable patches to that line only, and its
# previous release is the line's newest rather than the newest there is.
line=$(release_line_of_branch "${branch}") || exit 2
if [ -n "${line}" ]; then
	require_line_release_version "${version}" "${line}" "workbook release" || exit 1
fi

tag=v${version}
repository_root=$(CDPATH='' cd -- "${script_directory}/.." && pwd -P)
git_command() {
	git -C "${repository_root}" "$@"
}

if ! command -v git >/dev/null 2>&1; then
	fail "git is required but was not found in PATH"
fi
if [ "${skip_tests}" = no ] && ! command -v go >/dev/null 2>&1; then
	fail "go is required to test before releasing; pass --skip-tests to skip"
fi

# A release must describe a commit that reviewers can see, so refuse to tag
# uncommitted work or a branch other than the one being released.
current_branch=$(git_command symbolic-ref --quiet --short HEAD 2>/dev/null || echo "")
if [ "${current_branch}" != "${branch}" ]; then
	fail "releases are cut from ${branch}, but HEAD is ${current_branch:-detached}"
fi
if [ -n "$(git_command status --porcelain)" ]; then
	fail "the working tree has uncommitted changes"
fi

# Fetch only what the checks below read: the branch and the v* release tags.
# Other tags are left out on purpose. desktop-latest is moved by the desktop
# publisher on every desktop release, so fetching it would fail for any clone
# holding an older copy. --no-tags keeps a remote.<name>.tagOpt of --tags from
# fetching every tag anyway. Release tags are fetched without force: one whose
# remote and local copies differ is refused by name rather than silently
# repointed here.
if ! git_command fetch --quiet --no-tags "${remote}" \
	"+refs/heads/${branch}:refs/remotes/${remote}/${branch}" \
	'refs/tags/v*:refs/tags/v*'; then
	# Fetch reports nothing under --quiet, so find the rejected tags by
	# comparing each remote release tag with this clone's copy. Either copy
	# may be the one that moved, so the message blames neither side.
	moved_tags=
	if remote_tags=$(git_command ls-remote --refs --tags "${remote}" 'refs/tags/v*' 2>/dev/null); then
		while read -r remote_object remote_ref; do
			[ -n "${remote_ref}" ] || continue
			local_object=$(git_command rev-parse --verify --quiet "${remote_ref}" || echo "")
			if [ -n "${local_object}" ] && [ "${local_object}" != "${remote_object}" ]; then
				moved_tags="${moved_tags:+${moved_tags} }${remote_ref#refs/tags/}"
			fi
		done <<EOF
${remote_tags}
EOF
	fi
	if [ -n "${moved_tags}" ]; then
		fail "refused to fetch release tags that differ between ${remote} and this clone: ${moved_tags}; a published release tag never moves, so find out why before releasing"
	fi
	fail "could not fetch ${branch} and release tags from ${remote}"
fi

# Tags are immutable once the workflow has published against them, so a name
# already in use has to be resolved by choosing a new version.
if git_command rev-parse --verify --quiet "refs/tags/${tag}" >/dev/null; then
	fail "tag ${tag} already exists locally"
fi
if git_command ls-remote --exit-code --tags "${remote}" "refs/tags/${tag}" >/dev/null 2>&1; then
	fail "tag ${tag} already exists on ${remote}"
fi

# Once a line has its own branch, main has moved past it and the line cuts its
# patches: two histories under one minor would let the line's next patch become
# the newest release without what main's had shipped.
if [ -z "${line}" ]; then
	version_line=$(release_version_line "${version}")
	line_status=0
	git_command ls-remote --exit-code --heads "${remote}" "refs/heads/maint/v${version_line}" >/dev/null 2>&1 || line_status=$?
	case ${line_status} in
		0) fail "main has moved past ${version_line}, which maint/v${version_line} now patches; cut a minor or major release from main, or cut ${tag} with --branch maint/v${version_line}" ;;
		2) ;;
		*) fail "could not ask ${remote} whether maint/v${version_line} exists" ;;
	esac
fi

local_head=$(git_command rev-parse HEAD)
remote_head=$(git_command rev-parse "refs/remotes/${remote}/${branch}")
if [ "${local_head}" != "${remote_head}" ]; then
	fail "${branch} is not in sync with ${remote}/${branch}; pull or push first"
fi

# Version numbers only ever move forward, so catch a bump that would order
# below a release that already shipped. Resolving through the shared script
# rather than repeating the comparison here keeps this path and the two cut
# workflows from disagreeing about which version follows which. It reports its
# own refusal, so there is nothing to add to it.
# A stable version follows the newest stable release and never sees a
# pre-release tag; a pre-release has to clear every tag there is. On a line,
# the newest stable release is the line's.
if [ -n "${line}" ]; then
	previous_tag=$(newest_release_tag stable "${repository_root}" v "${line}")
	if [ -z "${previous_tag}" ]; then
		fail "${branch} has no v${line}.* release to patch; a line starts from a stable release of it"
	fi
elif is_prerelease_version "${version}"; then
	previous_tag=$(newest_release_tag any "${repository_root}")
else
	previous_tag=$(newest_release_tag stable "${repository_root}")
fi
if ! "${script_directory}/resolve-release-version.sh" \
	--version "${version}" --previous "${previous_tag}" >/dev/null; then
	exit 1
fi

echo "Releasing ${tag} from ${branch} at ${local_head}"
if [ -n "${previous_tag}" ]; then
	echo "  previous release  ${previous_tag}"
	echo "  changes since     $(git_command rev-list --count "${previous_tag}..HEAD") commits"
else
	echo "  previous release  none"
fi
# The tap is the one thing a pre-release deliberately does not touch, so say it
# before tagging rather than leaving the releaser to notice it afterwards.
if is_prerelease_version "${version}"; then
	echo "  pre-release       the Homebrew tap is left alone"
fi

if [ "${skip_tests}" = no ]; then
	echo "Running tests..."
	if [ "${dry_run}" = yes ]; then
		echo "  dry run: would run go test ./... -timeout 75m"
	else
		# The per-package limit CI and the release workflow use. Go's own ten
		# minutes is less than internal/cli takes beside the rest of the tree
		# on a machine with few cores.
		(cd -- "${repository_root}" && go test ./... -timeout 75m)
	fi
fi

if [ "${dry_run}" = yes ]; then
	echo
	echo "Dry run: every check passed. Without --dry-run this would run:"
	echo "  git tag --annotate ${tag} --message 'Workbook ${tag}' ${local_head}"
	echo "  git push ${remote} refs/tags/${tag}"
	exit 0
fi

git_command tag --annotate "${tag}" --message "Workbook ${tag}" "${local_head}"
# Push only the tag. Anything else in the working repository stays local, so a
# failed push leaves nothing published to unwind.
if ! git_command push "${remote}" "refs/tags/${tag}"; then
	git_command tag --delete "${tag}" >/dev/null
	fail "could not push ${tag} to ${remote}; the local tag was removed"
fi

echo
echo "Pushed ${tag}. The release workflow now builds and publishes:"
echo "  - the four platform archives and checksums.txt on the GitHub release"
if is_prerelease_version "${version}"; then
	echo "  - nothing in the Homebrew tap: this is a pre-release"
elif [ -n "${line}" ]; then
	# Only the newest release moves Latest, the tap and the desktop app, and
	# the workflow decides that from every tag, not from the branch.
	echo "  - the Homebrew formula in the tap, if ${tag} is the newest release;"
	echo "    a patch older than the newest release is published quietly"
else
	echo "  - the Homebrew formula in the tap"
fi
# Derive the Actions URL from the remote rather than hardcoding the owner, so
# a fork's operator is pointed at their own workflow runs.
remote_url=$(git_command remote get-url "${remote}" 2>/dev/null || echo "")
case ${remote_url} in
	git@github.com:*)
		repository_path=${remote_url#git@github.com:}
		;;
	https://github.com/*)
		repository_path=${remote_url#https://github.com/}
		;;
	*)
		repository_path=
		;;
esac
repository_path=${repository_path%.git}
if [ -n "${repository_path}" ]; then
	echo "Watch it at https://github.com/${repository_path}/actions"
fi
