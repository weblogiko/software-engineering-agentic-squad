#!/bin/sh
# Install or update squad from a GitHub release.
#
# The assets are published by .goreleaser.yaml: a tag v1.2.3 produces
# squad_1.2.3_<os>_<arch>.tar.gz and checksums.txt. The scheduled job
# (internal/schedule) records the binary's absolute path. An update
# replaces that file, any other squad binary already in the Go bin folder
# or on PATH, and every other file the release archive contains next to
# them. When nothing is installed yet, the binary goes in the Go bin
# folder: $GOBIN, $(go env GOPATH)/bin, or ~/go/bin. If that folder is
# not already on PATH, it is added to the shell startup file.
#
#   curl -fsSL https://raw.githubusercontent.com/weblogiko/software-engineering-agentic-squad/main/install.sh | sh
#   sh install.sh --version v1.2.3 --dir "$HOME/go/bin"

set -eu

REPO=weblogiko/software-engineering-agentic-squad

# Set by refresh_schedule. Empty when this machine has no squad job.
schedule_path=
schedule_broken=

die() {
	printf 'install: %s\n' "$*" >&2
	exit 1
}

usage() {
	cat <<'EOF'
Usage: install.sh [--version v1.2.3] [--dir DIR] [--force]

Download the latest squad release. The first install goes in the Go bin
folder ($GOBIN, or $(go env GOPATH)/bin, or ~/go/bin). An update replaces
the binary a scheduled Sweep runs, any other squad binary already in that
folder or on PATH, and any other file shipped in the release archive.

Running it again updates an existing install. ~/.squad and the schedule
are left as they are. If the install folder is not already on PATH, it
is added to the shell startup file. If the scheduled binary cannot be
replaced, the install stops instead of leaving that Sweep on the old file.

  --version v1.2.3   install this release instead of the latest
  --dir DIR          install DIR/squad instead of the default location
  --force            reinstall even when that version is already there
EOF
}

map_os() {
	case $1 in
	Darwin) printf '%s\n' darwin ;;
	Linux) printf '%s\n' linux ;;
	*) die "unsupported system: $1" ;;
	esac
}

map_arch() {
	case $1 in
	x86_64 | amd64) printf '%s\n' amd64 ;;
	arm64 | aarch64) printf '%s\n' arm64 ;;
	*) die "unsupported architecture: $1" ;;
	esac
}

version_of_tag() {
	case $1 in
	v*) printf '%s\n' "${1#v}" ;;
	*) printf '%s\n' "$1" ;;
	esac
}

normalize_tag() {
	tag=$1
	case $tag in
	v*) ;;
	[0-9]*) tag=v$tag ;;
	*) die "a version looks like v1.2.3 (got $tag)" ;;
	esac
	case $tag in
	*[!A-Za-z0-9._-]*) die "unexpected version: $tag" ;;
	esac
	printf '%s\n' "$tag"
}

release_tag_from_url() {
	url=$1
	url=${url%%\?*}
	url=${url%/}
	case $url in
	*/releases/tag/*) ;;
	*) die "no published release at $url" ;;
	esac
	normalize_tag "${url##*/}"
}

asset_name() {
	printf 'squad_%s_%s_%s.tar.gz\n' "$1" "$2" "$3"
}

# Second single-quoted word of a crontab line, honouring '\'' as one quote.
second_quoted() {
	awk '
		BEGIN { q = sprintf("%c", 39); mark = q "\\" q q }
		function extract(line,    i, n, c, cur, count, rest) {
			n = length(line)
			i = 1
			count = 0
			while (i <= n) {
				c = substr(line, i, 1)
				if (c != q) { i++; continue }
				i++
				cur = ""
				while (i <= n) {
					c = substr(line, i, 1)
					if (c == q) {
						rest = substr(line, i, 4)
						if (rest == mark) {
							cur = cur q
							i += 4
							continue
						}
						count++
						if (count == 2) { print cur; return }
						i++
						break
					}
					cur = cur c
					i++
				}
			}
		}
		{ extract($0) }
	'
}

plist_exe() {
	awk '
		/<key>ProgramArguments<\/key>/ { grab = 1; next }
		grab && /<string>/ {
			sub(/.*<string>/, "")
			sub(/<\/string>.*/, "")
			gsub(/&quot;/, "\"")
			gsub(/&lt;/, "<")
			gsub(/&gt;/, ">")
			gsub(/&amp;/, "\\&")
			print
			exit
		}
	' "$1"
}

