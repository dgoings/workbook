#!/bin/sh
set -eu

# Publishes the desktop app's release for a desktop-vX.Y.Z tag, then, when it
# is the newest stable desktop tag, points the rolling desktop-latest tag and
# release at it.
#
# Two releases carry one build because they answer two questions. The versioned
# release is the record of what shipped and is written once: someone who has
# downloaded desktop-v0.6.0 must always get the same bytes back. The rolling one
# is the address the download links and the app's updater are pinned to, so it
# is rewritten on every stable release that is the newest, and has to be
# refreshed even on a rerun that creates nothing. An older tag never touches
# it, so it never moves backward.
#
# A pre-release never touches it either. Everyone who downloads from the site
# or runs an installed copy reads that address, and a candidate is for the
# people who went looking for one: it is published as its own versioned
# release, flagged as a pre-release, and the rolling release stays on the
# newest stable build.
#
# The rolling release is touched only after the versioned one is published, and
# never before: desktop-latest naming a release that failed to publish sends
# every download to a page that does not exist.

usage() {
	cat <<'USAGE'
usage: scripts/publish-desktop-release.sh <tag> <dist-dir> <repository> [--bundles CLI_TAG]

Publishes the desktop release for <tag> from the artifacts in <dist-dir>, then
refreshes the rolling desktop-latest tag and release to match it when <tag> is
the newest stable desktop tag. An older tag is published with --latest=false and
leaves desktop-latest alone, and so does a pre-release such as
desktop-v1.0.0-rc1. Git commands run against the current directory's
repository, which the workflow has checked out at <tag>.

Options:
  --bundles CLI_TAG  the Workbook CLI release this build bundles, named in the notes
  -h, --help         show this message
USAGE
}

fail() {
	echo "workbench release: $1" >&2
	exit "${2:-1}"
}

tag=
distribution_directory=
repository=
cli_tag=
positional=0

while [ "$#" -gt 0 ]; do
	case $1 in
		--bundles)
			[ "$#" -ge 2 ] || fail "--bundles requires a value" 2
			cli_tag=$2
			shift
			;;
		--bundles=*)
			cli_tag=${1#--bundles=}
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
			positional=$((positional + 1))
			case ${positional} in
				1) tag=$1 ;;
				2) distribution_directory=$1 ;;
				3) repository=$1 ;;
				*)
					usage >&2
					fail "unexpected argument: $1" 2
					;;
			esac
			;;
	esac
	shift
done

if [ "${positional}" -ne 3 ]; then
	usage >&2
	fail "a tag, a distribution directory and a repository are required" 2
fi

case $0 in
	*/*) script_directory=${0%/*} ;;
	*) script_directory=. ;;
esac
# shellcheck source=scripts/release-version.sh
. "${script_directory}/release-version.sh"

# The tag validator owns the grammar, so this script never has its own idea of
# what a desktop version looks like; it exits 2 on anything malformed.
version=$("${script_directory}/validate-desktop-release-tag.sh" "${tag}")
prerelease=no
if is_prerelease_version "${version}"; then
	prerelease=yes
fi

# Only the newest desktop tag moves desktop-latest. An older one, a dispatched
# rerun of a superseded release or a patch to an older line, publishes its
# versioned release and leaves the rolling one serving the newest build. This
# is settled before anything reaches GitHub, so a question that cannot be
# answered stops the run with nothing to undo.
newest_status=0
newer_tag=$("${script_directory}/release-is-newest.sh" "${tag}") || newest_status=$?
case ${newest_status} in
	0 | 1) ;;
	*) exit "${newest_status}" ;;
esac

distribution_directory=$(CDPATH='' cd -- "${distribution_directory}" && pwd -P)

# Everything the build left directly in dist/ is a release asset, with one
# exception: electron-builder writes builder-debug.yml there as a log of its own
# run. Excluding it by name rather than by a pattern keeps the update manifests,
# latest-mac.yml and its siblings, which the app's updater reads and which would
# be lost to any rule broad enough to catch the debug log.
excluded_name=builder-debug.yml

asset_names=
for asset_path in "${distribution_directory}"/*; do
	[ -f "${asset_path}" ] || continue
	asset_name=${asset_path##*/}
	if [ "${asset_name}" = "${excluded_name}" ]; then
		continue
	fi
	# The asset list is a space-separated word list, as in publish-release.sh,
	# so a name with whitespace in it would split into assets that do not
	# exist and take the release down with it.
	case "${asset_name}" in
		*[[:space:]]*) fail "release asset ${asset_name} has whitespace in its name" ;;
	esac
	asset_names="${asset_names:+${asset_names} }${asset_name}"
