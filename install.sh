#!/bin/sh
# Install or update squad from a GitHub release.
#
# The assets are published by .goreleaser.yaml: a tag v1.2.3 produces
# squad_1.2.3_<os>_<arch>.tar.gz and checksums.txt. The scheduled job
# (internal/schedule) records the binary's absolute path, so an update
# replaces that file when it can. Otherwise the binary goes in the Go
# bin folder: $GOBIN, $(go env GOPATH)/bin, or ~/go/bin.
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

Download the latest squad release and install it into the Go bin folder
($GOBIN, or $(go env GOPATH)/bin, or ~/go/bin). When a Sweep is already
scheduled, replace the binary that job runs so the next Sweep uses the
new version.

Running it again updates an existing install. ~/.squad and the schedule
are left as they are.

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

# choose_dest prints the file to write. refresh_schedule runs first.
choose_dest() {
	home=$1
	forced=$2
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
		printf '%s\n' "$schedule_path"
		return 0
	fi
	if [ -n "$schedule_path" ] || [ -n "$schedule_broken" ]; then
		explain_schedule_skip "$fallback"
	fi
	printf '%s\n' "$fallback"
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

install_from_archive() {
	archive=$1
	checksums=$2
	name=$3
	dest=$4
	unpacked=$5
	verify_checksum "$checksums" "$name" "$archive"
	mkdir -p "$unpacked"
	tar -xzf "$archive" -C "$unpacked"
	src=
	if [ -f "$unpacked/squad" ]; then
		src=$unpacked/squad
	else
		for f in "$unpacked"/*/squad; do
			if [ -f "$f" ]; then
				src=$f
				break
			fi
		done
	fi
	if [ -z "$src" ]; then
		die "archive $name contains no squad binary"
	fi
	place_binary "$src" "$dest"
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

path_hint() {
	dir=$(dirname "$1")
	case ":${PATH}:" in
	*":${dir}:"*) ;;
	*) printf 'Add %s to PATH to run squad.\n' "$dir" ;;
	esac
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
	dest=$(choose_dest "$home" "$dir_flag")

	if [ -n "$version_flag" ]; then
		tag=$(normalize_tag "$version_flag")
	else
		tag=$(latest_tag)
	fi
	ver=$(version_of_tag "$tag")
	if [ "$force" -ne 1 ] && up_to_date "$dest" "$ver"; then
		printf 'squad %s is already installed at %s\n' "$ver" "$dest"
		path_hint "$dest"
		return 0
	fi

	name=$(asset_name "$ver" "$goos" "$goarch")
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT INT TERM
	base="https://github.com/${REPO}/releases/download/${tag}"
	printf 'Installing squad %s for %s/%s\n' "$ver" "$goos" "$goarch"
	download "$base/$name" "$tmp/$name"
	download "$base/checksums.txt" "$tmp/checksums.txt"
	install_from_archive "$tmp/$name" "$tmp/checksums.txt" "$name" "$dest" "$tmp/unpacked"
	printf 'Installed squad %s at %s\n' "$ver" "$dest"
	path_hint "$dest"
}

if [ "${SQUAD_INSTALL_SOURCE_ONLY:-}" != 1 ]; then
	main "$@"
fi