service_exe() {
	awk '
		/^ExecStart="/ {
			s = substr($0, 12)
			out = ""
			i = 1
			n = length(s)
			while (i <= n) {
				c = substr(s, i, 1)
				if (c == "\\") {
					out = out substr(s, i + 1, 1)
					i += 2
					continue
				}
				if (c == "\"") { print out; exit }
				if (c == "%" && substr(s, i + 1, 1) == "%") {
					out = out "%"
					i += 2
					continue
				}
				out = out c
				i++
			}
		}
	' "$1"
}

cron_block_exe() {
	line=$(awk '
		$0 == "# BEGIN squad sweep (managed by squad init; do not edit)" { grab = 1; next }
		$0 == "# END squad sweep" { exit }
		grab && $0 != "" && $0 !~ /^#/ { print; exit }
	')
	if [ -z "$line" ]; then
		return 0
	fi
	printf '%s\n' "$line" | second_quoted
}

# refresh_schedule reads the job squad init installs and sets schedule_path
# or schedule_broken. launchd wins, then systemd, then the managed cron block.
refresh_schedule() {
	home=$1
	cron_text=$2
	schedule_path=
	schedule_broken=
	plist=$home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist
	if [ -f "$plist" ]; then
		schedule_path=$(plist_exe "$plist")
		if [ -z "$schedule_path" ]; then
			schedule_broken=$plist
		fi
		return 0
	fi
	svc=$home/.config/systemd/user/squad-sweep.service
	if [ -f "$svc" ]; then
		schedule_path=$(service_exe "$svc")
		if [ -z "$schedule_path" ]; then
			schedule_broken=$svc
		fi
		return 0
	fi
	schedule_path=$(printf '%s\n' "$cron_text" | cron_block_exe)
	if [ -z "$schedule_path" ] && printf '%s\n' "$cron_text" | grep -F -q "# BEGIN squad sweep (managed by squad init; do not edit)"; then
		schedule_broken=crontab
	fi
}

# go_env_bindir prints GOBIN or the first GOPATH's bin, when go is installed.
go_env_bindir() {
	command -v go >/dev/null 2>&1 || return 1
	gobin=$(go env GOBIN 2>/dev/null || true)
	if [ -n "$gobin" ]; then
		printf '%s\n' "$gobin"
		return 0
	fi
	gopath=$(go env GOPATH 2>/dev/null || true)
	first=${gopath%%:*}
	if [ -n "$first" ]; then
		printf '%s\n' "$first/bin"
		return 0
	fi
	return 1
}

default_bindir() {
	home=$1
	if [ -n "${GOBIN:-}" ]; then
		printf '%s\n' "$GOBIN"
		return 0
	fi
	bindir=$(go_env_bindir || true)
	if [ -n "$bindir" ]; then
		printf '%s\n' "$bindir"
		return 0
	fi
	printf '%s\n' "$home/go/bin"
}

dest_ok() {
	path=$1
	case $path in
	/*) ;;
	*) return 1 ;;
	esac
	if [ "$(basename "$path")" != squad ]; then
		return 1
	fi
	if [ -d "$path" ]; then
		return 1
	fi
	if [ -e "$path" ] && [ ! -f "$path" ]; then
		return 1
	fi
	dir=$(dirname "$path")
	[ -d "$dir" ] && [ -w "$dir" ]
}

explain_schedule_skip() {
	fallback=$1
	if [ -n "$schedule_broken" ]; then
		printf 'A scheduled Sweep is configured in %s, and its binary path could not be read.\n' "$schedule_broken" >&2
	elif [ -n "$schedule_path" ]; then
		printf 'The scheduled Sweep runs %s, which stays as it is.\n' "$schedule_path" >&2
	else
		return 0
	fi
	printf 'Installing %s. Run `squad init` again so the schedule uses it.\n' "$fallback" >&2
}

# squad_on_path is the squad binary PATH would run, if any. Tests replace it.
squad_on_path() {
	command -v squad 2>/dev/null || true
}

# schedule_must_replace is true when a Sweep job on this machine points at a
# binary this install cannot write. Leaving it and installing somewhere else
# would keep the next Sweep on the old file.
schedule_must_replace() {
	if [ -n "$schedule_broken" ]; then
		return 0
	fi
	if [ -z "$schedule_path" ]; then
		return 1
	fi
	case $schedule_path in
	/*) ;;
	*) return 1 ;;
	esac
	if [ "$(basename "$schedule_path")" != squad ]; then
		return 1
	fi
	dir=$(dirname "$schedule_path")
	if [ ! -d "$dir" ]; then
		return 1
	fi
	if dest_ok "$schedule_path"; then
		return 1
	fi
	return 0
}

# add_target prints path once. target_list remembers what was printed.
target_list=
add_target() {
	path=$1
	case "
$target_list
" in
	*"
$path
"*) return 0 ;;
	esac
	target_list=${target_list:+$target_list
}$path
	printf '%s\n' "$path"
}

# add_existing adds a squad binary that is already on disk and writable.
add_existing() {
	path=$1
	if [ -z "$path" ] || [ ! -e "$path" ]; then
		return 0
	fi
	if dest_ok "$path"; then
		add_target "$path"
	fi
}

# install_targets prints each squad binary an update must replace, one per
# line. The scheduled job comes first. refresh_schedule runs first.
# --dir writes only that directory, so a trial install does not touch the
# job's binary.
install_targets() {
	home=$1
	forced=$2
	target_list=
	fallback=$(default_bindir "$home")/squad
	if [ -n "$forced" ]; then
		dest=${forced%/}/squad
		if [ "$dest" != "$schedule_path" ] && { [ -n "$schedule_path" ] || [ -n "$schedule_broken" ]; }; then
			explain_schedule_skip "$dest"
		fi
		printf '%s\n' "$dest"
		return 0
	fi
	if dest_ok "$schedule_path"; then
		add_target "$schedule_path"
	elif schedule_must_replace; then
		if [ -n "$schedule_broken" ]; then
			die "a scheduled Sweep is configured in $schedule_broken, and its binary path could not be read. The install stopped so that job is not left on the old binary."
		fi
		die "the scheduled Sweep runs $schedule_path, and this install cannot replace it. The install stopped so that job is not left on the old binary."
	elif [ -n "$schedule_path" ] || [ -n "$schedule_broken" ]; then
		explain_schedule_skip "$fallback"
		add_target "$fallback"
	else
		add_target "$fallback"
	fi
	add_existing "$fallback"
	add_existing "$(squad_on_path)"
}

# choose_dest prints the first file install_targets would write.
# The substitution keeps a refusal (die) from disappearing into a pipe.
choose_dest() {
	targets=$(install_targets "$@") || return $?
	printf '%s\n' "$targets" | awk 'NR == 1 { print; exit }'
}

checksum_for() {
	file=$1
	name=$2
	awk -v name="$name" '
		{
			fname = $NF
			sub(/^\*/, "", fname)
			if (fname == name) { print $1; exit }
		}
	' "$file"
}

