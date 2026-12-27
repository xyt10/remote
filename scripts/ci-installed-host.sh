#!/usr/bin/env bash
# Install the host on a CI runner the way a user would, then connect to it
# (internal/e2e TestInstalledHost). Leaves the screen locked.
set -uo pipefail
export REMOTE_CONTROL=http://127.0.0.1:7470 REMOTE_AUTHKEY=ci-key REMOTE_INSTALLED_HOST=1
exe=./remote-bin
[ "$RUNNER_OS" = Windows ] && exe=./remote-bin.exe
# The release build: ffmpeg and the drivers come out of the program.
scripts/deps.sh "$(go env GOOS)" "$(go env GOARCH)" internal/bundle/assets || exit 1
# It is an old one, though, and updates itself once it is installed.
. scripts/ci-update.sh
build_old "$exe" -tags bundle || exit 1
"$exe" coord -listen 127.0.0.1:7470 -authkey "$REMOTE_AUTHKEY" -state "$RUNNER_TEMP/coord" &
sleep 2
# Settings as on a computer that cannot be woken yet.
fast() { powershell.exe -NoProfile -Command "(Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Power').HiberbootEnabled" | tr -d '\r'; }
womp() { pmset -g custom | awk '/^[^ ]/ { ac = /^AC Power/ } ac && $1 == "womp" { print $2 }'; }
if [ "$RUNNER_OS" = Windows ]; then
  powershell.exe -NoProfile -Command "Set-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Power' HiberbootEnabled 1 -Type DWord
    Get-NetAdapter -Physical | Format-List Name, InterfaceDescription, NdisPhysicalMedium, PnPDeviceID
    Get-NetAdapterPowerManagement | Format-List Name, WakeOnMagicPacket
    foreach (\$c in 'MSPower_DeviceWakeEnable', 'MSNdis_DeviceWakeOnMagicPacketOnly') { \$c; Get-CimInstance -Namespace root\wmi -ClassName \$c -ErrorAction SilentlyContinue | Format-List InstanceName, Enable* }"
else
  sudo pmset -c womp 0; echo "wake for network access: $(womp)"
fi
echo "== install"
"$exe" install host -encoder libx264
echo "exit code $?"
sleep 5
if [ "$RUNNER_OS" = macOS ]; then
  # A fresh install has no permissions. The host must have asked for them,
  # and start afresh when they are switched on; do what the user would do in
  # System Settings (this machine is thrown away after the run).
  log=~/Library/Logs/remote-host.log
  codesign -dv ~/Applications/Remote.app 2>&1
  grep -q '没有「屏幕录制」权限' "$log" || { echo "the host did not ask for permission"; failed=1; }
  screencapture -x "$REMOTE_DESKTOP_OUT/permission-prompt.png" && sips -s format jpeg "$REMOTE_DESKTOP_OUT/permission-prompt.png" --out "$REMOTE_DESKTOP_OUT/permission-prompt.jpg" >/dev/null
  db="/Library/Application Support/com.apple.TCC/TCC.db"
  sudo sqlite3 "$db" "select service, client, client_type, auth_value from access where client like '%remote%'"
  # The host must not look while the system's permission service is down: it
  # would take that for a no, ask again, and so undo what is set here.
  pid=$(launchctl list | awk '$3 == "com.remote.host" { print $1 }')
  kill -STOP "$pid"
  # Like System Settings, note which program the permission is for.
  codesign -d -r- ~/Applications/Remote.app 2>/dev/null | sed -n 's/^.*designated => //p' | tee /dev/stderr | csreq -r- -b "$RUNNER_TEMP/identity"
  identity=$(xxd -p "$RUNNER_TEMP/identity" | tr -d '\n')
  [ -n "$identity" ] || { echo "no identity"; failed=1; }
  for s in kTCCServiceScreenCapture kTCCServiceAccessibility; do
    sudo sqlite3 "$db" "insert or replace into access (service, client, client_type, auth_value, auth_reason, auth_version, csreq, indirect_object_identifier_type, indirect_object_identifier, flags) values ('$s', 'io.github.xyt10.remote', 0, 2, 4, 1, X'$identity', 0, 'UNUSED', 0)"
  done
  sudo killall tccd
  sleep 2
  kill -CONT "$pid"
  for _ in $(seq 20); do grep -q 重新启动以生效 "$log" && break; sleep 1; done
  sleep 5
  sudo sqlite3 "$db" "select service, client, client_type, auth_value from access where client like '%remote%'"
fi
echo "== update"
# The program in use here and the host in the background. What follows is
# done with the new version; on a Mac with the permissions given to the old.
serve_new "$RUNNER_TEMP/site" -tags bundle || failed=1
echo "host: $(host_version)"
"$exe" update || failed=1
"$exe" version | head -1
[ "$("$exe" version | head -1 | tr -d '\r')" = $new ] || { echo "the program was not updated"; failed=1; }
wait_version $new || failed=1
if [ "$RUNNER_OS" = macOS ]; then
  codesign -d -r- ~/Applications/Remote.app
  ls -A ~/Applications
  sleep 5
  asked=$(grep -c '没有「屏幕录制」权限' "$log")
  [ "$asked" = 1 ] || { echo "asked for permission $asked times"; failed=1; }
else
  ls -A "/c/Program Files/Remote"