done

# A build missing a platform is broken, not partial, and the check runs before
# anything reaches GitHub: finding out half-way through leaves a draft release
# for a build that can never ship, and the rerun then refuses to publish over
# it.
#
# Every name is required exactly as electron-builder writes it, one installer
# per platform and architecture. A by-kind glob would pass a build that made
# one architecture and skipped the other, which is a whole set of users with
# nothing to download; and it would pass a renamed installer, which the update
# manifests then point at by a name that is not there. The three manifests are
# required for the same reason: they are what an installed copy reads, and a
# release without them is one nobody can update from. Their Linux arm64 sibling
# and the blockmaps are uploaded when present but not required, because neither
# is what a download or an update check asks for first.
for required_name in \
	Workbench-arm64.dmg \
	Workbench-x64.dmg \
	Workbench-x86_64.AppImage \
	Workbench-arm64.AppImage \
	Workbench-amd64.deb \
	Workbench-arm64.deb \
	Workbench-Setup-x64.exe \
	Workbench-Setup-arm64.exe \
	latest-mac.yml \
	latest-linux.yml \
	latest.yml; do
	if [ ! -f "${distribution_directory}/${required_name}" ]; then
		fail "missing release asset ${required_name}"
	fi
done

temporary_directory=$(mktemp -d "${TMPDIR:-/tmp}/workbench-publish.XXXXXX")
created_release=0
rolling_tag_moved=0
completed=0

rollback() {
	if [ "${created_release}" -eq 1 ]; then
		# Only a draft this run created may be deleted, and only after a fresh
		# look confirms it is still one. A publish that failed ambiguously may
		# have landed, and deleting a public release to tidy up after an error
		# is worse than leaving the error behind.
		rollback_release_is_draft=
		if rollback_release_is_draft=$(gh release view "${tag}" --repo "${repository}" --json isDraft --jq .isDraft 2>/dev/null); then
			if [ "${rollback_release_is_draft}" = true ]; then
				echo "workbench release: deleting confirmed draft ${tag}" >&2
				if gh release delete "${tag}" --repo "${repository}" --yes; then
					:
				else
					echo "workbench release: automatic draft deletion failed" >&2
				fi
			else
				# The release this run created is published, so the failure came
				# after that: almost always the rolling refresh. Reporting it as
				# a draft that could not be confirmed says the opposite of what
				# happened, and sends whoever reads it hunting for a draft that
				# is not there. Say what shipped and what is left to repair.
				echo "workbench release: ${tag} is published and stays that way" >&2
				if [ "${rolling_tag_moved}" -eq 1 ]; then
					echo "workbench release: the desktop-latest tag already points at ${tag}, but its release was not refreshed" >&2
				fi
				echo "workbench release: rerun this publication for ${tag}; it leaves the versioned release alone and repairs the rolling one" >&2
			fi
		else
			echo "workbench release: preserving ${tag}; rollback could not confirm it is still a draft" >&2
		fi
	fi
}

finish() {
	status=$?
	trap - EXIT HUP INT TERM
	if [ "${completed}" -ne 1 ]; then
		rollback
	fi
	rm -rf -- "${temporary_directory}"
	exit "${status}"
}
trap finish EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

release_is_draft=
if release_is_draft=$(gh release view "${tag}" --repo "${repository}" --json isDraft --jq .isDraft 2>/dev/null); then
	# The versioned release is written once. A rerun is allowed only when it is
	# the same build, so the existing release has to hold exactly these file
	# names with exactly these bytes: a different set of names means the build
	# changed shape, and different bytes mean someone would get something other
	# than what they already downloaded.
	existing_directory="${temporary_directory}/existing"
	mkdir -p -- "${existing_directory}"
	gh release download "${tag}" --repo "${repository}" --dir "${existing_directory}"

	for existing_asset in "${existing_directory}"/*; do
		# A release with no assets at all leaves the pattern unmatched; the
		# missing-asset check below reports that case in its own words.
		[ -e "${existing_asset}" ] || continue
		if [ ! -f "${existing_asset}" ]; then
			fail "existing release has an unexpected non-file asset"
		fi
		existing_name=${existing_asset##*/}
		case " ${asset_names} " in
			*" ${existing_name} "*) ;;
			*) fail "existing release has unexpected asset ${existing_name}" ;;
		esac
	done
	for asset_name in ${asset_names}; do
		if [ ! -f "${existing_directory}/${asset_name}" ]; then
			fail "existing release is missing asset ${asset_name}"
		fi
		if ! cmp -s \
			"${distribution_directory}/${asset_name}" \
			"${existing_directory}/${asset_name}"; then
			fail "${asset_name} does not match existing release asset"
		fi
	done
	echo "workbench release: ${tag} already holds this build; leaving it as it is" >&2