file_sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk 'NR == 1 { print $1 }'
		return 0
	fi
	if command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk 'NR == 1 { print $1 }'
		return 0
	fi
	die "need sha256sum or shasum to check the download"
}

verify_checksum() {
	checksums=$1
	name=$2
	archive=$3
	want=$(checksum_for "$checksums" "$name")
	if [ -z "$want" ]; then
		die "release has no checksum for $name"
	fi
	case $want in
	*[!0-9A-Fa-f]*) die "bad checksum for $name" ;;
	esac
	if [ "${#want}" -ne 64 ]; then
		die "bad checksum for $name"
	fi
	got=$(file_sha256 "$archive")
	want=$(printf '%s' "$want" | tr 'A-F' 'a-f')
	got=$(printf '%s' "$got" | tr 'A-F' 'a-f')
	if [ "$want" != "$got" ]; then
		die "checksum mismatch for $name"
	fi
}

place_binary() {
	src=$1
	dest=$2
	dir=$(dirname "$dest")
	mkdir -p "$dir"
	if [ ! -d "$dir" ] || [ ! -w "$dir" ]; then
		die "cannot write to $dir"
	fi
	if [ -e "$dest" ] && [ ! -f "$dest" ]; then
		die "$dest exists and is not a file"
	fi
	stage=$dir/squad.new.$$
	if ! cp "$src" "$stage"; then
		rm -f "$stage"
		die "cannot write $stage"
	fi
	chmod 755 "$stage"
	if ! mv -f "$stage" "$dest"; then
		rm -f "$stage"
		die "cannot replace $dest"
	fi
}

