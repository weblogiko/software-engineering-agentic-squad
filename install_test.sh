#!/bin/sh
# Exercises install.sh without the network. go test runs this.
set -eu

cd "$(dirname "$0")"
SQUAD_INSTALL_SOURCE_ONLY=1
# shellcheck source=install.sh
. ./install.sh

GOBIN=
go_env_bindir() {
	return 1
}

fail() {
	printf 'FAIL %s\n' "$*" >&2
	exit 1
}

eq() {
	if [ "$1" != "$2" ]; then
		fail "$3: got [$1] want [$2]"
	fi
}

eq "$(version_of_tag v1.2.3)" "1.2.3" "strip v"
eq "$(version_of_tag v1.2.3-rc.1)" "1.2.3-rc.1" "prerelease"
eq "$(normalize_tag 1.2.3)" "v1.2.3" "add v"
eq "$(release_tag_from_url "https://github.com/weblogiko/software-engineering-agentic-squad/releases/tag/v1.2.3")" "v1.2.3" "tag url"
eq "$(release_tag_from_url "https://github.com/weblogiko/software-engineering-agentic-squad/releases/tag/v1.2.3/")" "v1.2.3" "trailing slash"
eq "$(map_os Darwin)" "darwin" "darwin"
eq "$(map_os Linux)" "linux" "linux"
eq "$(map_arch x86_64)" "amd64" "x86_64"
eq "$(map_arch aarch64)" "arm64" "aarch64"
eq "$(asset_name 1.2.3 darwin arm64)" "squad_1.2.3_darwin_arm64.tar.gz" "asset"

if (map_os Windows) >/dev/null 2>&1; then
	fail "windows should be rejected"
fi
if (release_tag_from_url "https://github.com/example/releases/latest") >/dev/null 2>&1; then
	fail "a latest url is not a tag"
fi

eq "$(default_bindir /tmp/someone)" "/tmp/someone/go/bin" "home go bin"
GOBIN=/opt/bin
eq "$(default_bindir /tmp/someone)" "/opt/bin" "GOBIN"
GOBIN=

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

mkdir -p "$tmp/home/Library/LaunchAgents" "$tmp/home/.config/systemd/user" "$tmp/bin"
cat >"$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>Label</key><string>com.weblogiko.squad.sweep</string>
	<key>ProgramArguments</key>
	<array>
		<string>/tmp/a&amp;b &lt;c&gt; &quot;d/squad</string>
		<string>sweep</string>
	</array>
</dict>
</plist>
EOF
eq "$(plist_exe "$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist")" '/tmp/a&b <c> "d/squad' "plist unescape"

# A writable scheduled path is the install destination.
sched=$tmp/bin/squad
printf 'old\n' >"$sched"
cat >"$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist" <<EOF
<key>ProgramArguments</key>
<array>
	<string>${sched}</string>
	<string>sweep</string>
</array>
EOF
refresh_schedule "$tmp/home" ""
err=$tmp/err
dest=$(choose_dest "$tmp/home" "" 2>"$err")
eq "$dest" "$sched" "plist destination"
eq "$(cat "$err")" "" "plist is quiet"

# A path the user cannot replace falls back to ~/go/bin.
cat >"$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist" <<'EOF'
<key>ProgramArguments</key>
<array>
	<string>/usr/bin/squad</string>
	<string>sweep</string>
</array>
EOF
refresh_schedule "$tmp/home" ""
dest=$(choose_dest "$tmp/home" "" 2>"$err")
eq "$dest" "$tmp/home/go/bin/squad" "unwritable schedule falls back"
if ! grep -q "/usr/bin/squad" "$err"; then
	fail "missing schedule note: $(cat "$err")"
fi

rm "$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist"
cat >"$tmp/home/.config/systemd/user/squad-sweep.service" <<EOF
[Service]
Environment=SQUAD_HOME="/tmp/home/.squad"
ExecStart="${sched}" sweep
EOF
refresh_schedule "$tmp/home" ""
dest=$(choose_dest "$tmp/home" "" 2>"$err")
eq "$dest" "$sched" "systemd destination"

