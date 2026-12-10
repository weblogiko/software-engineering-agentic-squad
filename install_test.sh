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

# An update also replaces any other squad binary already on the machine.
mkdir -p "$tmp/home/go/bin" "$tmp/pathbin"
printf 'old-go\n' >"$tmp/home/go/bin/squad"
printf 'old-path\n' >"$tmp/pathbin/squad"
squad_on_path() {
	printf '%s\n' "$tmp/pathbin/squad"
}
got=$(install_targets "$tmp/home" "")
eq "$got" "$sched
$tmp/home/go/bin/squad
$tmp/pathbin/squad" "every installed squad"
squad_on_path() {
	command -v squad 2>/dev/null || true
}
rm -f "$tmp/home/go/bin/squad" "$tmp/pathbin/squad"

# A path the user cannot replace stops the install. A second copy would
# leave the Sweep on the old binary.
cat >"$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist" <<'EOF'
<key>ProgramArguments</key>
<array>
	<string>/usr/bin/squad</string>
	<string>sweep</string>
</array>
EOF
refresh_schedule "$tmp/home" ""
if (choose_dest "$tmp/home" "" 2>"$err"); then
	fail "unwritable schedule should stop the install"
fi
if ! grep -q "/usr/bin/squad" "$err"; then
	fail "missing refusal: $(cat "$err")"
fi

# A job whose binary path cannot be read stops the install too.
cat >"$tmp/home/Library/LaunchAgents/com.weblogiko.squad.sweep.plist" <<'EOF'
<key>ProgramArguments</key>
<array>
</array>
EOF
refresh_schedule "$tmp/home" ""
if (choose_dest "$tmp/home" "" 2>"$err"); then
	fail "an unreadable schedule should stop the install"
fi
if ! grep -q "could not be read" "$err"; then
	fail "missing unreadable-schedule refusal: $(cat "$err")"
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
printf 'helper-new\n' >"$tmp/src/helper"
name=squad_1.2.3_darwin_arm64.tar.gz
tar -czf "$tmp/$name" -C "$tmp/src" squad helper
hash=$(file_sha256 "$tmp/$name")
printf '%s  %s\n' "$hash" "$name" >"$tmp/checksums.txt"
mkdir -p "$tmp/installed" "$tmp/also"
printf 'helper-old\n' >"$tmp/installed/helper"
printf 'helper-old\n' >"$tmp/also/helper"
printf '%s\n' "$tmp/installed/squad" "$tmp/also/squad" >"$tmp/dests"
install_from_archive "$tmp/$name" "$tmp/checksums.txt" "$name" "$tmp/unpacked" "$tmp/dests"
eq "$("$tmp/installed/squad" version)" "squad 1.2.3" "installed version"
eq "$(cat "$tmp/installed/helper")" "helper-new" "replaced helper"
eq "$("$tmp/also/squad" version)" "squad 1.2.3" "second copy"
eq "$(cat "$tmp/also/helper")" "helper-new" "second helper"
if ! up_to_date "$tmp/installed/squad" "1.2.3"; then
	fail "up_to_date should accept the installed binary"
fi
if up_to_date "$tmp/installed/squad" "9.9.9"; then
	fail "up_to_date should reject a different version"
fi

printf '0000000000000000000000000000000000000000000000000000000000000000  %s\n' "$name" >"$tmp/bad.txt"
if (install_from_archive "$tmp/$name" "$tmp/bad.txt" "$name" "$tmp/unpacked2" "$tmp/dests") >/dev/null 2>&1; then
	fail "checksum mismatch was accepted"
fi

printf 'abc  %s\n' "$name" >"$tmp/short.txt"
if (install_from_archive "$tmp/$name" "$tmp/short.txt" "$name" "$tmp/unpacked3" "$tmp/dests") >/dev/null 2>&1; then
	fail "short checksum was accepted"
fi

eq "$(classify_crontab 0 '*/30 * * * * squad sweep')" "*/30 * * * * squad sweep" "crontab text"
eq "$(classify_crontab 1 'crontab: no crontab for user')" "" "missing crontab"
if (classify_crontab 1 'crontab: permission denied') >/dev/null 2>&1; then
	fail "a crontab error was ignored"