# install_from_archive checks the archive and copies every file in it into
# the directory of each destination listed in $5, one squad path per line.
# A later release that adds a file replaces the copy already installed
# beside squad. The list is a file so a path may contain spaces.
install_from_archive() {
	archive=$1
	checksums=$2
	name=$3
	unpacked=$4
	list=$5
	verify_checksum "$checksums" "$name" "$archive"
	rm -rf "$unpacked"
	mkdir -p "$unpacked"
	tar -xzf "$archive" -C "$unpacked"
	root=$unpacked
	if [ ! -f "$root/squad" ]; then
		root=
		for d in "$unpacked"/*; do
			if [ -f "$d/squad" ]; then
				root=$d
				break
			fi
		done
	fi
	if [ -z "$root" ] || [ ! -f "$root/squad" ]; then
		die "archive $name contains no squad binary"
	fi
	while IFS= read -r dest; do
		if [ -z "$dest" ]; then
			continue
		fi
		dir=$(dirname "$dest")
		for f in "$root"/*; do
			if [ -f "$f" ]; then
				place_binary "$f" "$dir/$(basename "$f")"
			fi
		done
	done <"$list"
}

up_to_date() {
	dest=$1
	ver=$2
	if [ ! -x "$dest" ]; then
		return 1
	fi
	got=$("$dest" version 2>/dev/null || true)
	[ "$got" = "squad $ver" ]
}

# targets_current reports whether every listed binary already is ver.
targets_current() {
	list=$1
	ver=$2
	while IFS= read -r dest; do
		if [ -z "$dest" ]; then
			continue
		fi
		if ! up_to_date "$dest" "$ver"; then
			return 1
		fi
	done <<EOF
$list
EOF
}

# quote_squote prints $1 wrapped in single quotes, safe for a shell startup file.
quote_squote() {
	rest=$1
	printf '%s' "'"
	while :; do
		case $rest in
		*\'*)
			printf '%s' "${rest%%\'*}"
			printf '%s' "'\\''"
			rest=${rest#*\'}
			;;
		*)
			printf '%s' "$rest"
			break
			;;
		esac
	done
	printf '%s' "'"
}

# append_path adds dir to PATH from a shell startup file, once.
# kind is sh or fish. A file that already has this dir is left as it is.
append_path() {
	file=$1
	dir=$2
	kind=$3
	if [ -f "$file" ] && grep -F "# squad-path: ${dir}" "$file" >/dev/null 2>&1; then
		return 0
	fi
	case $kind in
	fish)
		case $dir in
		*\'*)
			printf 'Add %s to PATH to run squad.\n' "$dir"
			return 0
			;;
		esac
		;;
	esac
	mkdir -p "$(dirname "$file")" || {
		printf 'Add %s to PATH to run squad.\n' "$dir"
		return 0
	}
	q=$(quote_squote "$dir")
	{
		printf '\n# squad-path: %s\n' "$dir"
		if [ "$kind" = fish ]; then
			printf 'fish_add_path --prepend %s\n' "$q"
		else
			printf 'export PATH=%s:"$PATH"\n' "$q"
		fi
	} >>"$file" || {
		printf 'Add %s to PATH to run squad.\n' "$dir"
		return 0
	}
	printf 'Added %s to PATH in %s. Open a new terminal to run squad.\n' "$dir" "$file"
}

# persist_path remembers dir for the user's login shell. The installer
# itself cannot change the shell that launched it.
persist_path() {
	dir=$1
	shell=${SHELL:-}
	case $shell in
	*/zsh)
		append_path "${ZDOTDIR:-$HOME}/.zshenv" "$dir" sh
		;;
	*/bash)
		append_path "$HOME/.bashrc" "$dir" sh
		profile=$HOME/.bash_profile
		if [ -f "$profile" ] && grep -F '.bashrc' "$profile" >/dev/null 2>&1; then
			return 0
		fi
		append_path "$profile" "$dir" sh
		;;
	*/fish)
		append_path "$HOME/.config/fish/config.fish" "$dir" fish
		;;
	*)
		append_path "$HOME/.profile" "$dir" sh
		;;
	esac
}