else
	set --
	for asset_name in ${asset_names}; do
		set -- "$@" "${distribution_directory}/${asset_name}"
	done
	# The app and the CLI version independently, so "which workbook is inside
	# this build?" has no answer on the release page unless the notes give one.
	if [ -n "${cli_tag}" ]; then
		notes="Workbench ${tag}, bundling Workbook ${cli_tag}."
	else
		notes="Workbench ${tag}."
	fi
	if [ "${prerelease}" = yes ]; then
		set -- "$@" --prerelease
	fi
	# --verify-tag refuses to invent a tag: the release names the commit that
	# was built, or it is not created. --draft holds the page back until every
	# asset has landed, so nobody downloads half a release.
	gh release create "${tag}" \
		"$@" \
		--repo "${repository}" \
		--verify-tag \
		--draft \
		--title "Workbench ${tag}" \
		--notes "${notes}"
	created_release=1
	release_is_draft=true
fi

if [ "${release_is_draft}" = true ]; then
	set -- --draft=false
	# gh patches only the flags it is given, so restate the pre-release one here
	# rather than trust that publishing the draft leaves it alone.
	if [ "${prerelease}" = yes ]; then
		set -- "$@" --prerelease
	fi
	# GitHub marks a release Latest when it is published, and the CLI's and the
	# app's releases share one repository, so an older tag has to say it is not.
	# Otherwise a rerun of a superseded desktop release would take Latest off the
	# newest release, which is the backward move this script exists to prevent.
	if [ "${newest_status}" -eq 1 ]; then
		set -- "$@" --latest=false
	fi
	gh release edit "${tag}" --repo "${repository}" "$@"
fi

if [ "${newest_status}" -eq 1 ]; then
	echo "workbench release: ${tag} is older than ${newer_tag}; leaving desktop-latest on the newest release" >&2
	completed=1
	exit 0
fi

# A pre-release stops here as well, however new it is. The rolling release is
# what the download links and every installed copy's update check read, so
# moving it would hand a candidate to people who never asked for one.
if [ "${prerelease}" = yes ]; then
	echo "workbench release: ${tag} is a pre-release; leaving desktop-latest on the newest stable release" >&2
	completed=1
	exit 0
fi

# Past this point the versioned release exists and is published, so the rolling
# release can be pointed at it. The tag moves first: the release is created
# against a tag, and a release whose tag names the previous build would serve
# the wrong source alongside the right binaries.
released_commit=$(git rev-parse "refs/tags/${tag}^{commit}")
git tag --force desktop-latest "${released_commit}"
git push --force origin refs/tags/desktop-latest
rolling_tag_moved=1

set --
for asset_name in ${asset_names}; do
	set -- "$@" "${distribution_directory}/${asset_name}"
done

if gh release view desktop-latest --repo "${repository}" >/dev/null 2>&1; then
	# --clobber replaces the previous build's assets in place. Without it the
	# upload fails on every name that already exists and the rolling release
	# keeps serving the release before this one.
	gh release upload desktop-latest "$@" --repo "${repository}" --clobber
	# Only a stable release reaches this point, and the flag is cleared rather
	# than left alone: a rolling release flagged by an earlier candidate, from
	# when a candidate still moved it, would otherwise stay hidden behind
	# "pre-release" for good.
	gh release edit desktop-latest --repo "${repository}" \
		--notes "Rolling release; currently ${tag}." \
		--prerelease=false
else
	# --verify-tag here for the same reason as above: the rolling tag was just
	# pushed, so a create that cannot find it means the push did not land, and
	# a release against a tag GitHub invents would serve these binaries from
	# whatever commit it chose.
	gh release create desktop-latest \
		"$@" \
		--repo "${repository}" \
		--verify-tag \
		--title "Workbench (latest)" \
		--notes "Rolling release; currently ${tag}."
fi

completed=1