fi

# A folder that is not on PATH is added to the login shell's startup file.
old_path=$PATH
old_home=$HOME
old_shell=${SHELL-}
old_zdot=${ZDOTDIR-}
unset ZDOTDIR || true

want_quote=$(cat <<'EOF'
'/tmp/a b/it'\''s'
EOF
)
eq "$(quote_squote "/tmp/a b/it's")" "$want_quote" "single quote"

HOME=$tmp/pathhome
SHELL=/bin/zsh
PATH=/usr/bin:/bin
mkdir -p "$HOME"
msg=$(path_hint "$HOME/go/bin/squad")
eq "$(grep -F "# squad-path: $HOME/go/bin" "$HOME/.zshenv")" "# squad-path: $HOME/go/bin" "zshenv marker"
if ! grep -F "export PATH='$HOME/go/bin':" "$HOME/.zshenv" >/dev/null; then
	fail "zshenv should export the install folder: $(cat "$HOME/.zshenv")"
fi
case $msg in
*"$HOME/.zshenv"*) ;;
*) fail "hint should name .zshenv: $msg" ;;
esac
msg2=$(path_hint "$HOME/go/bin/squad")
eq "$msg2" "" "second path hint is quiet"
eq "$(grep -c -F '# squad-path:' "$HOME/.zshenv")" "1" "one path marker"

HOME=$tmp/pathhome-on
SHELL=/bin/zsh
mkdir -p "$HOME/go/bin"
PATH="$HOME/go/bin:/usr/bin"
msg=$(path_hint "$HOME/go/bin/squad")
eq "$msg" "" "already on PATH is quiet"
if [ -e "$HOME/.zshenv" ]; then
	fail "a folder already on PATH must not be written again"
fi

HOME=$tmp/pathhome-space
SHELL=/bin/zsh
PATH=/usr/bin:/bin
mkdir -p "$HOME/my bin"
path_hint "$HOME/my bin/squad" >/dev/null
if ! grep -F "export PATH='$HOME/my bin':" "$HOME/.zshenv" >/dev/null; then
	fail "a folder with a space must be quoted: $(cat "$HOME/.zshenv")"
fi

HOME=$tmp/pathhome-bash
SHELL=/bin/bash
PATH=/usr/bin:/bin
mkdir -p "$HOME"
path_hint "$HOME/go/bin/squad" >/dev/null
if [ ! -f "$HOME/.bashrc" ] || [ ! -f "$HOME/.bash_profile" ]; then
	fail "bash should update .bashrc and .bash_profile"
fi
printf '%s\n' '. "$HOME/.bashrc"' >"$HOME/.bash_profile"
# The profile now sources bashrc, so a later folder is written only there.
path_hint "$HOME/other/bin/squad" >/dev/null
if ! grep -F "# squad-path: $HOME/other/bin" "$HOME/.bashrc" >/dev/null; then
	fail "bashrc should gain the second folder"
fi
if grep -F "# squad-path: $HOME/other/bin" "$HOME/.bash_profile" >/dev/null; then
	fail "a profile that sources bashrc must not gain a second copy"
fi

HOME=$tmp/pathhome-fish
SHELL=/usr/local/bin/fish
PATH=/usr/bin:/bin
mkdir -p "$HOME"
path_hint "$HOME/go/bin/squad" >/dev/null
if ! grep -F "fish_add_path --prepend '$HOME/go/bin'" "$HOME/.config/fish/config.fish" >/dev/null; then
	fail "fish config should prepend the folder: $(cat "$HOME/.config/fish/config.fish")"
fi

HOME=$tmp/pathhome-sh
SHELL=/bin/dash
PATH=/usr/bin:/bin
mkdir -p "$HOME"
path_hint "$HOME/go/bin/squad" >/dev/null
if [ ! -f "$HOME/.profile" ]; then
	fail "an unknown shell should update .profile"
fi

PATH=$old_path
HOME=$old_home
SHELL=$old_shell
if [ -n "$old_zdot" ]; then
	ZDOTDIR=$old_zdot
fi

printf 'done\n'