path_hint() {
	dir=$(dirname "$1")
	case ":${PATH}:" in
	*":${dir}:"*) return 0 ;;
	esac
	persist_path "$dir"
}

# curl_gh downloads from GitHub and gives up if the connection stalls.
# $1 is the overall time limit in seconds.
curl_gh() {
	limit=$1
	shift
	curl -fsSL --retry 3 --retry-delay 1 --connect-timeout 20 --max-time "$limit" "$@"
}

download() {
	curl_gh 300 -o "$2" "$1"
}

latest_tag() {
	url=$(curl_gh 60 -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest") || die "could not look up the latest release. Push a tag such as v0.1.0 first."
	release_tag_from_url "$url"
}

# classify_crontab turns the output of `crontab -l` into the text the
# schedule reader uses. "no crontab" means there is no job. Any other
# failure stops the install, so a cron Sweep is not left on the old binary.
classify_crontab() {
	status=$1
	out=$2
	if [ "$status" -eq 0 ]; then
		printf '%s\n' "$out"
		return 0
	fi
	case $out in
	*"no crontab"*) return 0 ;;
	esac
	flat=$(printf '%s' "$out" | tr '\n' ' ')
	die "could not read the crontab, so the scheduled Sweep's binary was not checked: $flat"
}

main() {
	version_flag=
	dir_flag=
	force=0
	while [ $# -gt 0 ]; do
		case $1 in
		--version)
			if [ $# -lt 2 ]; then
				die "--version needs a tag, for example v1.2.3"
			fi
			version_flag=$2
			shift 2
			;;
		--dir)
			if [ $# -lt 2 ]; then
				die "--dir needs a directory"
			fi
			dir_flag=$2
			shift 2
			;;
		--force)
			force=1
			shift
			;;
		--help | -h)
			usage
			exit 0
			;;
		*)
			die "unknown argument: $1"
			;;
		esac
	done

	goos=$(map_os "$(uname -s)")
	goarch=$(map_arch "$(uname -m)")
	home=${HOME:?}
	if [ -n "$dir_flag" ]; then
		mkdir -p "$dir_flag"
		dir_flag=$(cd "$dir_flag" && pwd)
	fi
	cron_text=
	if command -v crontab >/dev/null 2>&1; then
		cron_out=$(crontab -l 2>&1) && cron_status=0 || cron_status=$?
		cron_text=$(classify_crontab "$cron_status" "$cron_out")
	fi
	refresh_schedule "$home" "$cron_text"
	targets=$(install_targets "$home" "$dir_flag") || exit $?

	if [ -n "$version_flag" ]; then
		tag=$(normalize_tag "$version_flag")
	else
		tag=$(latest_tag)
	fi
	ver=$(version_of_tag "$tag")
	if [ "$force" -ne 1 ] && targets_current "$targets" "$ver"; then
		printf 'squad %s is already installed\n' "$ver"
		printf '%s\n' "$targets" | while IFS= read -r dest; do
			if [ -n "$dest" ]; then
				printf '  %s\n' "$dest"
				path_hint "$dest"
			fi
		done
		return 0
	fi

	name=$(asset_name "$ver" "$goos" "$goarch")
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT INT TERM
	printf '%s\n' "$targets" >"$tmp/targets"
	base="https://github.com/${REPO}/releases/download/${tag}"
	printf 'Installing squad %s for %s/%s\n' "$ver" "$goos" "$goarch"
	download "$base/$name" "$tmp/$name"
	download "$base/checksums.txt" "$tmp/checksums.txt"
	install_from_archive "$tmp/$name" "$tmp/checksums.txt" "$name" "$tmp/unpacked" "$tmp/targets"
	printf 'Installed squad %s\n' "$ver"
	while IFS= read -r dest; do
		if [ -n "$dest" ]; then
			printf '  %s\n' "$dest"
			path_hint "$dest"
		fi
	done <"$tmp/targets"
}

if [ "${SQUAD_INSTALL_SOURCE_ONLY:-}" != 1 ]; then
	main "$@"
fi
