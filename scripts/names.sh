#!/usr/bin/env bash
# names.sh FILE looks for private names in all that a push would publish: the
# files of the tree, tracked or not, every commit, the messages, the names of
# files, branches and tags. FILE has an extended regular expression a line,
# matched without case; empty lines and those of # are skipped. The list is
# itself private, so it stays out of the repository. Exit 1: something is
# found.
set -euo pipefail

file=${1:-}
file=${file/#\~\//$HOME/} # NAMES=~/names.txt: the shell leaves the ~ of an argument
if [ ! -r "$file" ]; then
	echo "names: no list of names: make names NAMES=<file out of the repository>" >&2
	exit 2
fi
root=$(git rev-parse --show-toplevel)
case "$(cd "$(dirname "$file")" && pwd -P)/" in
"$(cd "$root" && pwd -P)"/*)
	echo "names: $file is in the repository: keep the list out of it" >&2
	exit 2
	;;
esac

names=$(mktemp)
trap 'rm -f "$names"' EXIT
if ! grep -v -E '^[[:space:]]*(#|$)' "$file" >"$names"; then
	echo "names: $file has no names" >&2
	exit 2
fi
cd "$root"

# look prints the lines of stdin with a name under title. An error of grep, a
# wrong expression, is not "nothing found".
found=0
look() {
	local title=$1 out status=0
	out=$(grep -i -E -f "$names") || status=$?
	if [ "$status" -gt 1 ]; then
		echo "names: grep failed on $title" >&2
		exit 2
	fi
	if [ -n "$out" ]; then
		found=1
		printf '== %s\n%s\n' "$title" "$out" | cut -c1-240
	fi
}

# lines are the text lines of the tree or of a commit, as <commit>:<file>:<line>:<text>.
lines() { git grep -I -n -e '' "$@" || true; }

look "the tree" < <(lines --untracked)
look "the names of files" < <(
	git ls-files --cached --others --exclude-standard
	git log --all --format= --name-only | sort -u
)
look "the commits" < <(git rev-list --all | while read -r c; do lines "$c"; done | sed -E 's/^([0-9a-f]{8})[0-9a-f]*:/\1:/' | awk '{ k = substr($0, 10); sub(/:[0-9]+:/, ":", k) } !seen[k]++')
look "the messages" < <(git log --all --format='@%h%n%B' | awk '/^@[0-9a-f]+$/ { h = substr($0, 2); next } { print h ": " $0 }')
look "the branches and tags" < <(git for-each-ref --format='%(refname) %(contents:subject)')

exit "$found"
