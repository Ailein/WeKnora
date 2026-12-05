#!/bin/bash
# Installs (or reinstalls) the launchd job that runs sync_promotions.sh at 00:05
# and 06:05 local time — this Mac's clock is on Malaysia time (+08), so that is
# just after a promotion's last day ends. Log: ~/Library/Logs/weknora-togather-promotions.log
# Run it now:  launchctl kickstart gui/$(id -u)/local.weknora.togather-promotions
# Uninstall:   launchctl bootout gui/$(id -u)/local.weknora.togather-promotions
#              rm ~/Library/LaunchAgents/local.weknora.togather-promotions.plist
set -euo pipefail
LABEL=local.weknora.togather-promotions
SCRIPT="$(cd "$(dirname "$0")" && pwd)/sync_promotions.sh"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
LOG="$HOME/Library/Logs/weknora-togather-promotions.log"
mkdir -p "$HOME/Library/LaunchAgents" "$HOME/Library/Logs"
cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key>
  <array><string>/bin/bash</string><string>$SCRIPT</string></array>
  <key>StartCalendarInterval</key>
  <array>
    <dict><key>Hour</key><integer>0</integer><key>Minute</key><integer>5</integer></dict>
    <dict><key>Hour</key><integer>6</integer><key>Minute</key><integer>5</integer></dict>
  </array>
  <key>StandardOutPath</key><string>$LOG</string>
  <key>StandardErrorPath</key><string>$LOG</string>
</dict>
</plist>
EOF
plutil -lint "$PLIST" >/dev/null
launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
launchctl bootstrap "gui/$(id -u)" "$PLIST"
echo "installed $LABEL: $SCRIPT at 00:05 and 06:05 (log: $LOG)"