fi
# A password this script knows, for unlocking the screen from afar (the
# machine and its user are thrown away after the run).
pw="Rd7-$(openssl rand -hex 4)"
echo "::add-mask::$pw"
if [ "$RUNNER_OS" = Windows ]; then
  net.exe user "$USERNAME" "$pw" && export REMOTE_TEST_PASSWORD=$pw
  # The administrator prompt picks one of the administrators by itself.
  for u in $(powershell.exe -NoProfile -Command 'Get-LocalUser | Where-Object Enabled | Where-Object { (Get-LocalGroupMember -SID S-1-5-32-544).SID -contains $_.SID } | ForEach-Object Name' | tr -d '\r'); do
    echo "administrator $u"
    net.exe user "$u" "$pw"
  done
  # The runner signs in by itself with the old password.
  for v in AutoAdminLogon ForceAutoLogon; do
    MSYS_NO_PATHCONV=1 reg.exe add 'HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon' /v $v /t REG_SZ /d 0 /f >/dev/null
  done
  echo "fast startup: $(fast)"
  [ "$(fast)" = 0 ] || { echo "fast startup is still on"; failed=1; }
  cat "/c/Program Files/Remote/host/wake.json"; echo
  sc.exe qc RemoteHost | grep START_TYPE
  sc.exe qc RemoteHost | grep -q AUTO_START || { echo "the service does not start with Windows"; failed=1; }
else
  # Nobody knows the user's own password here, and macOS does not let anyone
  # else change it. The test types this one, which is wrong, to show that it
  # gets into the password box and is submitted.
  export REMOTE_TEST_PASSWORD=$pw REMOTE_TEST_PASSWORD_WRONG=1
  # It is that of another user, though, who signs in later. The sign-in
  # screen asks for name and password instead of showing pictures to click.
  sudo sysadminctl -addUser remotetest -fullName "Remote Test" -password "$pw" 2>&1 | grep -v -- ---
  # No questions about iCloud, Siri and so on at the first sign-in.
  sudo createhomedir -c -u remotetest
  sudo -u remotetest -H touch /Users/remotetest/.skipbuddy
  for k in DidSeeCloudSetup DidSeeSiriSetup DidSeePrivacy DidSeeAppearanceSetup DidSeeScreenTime DidSeeTouchIDSetup DidSeeAccessibility DidSeeTermsOfAddress DidSeeIntelligence; do
    sudo -u remotetest -H defaults write com.apple.SetupAssistant $k -bool true
  done
  sudo -u remotetest -H defaults write com.apple.SetupAssistant LastSeenCloudProductVersion "$(sw_vers -productVersion)"
  sudo -u remotetest -H defaults write com.apple.SetupAssistant LastSeenBuddyBuildVersion "$(sw_vers -buildVersion)"
  sudo defaults write /Library/Preferences/com.apple.loginwindow SHOWFULLNAME -bool true
  sudo defaults write /Library/Preferences/.GlobalPreferences MultipleSessionEnabled -bool true
  cp "$exe" /Users/Shared/remote-bin
  # Virtual Macs may not have this setting.
  echo "wake for network access: $(womp)"
  [ "$(womp)" = 0 ] && { echo "wake for network access is still off"; failed=1; }
  ls -l /Library/LaunchAgents/com.remote.host.login.plist "/Library/Application Support/Remote"
fi
go test -count=1 -v -timeout 18m -run TestInstalledHost ./internal/e2e
result=$?
# Small copies of the pictures, readable straight from the job log.
echo "== pictures"
for f in "${REMOTE_DESKTOP_OUT:-none}"/*.jpg; do
  [ -f "$f" ] || continue
  echo "PICTURE $(basename "$f") $(ffmpeg -loglevel error -i "$f" -vf scale=560:-2 -q:v 9 -f mjpeg - </dev/null | base64 | tr -d '\r\n')"
done
echo "== logs"
if [ "$RUNNER_OS" = Windows ]; then
  sc.exe query RemoteHost
  for f in service.log remote.log remote.log.crash; do echo "-- $f"; cat "/c/Program Files/Remote/host/$f"; done
else
  launchctl list | grep com.remote
  cat ~/Library/Logs/remote-host.log
  echo "-- sign-in screen"
  # What it is doing, if it is still there.
  if [ $result != 0 ]; then ps aux | grep -i "[f]fmpeg\|[l]ogin-host"; for p in $(pgrep -f "remote login-host"); do sudo sample $p 1 -mayDie 2>/dev/null | sed -n '/^Call graph/,/^Total number/p' | awk '/^ +[0-9]+ Thread_/ { if (b ~ /SkyLight|CoreGraphics|HIServices|mach_msg/) printf "%s", b; b = "" } { b = b substr($0, 1, 200) "\n" }' | head -200; done; sudo pkill -QUIT -f login-host; sleep 2; fi
  sudo cat /Library/Logs/remote-host-login.log /Library/Logs/remote-host-login.log.crash
  echo "-- second user"
  sudo cat /Users/remotetest/Library/Logs/remote-host.log
fi
echo "== uninstall"
"$exe" uninstall host || result=1
if [ -e /Library/LaunchAgents/com.remote.host.login.plist ]; then echo "the part for the sign-in screen is still there"; result=1; fi
if [ "$RUNNER_OS" = Windows ]; then
  [ "$(fast)" = 1 ] || { echo "fast startup was not put back: $(fast)"; result=1; }
elif [ "$(womp)" = 1 ]; then
  echo "wake for network access was not put back"; result=1
fi
kill %1 $site_pid
[ -n "${failed:-}" ] && result=1
exit $result