cat >"$tmp/home/.config/systemd/user/squad-sweep.service" <<'EOF'
[Service]
ExecStart="/tmp/say\"hi/100%%/squad" sweep
EOF
eq "$(service_exe "$tmp/home/.config/systemd/user/squad-sweep.service")" '/tmp/say"hi/100%/squad' "systemd unescape"

rm "$tmp/home/.config/systemd/user/squad-sweep.service"
cat >"$tmp/cron.txt" <<'EOF'
0 1 * * * backup
# BEGIN squad sweep (managed by squad init; do not edit)
*/30 * * * * SQUAD_HOME='/home/it'\''s/.squad' '/home/it'\''s/go/bin/squad' sweep >> '/log' 2>&1
# END squad sweep
5 2 * * * other
EOF
eq "$(cron_block_exe <"$tmp/cron.txt")" "/home/it's/go/bin/squad" "cron quotes"
# cron's path is not on this machine, so the install goes to the Go bin folder.
refresh_schedule "$tmp/home" "$(cat "$tmp/cron.txt")"
dest=$(choose_dest "$tmp/home" "" 2>"$err")
eq "$dest" "$tmp/home/go/bin/squad" "missing cron path falls back"

refresh_schedule "$tmp/home" ""
dest=$(choose_dest "$tmp/home" "" 2>"$err")
eq "$dest" "$tmp/home/go/bin/squad" "no schedule"
eq "$(cat "$err")" "" "no schedule is quiet"

# --dir still names the scheduled binary when it writes somewhere else.
refresh_schedule "$tmp/home" ""
printf 'x\n' >"$sched"
cat >"$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist" <<EOF
<key>ProgramArguments</key>
<array>
	<string>${sched}</string>
	<string>sweep</string>
</array>
EOF
refresh_schedule "$tmp/home" ""
dest=$(choose_dest "$tmp/home" "$tmp/other" 2>"$err")
eq "$dest" "$tmp/other/squad" "forced dir"
if ! grep -q "squad init" "$err"; then
	fail "forced dir should mention re-running init: $(cat "$err")"
fi

mkdir -p "$tmp/src"
cat >"$tmp/src/squad" <<'EOF'
#!/bin/sh
if [ "$1" = version ]; then
	printf '%s\n' "squad 1.2.3"
fi
EOF
chmod 755 "$tmp/src/squad"
name=squad_1.2.3_darwin_arm64.tar.gz
tar -czf "$tmp/$name" -C "$tmp/src" squad
hash=$(file_sha256 "$tmp/$name")
printf '%s  %s\n' "$hash" "$name" >"$tmp/checksums.txt"
install_from_archive "$tmp/$name" "$tmp/checksums.txt" "$name" "$tmp/installed/squad" "$tmp/unpacked"
eq "$("$tmp/installed/squad" version)" "squad 1.2.3" "installed version"
if ! up_to_date "$tmp/installed/squad" "1.2.3"; then
	fail "up_to_date should accept the installed binary"
fi
if up_to_date "$tmp/installed/squad" "9.9.9"; then
	fail "up_to_date should reject a different version"
fi

printf '0000000000000000000000000000000000000000000000000000000000000000  %s\n' "$name" >"$tmp/bad.txt"
if (install_from_archive "$tmp/$name" "$tmp/bad.txt" "$name" "$tmp/nope/squad" "$tmp/unpacked2") >/dev/null 2>&1; then
	fail "checksum mismatch was accepted"
fi

printf 'abc  %s\n' "$name" >"$tmp/short.txt"
if (install_from_archive "$tmp/$name" "$tmp/short.txt" "$name" "$tmp/nope/squad" "$tmp/unpacked3") >/dev/null 2>&1; then
	fail "short checksum was accepted"
fi

eq "$(classify_crontab 0 '*/30 * * * * squad sweep')" "*/30 * * * * squad sweep" "crontab text"
eq "$(classify_crontab 1 'crontab: no crontab for user')" "" "missing crontab"
if (classify_crontab 1 'crontab: permission denied') >/dev/null 2>&1; then
	fail "a crontab error was ignored"
fi

printf 'done\n'
